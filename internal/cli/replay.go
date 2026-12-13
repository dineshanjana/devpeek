package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/redact"
	"github.com/dineshanjana/devpeek/internal/replay"
	"github.com/dineshanjana/devpeek/internal/textdiff"
)

// fetchDetail gets one request; reveal=true returns raw (unredacted) values.
func fetchDetail(id string, reveal bool) (*api.DetailResponse, error) {
	c, err := mustClient()
	if err != nil {
		return nil, err
	}
	q := url.Values{"source": {"false"}}
	if reveal {
		q.Set("reveal", "true")
	}
	var d api.DetailResponse
	if err := c.Get(context.Background(), "/v1/requests/"+strings.TrimPrefix(id, "#"), q, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func newRedactor() *redact.Redactor {
	cfg, _ := config.Load()
	return redact.New(redact.Options{
		Headers: cfg.Redaction.Headers, JSONFields: cfg.Redaction.JSONFields,
		QueryParams: cfg.Redaction.QueryParams, JWTSummary: cfg.JWTSummaryEnabled(),
	})
}

func defaultShell() string {
	if runtime.GOOS == "windows" && os.Getenv("MSYSTEM") == "" && os.Getenv("SHELL") == "" {
		return replay.ShellPowerShell
	}
	return replay.ShellBash
}

// ---- curl ----

func curlCmd() *cobra.Command {
	var reveal bool
	var shell string
	cmd := &cobra.Command{
		Use:   "curl <id>",
		Short: "Print a captured request as a curl command",
		Long: "Print a captured request as a curl command.\n\n" +
			"Secrets (cookies, tokens) are redacted unless you pass --reveal, so the default output is safe to\n" +
			"paste into an issue but won't authenticate. --shell powershell targets PowerShell 7.3+; Windows\n" +
			"PowerShell 5.1 mangles double quotes in arguments, so use bash (Git Bash/WSL) or cmd there.",
		Example: "  devpeek curl 42\n  devpeek curl 42 --reveal --shell bash",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := fetchDetail(args[0], reveal)
			if err != nil {
				return err
			}
			spec, err := replay.FromRequest(d.Item)
			if err != nil {
				fmt.Fprintln(os.Stderr, yellow("! "+err.Error()))
			}
			out, err := replay.Curl(spec, shell)
			if err != nil {
				return err
			}
			fmt.Println(out)
			if !reveal && len(d.Redacted) > 0 {
				fmt.Fprintln(os.Stderr, dim("redacted: "+strings.Join(d.Redacted, ", ")+" (use --reveal for a working command)"))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&reveal, "reveal", false, "include real cookies and tokens (local terminal only)")
	cmd.Flags().StringVar(&shell, "shell", defaultShell(), "quoting style: bash, powershell or cmd")
	return cmd
}

// ---- replay ----

type replayOpts struct {
	edit, yes, full, reveal, asJSON, noDiff bool
	method, url, data                       string
	headers                                 []string
	timeout                                 time.Duration
}

func replayCmd() *cobra.Command {
	var o replayOpts
	cmd := &cobra.Command{
		Use:   "replay <id>",
		Short: "Send a captured request again (optionally edited) and compare the response",
		Long: "Send a captured request again from the terminal, with its original headers and cookies, and\n" +
			"compare the new response with the one the browser got.\n\n" +
			"The replay is sent by devpeek, not the browser: there's no CORS check, and it isn't captured.\n" +
			"Requests that can change data (POST, PUT, PATCH, DELETE) ask for confirmation unless you pass --yes.",
		Example: "  devpeek replay 42\n" +
			"  devpeek replay 42 --edit                      open the request in your editor first\n" +
			"  devpeek replay 42 --data '{\"dob\":\"1995-12-10\"}' --yes\n" +
			"  devpeek replay 42 -H 'Authorization: Bearer x' -X PUT",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return runReplay(args[0], o) },
	}
	fl := cmd.Flags()
	fl.BoolVarP(&o.edit, "edit", "e", false, "edit the request in $EDITOR before sending")
	fl.StringVarP(&o.method, "method", "X", "", "override the HTTP method")
	fl.StringVar(&o.url, "url", "", "override the URL")
	fl.StringArrayVarP(&o.headers, "header", "H", nil, "set a header ('Name: value'); 'Name:' removes it")
	fl.StringVarP(&o.data, "data", "d", "", "replace the request body")
	fl.BoolVarP(&o.yes, "yes", "y", false, "don't ask before re-sending requests that can change data")
	fl.BoolVar(&o.full, "body", false, "show the full response body")
	fl.BoolVar(&o.reveal, "reveal", false, "show secrets in the output unredacted")
	fl.BoolVar(&o.noDiff, "no-diff", false, "don't compare with the original response")
	fl.BoolVar(&o.asJSON, "json", false, "output JSON")
	fl.DurationVar(&o.timeout, "timeout", 30*time.Second, "request timeout")
	return cmd
}

func runReplay(id string, o replayOpts) error {
	d, err := fetchDetail(id, true) // raw values: the replay needs the real cookies
	if err != nil {
		return err
	}
	orig := d.Item
	spec, buildErr := replay.FromRequest(orig)
	if o.method != "" {
		spec.Method = strings.ToUpper(o.method)
	}
	if o.url != "" {
		spec.URL = o.url
	}
	for _, h := range o.headers {
		name, value, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return fmt.Errorf("invalid header %q (use 'Name: value')", h)
		}
		if strings.TrimSpace(value) == "" {
			spec.Del(strings.TrimSpace(name))
		} else {
			spec.Set(strings.TrimSpace(name), strings.TrimSpace(value))
		}
	}
	if o.data != "" {
		spec.Body, buildErr = o.data, nil
	}
	if o.edit {
		if spec, err = editSpec(spec, orig.ID); err != nil {
			return err
		}
		buildErr = nil
	}
	if buildErr != nil {
		return buildErr
	}
	if !replay.SafeMethod(spec.Method) && !o.yes {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return fmt.Errorf("%s can change data on the server; pass --yes to send it", spec.Method)
		}
		fmt.Fprintf(os.Stderr, "Send %s %s again? It may change data on the server. [y/N] ", bold(spec.Method), spec.URL)
		ans, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
			return errors.New("canceled")
		}
	}

	ctx, cancel := ctxWithSignals()
	defer cancel()
	res, err := replay.Send(ctx, spec, o.timeout)
	if err != nil {
		return fmt.Errorf("replay failed: %w", err)
	}

	rd := newRedactor()
	rep := &redact.Report{}
	respHeaders := model.Headers{}
	for k, v := range res.Headers {
		respHeaders[k] = strings.Join(v, ", ")
	}
	ct := res.Headers.Get("Content-Type")
	newBody := model.Body{State: model.BodyEmpty}
	if len(res.Body) > 0 {
		newBody = model.Body{State: model.BodyCaptured, Size: int64(len(res.Body)), Truncated: res.Truncated}
		if replay.IsText(ct, res.Body) {
			newBody.Text = string(res.Body)
		} else {
			newBody.Base64 = true
		}
	}
	origBody := orig.ResponseBody
	if !o.reveal {
		respHeaders = rd.Headers(respHeaders, "response.headers", rep)
		newBody = rd.Body(newBody, "response.body", rep)
		origBody = rd.Body(origBody, "original.response.body", rep)
	}
	diff := ""
	if !o.noDiff && origBody.State == model.BodyCaptured && !origBody.Base64 && newBody.Text != "" {
		diff = textdiff.Unified(prettyBody(origBody.Text), prettyBody(newBody.Text), 2, 60)
	}

	if o.asJSON {
		sent := spec
		if !o.reveal {
			hs := model.Headers{}
			for _, h := range spec.Headers {
				hs[h.Name] = h.Value
			}
			hs = rd.Headers(hs, "request.headers", rep)
			sent.Headers = nil
			for _, h := range spec.Headers {
				sent.Headers = append(sent.Headers, replay.Header{Name: h.Name, Value: hs[h.Name]})
			}
			sent.URL = rd.URL(sent.URL, "request.url", rep)
			sent.Body = rd.Body(model.Body{State: model.BodyCaptured, Text: sent.Body}, "request.body", rep).Text
		}
		return printJSON(map[string]any{
			"replayed_id": orig.ID,
			"request":     map[string]any{"method": sent.Method, "url": sent.URL, "headers": sent.Headers, "body": sent.Body},
			"response": map[string]any{"status": res.Status, "status_text": res.StatusText, "duration_ms": res.Duration.Milliseconds(),
				"headers": respHeaders, "body": newBody},
			"original":     map[string]any{"status": orig.Status, "duration_ms": orig.DurationMs, "error": api.ErrorText(orig)},
			"body_changed": diff != "",
			"body_diff":    diff,
			"redacted":     rep.Paths(),
		})
	}

	fmt.Printf("%s %s %s\n", bold(fmt.Sprintf("replay of #%d", orig.ID)), bold(spec.Method), spec.URL)
	fmt.Println(dim("  sent by devpeek from this terminal (not the browser), so it isn't captured"))
	status := fmt.Sprintf("%d %s", res.Status, res.StatusText)
	fmt.Printf("  %-9s %s  %s  %s\n", "now", statusColor(res.Status, "finished")(status), fmtDuration(float64(res.Duration.Microseconds())/1000), fmtSize(int64(len(res.Body))))
	before := fmt.Sprintf("%d %s", orig.Status, orig.StatusText)
	if orig.State == model.StateFailed {
		before = "failed: " + api.ErrorText(orig)
	}
	fmt.Printf("  %-9s %s  %s\n", "original", statusColor(orig.Status, string(orig.State))(before), fmtDuration(orig.DurationMs))
	printHeaders(os.Stdout, "Response headers", respHeaders)
	printBody(os.Stdout, "Response body", newBody, ct, o.full)
	switch {
	case o.noDiff:
	case diff != "":
		fmt.Println()
		fmt.Println(bold("Changes vs the original response body"))
		for _, line := range strings.Split(strings.TrimRight(diff, "\n"), "\n") {
			switch {
			case strings.HasPrefix(line, "- "):
				fmt.Println("  " + red(line))
			case strings.HasPrefix(line, "+ "):
				fmt.Println("  " + green(line))
			default:
				fmt.Println("  " + dim(line))
			}
		}
	case origBody.State == model.BodyCaptured && newBody.Text != "":
		fmt.Println()
		fmt.Println(dim("Response body is the same as the original."))
	}
	if paths := rep.Paths(); len(paths) > 0 {
		fmt.Println()
		fmt.Println(dim("redacted: " + strings.Join(paths, ", ") + "  (use --reveal to see raw values)"))
	}
	return nil
}

// editSpec opens the request in the user's editor and parses it back. The
// temp file holds real cookies, so it is private and removed afterwards.
func editSpec(s replay.Spec, id uint64) (replay.Spec, error) {
	f, err := os.CreateTemp("", "devpeek-replay-*.http")
	if err != nil {
		return s, err
	}
	path := f.Name()
	defer os.Remove(path)
	_ = os.Chmod(path, 0o600)
	header := fmt.Sprintf("# Replay of request #%d. Edit it, save and close the editor to send it.\n"+
		"# Delete everything to cancel. Lines starting with # at the top are ignored.\n", id)
	if _, err := f.WriteString(header + replay.Format(s)); err != nil {
		f.Close()
		return s, err
	}
	f.Close()
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
		if runtime.GOOS == "windows" {
			editor = "notepad"
		}
	}
	fields := strings.Fields(editor)
	cmd := exec.Command(fields[0], append(fields[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return s, fmt.Errorf("editor %q failed: %w", editor, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if strings.TrimSpace(stripComments(string(data))) == "" {
		return s, errors.New("canceled (the request was empty)")
	}
	return replay.Parse(string(data))
}

func stripComments(s string) string {
	var b strings.Builder
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(l, "\ufeff")), "#") {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}
