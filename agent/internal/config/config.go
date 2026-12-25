package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config holds all configuration options for rmcp-agent.
// Precedence: CLI flags > Environment variables > TOML file > Defaults.
type Config struct {
	Server       string   `toml:"server"`
	User         string   `toml:"user"`
	UUID         string   `toml:"uuid"`
	Name         string   `toml:"name"`
	Secret       string   `toml:"secret"`
	Caps         []string `toml:"caps"`
	ReadOnly     bool     `toml:"readonly"`
	Shells       []string `toml:"shells"`
	DefaultShell string   `toml:"default_shell"`
	Root         string   `toml:"root"`
	MaxSessions  int      `toml:"max_sessions"`
	MaxOutputKB  int      `toml:"max_output_kb"`
	CACert       string   `toml:"ca_cert"`
	Insecure     bool     `toml:"insecure"`
	Reconnect    *bool    `toml:"reconnect"`

	// Cross-public-network tuning (seconds).
	HandshakeTimeoutSec int `toml:"handshake_timeout_sec"`
	PingIntervalSec     int `toml:"ping_interval_sec"`
	PongTimeoutSec      int `toml:"pong_timeout_sec"`
	WriteTimeoutSec     int `toml:"write_timeout_sec"`

	// LoadedConfigPath records the TOML file that was loaded, if any.
	LoadedConfigPath string `toml:"-"`
}

// DefaultConfig returns built-in defaults optimized for high-latency public networks.
func DefaultConfig() Config {
	reconnect := true
	return Config{
		Caps:                []string{"sysinfo", "shell", "session", "fs"},
		MaxSessions:         8,
		MaxOutputKB:         128,
		Reconnect:           &reconnect,
		HandshakeTimeoutSec: 20,
		PingIntervalSec:     25,
		PongTimeoutSec:      90,
		WriteTimeoutSec:     15,
	}
}

// ReconnectEnabled returns the effective reconnect setting (defaults to true).
func (c Config) ReconnectEnabled() bool {
	if c.Reconnect == nil {
		return true
	}
	return *c.Reconnect
}

// DiscoverDefaultConfigPath checks for a TOML config file alongside the executable.
// It checks <exeDir>/<exeBase>.toml first, then <exeDir>/rmcp-agent.toml.
func DiscoverDefaultConfigPath(exePath string) string {
	if exePath == "" {
		return ""
	}
	dir := filepath.Dir(exePath)
	base := strings.TrimSuffix(filepath.Base(exePath), filepath.Ext(exePath))

	candidates := []string{}
	if base != "" && !strings.EqualFold(base, "rmcp-agent") {
		candidates = append(candidates, filepath.Join(dir, base+".toml"))
	}
	candidates = append(candidates, filepath.Join(dir, "rmcp-agent.toml"))

	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// LoadTOML merges a TOML file onto dst. Unknown keys are rejected to catch typos early.
func LoadTOML(path string, dst *Config) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config %q: %w", path, err)
	}
	meta, err := toml.Decode(string(data), dst)
	if err != nil {
		return fmt.Errorf("parse TOML config %q: %w", path, err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			keys = append(keys, k.String())
		}
		return fmt.Errorf("unknown config key(s) in %q: %s", path, strings.Join(keys, ", "))
	}
	dst.LoadedConfigPath = path
	return nil
}

// ApplyEnv overlays RMCP_* environment variables onto dst.
func ApplyEnv(dst *Config) error {
	if v := strings.TrimSpace(os.Getenv("RMCP_SERVER")); v != "" {
		dst.Server = v
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_USER")); v != "" {
		dst.User = v
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_UUID")); v != "" {
		dst.UUID = v
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_NAME")); v != "" {
		dst.Name = v
	}
	if v := os.Getenv("RMCP_SECRET"); v != "" {
		dst.Secret = v
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_CAPS")); v != "" {
		dst.Caps = SplitCSV(v)
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_READONLY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid RMCP_READONLY=%q: %w", v, err)
		}
		dst.ReadOnly = b
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_SHELLS")); v != "" {
		dst.Shells = SplitCSV(v)
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_DEFAULT_SHELL")); v != "" {
		dst.DefaultShell = v
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_ROOT")); v != "" {
		dst.Root = v
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_CA_CERT")); v != "" {
		dst.CACert = v
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_INSECURE")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid RMCP_INSECURE=%q: %w", v, err)
		}
		dst.Insecure = b
	}
	if v := strings.TrimSpace(os.Getenv("RMCP_RECONNECT")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid RMCP_RECONNECT=%q: %w", v, err)
		}
		dst.Reconnect = &b
	}
	return nil
}

// Normalize clamps numeric parameters to safe defaults.
func (c *Config) Normalize() {
	if c.MaxSessions <= 0 {
		c.MaxSessions = 8
	}
	if c.MaxOutputKB <= 0 {
		c.MaxOutputKB = 128
	}
	if c.HandshakeTimeoutSec <= 0 {
		c.HandshakeTimeoutSec = 20
	}
	if c.PingIntervalSec <= 0 {
		c.PingIntervalSec = 25
	}
	if c.PongTimeoutSec <= c.PingIntervalSec {
		c.PongTimeoutSec = c.PingIntervalSec*3 + 15
	}
	if c.WriteTimeoutSec <= 0 {
		c.WriteTimeoutSec = 15
	}
	c.Caps = cleanList(c.Caps)
	c.Shells = cleanList(c.Shells)
}

// SplitCSV parses a comma-separated string into lowercase trimmed non-empty tokens.
func SplitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	return cleanList(parts)
}

func cleanList(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		v := strings.ToLower(strings.TrimSpace(s))
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
