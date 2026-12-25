package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadTOMLAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	tomlPath := filepath.Join(dir, "rmcp-agent.toml")
	content := `
server = "https://mcp.example.com"
user = "ops"
name = "WinServer-2012"
caps = ["sysinfo", "shell"]
shells = ["powershell", "cmd"]
readonly = true
reconnect = false
max_sessions = 4
ping_interval_sec = 30
pong_timeout_sec = 120
`
	if err := os.WriteFile(tomlPath, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	// Test default discovery next to executable
	fakeExe := filepath.Join(dir, "rmcp-agent.exe")
	if got := DiscoverDefaultConfigPath(fakeExe); got != tomlPath {
		t.Fatalf("expected discovered path %q, got %q", tomlPath, got)
	}

	cfg := DefaultConfig()
	if err := LoadTOML(tomlPath, &cfg); err != nil {
		t.Fatalf("LoadTOML failed: %v", err)
	}
	if cfg.Server != "https://mcp.example.com" || cfg.User != "ops" || cfg.Name != "WinServer-2012" {
		t.Fatalf("unexpected basic fields: %+v", cfg)
	}
	if !cfg.ReadOnly || cfg.ReconnectEnabled() {
		t.Fatalf("expected readonly=true reconnect=false, got readonly=%v reconnect=%v", cfg.ReadOnly, cfg.ReconnectEnabled())
	}
	if cfg.MaxSessions != 4 || cfg.PingIntervalSec != 30 || cfg.PongTimeoutSec != 120 {
		t.Fatalf("unexpected tuning fields: %+v", cfg)
	}

	// Env overrides TOML
	t.Setenv("RMCP_USER", "env-user")
	t.Setenv("RMCP_RECONNECT", "true")
	if err := ApplyEnv(&cfg); err != nil {
		t.Fatalf("ApplyEnv failed: %v", err)
	}
	if cfg.User != "env-user" || !cfg.ReconnectEnabled() {
		t.Fatalf("env did not override TOML: user=%q reconnect=%v", cfg.User, cfg.ReconnectEnabled())
	}
}

func TestLoadTOMLRejectsUnknownKey(t *testing.T) {
	dir := t.TempDir()
	tomlPath := filepath.Join(dir, "bad.toml")
	if err := os.WriteFile(tomlPath, []byte(`typo_key = "oops"`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	if err := LoadTOML(tomlPath, &cfg); err == nil {
		t.Fatal("expected error for unknown TOML key")
	}
}
