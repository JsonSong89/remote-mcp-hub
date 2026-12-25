//go:build !windows

package env

import (
	"os/exec"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

// detectPlatformShells probes Unix shells in default priority order:
// bash > zsh > sh > pwsh.
func detectPlatformShells() []protocol.ShellInfo {
	var shells []protocol.ShellInfo

	type candidate struct {
		name      string
		family    string
		paths     []string
		verArgs   []string
	}

	list := []candidate{
		{name: "bash", family: protocol.ShellFamilyPosix, paths: []string{"bash", "/bin/bash", "/usr/bin/bash", "/usr/local/bin/bash"}, verArgs: []string{"--version"}},
		{name: "zsh", family: protocol.ShellFamilyPosix, paths: []string{"zsh", "/bin/zsh", "/usr/bin/zsh", "/usr/local/bin/zsh"}, verArgs: []string{"--version"}},
		{name: "sh", family: protocol.ShellFamilyPosix, paths: []string{"sh", "/bin/sh", "/usr/bin/sh"}},
		{name: "pwsh", family: protocol.ShellFamilyPowerShell, paths: []string{"pwsh", "/usr/bin/pwsh", "/usr/local/bin/pwsh"}, verArgs: []string{"-NoLogo", "-NoProfile", "-Command", "$PSVersionTable.PSVersion.ToString()"}},
	}

	for _, c := range list {
		p := findUnixShell(c.paths)
		if p == "" {
			continue
		}
		ver := ""
		if len(c.verArgs) > 0 {
			ver = probeVersion(p, c.verArgs...)
		}
		shells = append(shells, protocol.ShellInfo{
			Name:    c.name,
			Path:    p,
			Version: ver,
			Family:  c.family,
		})
	}
	return shells
}

func findUnixShell(paths []string) string {
	for _, p := range paths {
		if p[0] == '/' {
			if fileExists(p) {
				return p
			}
			continue
		}
		if resolved, err := exec.LookPath(p); err == nil && fileExists(resolved) {
			return resolved
		}
	}
	return ""
}
