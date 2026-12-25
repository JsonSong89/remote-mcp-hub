package env

import (
	"runtime"
	"strings"
	"testing"
)

func TestDetectHostEnv(t *testing.T) {
	host, err := Detect(nil, "")
	if err != nil {
		t.Fatalf("Detect failed: %v", err)
	}
	if len(host.Shells) == 0 {
		t.Fatal("expected at least one shell detected")
	}
	if host.DefaultShell == "" {
		t.Fatal("expected non-empty default shell")
	}
	t.Logf("Detected OS=%s/%s default=%s shells=%v", host.OS, host.Arch, host.DefaultShell, host.ShellNames())

	if runtime.GOOS == "windows" {
		if sh, ok := host.FindShell("gitbash"); ok {
			lower := strings.ToLower(sh.Path)
			if strings.Contains(lower, `\system32\bash.exe`) {
				t.Fatalf("gitbash must not resolve to WSL System32 stub: %s", sh.Path)
			}
			t.Logf("Detected gitbash at %s (%s)", sh.Path, sh.Version)
		}
		if _, ok := host.FindShell("cmd"); !ok {
			t.Fatal("expected cmd to be detected on Windows")
		}
	}

	// Test allowlist + default override using the last detected shell
	last := host.Shells[len(host.Shells)-1].Name
	filtered, err := Detect([]string{last}, last)
	if err != nil {
		t.Fatalf("Detect with allowlist failed: %v", err)
	}
	if len(filtered.Shells) != 1 || filtered.DefaultShell != last {
		t.Fatalf("unexpected filtered result: %+v", filtered.Shells)
	}

	// Non-existent allowlist must fail
	if _, err := Detect([]string{"nonexistent_shell_xyz"}, ""); err == nil {
		t.Fatal("expected error for nonexistent shell allowlist")
	}
}
