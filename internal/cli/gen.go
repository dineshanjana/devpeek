package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/apispec"
	"github.com/dineshanjana/devpeek/internal/codegen"
	"github.com/dineshanjana/devpeek/internal/contract"
	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/mock"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/testgen"
	"github.com/dineshanjana/devpeek/internal/traffic"
	"github.com/dineshanjana/devpeek/internal/version"
)

// trafficFlags adds the shared traffic selection flags.
func trafficFlags(cmd *cobra.Command, q *traffic.Query) {
	fl := cmd.Flags()
	fl.StringVar(&q.Host, "host", "", "only requests to hosts containing this (e.g. localhost:8080)")
	fl.StringVarP(&q.URL, "url", "u", "", "only URLs containing this")
	fl.StringVar(&q.Since, "since", "", "only traffic newer than this (5m, 1h)")
	fl.StringVar(&q.Tab, "tab", "", "only this tab")
	fl.StringVar(&q.Snapshot, "snapshot", "", "use a saved snapshot instead of the live capture (works offline)")
	fl.StringVar(&q.Session, "session", "", "use a history session (ID, name or \"last\") instead of the live capture")
}

func loadTraffic(q traffic.Query) (*traffic.Result, error) {
	res, err := traffic.Load(context.Background(), q)
	if err != nil {
		return nil, err
	}
	if len(res.Requests) == 0 {
		return nil, fmt.Errorf("no fetch/XHR requests captured%s yet; use your app in the Devpeek browser first", filterNote(q))
	}
	return res, nil
}

func filterNote(q traffic.Query) string {
	var parts []string
	if q.Host != "" {
		parts = append(parts, "host "+q.Host)
	}
	if q.URL != "" {
		parts = append(parts, "URL "+q.URL)
	}
	if q.Since != "" {
		parts = append(parts, "since "+q.Since)
	}
	if len(parts) == 0 {
		return ""
	}
	return " matching " + strings.Join(parts, ", ")
}

func tool() string { return "devpeek " + version.Version }

// writeOutput prints to stdout or writes a file.
func writeOutput(out, text, what string) error {
	if out == "" {
		fmt.Print(text)
		if !strings.HasSuffix(text, "\n") {
			fmt.Println()
		}
		return nil
	}
	if dir := filepath.Dir(out); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(out, []byte(text), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s wrote %s · %s\n", green("✓"), out, what)
	return nil
}

func warnMultiHost(sp *apispec.Spec, q traffic.Query) {
	if hosts := sp.Hosts(); len(hosts) > 1 && q.Host == "" {
		fmt.Fprintf(os.Stderr, "%s traffic from %d hosts (%s); use --host to pick one\n", yellow("!"), len(hosts), strings.Join(hosts, ", "))
	}
}

// ---- spec ----

func specCmd() *cobra.Command {
	var q traffic.Query
	var out, format, title string
	var noExamples bool
	cmd := &cobra.Command{
		Use:   "spec",
		Short: "Write an OpenAPI 3.1 spec inferred from the captured API traffic",
		Long: `Writes an OpenAPI 3.1 document describing every fetch/XHR endpoint Devpeek
captured: paths with parameters, query parameters, request bodies and the
response for each status code, with schemas inferred from real bodies.
It only describes what was seen; review it before publishing.`,
		Example: `  devpeek spec --host localhost:8080 -o openapi.yaml
  devpeek spec --format json
  devpeek spec --snapshot before`,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := loadTraffic(q)
			if err != nil {
				return err
			}
			sp := apispec.Build(res.Requests)
			if len(sp.Operations) == 0 {
				return fmt.Errorf("no API calls to describe (skipped: %v)", sp.Skipped)
			}
			warnMultiHost(sp, q)
			if title == "" {
				title = "API at " + sp.Hosts()[0]
			}
			doc := sp.OpenAPI(apispec.DocOptions{Title: title, Examples: !noExamples, Tool: tool()})
			var text string
			switch format {
			case "yaml", "yml":
				b, err := apispec.YAML(doc)
				if err != nil {
					return err
				}
				text = string(b)
			case "json":
				b, err := json.MarshalIndent(doc, "", "  ")
				if err != nil {
					return err
				}
				text = string(b) + "\n"
			default:
				return fmt.Errorf("unknown format %q (use yaml or json)", format)
			}
			return writeOutput(out, text, fmt.Sprintf("%d operations from %d requests (%s)", len(sp.Operations), len(res.Requests), res.Source))
		},
	}
	trafficFlags(cmd, &q)
	cmd.Flags().StringVarP(&out, "out", "o", "", "write to a file instead of stdout")
	cmd.Flags().StringVar(&format, "format", "yaml", "yaml or json")
	cmd.Flags().StringVar(&title, "title", "", "info.title of the document")
	cmd.Flags().BoolVar(&noExamples, "no-examples", false, "leave out the captured (redacted) example bodies")
	return cmd
}

// ---- types ----

func typesCmd() *cobra.Command {
	var q traffic.Query
	var out, lang, pkg string
	cmd := &cobra.Command{
		Use:   "types [endpoint or request ID...]",
		Short: "Generate TypeScript, Zod or Go types from captured request and response bodies",
		Long: `Generates types for the request body, success response and error response
of each endpoint, inferred from every captured call. Without arguments it
covers all endpoints; otherwise name them as "PATCH /api/profile" or by a
request ID.`,
		Example: `  devpeek types --lang ts -o src/api/types.ts
  devpeek types "GET /api/users/:id" --lang zod
  devpeek types 42 --lang go --package client`,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := loadTraffic(q)
			if err != nil {
				return err
			}
			sp := apispec.Build(res.Requests)
			ops, err := selectOps(sp, res.Requests, args)
			if err != nil {
				return err
			}
			var named []codegen.Named
			for _, op := range ops {
				named = append(named, codegen.ForOperation(op)...)
			}
			if len(named) == 0 {
				return errors.New("no JSON bodies captured for these endpoints, so there is nothing to type")
			}
			header := fmt.Sprintf("Generated by %s from %d captured requests (%s).\nTypes describe only what was seen: fields that never appeared are missing.", tool(), len(res.Requests), res.Source)
			code, err := codegen.Generate(lang, named, codegen.Options{Package: pkg, Header: header})
			if err != nil {
				return err
			}
			return writeOutput(out, code, fmt.Sprintf("%d types for %d endpoints", len(named), len(ops)))
		},
	}
	trafficFlags(cmd, &q)
	cmd.Flags().StringVarP(&out, "out", "o", "", "write to a file instead of stdout")
	cmd.Flags().StringVarP(&lang, "lang", "l", "ts", "ts, zod or go")
	cmd.Flags().StringVar(&pkg, "package", "api", "Go package name")
	return cmd
}

var methodRe = regexp.MustCompile(`^(?i)(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)$`)

// selectOps resolves arguments ("PATCH /api/profile", "PATCH", "/api/x",
// "42") to operations. No arguments: all of them.
func selectOps(sp *apispec.Spec, reqs []model.Request, args []string) ([]*apispec.Operation, error) {
	if len(args) == 0 {
		return sp.Operations, nil
	}
	// Join "PATCH" "/api/profile" given as two arguments.
	var specs []string
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if methodRe.MatchString(a) && i+1 < len(args) && strings.HasPrefix(args[i+1], "/") {
			a += " " + args[i+1]
			i++
		}
		specs = append(specs, a)
	}
	var out []*apispec.Operation
	seen := map[*apispec.Operation]bool{}
	for _, s := range specs {
		var op *apispec.Operation
		if ids, err := traffic.ParseIDs([]string{s}); err == nil && len(ids) == 1 {
			for i := range reqs {
				if reqs[i].ID == ids[0] {
					op = sp.FindOn(reqs[i].Host, reqs[i].Method, reqs[i].Path)
				}
			}
			if op == nil {
				return nil, fmt.Errorf("request #%d isn't a captured API call", ids[0])
			}
		} else if m, p, ok := strings.Cut(s, " "); ok {
			ops := sp.FindAll(m, strings.TrimSpace(p))
			if len(ops) > 1 {
				hosts := make([]string, len(ops))
				for i, o := range ops {
					hosts[i] = o.Host
				}
				return nil, fmt.Errorf("%q was captured on several hosts (%s); add --host", s, strings.Join(hosts, ", "))
			}
			if len(ops) == 1 {
				op = ops[0]
			}
		}
		if op == nil {
			return nil, fmt.Errorf("no captured endpoint matches %q (see: devpeek endpoints)", s)
		}
		if !seen[op] {
			seen[op] = true
			out = append(out, op)
		}
	}
	return out, nil
}

// ---- test ----

func testCmd() *cobra.Command {
	var q traffic.Query
	var out, format string
	var expect int
	var errorsOnly bool
	cmd := &cobra.Command{
		Use:   "test <request ID...>",
		Short: "Turn captured requests into Playwright tests, Go tests, .http files or curl",
		Long: `Writes a test that sends the captured request again and checks the
response status and shape. A request that failed when captured (a bug)
becomes a regression test that expects success: it fails until the bug is
fixed. Secrets redacted at capture become environment variables.`,
		Example: `  devpeek test 42 -o tests/profile.spec.ts
  devpeek test 42 43 --format go -o api_test.go
  devpeek test --errors --format http -o failing.http`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 && !errorsOnly {
				return errors.New("give request IDs (see: devpeek requests) or use --errors")
			}
			res, err := loadTraffic(q)
			if err != nil {
				return err
			}
			var picked []model.Request
			if errorsOnly {
				for _, r := range res.Requests {
					if ok, _ := apispec.Usable(&r); ok && r.Status >= 400 {
						picked = append(picked, r)
					}
				}
				if len(picked) == 0 {
					return errors.New("no failed API requests captured")
				}
			}
			if len(args) > 0 {
				ids, err := traffic.ParseIDs(args)
				if err != nil {
					return err
				}
				more, err := res.Find(ids)
				if err != nil {
					return err
				}
				picked = append(picked, more...)
			}
			sp := apispec.Build(res.Requests)
			var cases []testgen.Case
			for _, r := range picked {
				c := testgen.Case{Request: r, ExpectStatus: expect}
				if op := sp.FindOn(r.Host, r.Method, r.Path); op != nil {
					c.Name = op.OperationID
					if _, b := op.Success(); b != nil && !b.Opaque {
						c.Shape = b.Schema
					}
				}
				cases = append(cases, c)
			}
			text, err := testgen.Generate(format, cases, testgen.Options{Tool: tool()})
			if err != nil {
				return err
			}
			return writeOutput(out, text, fmt.Sprintf("%d tests (%s)", len(cases), format))
		},
	}
	trafficFlags(cmd, &q)
	cmd.Flags().StringVarP(&out, "out", "o", "", "write to a file instead of stdout")
	cmd.Flags().StringVarP(&format, "format", "f", "playwright", "playwright, go, http or curl")
	cmd.Flags().IntVar(&expect, "expect-status", 0, "expected status (default: the captured one, or any 2xx if it failed)")
	cmd.Flags().BoolVar(&errorsOnly, "errors", false, "one test per failed API request")
	cmd.Flags().BoolVar(&q.Reveal, "reveal", false, "use real secrets instead of environment variables (don't commit the result)")
	return cmd
}

// ---- fixtures ----

func fixturesCmd() *cobra.Command {
	var q traffic.Query
	var dir string
	cmd := &cobra.Command{
		Use:   "fixtures",
		Short: "Save captured API responses as JSON fixture files (redacted)",
		Long: `Writes the newest captured response of every endpoint and status code to
<dir>/<host>/<METHOD>_<path>.<status>.json, plus an index.json, for use as
test fixtures or mock data. Secrets are redacted.`,
		Example: `  devpeek fixtures -o tests/fixtures --host localhost:8080`,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := loadTraffic(q)
			if err != nil {
				return err
			}
			type item struct {
				Endpoint string `json:"endpoint"`
				Status   int    `json:"status"`
				File     string `json:"file"`
				Request  uint64 `json:"request_id"`
			}
			newest := map[string]model.Request{}
			var keys []string
			for _, r := range res.Requests {
				if ok, _ := apispec.Usable(&r); !ok {
					continue
				}
				if _, ok := apispec.BodyText(r.ResponseBody); !ok {
					continue
				}
				k := r.Host + " " + r.Method + " " + endpoints.Pattern(r.Path) + " " + strconv.Itoa(r.Status)
				if _, ok := newest[k]; !ok {
					keys = append(keys, k)
				}
				newest[k] = r
			}
			sort.Strings(keys)
			var index []item
			for _, k := range keys {
				r := newest[k]
				text, _ := apispec.BodyText(r.ResponseBody)
				ext := ".json"
				var pretty []byte
				if v, ok := parseAny(text); ok {
					pretty, _ = json.MarshalIndent(v, "", "  ")
				} else {
					ext, pretty = ".txt", []byte(text)
				}
				name := fmt.Sprintf("%s_%s.%d%s", r.Method, slug(endpoints.Pattern(r.Path)), r.Status, ext)
				rel := filepath.ToSlash(filepath.Join(slug(r.Host), name))
				path := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(path, append(pretty, '\n'), 0o644); err != nil {
					return err
				}
				index = append(index, item{Endpoint: r.Method + " " + endpoints.Pattern(r.Path), Status: r.Status, File: rel, Request: r.ID})
			}
			if len(index) == 0 {
				return errors.New("no captured response bodies to save")
			}
			b, _ := json.MarshalIndent(map[string]any{"generated_by": tool(), "source": res.Source, "redacted": res.Redacted, "fixtures": index}, "", "  ")
			if err := os.WriteFile(filepath.Join(dir, "index.json"), append(b, '\n'), 0o644); err != nil {
				return err
			}
			fmt.Printf("%s wrote %d fixtures to %s (index: %s)\n", green("✓"), len(index), dir, filepath.Join(dir, "index.json"))
			return nil
		},
	}
	trafficFlags(cmd, &q)
	cmd.Flags().StringVarP(&dir, "out", "o", "fixtures", "folder to write to")
	return cmd
}

func parseAny(text string) (any, bool) {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return nil, false
	}
	return v, true
}

var slugRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func slug(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ReplaceAll(s, ":", "_"), "-"), "-")
	if s == "" {
		return "root"
	}
	return s
}

// ---- mock ----

func mockCmd() *cobra.Command {
	var q traffic.Query
	var port int
	var latency, jitter time.Duration
	var failRate float64
	var failStatus int
	var force []string
	cmd := &cobra.Command{
		Use:   "mock",
		Short: "Serve captured responses as a local mock API",
		Long: `Starts a mock API on 127.0.0.1 that answers with the responses Devpeek
captured, matched by method and endpoint (and GraphQL operationName). Point
your frontend at it to keep working while the backend is down, or add
latency and failures to test loading and error states. CORS is allowed for
any local frontend. The data is loaded once at start.`,
		Example: `  devpeek mock --host localhost:8080 --port 8081
  devpeek mock --latency 800ms --jitter 400ms
  devpeek mock --fail "PATCH /api/profile=500" --fail-rate 0.1
  devpeek mock --snapshot before`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if failRate < 0 || failRate > 1 {
				return errors.New("--fail-rate must be between 0 and 1 (e.g. 0.1 for 10%)")
			}
			forced := map[string]int{}
			for _, f := range force {
				route, code, ok := strings.Cut(f, "=")
				n, err := strconv.Atoi(strings.TrimSpace(code))
				if !ok || err != nil || n < 100 || n > 599 || !strings.Contains(strings.TrimSpace(route), " ") {
					return fmt.Errorf("--fail %q: use \"METHOD /path=STATUS\", e.g. \"PATCH /api/profile=503\"", f)
				}
				forced[strings.TrimSpace(route)] = n
			}
			res, err := loadTraffic(q)
			if err != nil {
				return err
			}
			srv := mock.New(res.Requests, mock.Options{Latency: latency, Jitter: jitter, FailRate: failRate, FailStatus: failStatus, Force: forced, Log: os.Stdout})
			routes := srv.Routes()
			if len(routes) == 0 {
				return errors.New("no API responses captured to serve")
			}
			ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
			if err != nil {
				return fmt.Errorf("can't listen on port %d: %w", port, err)
			}
			fmt.Printf("%s Devpeek mock on %s  %s\n", green("●"), bold("http://localhost:"+strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)), dim("from "+res.Source))
			for _, r := range routes {
				var codes []string
				for _, c := range r.Statuses {
					codes = append(codes, strconv.Itoa(c))
				}
				fmt.Printf("  %-7s %s %s\n", r.Method, r.Pattern, dim(strings.Join(codes, ",")))
			}
			var extras []string
			if latency > 0 || jitter > 0 {
				l := "latency " + latency.String()
				if jitter > 0 {
					l += " + up to " + jitter.String()
				}
				extras = append(extras, l)
			}
			if failRate > 0 {
				extras = append(extras, fmt.Sprintf("%.0f%% failures (%d)", failRate*100, failStatus))
			}
			for k, v := range forced {
				extras = append(extras, fmt.Sprintf("%s → %d", k, v))
			}
			if len(extras) > 0 {
				fmt.Println(dim("  " + strings.Join(extras, " · ")))
			}
			fmt.Println(dim("  Ctrl+C to stop"))
			hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}
			ctx, cancel := ctxWithSignals()
			defer cancel()
			go func() {
				<-ctx.Done()
				sctx, c := context.WithTimeout(context.Background(), 2*time.Second)
				defer c()
				_ = hs.Shutdown(sctx)
			}()
			if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
	trafficFlags(cmd, &q)
	fl := cmd.Flags()
	fl.IntVarP(&port, "port", "p", 4010, "port to listen on (127.0.0.1 only)")
	fl.DurationVar(&latency, "latency", 0, "delay every response (e.g. 500ms)")
	fl.DurationVar(&jitter, "jitter", 0, "plus a random delay up to this")
	fl.Float64Var(&failRate, "fail-rate", 0, "share of requests that fail, 0..1")
	fl.IntVar(&failStatus, "fail-status", 500, "status for --fail-rate failures")
	fl.StringArrayVar(&force, "fail", nil, `always answer a route with a status: "PATCH /api/profile=503" (repeatable)`)
	fl.BoolVar(&q.Reveal, "reveal", false, "serve unredacted responses (e.g. real tokens from a login response)")
	return cmd
}

// ---- contract ----

func contractCmd() *cobra.Command {
	var q traffic.Query
	var goDir, specPath string
	var asJSON, all, strict bool
	cmd := &cobra.Command{
		Use:   "contract",
		Short: "Check captured requests against your Go structs or an OpenAPI spec",
		Long: `Compares what the frontend really sent with what the backend expects.

--go DIR   finds each endpoint's Go handler (from the route registration, or
           the "served by" location when the backend uses the Devpeek
           middleware), the struct it decodes the body into, and checks
           every captured body with encoding/json's rules: unknown fields
           Go silently drops (sendEmail vs send_email), types that fail to
           decode ("7" into an int), time.Time formats, required tags.
--spec F   checks requests and responses against an OpenAPI 3 file:
           undocumented endpoints and statuses, required fields, types,
           formats and enums.`,
		Example: `  devpeek contract --go ./backend
  devpeek contract --spec openapi.yaml --host localhost:8080
  devpeek contract --go . --strict      # exit 1 on errors`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if goDir == "" && specPath == "" {
				switch {
				case fileExists("go.mod"):
					goDir = "."
				case fileExists("openapi.yaml"):
					specPath = "openapi.yaml"
				case fileExists("openapi.json"):
					specPath = "openapi.json"
				default:
					return errors.New("say what to check against: --go <folder with the Go backend> or --spec <openapi.yaml>")
				}
				fmt.Fprintln(os.Stderr, dim("checking against "+goDir+specPath+" (found in this folder)"))
			}
			res, err := loadTraffic(q)
			if err != nil {
				return err
			}
			var reps []*contract.Report
			if goDir != "" {
				idx, err := contract.ScanGo(goDir)
				if err != nil {
					return err
				}
				reps = append(reps, contract.CheckGo(idx, res.Requests, contract.GoOptions{ServedBy: res.ServedBy(context.Background(), 60)}))
			}
			if specPath != "" {
				s, err := contract.LoadSpec(specPath)
				if err != nil {
					return err
				}
				reps = append(reps, contract.CheckSpec(s, res.Requests))
			}
			if asJSON {
				if err := printJSON(map[string]any{"source": res.Source, "reports": reps}); err != nil {
					return err
				}
			} else {
				for _, r := range reps {
					printContract(r, all)
				}
			}
			if strict {
				for _, r := range reps {
					if e, _, _ := r.Counts(); e > 0 {
						return errSilentFail
					}
				}
			}
			return nil
		},
	}
	trafficFlags(cmd, &q)
	cmd.Flags().StringVar(&goDir, "go", "", "folder with the Go backend source")
	cmd.Flags().StringVar(&specPath, "spec", "", "OpenAPI 3 file (.yaml or .json)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	cmd.Flags().BoolVarP(&all, "all", "a", false, "also show notes (fields never sent, case-only matches)")
	cmd.Flags().BoolVar(&strict, "strict", false, "exit with status 1 if there are errors")
	return cmd
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func printContract(r *contract.Report, all bool) {
	src := strings.TrimPrefix(strings.TrimPrefix(r.Source, "go:"), "openapi:")
	kind := "Go code in"
	if strings.HasPrefix(r.Source, "openapi:") {
		kind = "OpenAPI spec"
	}
	reqs := 0
	for _, c := range r.Checked {
		reqs += c.Requests
	}
	fmt.Printf("%s %s %s  %s\n", bold("Contract check:"), kind, src, dim(fmt.Sprintf("(%d endpoints, %d requests)", len(r.Checked), reqs)))
	for _, n := range r.Notes {
		fmt.Println(dim("  " + n))
	}
	byEp := map[string][]contract.Finding{}
	for _, f := range r.Findings {
		byEp[f.Endpoint] = append(byEp[f.Endpoint], f)
	}
	hiddenInfo := 0
	for _, c := range r.Checked {
		fs := byEp[c.Endpoint]
		var shown []contract.Finding
		worst := ""
		for _, f := range fs {
			if f.Severity == contract.SevInfo && !all {
				hiddenInfo++
				continue
			}
			shown = append(shown, f)
			if worst == "" || f.Severity == contract.SevError {
				worst = f.Severity
			}
		}
		icon := green("✓")
		switch {
		case c.Note != "" && c.Against == "":
			icon = dim("?")
		case worst == contract.SevError:
			icon = red("✗")
		case worst == contract.SevWarning:
			icon = yellow("!")
		}
		fmt.Println()
		detail := c.Against
		if c.Handler != "" {
			detail = c.Handler + " → " + strings.SplitN(c.Against, ", decoded at", 2)[0]
		}
		if c.Note != "" && c.Against == "" {
			detail = c.Note
		}
		fmt.Printf("%s %s  %s\n", icon, bold(c.Endpoint), dim(detail))
		for _, f := range shown {
			sev := map[string]func(string) string{contract.SevError: red, contract.SevWarning: yellow, contract.SevInfo: blue}[f.Severity]
			field := f.Field
			if field == "" {
				field = f.Direction
			}
			if f.Status > 0 && f.Direction == "response" {
				field = fmt.Sprintf("%d %s", f.Status, field)
			}
			fmt.Printf("  %s %s  %s\n", sev(fmt.Sprintf("%-7s", f.Severity)), bold(field), f.Message)
			var meta []string
			if f.Got != "" {
				meta = append(meta, "got "+f.Got)
			}
			if f.Expected != "" {
				meta = append(meta, "expected "+f.Expected)
			}
			if f.Suggestion != "" {
				meta = append(meta, "fix: "+f.Suggestion)
			}
			if f.Location != "" {
				meta = append(meta, f.Location)
			}
			ids := make([]string, len(f.RequestIDs))
			for i, id := range f.RequestIDs {
				ids[i] = "#" + strconv.FormatUint(id, 10)
			}
			meta = append(meta, strings.Join(ids, " "))
			if f.Count > 1 {
				meta = append(meta, fmt.Sprintf("%d times", f.Count))
			}
			fmt.Printf("          %s\n", dim(strings.Join(meta, " · ")))
		}
	}
	e, w, i := r.Counts()
	fmt.Println()
	summary := fmt.Sprintf("%d errors, %d warnings, %d notes", e, w, i)
	if hiddenInfo > 0 {
		summary += " (notes hidden; use --all)"
	}
	switch {
	case e > 0:
		fmt.Println(red(summary))
	case w > 0:
		fmt.Println(yellow(summary))
	default:
		fmt.Println(green(summary))
	}
}
