// Package cli implements the devpeek command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/client"
	"github.com/dineshanjana/devpeek/internal/config"
	"github.com/dineshanjana/devpeek/internal/daemon"
	"github.com/dineshanjana/devpeek/internal/version"
)

// Execute runs the CLI.
func Execute() int {
	root := newRoot()
	if err := root.Execute(); err != nil {
		if errors.Is(err, errSilentFail) {
			return 1 // the command already explained the failure
		}
		if errors.Is(err, client.ErrNotRunning) {
			fmt.Fprintln(os.Stderr, yellow("✗ ")+err.Error())
		} else {
			fmt.Fprintln(os.Stderr, red("✗ ")+err.Error())
		}
		return 1
	}
	return 0
}

// errSilentFail makes the command exit with status 1 without printing more.
var errSilentFail = errors.New("failed")

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "devpeek",
		Short: "A local flight recorder for browser traffic, searchable by you and your AI agent",
		Long: `Devpeek records your browser's network traffic locally and makes it
searchable from the terminal and available to AI coding agents over MCP.

  devpeek start --open http://localhost:3000   start capturing
  devpeek errors                               failed requests
  devpeek inspect 42                           full details of request #42
  devpeek endpoints                            discovered API endpoints

Agents: claude mcp add --scope user devpeek -- devpeek mcp`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.Version,
	}
	root.AddCommand(
		startCmd(), stopCmd(), statusCmd(), openCmd(), tabsCmd(),
		requestsCmd("requests", false), requestsCmd("errors", true), searchCmd(),
		inspectCmd(), endpointsCmd(), consoleCmd(), watchCmd(), exportCmd(),
		curlCmd(), replayCmd(), resetCmd(), wsCmd(), doctorCmd(), snapshotCmd(), diffCmd(), tuiCmd(), runCmd(), logsCmd(), traceCmd(), capsuleCmd(), momentCmd(), screenshotCmd(), actionsCmd(), hookCmd(), agentCmd(), historyCmd(),
		specCmd(), typesCmd(), testCmd(), fixturesCmd(), mockCmd(), contractCmd(),
		mcpCmd(), configCmd(), daemonCmd(),
	)
	return root
}

func ctxWithSignals() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func mustClient() (*client.Client, error) {
	return client.New()
}

// ---- start / stop / status ----

func startCmd() *cobra.Command {
	var open, attach string
	var headless, foreground, allTabs bool
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the Devpeek daemon and a managed browser",
		Long: `Start the background daemon and a Chrome/Edge window that Devpeek records.
Use that window to work with your app; every request is captured from then on.
If Devpeek is already running, --open just opens the URL in a new tab.

--attach connects to your own Chrome/Edge instead (turn on remote debugging
first: chrome://inspect/#remote-debugging). Devpeek then records only local
dev tabs (localhost, 127.0.0.1, *.localhost, *.test, private IPs, plus
browser.local_hosts from config) and tabs it opened; it never connects to
your other tabs, and it leaves the browser running on stop.`,
		Example: `  devpeek start --open http://localhost:3000
  devpeek start --open :3000
  devpeek start --headless
  devpeek start --attach                 # your running Chrome/Edge
  devpeek start --attach 9222 --open :3000`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				// `--attach 9222`: a flag with an optional value only takes
				// it as --attach=9222, so accept the spaced form here.
				if attach != "auto" {
					return fmt.Errorf("unexpected argument %q", args[0])
				}
				attach = args[0]
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			if open != "" {
				open = api.NormalizeURL(open)
			}
			if attach != "" && headless {
				return errors.New("--headless only applies to the managed browser, not with --attach")
			}
			if allTabs && attach == "" {
				return errors.New("--all-tabs only applies with --attach (the managed browser always records every tab)")
			}
			ctx := context.Background()
			if c, err := client.New(); err == nil && c.Ping(ctx) == nil {
				fmt.Println(green("✓") + " Devpeek is already running")
				if open != "" {
					var res map[string]string
					if err := c.Post(ctx, "/v1/tabs/open", map[string]string{"url": open}, &res); err != nil {
						return err
					}
					fmt.Printf("  opened %s\n", open)
				}
				return nil
			}
			cwd, _ := os.Getwd()
			if foreground {
				sctx, cancel := ctxWithSignals()
				defer cancel()
				log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
				fmt.Println(dim("running in the foreground; press Ctrl+C to stop"))
				return daemon.Run(sctx, cfg, daemon.Options{OpenURL: open, Headless: headless, Roots: []string{cwd}, Attach: attach, AllTabs: allTabs}, log)
			}
			return spawnDaemon(cfg, daemon.Options{OpenURL: open, Headless: headless, Roots: []string{cwd}, Attach: attach, AllTabs: allTabs})
		},
	}
	cmd.Flags().StringVar(&open, "open", "", "URL to open in the browser (e.g. http://localhost:3000 or :3000)")
	cmd.Flags().BoolVar(&headless, "headless", false, "run the browser without a window")
	cmd.Flags().StringVar(&attach, "attach", "", "attach to your own debug-enabled browser: auto (default), a port, host:port or ws:// URL")
	cmd.Flags().Lookup("attach").NoOptDefVal = "auto"
	cmd.Flags().BoolVar(&allTabs, "all-tabs", false, "with --attach: record every tab, not only local dev pages")
	cmd.Flags().BoolVar(&foreground, "foreground", false, "run the daemon in this terminal (for debugging)")
	return cmd
}

func spawnDaemon(cfg config.Config, o daemon.Options) error {
	open := o.OpenURL
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.LogDir(), 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(config.LogDir(), "daemon.log")
	if st, err := os.Stat(logPath); err == nil && st.Size() > 5<<20 {
		_ = os.Rename(logPath, logPath+".1")
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()

	args := []string{"daemon"}
	for _, r := range o.Roots {
		args = append(args, "--root", r)
	}
	if open != "" {
		args = append(args, "--open", open)
	}
	if o.Headless {
		args = append(args, "--headless")
	}
	if o.Attach != "" {
		args = append(args, "--attach", o.Attach)
	}
	if o.AllTabs {
		args = append(args, "--all-tabs")
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()

	fmt.Print("Starting Devpeek")
	ctx := context.Background()
	deadline := time.Now().Add(45 * time.Second)
	if o.Attach != "" {
		fmt.Print(" (if your browser asks, allow the remote debugging connection)")
		deadline = time.Now().Add(90 * time.Second)
	}
	var st api.StatusResponse
	for time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
		fmt.Print(".")
		c, err := client.New()
		if err != nil || c.Info.PID != pid {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err = c.Get(sctx, "/v1/status", nil, &st)
		cancel()
		if err != nil || st.Browser.State == "starting" {
			continue
		}
		fmt.Println()
		if st.Browser.State != "connected" {
			if o.Attach != "" {
				fmt.Println(yellow("!") + " Devpeek daemon is running, but could not attach to your browser:")
				fmt.Println("  " + strings.ReplaceAll(st.Browser.Error, "\n", "\n  "))
				fmt.Println(dim("  logs: " + logPath))
				return nil
			}
			fmt.Println(yellow("!") + " Devpeek daemon is running, but the browser did not start:")
			fmt.Println("  " + st.Browser.Error)
			fmt.Println(dim("  logs: " + logPath))
			return nil
		}
		fmt.Printf("%s Devpeek running  %s\n", green("✓"), dim(fmt.Sprintf("pid %d · api 127.0.0.1:%d · %s", pid, c.Info.Port, browserName(st.Browser.Exe))))
		if o.Attach != "" {
			fmt.Printf("  attached to your %s · recording %s\n", browserName(st.Browser.Exe), st.Browser.Scope)
			if st.Browser.Scope != "all tabs" {
				fmt.Println(dim("  other tabs are not connected to; reload an already open dev tab to capture its page load"))
			}
			if open != "" {
				fmt.Printf("  opened %s in a new tab\n", open)
			}
		} else if open != "" {
			fmt.Printf("  capturing %s\n", open)
		} else {
			fmt.Println("  open your app in the Devpeek browser window to start capturing")
		}
		fmt.Println()
		fmt.Println(dim("  devpeek watch            live requests"))
		fmt.Println(dim("  devpeek errors           failed requests"))
		fmt.Println(dim("  devpeek inspect <id>     full details"))
		fmt.Println(dim("  agents: claude mcp add --scope user devpeek -- devpeek mcp"))
		return nil
	}
	fmt.Println()
	return fmt.Errorf("daemon did not become ready; see %s", logPath)
}

func browserName(exe string) string {
	if exe == "" {
		return "browser"
	}
	if !strings.ContainsAny(exe, `/\`) && !strings.HasSuffix(strings.ToLower(exe), ".exe") {
		return exe // already a display name (attached browser)
	}
	b := strings.ToLower(filepath.Base(exe))
	switch {
	case strings.Contains(b, "msedge") || strings.Contains(b, "edge"):
		return "Edge"
	case strings.Contains(b, "brave"):
		return "Brave"
	case strings.Contains(b, "chromium"):
		return "Chromium"
	case b == "":
		return "browser"
	default:
		return "Chrome"
	}
}

func stopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the daemon and close the managed browser (an attached browser keeps running)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			c, err := client.New()
			if err != nil || c.Ping(ctx) != nil {
				_ = os.Remove(config.DaemonFilePath())
				_ = os.Remove(config.LockFilePath())
				fmt.Println("Devpeek is not running")
				return nil
			}
			if err := c.Post(ctx, "/v1/shutdown", map[string]string{}, nil); err != nil {
				return err
			}
			for i := 0; i < 40; i++ {
				time.Sleep(200 * time.Millisecond)
				if c.Ping(ctx) != nil {
					fmt.Println(green("✓") + " Devpeek stopped")
					return nil
				}
			}
			return errors.New("daemon did not stop in time")
		},
	}
}

func statusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show daemon, browser and capture status",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			var st api.StatusResponse
			if err := c.Get(context.Background(), "/v1/status", nil, &st); err != nil {
				return err
			}
			if asJSON {
				return printJSON(st)
			}
			state := st.Browser.State
			switch state {
			case "connected":
				state = green(state)
			case "disconnected":
				state = red(state)
			}
			fmt.Printf("%s Devpeek %s  %s\n", green("●"), st.Version, dim(fmt.Sprintf("pid %d · up %s · api 127.0.0.1:%d", st.PID, time.Since(st.StartedAt).Round(time.Second), c.Info.Port)))
			mode := browserName(st.Browser.Exe)
			if st.Browser.Mode == "attached" {
				mode = "attached to your " + mode + " · recording " + st.Browser.Scope
			}
			fmt.Printf("  browser   %s %s\n", state, dim(mode))
			if st.Browser.Error != "" {
				fmt.Printf("            %s\n", yellow(strings.ReplaceAll(st.Browser.Error, "\n", "\n            ")))
			}
			fmt.Printf("  tabs      %d open\n", st.TabsOpen)
			fmt.Printf("  captured  %d requests · %s · %d console entries\n", st.Store.Requests, fmtSize(st.Store.Bytes), st.Store.Console)
			if st.Store.DroppedOldest > 0 {
				fmt.Printf("  dropped   %d oldest requests (limit %d requests / %d MB)\n", st.Store.DroppedOldest, st.Limits.MaxRequests, st.Limits.MaxMemoryMB)
			}
			printBackendStatus(st.Backend)
			if st.History != "" {
				fmt.Printf("  history   %s\n", dim("recording session "+st.History+" · devpeek history"))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func openCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "open <url>",
		Short:   "Open a URL in the managed browser (restarts it if it was closed)",
		Example: "  devpeek open http://localhost:3000/admin",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			var res map[string]string
			if err := c.Post(context.Background(), "/v1/tabs/open", map[string]string{"url": args[0]}, &res); err != nil {
				return err
			}
			fmt.Printf("%s opened %s\n", green("✓"), res["url"])
			return nil
		},
	}
}

// ---- config ----

func configCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Show configuration"}
	cmd.AddCommand(&cobra.Command{
		Use:   "path",
		Short: "Print the config file and data folder locations",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Println("config   ", config.Path())
			fmt.Println("data     ", config.Dir())
			fmt.Println("profile  ", filepath.Join(config.Dir(), "profile"))
			fmt.Println("log      ", filepath.Join(config.LogDir(), "daemon.log"))
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "Print the effective configuration",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			return printJSON(cfg)
		},
	})
	return cmd
}

// ---- hidden daemon entry point ----

func daemonCmd() *cobra.Command {
	var open, attach string
	var headless, allTabs bool
	var roots []string
	cmd := &cobra.Command{
		Use:    "daemon",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			ctx, cancel := ctxWithSignals()
			defer cancel()
			level := slog.LevelInfo
			if os.Getenv("DEVPEEK_DEBUG") != "" {
				level = slog.LevelDebug // troubleshooting: DEVPEEK_DEBUG=1 devpeek start
			}
			log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
			err = daemon.Run(ctx, cfg, daemon.Options{OpenURL: open, Headless: headless, Roots: roots, Attach: attach, AllTabs: allTabs}, log)
			if err != nil {
				log.Error("daemon exited", "err", err)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&open, "open", "", "")
	cmd.Flags().BoolVar(&headless, "headless", false, "")
	cmd.Flags().StringArrayVar(&roots, "root", nil, "")
	cmd.Flags().StringVar(&attach, "attach", "", "")
	cmd.Flags().BoolVar(&allTabs, "all-tabs", false, "")
	return cmd
}
