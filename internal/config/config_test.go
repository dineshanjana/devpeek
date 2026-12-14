package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadV05Settings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DEVPEEK_HOME", dir)
	yaml := `
capture:
  actions: false
history:
  enabled: true
  max_days: 3
redaction:
  headers: [x-tenant]
  patterns:
    - {name: customer-id, regex: 'CUST-\d+'}
doctor:
  rules:
    - name: Legacy API
      url: /api/legacy/
      severity: error
      missing_header: X-Request-Id
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Capture.Actions == nil || *cfg.Capture.Actions || cfg.Capture.Screenshots != nil {
		t.Errorf("capture flags: %v %v", cfg.Capture.Actions, cfg.Capture.Screenshots)
	}
	if !cfg.History.Enabled || cfg.History.MaxDays != 3 || cfg.History.MaxMB != 500 {
		t.Errorf("history = %+v", cfg.History)
	}
	if len(cfg.Redaction.Patterns) != 1 || cfg.Redaction.Patterns[0].Regex != `CUST-\d+` {
		t.Errorf("patterns = %+v", cfg.Redaction.Patterns)
	}
	if len(cfg.Redaction.Headers) < 9 { // defaults are kept, x-tenant added
		t.Errorf("headers = %v", cfg.Redaction.Headers)
	}
	if len(cfg.Doctor.Rules) != 1 || cfg.Doctor.Rules[0].Header != "X-Request-Id" {
		t.Errorf("doctor rules = %+v", cfg.Doctor.Rules)
	}
	if HistoryDir() != filepath.Join(dir, "history") {
		t.Errorf("HistoryDir = %s", HistoryDir())
	}
}

func TestAgentConfig(t *testing.T) {
	var a AgentConfig
	if !a.PanelEnabled() || a.ScreenshotMode() != "ask" {
		t.Errorf("defaults: panel %v, screenshots %q", a.PanelEnabled(), a.ScreenshotMode())
	}
	off := false
	a = AgentConfig{Panel: &off, Screenshots: "Never"}
	if a.PanelEnabled() || a.ScreenshotMode() != "never" {
		t.Errorf("off: panel %v, screenshots %q", a.PanelEnabled(), a.ScreenshotMode())
	}
	if (AgentConfig{Screenshots: "always"}).ScreenshotMode() != "always" || (AgentConfig{Screenshots: "bogus"}).ScreenshotMode() != "ask" {
		t.Error("screenshot modes")
	}
}
