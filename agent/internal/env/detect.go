package env

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strings"
	"time"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

// HostEnv captures the detected runtime environment of the remote agent.
type HostEnv struct {
	OS           string
	Arch         string
	Hostname     string
	Username     string
	WorkDir      string
	Shells       []protocol.ShellInfo
	DefaultShell string
}

// Detect inspects the local host for OS metadata and available shells.
// allowedShells optionally restricts shells to a whitelist.
// preferredDefault optionally overrides the auto-selected default shell.
func Detect(allowedShells []string, preferredDefault string) (*HostEnv, error) {
	hostname, _ := os.Hostname()
	wd, _ := os.Getwd()
	username := detectUsername()

	detected := detectPlatformShells()

	// Filter by allowlist if specified.
	shells := detected
	if len(allowedShells) > 0 {
		allowSet := make(map[string]struct{}, len(allowedShells))
		for _, s := range allowedShells {
			allowSet[strings.ToLower(strings.TrimSpace(s))] = struct{}{}
		}
		filtered := make([]protocol.ShellInfo, 0, len(detected))
		for _, sh := range detected {
			if _, ok := allowSet[sh.Name]; ok {
				filtered = append(filtered, sh)
			}
		}
		if len(filtered) == 0 {
			avail := make([]string, 0, len(detected))
			for _, sh := range detected {
				avail = append(avail, sh.Name)
			}
			return nil, fmt.Errorf("none of requested shells %v found on host (detected: %v)", allowedShells, avail)
		}
		shells = filtered
	}

	// Pick default shell.
	defaultShell := ""
	preferred := strings.ToLower(strings.TrimSpace(preferredDefault))
	if preferred != "" {
		found := false
		for i := range shells {
			if shells[i].Name == preferred {
				shells[i].Default = true
				defaultShell = shells[i].Name
				found = true
			} else {
				shells[i].Default = false
			}
		}
		if !found {
			avail := make([]string, 0, len(shells))
			for _, sh := range shells {
				avail = append(avail, sh.Name)
			}
			return nil, fmt.Errorf("requested default shell %q not available (available: %v)", preferred, avail)
		}
	} else if len(shells) > 0 {
		shells[0].Default = true
		defaultShell = shells[0].Name
	}

	return &HostEnv{
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		Hostname:     hostname,
		Username:     username,
		WorkDir:      wd,
		Shells:       shells,
		DefaultShell: defaultShell,
	}, nil
}

// FindShell looks up a shell by name (or returns the default shell when name is empty).
func (h *HostEnv) FindShell(name string) (protocol.ShellInfo, bool) {
	target := strings.ToLower(strings.TrimSpace(name))
	if target == "" {
		target = h.DefaultShell
	}
	for _, sh := range h.Shells {
		if sh.Name == target {
			return sh, true
		}
	}
	return protocol.ShellInfo{}, false
}

// ShellNames returns the ordered slice of available shell identifiers.
func (h *HostEnv) ShellNames() []string {
	out := make([]string, 0, len(h.Shells))
	for _, sh := range h.Shells {
		out = append(out, sh.Name)
	}
	return out
}

func detectUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		// On Windows, strip DOMAIN\ prefix for cleaner display.
		if idx := strings.LastIndex(u.Username, `\`); idx >= 0 && idx+1 < len(u.Username) {
			return u.Username[idx+1:]
		}
		return u.Username
	}
	for _, key := range []string{"USER", "USERNAME"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return "unknown"
}

func probeVersion(exe string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if idx := strings.IndexAny(line, "\r\n"); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	if len(line) > 80 {
		line = line[:80]
	}
	return line
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
