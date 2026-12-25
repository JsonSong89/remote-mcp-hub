//go:build windows

package env

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

// detectPlatformShells probes Windows shells in default priority order:
// pwsh > powershell > gitbash > cmd.
func detectPlatformShells() []protocol.ShellInfo {
	var shells []protocol.ShellInfo

	// 1. PowerShell 7+ (pwsh)
	if p := findPwsh(); p != "" {
		ver := probeVersion(p, "-NoLogo", "-NoProfile", "-Command", "$PSVersionTable.PSVersion.ToString()")
		shells = append(shells, protocol.ShellInfo{
			Name:    "pwsh",
			Path:    p,
			Version: ver,
			Family:  protocol.ShellFamilyPowerShell,
		})
	}

	// 2. Windows PowerShell (2.0 - 5.1)
	if p := findWindowsPowerShell(); p != "" {
		ver := probeVersion(p, "-NoLogo", "-NoProfile", "-Command", "$PSVersionTable.PSVersion.ToString()")
		shells = append(shells, protocol.ShellInfo{
			Name:    "powershell",
			Path:    p,
			Version: ver,
			Family:  protocol.ShellFamilyPowerShell,
		})
	}

	// 3. Git Bash (explicitly excluding WSL System32\bash.exe)
	if p := findGitBash(); p != "" {
		ver := probeVersion(p, "--version")
		shells = append(shells, protocol.ShellInfo{
			Name:    "gitbash",
			Path:    p,
			Version: ver,
			Family:  protocol.ShellFamilyPosix,
		})
	}

	// 4. Windows Command Prompt (cmd.exe)
	if p := findCmd(); p != "" {
		shells = append(shells, protocol.ShellInfo{
			Name:    "cmd",
			Path:    p,
			Version: "Windows cmd",
			Family:  protocol.ShellFamilyCmd,
		})
	}

	return shells
}

func findPwsh() string {
	if p, err := exec.LookPath("pwsh.exe"); err == nil && fileExists(p) {
		return p
	}
	if p, err := exec.LookPath("pwsh"); err == nil && fileExists(p) {
		return p
	}
	for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432")} {
		if base == "" {
			continue
		}
		for _, ver := range []string{"7", "6"} {
			candidate := filepath.Join(base, "PowerShell", ver, "pwsh.exe")
			if fileExists(candidate) {
				return candidate
			}
		}
	}
	return ""
}

func findWindowsPowerShell() string {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	candidate := filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if fileExists(candidate) {
		return candidate
	}
	if p, err := exec.LookPath("powershell.exe"); err == nil && fileExists(p) {
		return p
	}
	return ""
}

func findGitBash() string {
	candidates := make([]string, 0, 8)

	// Derive from git.exe if present on PATH (handles custom install dirs, Scoop, portable Git).
	if gitPath, err := exec.LookPath("git.exe"); err == nil {
		if resolved, err := filepath.EvalSymlinks(gitPath); err == nil {
			gitPath = resolved
		}
		gitDir := filepath.Dir(gitPath)      // e.g. ...\Git\cmd or ...\Git\bin
		gitRoot := filepath.Dir(gitDir)      // e.g. ...\Git
		candidates = append(candidates,
			filepath.Join(gitRoot, "bin", "bash.exe"),
			filepath.Join(gitRoot, "usr", "bin", "bash.exe"),
			filepath.Join(gitDir, "bash.exe"),
		)
	}

	// Well-known Git for Windows installation paths.
	for _, base := range []string{
		os.Getenv("ProgramFiles"),
		os.Getenv("ProgramFiles(x86)"),
		os.Getenv("ProgramW6432"),
	} {
		if base == "" {
			continue
		}
		candidates = append(candidates,
			filepath.Join(base, "Git", "bin", "bash.exe"),
			filepath.Join(base, "Git", "usr", "bin", "bash.exe"),
		)
	}
	if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
		candidates = append(candidates,
			filepath.Join(localApp, "Programs", "Git", "bin", "bash.exe"),
			filepath.Join(localApp, "Programs", "Git", "usr", "bin", "bash.exe"),
		)
	}
	if scoop := os.Getenv("SCOOP"); scoop != "" {
		candidates = append(candidates, filepath.Join(scoop, "apps", "git", "current", "bin", "bash.exe"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, "scoop", "apps", "git", "current", "bin", "bash.exe"))
	}

	// Check bash.exe on PATH only if it is NOT the Windows System32 WSL stub.
	if p, err := exec.LookPath("bash.exe"); err == nil {
		candidates = append(candidates, p)
	}

	for _, c := range candidates {
		if c == "" || !fileExists(c) {
			continue
		}
		if isWindowsSystemStub(c) {
			continue
		}
		return c
	}
	return ""
}

func isWindowsSystemStub(path string) bool {
	cleaned := strings.ToLower(filepath.Clean(path))
	sysRoot := strings.ToLower(filepath.Clean(os.Getenv("SystemRoot")))
	if sysRoot == "" {
		sysRoot = `c:\windows`
	}
	return strings.HasPrefix(cleaned, filepath.Join(sysRoot, "system32")+string(os.PathSeparator)) ||
		strings.HasPrefix(cleaned, filepath.Join(sysRoot, "syswow64")+string(os.PathSeparator))
}

func findCmd() string {
	if comspec := os.Getenv("ComSpec"); fileExists(comspec) {
		return comspec
	}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	candidate := filepath.Join(sysRoot, "System32", "cmd.exe")
	if fileExists(candidate) {
		return candidate
	}
	if p, err := exec.LookPath("cmd.exe"); err == nil && fileExists(p) {
		return p
	}
	return ""
}
