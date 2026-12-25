package shell

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

const (
	DefaultTimeout    = 30 * time.Second
	MaxTimeout        = 300 * time.Second
	DefaultMaxOutput  = 128 * 1024
)

// ExecOptions configures a one-shot command or script execution.
type ExecOptions struct {
	Shell          protocol.ShellInfo
	Command        string
	WorkDir        string
	Timeout        time.Duration
	ExtraEnv       map[string]string
	MaxOutputBytes int
}

// ExecResult captures the outcome of a one-shot command execution.
type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
	DurationMs int64  `json:"duration_ms"`
	ShellUsed  string `json:"shell_used"`
}

// limitedBuffer caps stored bytes while draining all writes so child pipes never block.
type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newLimitedBuffer(limit int) *limitedBuffer {
	if limit <= 0 {
		limit = DefaultMaxOutput
	}
	return &limitedBuffer{limit: limit}
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	origLen := len(p)
	remain := l.limit - l.buf.Len()
	if remain <= 0 {
		l.truncated = true
		return origLen, nil
	}
	if len(p) > remain {
		l.buf.Write(p[:remain])
		l.truncated = true
	} else {
		l.buf.Write(p)
	}
	return origLen, nil
}

func (l *limitedBuffer) Bytes() ([]byte, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]byte, l.buf.Len())
	copy(out, l.buf.Bytes())
	return out, l.truncated
}

// ExecOneShot runs a command or multi-line script in a fresh shell process,
// enforcing timeout with full process-tree cleanup and output size limits.
func ExecOneShot(ctx context.Context, opts ExecOptions) (*ExecResult, error) {
	if opts.Shell.Path == "" {
		return nil, errors.New("shell executable path is empty")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > MaxTimeout {
		timeout = MaxTimeout
	}
	maxBytes := opts.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxOutput
	}

	cmd, cleanup, err := buildOneShotCmd(opts)
	if err != nil {
		return nil, err
	}
	if cleanup != nil {
		defer cleanup()
	}

	if opts.WorkDir != "" {
		cmd.Dir = opts.WorkDir
	}
	cmd.Env = buildEnvSlice(opts.Shell, opts.ExtraEnv)
	prepareCmd(cmd)

	stdoutBuf := newLimitedBuffer(maxBytes)
	stderrBuf := newLimitedBuffer(maxBytes)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", opts.Shell.Name, err)
	}
	procHandle := attachProcessTree(cmd)
	defer procHandle.Release()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitCh:
	case <-timer.C:
		timedOut = true
		procHandle.Kill()
		waitErr = <-waitCh
	case <-ctx.Done():
		procHandle.Kill()
		<-waitCh
		return nil, ctx.Err()
	}

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	if timedOut {
		exitCode = -1
	}

	rawOut, outTrunc := stdoutBuf.Bytes()
	rawErr, errTrunc := stderrBuf.Bytes()

	return &ExecResult{
		Stdout:     DecodeHostOutput(rawOut),
		Stderr:     DecodeHostOutput(rawErr),
		ExitCode:   exitCode,
		TimedOut:   timedOut,
		Truncated:  outTrunc || errTrunc,
		DurationMs: time.Since(start).Milliseconds(),
		ShellUsed:  opts.Shell.Name,
	}, nil
}

func buildOneShotCmd(opts ExecOptions) (*exec.Cmd, func(), error) {
	switch opts.Shell.Family {
	case protocol.ShellFamilyPowerShell:
		preamble := "[Console]::InputEncoding=[System.Text.Encoding]::UTF8;[Console]::OutputEncoding=[System.Text.Encoding]::UTF8;$OutputEncoding=[System.Text.Encoding]::UTF8\n"
		encoded := encodePowerShellUTF16LE(preamble + opts.Command)
		cmd := exec.Command(
			opts.Shell.Path,
			"-NoLogo",
			"-NoProfile",
			"-NonInteractive",
			"-ExecutionPolicy", "Bypass",
			"-EncodedCommand", encoded,
		)
		return cmd, nil, nil

	case protocol.ShellFamilyCmd:
		if strings.ContainsAny(opts.Command, "\r\n") {
			tmpFile, err := os.CreateTemp("", "rmcp-*.cmd")
			if err != nil {
				return nil, nil, fmt.Errorf("create temp batch script: %w", err)
			}
			tmpPath := tmpFile.Name()
			script := "@echo off\r\nchcp 65001 >nul 2>&1\r\n" + normalizeCRLF(opts.Command) + "\r\n"
			if _, err := tmpFile.WriteString(script); err != nil {
				_ = tmpFile.Close()
				_ = os.Remove(tmpPath)
				return nil, nil, fmt.Errorf("write temp batch script: %w", err)
			}
			_ = tmpFile.Close()
			cmd := exec.Command(opts.Shell.Path, "/D", "/C", tmpPath)
			return cmd, func() { _ = os.Remove(tmpPath) }, nil
		}
		cmd := exec.Command(opts.Shell.Path, "/D", "/C", "chcp 65001 >nul 2>&1 & "+opts.Command)
		return cmd, nil, nil

	case protocol.ShellFamilyPosix:
		script := normalizeLF(opts.Command)
		if !strings.HasSuffix(script, "\n") {
			script += "\n"
		}
		var args []string
		switch opts.Shell.Name {
		case "bash", "gitbash":
			args = []string{"--noprofile", "--norc", "-s"}
		case "zsh":
			args = []string{"-f", "-s"}
		default:
			args = []string{"-s"}
		}
		cmd := exec.Command(opts.Shell.Path, args...)
		cmd.Stdin = strings.NewReader(script)
		return cmd, nil, nil

	default:
		return nil, nil, fmt.Errorf("unsupported shell family %q", opts.Shell.Family)
	}
}

func buildEnvSlice(sh protocol.ShellInfo, extra map[string]string) []string {
	env := os.Environ()
	if sh.Name == "gitbash" {
		if _, ok := extra["LC_ALL"]; !ok {
			env = append(env, "LC_ALL=C.UTF-8")
		}
		if _, ok := extra["LANG"]; !ok {
			env = append(env, "LANG=C.UTF-8")
		}
	}
	for k, v := range extra {
		if k == "" {
			continue
		}
		env = append(env, k+"="+v)
	}
	return env
}

func encodePowerShellUTF16LE(script string) string {
	u16 := utf16.Encode([]rune(script))
	b := make([]byte, len(u16)*2)
	for i, v := range u16 {
		b[i*2] = byte(v)
		b[i*2+1] = byte(v >> 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func normalizeLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func normalizeCRLF(s string) string {
	return strings.ReplaceAll(normalizeLF(s), "\n", "\r\n")
}
