package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/client"
	"github.com/dineshanjana/devpeek/internal/proc"
)

func runCmd() *cobra.Command {
	var name string
	var noEnv bool
	cmd := &cobra.Command{
		Use:   "run [--name api] -- <command> [args...]",
		Short: "Run your backend and link its logs to browser requests",
		Long: `Runs a server command exactly as usual (output still appears here) and
sends its log lines to Devpeek, so each captured browser request shows the
backend lines logged while it ran: errors, panics, access-log entries.

JSON logs (slog, zap, zerolog, logrus, pino), logfmt and plain text all work.
Panics and stack traces are kept together as one entry.

The command also gets DEVPEEK_ENDPOINT/DEVPEEK_TOKEN (used by the Go
middleware) and, unless already set, OTEL_SERVICE_NAME and
OTEL_EXPORTER_OTLP_ENDPOINT pointing at Devpeek's OpenTelemetry receiver
(with OTEL_BSP_SCHEDULE_DELAY and OTEL_BLRP_SCHEDULE_DELAY at 200ms, so
spans show up live instead of every 5 seconds).

In the Devpeek panel chat, the agent can ask to restart the command after it
changed the code; the panel asks you first. Devpeek stops the command and
everything it started (the server that "go run" builds, for example) and
runs it again in this terminal.`,
		Example: `  devpeek run -- go run ./cmd/api
  devpeek run --name web -- npm run dev
  devpeek run -- python manage.py runserver`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if name == "" {
				name = serviceName(args)
			}
			code, err := runService(name, args, !noEnv)
			if err != nil {
				return err
			}
			if code != 0 {
				os.Exit(code)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "service name shown in Devpeek (default: from the command or folder)")
	cmd.Flags().BoolVar(&noEnv, "no-env", false, "don't add DEVPEEK_* and OTEL_* variables to the command's environment")
	cmd.Flags().SetInterspersed(false)
	return cmd
}

// serviceName guesses a name: "./cmd/api" -> api, otherwise the folder.
func serviceName(args []string) string {
	for i := len(args) - 1; i >= 1; i-- {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			continue
		}
		if strings.HasPrefix(a, "./") || strings.HasPrefix(a, ".\\") || strings.ContainsAny(a, `/\`) || strings.HasSuffix(a, ".go") || strings.HasSuffix(a, ".js") || strings.HasSuffix(a, ".py") {
			base := strings.TrimSuffix(filepath.Base(filepath.Clean(a)), filepath.Ext(a))
			switch base {
			case "", ".", "main", "index", "server", "app", "manage", "...":
			default:
				return base
			}
		}
	}
	wd, _ := os.Getwd()
	if b := filepath.Base(wd); b != "" && b != "." && b != string(filepath.Separator) {
		return b
	}
	return strings.TrimSuffix(filepath.Base(args[0]), ".exe")
}

// logShipper batches log lines to the daemon and reconnects when it
// (re)starts.
type logShipper struct {
	service string
	mu      sync.Mutex
	queue   []backend.Log
	c       *client.Client
	lastTry time.Time
	warned  bool
	dropped int
}

func (s *logShipper) add(l backend.Log) {
	l.Service, l.Source = s.service, "run"
	s.mu.Lock()
	if len(s.queue) < 10000 {
		s.queue = append(s.queue, l)
	} else {
		s.dropped++
	}
	s.mu.Unlock()
}

func (s *logShipper) conn() *client.Client {
	if s.c != nil {
		return s.c
	}
	if time.Since(s.lastTry) < 3*time.Second {
		return nil
	}
	s.lastTry = time.Now()
	c, err := client.New()
	if err != nil || c.Ping(context.Background()) != nil {
		if !s.warned {
			s.warned = true
			fmt.Fprintln(os.Stderr, yellow("devpeek: ")+"Devpeek isn't running, so these logs aren't recorded yet. Start it with: devpeek start")
		}
		return nil
	}
	if s.warned {
		fmt.Fprintln(os.Stderr, green("devpeek: ")+"connected; recording logs from now on")
	}
	s.c = c
	return c
}

func (s *logShipper) flush() {
	s.mu.Lock()
	batch := s.queue
	s.queue = nil
	s.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	for attempt := 0; attempt < 2; attempt++ {
		c := s.conn()
		if c == nil {
			break
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := c.Post(ctx, "/v1/ingest", api.IngestRequest{Logs: batch}, nil)
		cancel()
		if err == nil {
			return
		}
		// Daemon gone or restarted with a new token: look it up again now.
		s.c, s.lastTry = nil, time.Time{}
	}
	s.requeue(batch)
}

// requeue keeps undelivered lines (up to a minute old) for the next flush,
// so a daemon restart doesn't lose them.
func (s *logShipper) requeue(batch []backend.Log) {
	cutoff := time.Now().Add(-time.Minute)
	kept := batch[:0]
	for _, l := range batch {
		if l.Time.After(cutoff) {
			kept = append(kept, l)
		}
	}
	s.mu.Lock()
	s.queue = append(kept, s.queue...)
	if over := len(s.queue) - 10000; over > 0 {
		s.queue = s.queue[over:]
		s.dropped += over
	}
	s.mu.Unlock()
}

// lineGrouper turns a stream into log entries, keeping multi-line panics
// and stack traces together.
type lineGrouper struct {
	stream  string
	out     func(backend.Log)
	mu      sync.Mutex
	pending *backend.Log
	stack   []string
	last    time.Time
}

const maxStackLines = 200

func (g *lineGrouper) line(text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	clean := backend.StripANSI(strings.TrimRight(text, "\r\n"))
	if strings.TrimSpace(clean) == "" {
		return // blank lines don't end a panic (Go prints one before "goroutine")
	}
	if g.pending != nil && backend.IsContinuation(clean) {
		if len(g.stack) < maxStackLines {
			g.stack = append(g.stack, clean)
		}
		g.last = now
		return
	}
	g.flushLocked()
	l := backend.ParseLine(clean, now)
	l.Stream = g.stream
	g.pending, g.last = &l, now
}

func (g *lineGrouper) flushLocked() {
	if g.pending == nil {
		return
	}
	l := *g.pending
	if len(g.stack) > 0 {
		if l.Attrs == nil {
			l.Attrs = map[string]string{}
		}
		l.Attrs["stack"] = strings.Join(g.stack, "\n")
		if l.Level == "" || l.Level == backend.LevelInfo {
			if strings.HasPrefix(l.Message, "panic:") || strings.Contains(strings.Join(g.stack, "\n"), "goroutine ") {
				l.Level = backend.LevelError
			}
		}
	}
	g.pending, g.stack = nil, nil
	g.out(l)
}

// idleFlush emits a pending entry once no continuation line arrived for a while.
func (g *lineGrouper) idleFlush(after time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending != nil && time.Since(g.last) >= after {
		g.flushLocked()
	}
}

func (g *lineGrouper) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.flushLocked()
}

// runService runs the command, tees its output and ships logs. It returns
// the command's exit code.
func runService(name string, args []string, setEnv bool) (int, error) {
	ship := &logShipper{service: name}
	env := os.Environ()
	if c := ship.conn(); c != nil && setEnv {
		env = append(env, "DEVPEEK_ENDPOINT=http://127.0.0.1:"+fmt.Sprint(c.Info.Port), "DEVPEEK_TOKEN="+c.Info.Token)
		setIfUnset := func(k, v string) {
			if os.Getenv(k) == "" && v != "" {
				env = append(env, k+"="+v)
			}
		}
		setIfUnset("DEVPEEK_SERVICE", name)
		setIfUnset("OTEL_SERVICE_NAME", name)
		var st api.StatusResponse
		if c.Get(context.Background(), "/v1/status", nil, &st) == nil && st.Backend != nil && st.Backend.OTLP != "" {
			if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
				// OpenTelemetry batches for 5s (spans) and 1s (logs) by default:
				// too slow for live views. Only when the data goes to Devpeek.
				setIfUnset("OTEL_BSP_SCHEDULE_DELAY", "200")
				setIfUnset("OTEL_BLRP_SCHEDULE_DELAY", "200")
			}
			setIfUnset("OTEL_EXPORTER_OTLP_ENDPOINT", st.Backend.OTLP)
			setIfUnset("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
		}
	}

	outG := &lineGrouper{stream: "stdout", out: ship.add}
	errG := &lineGrouper{stream: "stderr", out: ship.add}
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(250 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				outG.idleFlush(300 * time.Millisecond)
				errG.idleFlush(300 * time.Millisecond)
				ship.flush()
			}
		}
	}()
	defer close(done)

	// The panel's agent can ask Devpeek to restart this service after it
	// changed the code.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctl := newRunControl(name, strings.Join(args, " "))
	go ctl.poll(ctx)

	// Ctrl+C reaches the whole console group, so the command gets it too.
	// Devpeek waits for it to exit (to keep its last lines); a second
	// Ctrl+C kills it.
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt)
	defer signal.Stop(sigs)
	var cur struct {
		sync.Mutex
		cmd         *exec.Cmd
		interrupted bool
	}
	go func() {
		n := 0
		for range sigs {
			n++
			cur.Lock()
			cur.interrupted = true
			if n >= 2 && cur.cmd != nil && cur.cmd.Process != nil {
				_ = cur.cmd.Process.Kill()
			}
			cur.Unlock()
		}
	}()

	restartID := ""
	for {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Env = env
		cmd.Stdin = os.Stdin
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			ctl.ack(restartID, err)
			return 1, err
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			ctl.ack(restartID, err)
			return 1, err
		}
		if err := cmd.Start(); err != nil {
			err = fmt.Errorf("start %s: %w", args[0], err)
			ctl.ack(restartID, err)
			return 1, err
		}
		cur.Lock()
		cur.cmd = cmd
		cur.Unlock()
		verb := "started"
		if restartID != "" {
			verb = "restarted"
		}
		fmt.Fprintln(os.Stderr, dim(fmt.Sprintf("devpeek: %s %q as service %q (pid %d)", verb, strings.Join(args, " "), name, cmd.Process.Pid)))
		ship.add(backend.Log{Time: time.Now(), Level: backend.LevelInfo, Message: "devpeek run: " + verb + " " + strings.Join(args, " ")})
		ctl.ack(restartID, nil)
		restartID = ""

		exited := make(chan error, 1)
		go func() {
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); tee(stdout, os.Stdout, outG) }()
			go func() { defer wg.Done(); tee(stderr, os.Stderr, errG) }()
			wg.Wait()
			exited <- cmd.Wait()
		}()

		select {
		case rid := <-ctl.restarts:
			fmt.Fprintln(os.Stderr, dim("devpeek: restarting (the agent in the Devpeek panel asked, and you allowed it)"))
			ship.add(backend.Log{Time: time.Now(), Level: backend.LevelInfo, Message: "devpeek run: restarting at the agent's request"})
			proc.KillTree(cmd.Process)
			<-exited
			outG.close()
			errG.close()
			cur.Lock()
			stop := cur.interrupted
			cur.Unlock()
			if stop {
				ctl.ack(rid, errors.New("the user pressed Ctrl+C"))
				return 130, nil
			}
			restartID = rid
			continue
		case waitErr := <-exited:
			outG.close()
			errG.close()
			code := 0
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				code = exitErr.ExitCode()
			} else if waitErr != nil {
				code = 1
			}
			lvl := backend.LevelInfo
			if code != 0 {
				lvl = backend.LevelError
			}
			ship.add(backend.Log{Time: time.Now(), Level: lvl, Message: fmt.Sprintf("devpeek run: process exited with code %d", code)})
			ship.flush()
			if ship.dropped > 0 {
				fmt.Fprintln(os.Stderr, dim(fmt.Sprintf("devpeek: %d log lines were not recorded (queue full)", ship.dropped)))
			}
			return code, nil
		}
	}
}

// runControl keeps a long poll open to the daemon for restart requests.
type runControl struct {
	instance, service, command string
	restarts                   chan string
}

func newRunControl(service, command string) *runControl {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return &runControl{instance: hex.EncodeToString(b), service: service, command: command, restarts: make(chan string, 1)}
}

func (rc *runControl) poll(ctx context.Context) {
	q := url.Values{"instance": {rc.instance}, "service": {rc.service}, "command": {rc.command}}
	for ctx.Err() == nil {
		c, err := client.New()
		if err == nil {
			var resp api.RunControlResponse
			if err = c.Get(ctx, "/v1/backend/control", q, &resp); err == nil {
				if resp.Restart != "" {
					select {
					case rc.restarts <- resp.Restart:
					default:
						rc.ack(resp.Restart, errors.New("a restart is already under way"))
					}
				}
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// ack tells the daemon a restart is done (err nil) or failed.
func (rc *runControl) ack(id string, err error) {
	if id == "" {
		return
	}
	c, cerr := client.New()
	if cerr != nil {
		return
	}
	a := api.RunAck{Instance: rc.instance, Restart: id}
	if err != nil {
		a.Error = err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.Post(ctx, "/v1/backend/control/ack", a, nil)
}

// tee copies output through unchanged (colours, partial lines) and feeds
// complete lines to the grouper.
func tee(r io.Reader, w io.Writer, g *lineGrouper) {
	br := bufio.NewReaderSize(r, 64*1024)
	var partial strings.Builder
	buf := make([]byte, 32*1024)
	for {
		n, err := br.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			_, _ = w.Write(chunk)
			for len(chunk) > 0 {
				i := indexByte(chunk, '\n')
				if i < 0 {
					if partial.Len() < 64*1024 {
						partial.Write(chunk)
					}
					break
				}
				partial.Write(chunk[:i])
				g.line(partial.String())
				partial.Reset()
				chunk = chunk[i+1:]
			}
		}
		if err != nil {
			if partial.Len() > 0 {
				g.line(partial.String())
			}
			return
		}
	}
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}
