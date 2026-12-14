// Package config loads Devpeek settings from ~/.devpeek/config.yaml and
// provides the well-known file locations Devpeek uses.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config holds every user-tunable setting. Zero values are replaced by
// defaults in Load.
type Config struct {
	Browser    BrowserConfig    `yaml:"browser" json:"browser"`
	API        APIConfig        `yaml:"api" json:"api"`
	Capture    CaptureConfig    `yaml:"capture" json:"capture"`
	Redaction  RedactionConfig  `yaml:"redaction" json:"redaction"`
	MCP        MCPConfig        `yaml:"mcp" json:"mcp"`
	SourceMaps SourceMapsConfig `yaml:"source_maps" json:"source_maps"`
	Backend    BackendConfig    `yaml:"backend" json:"backend"`
	History    HistoryConfig    `yaml:"history" json:"history"`
	Doctor     DoctorConfig     `yaml:"doctor" json:"doctor"`
	Agent      AgentConfig      `yaml:"agent" json:"agent"`
}

// AgentConfig controls Agent Mode: the panel Devpeek adds to pages in its
// own browser window.
type AgentConfig struct {
	// Panel shows the Devpeek button and panel in pages (default true).
	// Never shown in a browser Devpeek attached to.
	Panel *bool `yaml:"panel" json:"panel"`
	// Screenshots: ask (default: off until you include one, then on),
	// always, or never.
	Screenshots string `yaml:"screenshots" json:"screenshots"`
	// Chat lets the panel run the user's own Claude Code or Codex (default
	// true). Off: the panel only sends moments to the terminal or a report.
	Chat *bool `yaml:"chat" json:"chat"`
	// Default agent for chats: auto (the installed one; Claude Code if
	// both), claude or codex.
	Default string `yaml:"default" json:"default"`
	// Projects maps an app's host ("localhost:5173") to the folder its
	// agent works in. The folder chosen in the panel wins.
	Projects map[string]string `yaml:"projects" json:"projects"`
	// MaxBudgetUSD caps Claude Code's spending per chat (0 = no cap).
	MaxBudgetUSD float64 `yaml:"max_budget_usd" json:"max_budget_usd"`
	// Browser: may agents use the page (click, type, navigate)?
	Browser BrowserControl `yaml:"browser" json:"browser"`
	// VerifyRounds is how many fix attempts the panel's agent makes before
	// it stops and asks the user (default 3).
	VerifyRounds int `yaml:"verify_rounds" json:"verify_rounds"`
}

// BrowserControl configures the agent's browser tools.
type BrowserControl struct {
	// Control: off, ask (default: the panel asks before the first action,
	// with "allow for this chat"), or allow.
	Control string `yaml:"control" json:"control"`
	// Origins the agent may open besides the app's own ("http://localhost:8080").
	Origins []string `yaml:"origins" json:"origins"`
	// TerminalAgents also gives the browser tools to agents in the user's
	// terminal (default false). Their clicks and typing need control: allow.
	TerminalAgents bool `yaml:"terminal_agents" json:"terminal_agents"`
}

// Mode is "off", "ask" or "allow".
func (b BrowserControl) Mode() string {
	switch strings.ToLower(strings.TrimSpace(b.Control)) {
	case "off", "no", "false", "never":
		return "off"
	case "allow", "on", "yes", "true", "always":
		return "allow"
	}
	return "ask"
}

// Rounds is VerifyRounds with its default.
func (a AgentConfig) Rounds() int {
	if a.VerifyRounds <= 0 {
		return 3
	}
	if a.VerifyRounds > 10 {
		return 10
	}
	return a.VerifyRounds
}

// ChatEnabled reports whether the panel may run an agent.
func (a AgentConfig) ChatEnabled() bool { return a.Chat == nil || *a.Chat }

// PanelEnabled reports whether pages get the Agent Mode panel.
func (a AgentConfig) PanelEnabled() bool { return a.Panel == nil || *a.Panel }

// ScreenshotMode is "ask", "always" or "never".
func (a AgentConfig) ScreenshotMode() string {
	switch strings.ToLower(strings.TrimSpace(a.Screenshots)) {
	case "always", "on", "yes", "true":
		return "always"
	case "never", "off", "no", "false":
		return "never"
	}
	return "ask"
}

// HistoryConfig keeps captured traffic on disk across restarts (redacted).
type HistoryConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
	MaxDays int  `yaml:"max_days" json:"max_days"` // delete sessions older than this
	MaxMB   int  `yaml:"max_mb" json:"max_mb"`     // then the oldest until under this
	// Static also keeps successful scripts, stylesheets, images and fonts.
	Static bool `yaml:"static" json:"static"`
}

// HistoryDir is where history sessions are stored.
func HistoryDir() string { return filepath.Join(Dir(), "history") }

// BackendConfig controls what Devpeek accepts from servers.
type BackendConfig struct {
	// OTLPPort is the OpenTelemetry (OTLP/HTTP) receiver port on 127.0.0.1.
	// -1 turns the receiver off.
	OTLPPort int `yaml:"otlp_port" json:"otlp_port"`
	MaxSpans int `yaml:"max_spans" json:"max_spans"`
	MaxLogs  int `yaml:"max_logs" json:"max_logs"`
}

type BrowserConfig struct {
	// Path is "auto" (detect Chrome/Edge/Brave/Chromium) or a full path.
	Path     string `yaml:"path" json:"path"`
	Profile  string `yaml:"profile" json:"profile"`
	Headless bool   `yaml:"headless" json:"headless"`
	// LocalHosts are extra host patterns (e.g. "*.staging.example.com")
	// recorded when Devpeek is attached to your own browser. Local dev hosts
	// (localhost, 127.0.0.1, *.localhost, *.test, private IPs…) always are.
	LocalHosts []string `yaml:"local_hosts" json:"local_hosts"`
}

type APIConfig struct {
	// Port is the preferred loopback port. If it is taken a free port is used.
	Port int `yaml:"port" json:"port"`
}

type CaptureConfig struct {
	MaxRequests int      `yaml:"max_requests" json:"max_requests"`
	MaxMemoryMB int      `yaml:"max_memory_mb" json:"max_memory_mb"`
	MaxBodyKB   int      `yaml:"max_body_kb" json:"max_body_kb"`
	BodyTypes   []string `yaml:"body_types" json:"body_types"`
	IgnoreURLs  []string `yaml:"ignore_urls" json:"ignore_urls"`
	MaxConsole  int      `yaml:"max_console" json:"max_console"`
	// Actions records clicks, field edits (never values), submits and
	// navigations for bug capsules (default true).
	Actions *bool `yaml:"actions" json:"actions"`
	// Screenshots takes a screenshot when an API call or page load fails
	// (default true). They stay in memory and only leave in a capsule.
	Screenshots *bool `yaml:"screenshots" json:"screenshots"`
}

type RedactionConfig struct {
	Headers     []string `yaml:"headers" json:"headers"`
	JSONFields  []string `yaml:"json_fields" json:"json_fields"`
	QueryParams []string `yaml:"query_params" json:"query_params"`
	JWTSummary  *bool    `yaml:"jwt_summary" json:"jwt_summary"`
	// Patterns are extra regular expressions whose matches are hidden in
	// every text value (bodies, URLs, logs, console), e.g. internal IDs.
	Patterns []RedactPattern `yaml:"patterns" json:"patterns"`
}

// RedactPattern is a custom redaction rule.
type RedactPattern struct {
	Name  string `yaml:"name" json:"name"`   // shown as ‹redacted name›
	Regex string `yaml:"regex" json:"regex"` // Go RE2 syntax
}

// DoctorConfig holds custom doctor rules.
type DoctorConfig struct {
	Rules []DoctorRule `yaml:"rules" json:"rules"`
}

// DoctorRule flags requests matching conditions. All set conditions must
// hold. Example: flag any call to /api/legacy, or /api/search slower than
// 300 ms, or responses over 200 KB.
type DoctorRule struct {
	Name     string `yaml:"name" json:"name"`
	Severity string `yaml:"severity" json:"severity"` // error, warning (default), info
	Message  string `yaml:"message" json:"message"`
	Fix      string `yaml:"fix" json:"fix"`
	Method   string `yaml:"method" json:"method"`                 // GET, POST… (empty = any)
	URL      string `yaml:"url" json:"url"`                       // substring or glob (*), or a regex in /slashes/
	Status   string `yaml:"status" json:"status"`                 // 500, 5xx, 400-499, failed, error
	SlowerMs int    `yaml:"slower_ms" json:"slower_ms"`           // duration above
	LargerKB int    `yaml:"larger_kb" json:"larger_kb"`           // response size above
	Header   string `yaml:"missing_header" json:"missing_header"` // response header that must be present
}

type MCPConfig struct {
	MaxItems     int `yaml:"max_items" json:"max_items"`
	MaxBodyChars int `yaml:"max_body_chars" json:"max_body_chars"`
}

type SourceMapsConfig struct {
	// Roots are folders used to turn bundler paths (webpack://, /src/...)
	// into real file paths.
	Roots []string `yaml:"roots" json:"roots"`
}

// Default returns the built-in defaults.
func Default() Config {
	t := true
	return Config{
		Browser: BrowserConfig{Path: "auto", Profile: filepath.Join(Dir(), "profile")},
		API:     APIConfig{Port: 7331},
		Backend: BackendConfig{OTLPPort: 4318, MaxSpans: 10000, MaxLogs: 20000},
		Capture: CaptureConfig{
			MaxRequests: 5000,
			MaxMemoryMB: 200,
			MaxBodyKB:   1024,
			BodyTypes:   []string{"fetch", "xhr", "document"},
			IgnoreURLs: []string{
				"*/@vite/*", "*/@react-refresh*", "*hot-update*", "*sockjs-node*",
				"*/__webpack_hmr*", "*/_next/webpack-hmr*", "*/favicon.ico",
			},
			MaxConsole: 1000,
		},
		Redaction: RedactionConfig{
			Headers: []string{"authorization", "proxy-authorization", "cookie", "set-cookie",
				"x-api-key", "x-auth-token", "x-csrf-token", "x-xsrf-token"},
			JSONFields: []string{"password", "passwd", "token", "secret", "access_token",
				"refresh_token", "id_token", "client_secret", "api_key", "apikey",
				"card_number", "cardnumber", "cvv", "ssn"},
			QueryParams: []string{"token", "access_token", "id_token", "api_key", "apikey",
				"key", "secret", "password", "signature", "sig", "auth"},
			JWTSummary: &t,
		},
		MCP:     MCPConfig{MaxItems: 50, MaxBodyChars: 4000},
		History: HistoryConfig{MaxDays: 14, MaxMB: 500},
	}
}

// Dir is Devpeek's home folder: ~/.devpeek (or $DEVPEEK_HOME).
func Dir() string {
	if d := os.Getenv("DEVPEEK_HOME"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".devpeek"
	}
	return filepath.Join(home, ".devpeek")
}

func Path() string           { return filepath.Join(Dir(), "config.yaml") }
func DaemonFilePath() string { return filepath.Join(Dir(), "daemon.json") }
func LockFilePath() string   { return filepath.Join(Dir(), "daemon.lock") }
func LogDir() string         { return filepath.Join(Dir(), "logs") }

// Load reads the config file if it exists and fills in defaults.
func Load() (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(Path())
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	var user Config
	if err := yaml.Unmarshal(data, &user); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", Path(), err)
	}
	merge(&cfg, user)
	return cfg, nil
}

func merge(dst *Config, src Config) {
	if src.Browser.Path != "" {
		dst.Browser.Path = src.Browser.Path
	}
	if src.Browser.Profile != "" {
		dst.Browser.Profile = expandHome(src.Browser.Profile)
	}
	dst.Browser.Headless = src.Browser.Headless
	dst.Browser.LocalHosts = appendUnique(dst.Browser.LocalHosts, src.Browser.LocalHosts...)
	if src.API.Port != 0 {
		dst.API.Port = src.API.Port
	}
	c := src.Capture
	if c.MaxRequests > 0 {
		dst.Capture.MaxRequests = c.MaxRequests
	}
	if c.MaxMemoryMB > 0 {
		dst.Capture.MaxMemoryMB = c.MaxMemoryMB
	}
	if c.MaxBodyKB > 0 {
		dst.Capture.MaxBodyKB = c.MaxBodyKB
	}
	if c.BodyTypes != nil {
		dst.Capture.BodyTypes = c.BodyTypes
	}
	if c.IgnoreURLs != nil {
		dst.Capture.IgnoreURLs = c.IgnoreURLs
	}
	if c.MaxConsole > 0 {
		dst.Capture.MaxConsole = c.MaxConsole
	}
	if c.Actions != nil {
		dst.Capture.Actions = c.Actions
	}
	if c.Screenshots != nil {
		dst.Capture.Screenshots = c.Screenshots
	}
	r := src.Redaction
	// User lists extend the defaults: removing a default secret rule must be
	// a deliberate code change, not an accidental config typo.
	dst.Redaction.Headers = appendUnique(dst.Redaction.Headers, r.Headers...)
	dst.Redaction.JSONFields = appendUnique(dst.Redaction.JSONFields, r.JSONFields...)
	dst.Redaction.QueryParams = appendUnique(dst.Redaction.QueryParams, r.QueryParams...)
	if r.JWTSummary != nil {
		dst.Redaction.JWTSummary = r.JWTSummary
	}
	if src.MCP.MaxItems > 0 {
		dst.MCP.MaxItems = src.MCP.MaxItems
	}
	if src.MCP.MaxBodyChars > 0 {
		dst.MCP.MaxBodyChars = src.MCP.MaxBodyChars
	}
	if b := src.Backend; b.OTLPPort != 0 {
		dst.Backend.OTLPPort = b.OTLPPort
	}
	if src.Backend.MaxSpans > 0 {
		dst.Backend.MaxSpans = src.Backend.MaxSpans
	}
	if src.Backend.MaxLogs > 0 {
		dst.Backend.MaxLogs = src.Backend.MaxLogs
	}
	if src.Agent.Panel != nil {
		dst.Agent.Panel = src.Agent.Panel
	}
	if src.Agent.Chat != nil {
		dst.Agent.Chat = src.Agent.Chat
	}
	if src.Agent.Default != "" {
		dst.Agent.Default = src.Agent.Default
	}
	if len(src.Agent.Projects) > 0 {
		dst.Agent.Projects = src.Agent.Projects
	}
	if src.Agent.MaxBudgetUSD > 0 {
		dst.Agent.MaxBudgetUSD = src.Agent.MaxBudgetUSD
	}
	if src.Agent.Browser.Control != "" {
		dst.Agent.Browser.Control = src.Agent.Browser.Control
	}
	if len(src.Agent.Browser.Origins) > 0 {
		dst.Agent.Browser.Origins = src.Agent.Browser.Origins
	}
	if src.Agent.Browser.TerminalAgents {
		dst.Agent.Browser.TerminalAgents = true
	}
	if src.Agent.VerifyRounds > 0 {
		dst.Agent.VerifyRounds = src.Agent.VerifyRounds
	}
	if src.Agent.Screenshots != "" {
		dst.Agent.Screenshots = src.Agent.Screenshots
	}
	h := src.History
	dst.History.Enabled = h.Enabled
	dst.History.Static = h.Static
	if h.MaxDays > 0 {
		dst.History.MaxDays = h.MaxDays
	}
	if h.MaxMB > 0 {
		dst.History.MaxMB = h.MaxMB
	}
	dst.Doctor.Rules = append(dst.Doctor.Rules, src.Doctor.Rules...)
	dst.Redaction.Patterns = append(dst.Redaction.Patterns, src.Redaction.Patterns...)
	for _, root := range src.SourceMaps.Roots {
		dst.SourceMaps.Roots = append(dst.SourceMaps.Roots, expandHome(root))
	}
}

func appendUnique(list []string, more ...string) []string {
	seen := map[string]bool{}
	for _, v := range list {
		seen[strings.ToLower(v)] = true
	}
	for _, v := range more {
		if !seen[strings.ToLower(v)] {
			list = append(list, strings.ToLower(v))
			seen[strings.ToLower(v)] = true
		}
	}
	return list
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// JWTSummaryEnabled reports whether JWT claim summaries are on.
func (c Config) JWTSummaryEnabled() bool {
	return c.Redaction.JWTSummary == nil || *c.Redaction.JWTSummary
}
