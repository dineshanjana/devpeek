package cli

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/doctor"
)

func doctorCmd() *cobra.Command {
	var since, host, tab, format, out string
	var verbose bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check captured traffic for errors, performance problems and security issues",
		Long: "Analyse the captured traffic and report problems: failing endpoints, CORS errors, unreachable\n" +
			"servers, duplicate and N+1 requests, slow endpoints, request waterfalls, large responses,\n" +
			"secrets in URLs, risky CORS, insecure cookies, missing security headers, mixed content and\n" +
			"third-party hosts.\n\n" +
			"Use the app first (or reproduce a flow), then run doctor. Reports are redacted, so the\n" +
			"Markdown and HTML versions are safe to attach to issues and PRs.",
		Example: "  devpeek doctor\n" +
			"  devpeek doctor --since 10m --host localhost:8080\n" +
			"  devpeek doctor --format md -o doctor.md\n" +
			"  devpeek doctor --format html -o doctor.html",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			for k, v := range map[string]string{"since": since, "host": host, "tab": tab} {
				if v != "" {
					q.Set(k, v)
				}
			}
			var rep doctor.Report
			if err := c.Get(context.Background(), "/v1/doctor", q, &rep); err != nil {
				return err
			}
			var text string
			switch format {
			case "json":
				if out == "" {
					return printJSON(rep)
				}
				b, _ := jsonIndent(rep)
				text = string(b)
			case "md", "markdown":
				text = doctor.Markdown(rep)
			case "html":
				text = doctor.HTML(rep)
			case "", "text":
				if out != "" {
					return fmt.Errorf("--out needs --format md, html or json")
				}
				printDoctor(rep, verbose)
				return nil
			default:
				return fmt.Errorf("unknown format %q (use text, md, html or json)", format)
			}
			if out == "" {
				fmt.Print(text)
				return nil
			}
			if err := os.WriteFile(out, []byte(text), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "%s wrote %s · %s\n", green("✓"), out, doctor.Headline(rep))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&since, "since", "", "only traffic newer than this (5m, 1h); default: everything captured")
	fl.StringVar(&host, "host", "", "only requests to hosts containing this")
	fl.StringVar(&tab, "tab", "", "only this tab")
	fl.StringVar(&format, "format", "text", "text, md, html or json")
	fl.StringVarP(&out, "out", "o", "", "write the report to a file")
	fl.BoolVarP(&verbose, "verbose", "v", false, "show hints and request IDs for info findings too")
	return cmd
}

func printDoctor(rep doctor.Report, verbose bool) {
	fmt.Println(bold("Devpeek doctor") + "  " + dim(doctor.Headline(rep)))
	for _, n := range rep.Notes {
		fmt.Println(dim("  " + n))
	}
	if len(rep.Findings) == 0 {
		fmt.Println()
		fmt.Println(green("✓") + " Nothing to report.")
		return
	}
	icon := map[doctor.Severity]string{doctor.SevError: red("✗"), doctor.SevWarning: yellow("!"), doctor.SevInfo: blue("i")}
	color := map[doctor.Severity]func(string) string{doctor.SevError: red, doctor.SevWarning: yellow, doctor.SevInfo: blue}
	last := doctor.Severity("")
	for _, f := range rep.Findings {
		if f.Severity != last {
			last = f.Severity
			fmt.Println()
			label := map[doctor.Severity]string{doctor.SevError: "Errors", doctor.SevWarning: "Warnings", doctor.SevInfo: "Notes"}[f.Severity]
			fmt.Println(color[f.Severity](bold(label)))
		}
		fmt.Printf("  %s %s %s\n", icon[f.Severity], bold(f.Title), dim("["+f.Category+"]"))
		full := verbose || f.Severity != doctor.SevInfo
		if f.Detail != "" {
			fmt.Println(indent(wrap(f.Detail, termWidth()-6), "    "))
		}
		if full && f.Hint != "" {
			fmt.Println(indent(wrap("→ "+f.Hint, termWidth()-6), "    "))
		}
		if full && len(f.Requests) > 0 {
			ids := make([]string, len(f.Requests))
			for i, id := range f.Requests {
				ids[i] = fmt.Sprintf("#%d", id)
			}
			fmt.Println(dim("    requests " + strings.Join(ids, " ")))
		}
	}
	fmt.Println()
	fmt.Println(dim("devpeek inspect <id> shows a request · --format md|html -o file saves a shareable report"))
}

// wrap breaks text into lines of at most width characters at spaces.
func wrap(s string, width int) string {
	if width < 30 {
		width = 30
	}
	var lines []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, w := range strings.Fields(para) {
			if line != "" && len([]rune(line))+1+len([]rune(w)) > width {
				lines = append(lines, line)
				line = w
				continue
			}
			if line == "" {
				line = w
			} else {
				line += " " + w
			}
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
