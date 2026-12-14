package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/agentrun"
)

// agentApproveCmd is the PreToolUse hook Devpeek gives Claude Code when it
// runs it for the panel chat. It asks the daemon, which asks the user in
// the panel, and prints Claude Code's hook decision. Any failure denies the
// call: an agent started from the panel never acts without an answer.
func agentApproveCmd() *cobra.Command {
	var conversation string
	cmd := &cobra.Command{
		Use:    "approve",
		Short:  "Claude Code PreToolUse hook for panel chats (Devpeek sets this up)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var in struct {
				ToolName  string          `json:"tool_name"`
				ToolInput json.RawMessage `json:"tool_input"`
			}
			if err := json.NewDecoder(io.LimitReader(os.Stdin, 4<<20)).Decode(&in); err != nil || in.ToolName == "" {
				printHookDecision(agentrun.Decision{Decision: agentrun.Deny, Reason: "Devpeek couldn't read the tool call"})
				return nil
			}
			c, err := mustClient()
			if err != nil {
				printHookDecision(agentrun.Decision{Decision: agentrun.Deny, Reason: "Devpeek isn't running, so nobody can approve this"})
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 11*time.Minute)
			defer cancel()
			var d agentrun.Decision
			err = c.Post(ctx, "/v1/agent/approvals/request", agentrun.ApprovalRequest{
				Conversation: conversation, ToolName: in.ToolName, ToolInput: in.ToolInput,
			}, &d)
			if err != nil {
				d = agentrun.Decision{Decision: agentrun.Deny, Reason: "Devpeek didn't answer: " + err.Error()}
			}
			printHookDecision(d)
			return nil
		},
	}
	cmd.Flags().StringVar(&conversation, "conversation", "", "panel chat ID")
	_ = cmd.MarkFlagRequired("conversation")
	return cmd
}

// printHookDecision writes Claude Code's PreToolUse output. No decision
// prints nothing, so Claude Code's own permission rules apply.
func printHookDecision(d agentrun.Decision) {
	if d.Decision == "" {
		return
	}
	out := map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": d.Decision, "permissionDecisionReason": d.Reason,
	}}
	b, _ := json.Marshal(out)
	fmt.Println(string(b))
}

// agentApprovalsCmd answers the panel's questions from a terminal.
func agentApprovalsCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "approvals [allow|allow-chat|deny <id>]",
		Short: "List or answer what the agent in the Devpeek panel is waiting for",
		Long: `List the edits, commands and tool calls the agent in the Devpeek panel wants to make,
or answer one from the terminal:

  devpeek agent approvals                 what's waiting
  devpeek agent approvals allow a_1f2e3   allow it once
  devpeek agent approvals allow-chat a_1f allow it, and similar calls for the rest of the chat
  devpeek agent approvals deny a_1f2e3`,
		Args: cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			ctx := context.Background()
			if len(args) > 0 {
				if len(args) != 2 {
					return fmt.Errorf("usage: devpeek agent approvals %s <id>", args[0])
				}
				d := map[string]string{"allow": agentrun.Allow, "allow-chat": agentrun.AllowChat, "deny": agentrun.Deny}[args[0]]
				if d == "" {
					return fmt.Errorf("unknown answer %q: use allow, allow-chat or deny", args[0])
				}
				if err := c.Post(ctx, "/v1/agent/approvals/"+args[1], map[string]string{"decision": d}, nil); err != nil {
					return err
				}
				fmt.Printf("%s %s: %s\n", green("✓"), args[1], args[0])
				return nil
			}
			var out struct {
				Approvals []agentrun.PendingApproval `json:"approvals"`
			}
			if err := c.Get(ctx, "/v1/agent/approvals", nil, &out); err != nil {
				return err
			}
			if jsonOut {
				return printJSON(out)
			}
			if len(out.Approvals) == 0 {
				fmt.Println("Nothing is waiting for an answer.")
				return nil
			}
			for _, a := range out.Approvals {
				fmt.Printf("%s  %s wants to %s: %s\n", bold(a.ID), a.Agent, approvalVerb(a.Kind), a.Summary)
				if a.Detail != "" {
					for _, l := range strings.Split(strings.TrimRight(a.Detail, "\n"), "\n") {
						fmt.Println("    " + l)
					}
				}
			}
			fmt.Println(dim("Answer with: devpeek agent approvals allow|allow-chat|deny <id>"))
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "JSON output")
	return cmd
}

func approvalVerb(kind string) string {
	switch kind {
	case "edit":
		return "edit"
	case "command":
		return "run"
	case "codex_mode":
		return "decide"
	}
	return "use a tool"
}
