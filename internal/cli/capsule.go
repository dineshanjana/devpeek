package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/capsule"
	"github.com/dineshanjana/devpeek/internal/model"
)

func capsuleCmd() *cobra.Command {
	var last, tab, out, title, note string
	var noShots, reveal, open, md bool
	cmd := &cobra.Command{
		Use:   "capsule",
		Short: "Save the last minutes as a shareable bug capsule (redacted)",
		Long: `Saves what just happened in one redacted JSON file: your clicks and
field edits (never the values), the requests with their bodies and the code
that sent them, console errors, backend logs and screenshots taken when
something failed.

Attach the file to an issue, send it to a teammate, or give it to an agent.
Open it with "devpeek capsule view <file>".`,
		Example: `  devpeek capsule                         # last 2 minutes
  devpeek capsule --last 5m --title "Save profile fails" --open
  devpeek capsule --md > issue.md          # also print a Markdown summary
  devpeek capsule view devpeek-capsule-20261211-151300.json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			var cap capsule.Capsule
			req := api.CapsuleRequest{Since: last, Tab: tab, Screenshots: !noShots, Title: title, Note: note, Reveal: reveal}
			if err := c.Post(ctx, "/v1/capsule", req, &cap); err != nil {
				return err
			}
			if out == "" {
				out = capsule.DefaultName(time.Now())
			}
			if err := capsule.Write(out, &cap); err != nil {
				return err
			}
			if md {
				fmt.Print(capsule.Markdown(&cap, filepath.Base(out)))
			} else {
				printCapsuleSummary(&cap)
				fmt.Printf("\n%s wrote %s (%s)\n", green("✓"), out, humanBytes(fileSize(out)))
				if reveal {
					fmt.Println(yellow("! contains real secrets (--reveal): don't share it"))
				}
				if len(cap.Screenshots) > 0 {
					fmt.Println(dim("  screenshots can show personal data that text redaction can't hide; check them before sharing"))
				}
				fmt.Println(dim("  view: devpeek capsule view " + out + " · issue text: devpeek capsule md " + out))
			}
			if open {
				return viewCapsule(&cap, "", true)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&last, "last", "2m", "how far back (e.g. 30s, 2m, 10m)")
	cmd.Flags().StringVar(&tab, "tab", "", "only this tab")
	cmd.Flags().StringVarP(&out, "out", "o", "", "file name (default devpeek-capsule-<time>.json)")
	cmd.Flags().StringVar(&title, "title", "", "short title, e.g. \"Save profile fails\"")
	cmd.Flags().StringVar(&note, "note", "", "what you expected and what happened")
	cmd.Flags().BoolVar(&noShots, "no-screenshots", false, "leave screenshots out")
	cmd.Flags().BoolVar(&reveal, "reveal", false, "keep real secrets (never share the result)")
	cmd.Flags().BoolVar(&open, "open", false, "open the viewer afterwards")
	cmd.Flags().BoolVar(&md, "md", false, "print a Markdown summary for an issue instead of the text summary")
	cmd.AddCommand(capsuleViewCmd(), capsuleMDCmd(), capsuleShowCmd())
	return cmd
}

func capsuleViewCmd() *cobra.Command {
	var out string
	var noOpen bool
	cmd := &cobra.Command{
		Use:   "view <file>",
		Short: "Open a capsule in a self-contained HTML viewer",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cap, err := capsule.Load(args[0])
			if err != nil {
				return err
			}
			if out == "" && noOpen {
				out = strings.TrimSuffix(args[0], filepath.Ext(args[0])) + ".html"
			}
			return viewCapsule(cap, out, !noOpen)
		},
	}
	cmd.Flags().StringVarP(&out, "out", "o", "", "write the HTML here (default: a temporary file)")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "only write the HTML file")
	return cmd
}

func capsuleMDCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "md <file>",
		Short: "Print a Markdown summary of a capsule for a GitHub issue",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cap, err := capsule.Load(args[0])
			if err != nil {
				return err
			}
			return writeOutput(out, capsule.Markdown(cap, filepath.Base(args[0])), "Markdown summary")
		},
	}
	cmd.Flags().StringVarP(&out, "out", "o", "", "write to a file instead of stdout")
	return cmd
}

func capsuleShowCmd() *cobra.Command {
	var all, jsonOut bool
	cmd := &cobra.Command{
		Use:   "show <file>",
		Short: "Print a capsule's summary and steps in the terminal",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cap, err := capsule.Load(args[0])
			if err != nil {
				return err
			}
			if jsonOut {
				return printJSON(cap)
			}
			printCapsuleSummary(cap)
			steps := capsule.Steps(cap, 40)
			if all {
				steps = cap.Timeline
			}
			if len(steps) > 0 {
				fmt.Println()
				fmt.Println(bold("Timeline"))
				for _, e := range steps {
					line := fmt.Sprintf("  %s  %-10s %s", e.Time.Local().Format("15:04:05.000"), e.Kind, e.Text)
					if e.Error {
						line = red(line)
					}
					fmt.Println(line)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "every timeline entry, not only steps and errors")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the whole capsule as JSON")
	return cmd
}

func printCapsuleSummary(c *capsule.Capsule) {
	title := c.Title
	if title == "" {
		title = "Capsule"
	}
	s := c.Summary
	fmt.Printf("%s %s\n", bold(title), dim(c.From.Local().Format("15:04:05")+" – "+c.To.Local().Format("15:04:05")))
	failed := fmt.Sprintf("%d failed", s.Failed)
	if s.Failed > 0 {
		failed = red(failed)
	}
	fmt.Printf("  %d requests · %s · %d console errors · %d backend errors · %d actions · %d screenshots\n",
		s.Requests, failed, s.ConsoleErrors, s.BackendErrors, s.Actions, s.Screenshots)
	for _, h := range s.Headline {
		fmt.Println("  " + red("✗") + " " + h)
	}
	if s.Actions == 0 {
		fmt.Println(dim("  no clicks recorded in this window (they're recorded from the moment Devpeek attached)"))
	}
}

func viewCapsule(c *capsule.Capsule, out string, open bool) error {
	page, err := capsule.HTML(c)
	if err != nil {
		return err
	}
	if out == "" {
		f, err := os.CreateTemp("", "devpeek-capsule-*.html")
		if err != nil {
			return err
		}
		out = f.Name()
		f.Close()
	}
	if err := os.WriteFile(out, page, 0o600); err != nil {
		return err
	}
	fmt.Printf("%s viewer: %s\n", green("✓"), out)
	if open {
		if err := openLocal(out); err != nil {
			fmt.Fprintln(os.Stderr, yellow("!")+" couldn't open a browser: "+err.Error())
		}
	}
	return nil
}

// openLocal opens a local file with the system's default handler.
func openLocal(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", abs)
	case "darwin":
		cmd = exec.Command("open", abs)
	default:
		cmd = exec.Command("xdg-open", abs)
	}
	return cmd.Start()
}

func fileSize(path string) int64 {
	if st, err := os.Stat(path); err == nil {
		return st.Size()
	}
	return 0
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// ---- screenshot ----

func screenshotCmd() *cobra.Command {
	var tab, out string
	cmd := &cobra.Command{
		Use:   "screenshot",
		Short: "Save a screenshot of a recorded tab (JPEG)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			path := "/v1/screenshot"
			if tab != "" {
				path += "?tab=" + url.QueryEscape(tab)
			}
			var sh model.Screenshot
			if err := c.Post(ctx, path, nil, &sh); err != nil {
				return err
			}
			if len(sh.Data) == 0 {
				return errors.New("the browser returned an empty screenshot")
			}
			if out == "" {
				out = "devpeek-screenshot-" + time.Now().Format("20060102-150405") + ".jpg"
			}
			if err := os.WriteFile(out, sh.Data, 0o600); err != nil {
				return err
			}
			fmt.Printf("%s wrote %s (%s) · %s\n", green("✓"), out, humanBytes(int64(len(sh.Data))), dim(sh.URL))
			return nil
		},
	}
	cmd.Flags().StringVar(&tab, "tab", "", "tab ID (default: the tab with the newest request)")
	cmd.Flags().StringVarP(&out, "out", "o", "", "file name")
	return cmd
}

// ---- actions ----

func actionsCmd() *cobra.Command {
	var since, tab string
	var limit int
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "actions",
		Short: "What you did in the browser: clicks, field edits (never values), submits, navigations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if since != "" {
				q.Set("since", since)
			}
			if tab != "" {
				q.Set("tab", tab)
			}
			q.Set("limit", fmt.Sprint(limit))
			var res api.ListResponse[model.Action]
			if err := c.Get(context.Background(), "/v1/actions", q, &res); err != nil {
				return err
			}
			if jsonOut {
				return printJSON(res)
			}
			if len(res.Items) == 0 {
				fmt.Println(dim("No actions recorded yet. Click around in the Devpeek window."))
				return nil
			}
			for _, a := range res.Items {
				fmt.Printf("%s  %s\n", dim(a.Time.Local().Format("15:04:05.000")), capsule.ActionText(a))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "only newer than this (30s, 5m)")
	cmd.Flags().StringVar(&tab, "tab", "", "only this tab")
	cmd.Flags().IntVarP(&limit, "limit", "n", 50, "newest N")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "output JSON")
	return cmd
}
