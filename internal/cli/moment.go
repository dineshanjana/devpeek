package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/moment"
)

func momentCmd() *cobra.Command {
	var note, element, tab string
	var noShot, queue, asJSON bool
	cmd := &cobra.Command{
		Use:   "moment",
		Short: "Capture a browser moment for your agent: page, element, failures, screenshot",
		Long: `Captures what the Devpeek browser shows right now, the same way the Devpeek
panel in the page does: a screenshot (sensitive fields covered), the element
you name with the component and source line that rendered it, failed
requests and requests that fed that element (with server and database time),
console errors and your last actions. Secrets are redacted.

It prints a Markdown summary for an agent. With --queue, your next Claude
Code prompt picks it up through the Devpeek hook; agents can also read it
with the MCP tool get_moment.

Easier from the browser: click the Devpeek button on the left edge of the
page, point at the element and type your question.`,
		Example: `  devpeek moment --note "total is wrong" --element ".total-value"
  devpeek moment --queue --note "why is this list empty?"
  devpeek moment list
  devpeek moment show m_7f3a2c91
  devpeek moment screenshot m_7f3a2c91 -o total.jpg`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			req := api.MomentRequest{Note: note, Tab: tab, Element: element, Screenshot: !noShot}
			if queue {
				req.Destination = moment.ToTerminal
			}
			var out api.MomentResponse
			if err := c.Post(ctx, "/v1/moments", req, &out); err != nil {
				return err
			}
			if asJSON {
				return printJSON(out)
			}
			fmt.Print(out.Markdown)
			if queue {
				fmt.Fprintln(os.Stderr, green("✓")+" queued: your next Claude Code prompt picks it up (Devpeek hook), or ask your agent to call get_moment.")
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&note, "note", "n", "", "what you want the agent to look at")
	cmd.Flags().StringVarP(&element, "element", "e", "", "CSS selector of the element to describe, e.g. \".total-value\"")
	cmd.Flags().StringVar(&tab, "tab", "", "tab ID (default: the tab with the newest request)")
	cmd.Flags().BoolVar(&noShot, "no-screenshot", false, "don't take a screenshot")
	cmd.Flags().BoolVar(&queue, "queue", false, "queue it for your terminal agent (the Claude Code hook announces it)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.AddCommand(momentListCmd(), momentShowCmd(), momentShotCmd())
	return cmd
}

func momentListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List recent moments (kept in memory until Devpeek stops)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			var out api.ListResponse[moment.Moment]
			if err := c.Get(context.Background(), "/v1/moments", nil, &out); err != nil {
				return err
			}
			if asJSON {
				return printJSON(out)
			}
			if len(out.Items) == 0 {
				fmt.Println(dim("No moments yet. Click the Devpeek button in the page, or run: devpeek moment --note \"…\""))
				return nil
			}
			for _, m := range out.Items {
				state := ""
				switch {
				case m.Destination == moment.ToReport:
					state = dim("bug report")
				case m.Destination == moment.ToPanel:
					state = dim("sent to the panel chat")
				case m.Delivered != nil:
					state = green("delivered")
				case m.Destination == moment.ToTerminal:
					state = yellow("waiting for your agent")
				}
				line := fmt.Sprintf("%s  %s  %s", bold(m.ID), m.Time.Local().Format("15:04:05"), state)
				fmt.Println(line)
				if m.Note != "" {
					fmt.Println("    " + truncMiddle(strings.Join(strings.Fields(m.Note), " "), 100))
				}
				if e := m.Element; e != nil {
					el := "<" + e.Tag + ">"
					if c := e.Component; c != nil && c.Location() != "" {
						el += " " + c.Location()
					}
					fmt.Println(dim("    " + el))
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func momentShowCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show [id]",
		Short: "Print a moment's summary (default: the newest)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			id := "last"
			if len(args) == 1 {
				id = args[0]
			}
			var out api.MomentResponse
			if err := c.Get(context.Background(), "/v1/moments/"+url.PathEscape(id), nil, &out); err != nil {
				return err
			}
			if asJSON {
				return printJSON(out)
			}
			fmt.Print(out.Markdown)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func momentShotCmd() *cobra.Command {
	var outPath string
	cmd := &cobra.Command{
		Use:   "screenshot [id]",
		Short: "Save a moment's screenshot as a JPEG file",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			id := "last"
			if len(args) == 1 {
				id = args[0]
			}
			resp, err := c.Raw(context.Background(), "/v1/moments/"+url.PathEscape(id)+"/screenshot", nil)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("no screenshot (%s)", resp.Status)
			}
			if outPath == "" {
				outPath = "devpeek-" + id + ".jpg"
			}
			f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, io.LimitReader(resp.Body, 50<<20)); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			fmt.Println(green("✓") + " saved " + outPath)
			return nil
		},
	}
	cmd.Flags().StringVarP(&outPath, "output", "o", "", "file to write (default devpeek-<id>.jpg)")
	return cmd
}
