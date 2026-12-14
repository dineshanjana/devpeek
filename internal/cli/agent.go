package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/agentsetup"
	"github.com/dineshanjana/devpeek/internal/config"
)

// hookCmd is what Claude Code runs on every prompt. It must be fast and
// quiet: no output when Devpeek isn't running or nothing new failed, and it
// never fails the prompt.
func hookCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "hook claude",
		Short:  "Claude Code prompt hook: adds a one-line runtime status when something failed",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "claude" {
				return fmt.Errorf("unknown hook %q (supported: claude)", args[0])
			}
			var in struct {
				SessionID string `json:"session_id"`
			}
			_ = json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&in)
			if os.Getenv("DEVPEEK_CONVERSATION") != "" {
				return nil // a chat started from the panel: the user is already looking at the page
			}
			c, err := mustClient()
			if err != nil {
				return nil // not running: say nothing
			}
			since := agentsetup.SessionSince(filepath.Join(config.Dir(), "hooks"), in.SessionID, time.Now())
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if s := agentsetup.Status(ctx, c, since); s != "" {
				fmt.Println(s)
			}
			if s := agentsetup.Moments(ctx, c, c); s != "" {
				fmt.Println(s)
			}
			return nil
		},
	}
	return cmd
}

func agentCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Connect Devpeek to coding agents (Claude Code hook, CLAUDE.md / AGENTS.md)",
	}
	cmd.AddCommand(agentSetupCmd(), agentSnippetCmd(), agentApproveCmd(), agentApprovalsCmd())
	return cmd
}

func agentSetupCmd() *cobra.Command {
	var scope string
	var dryRun, remove bool
	cmd := &cobra.Command{
		Use:   "setup claude",
		Short: "Install the Claude Code hook that tells the agent when requests fail",
		Long: `Adds a UserPromptSubmit hook to Claude Code's settings. On each prompt it
adds one line like:

  [Devpeek] Browser runtime in the last 3m: 2 failed requests: #42 PATCH /api/profile → 500 (×2)

only when something new failed. It prints nothing when Devpeek isn't running,
and never sends your prompt anywhere.

Scopes: local (.claude/settings.local.json, just you, this project),
project (.claude/settings.json, shared with the team), user (~/.claude/settings.json, all projects).`,
		Example: `  devpeek agent setup claude                 # this project, just you
  devpeek agent setup claude --scope user    # every project
  devpeek agent setup claude --remove`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "claude" {
				return fmt.Errorf("unknown agent %q: hooks exist for Claude Code (claude); for Codex and others use: devpeek agent snippet --write AGENTS.md", args[0])
			}
			path, err := settingsPath(scope)
			if err != nil {
				return err
			}
			doc, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			existed := err == nil
			var out []byte
			var changed bool
			if remove {
				if !existed {
					fmt.Println(dim("Nothing to remove: " + path + " doesn't exist."))
					return nil
				}
				out, changed, err = agentsetup.RemoveHook(doc)
			} else {
				out, changed, err = agentsetup.MergeHook(doc, hookCommand())
			}
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if !changed {
				if remove {
					fmt.Println(dim("The Devpeek hook isn't in " + path + "."))
				} else {
					fmt.Println(green("✓") + " the Devpeek hook is already in " + path)
				}
				return nil
			}
			if dryRun {
				fmt.Println(dim("Would write " + path + ":"))
				fmt.Print(string(out))
				return nil
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if existed {
				if err := os.WriteFile(path+".bak", doc, 0o600); err != nil {
					return err
				}
			}
			if err := os.WriteFile(path, out, 0o600); err != nil {
				return err
			}
			if remove {
				fmt.Println(green("✓") + " removed the Devpeek hook from " + path)
				return nil
			}
			fmt.Println(green("✓") + " added the Devpeek hook to " + path)
			if existed {
				fmt.Println(dim("  backup: " + path + ".bak"))
			}
			fmt.Println(dim("  Claude Code picks it up in new sessions (or after /hooks)."))
			fmt.Println(dim("  MCP tools, if not added yet: claude mcp add --scope user devpeek -- devpeek mcp"))
			fmt.Println(dim("  Instructions for the agent: devpeek agent snippet --write CLAUDE.md"))
			return nil
		},
	}
	cmd.Flags().StringVar(&scope, "scope", "local", "local, project or user")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the new settings without writing them")
	cmd.Flags().BoolVar(&remove, "remove", false, "remove the hook")
	return cmd
}

func settingsPath(scope string) (string, error) {
	switch scope {
	case "local":
		return filepath.Join(".claude", "settings.local.json"), nil
	case "project":
		return filepath.Join(".claude", "settings.json"), nil
	case "user":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".claude", "settings.json"), nil
	}
	return "", fmt.Errorf("unknown scope %q (use local, project or user)", scope)
}

// hookCommand is "devpeek hook claude" when devpeek is on PATH as this same
// program, otherwise the full path (quoted).
func hookCommand() string {
	self, err := os.Executable()
	if err == nil {
		if p, err := exec.LookPath("devpeek"); err == nil && sameFile(p, self) {
			return "devpeek hook claude"
		}
		return `"` + filepath.ToSlash(self) + `" hook claude`
	}
	return "devpeek hook claude"
}

func sameFile(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

func agentSnippetCmd() *cobra.Command {
	var write string
	cmd := &cobra.Command{
		Use:   "snippet",
		Short: "Print (or add) Devpeek instructions for CLAUDE.md or AGENTS.md",
		Example: `  devpeek agent snippet                    # print it
  devpeek agent snippet --write CLAUDE.md   # Claude Code
  devpeek agent snippet --write AGENTS.md   # Codex and other agents`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if write == "" {
				fmt.Print(agentsetup.Snippet())
				return nil
			}
			if !strings.EqualFold(filepath.Ext(write), ".md") {
				return fmt.Errorf("%s: expected a Markdown file such as CLAUDE.md or AGENTS.md", write)
			}
			doc, err := os.ReadFile(write)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			out, changed := agentsetup.UpsertSnippet(string(doc))
			if !changed {
				fmt.Println(green("✓") + " " + write + " already has the current Devpeek section")
				return nil
			}
			if err := os.WriteFile(write, []byte(out), 0o644); err != nil {
				return err
			}
			verb := "added the Devpeek section to"
			if strings.Contains(string(doc), "<!-- devpeek:start -->") {
				verb = "updated the Devpeek section in"
			}
			fmt.Println(green("✓") + " " + verb + " " + write)
			return nil
		},
	}
	cmd.Flags().StringVar(&write, "write", "", "add or update the section in this file")
	return cmd
}
