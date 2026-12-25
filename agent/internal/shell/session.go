package shell

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/JsonSong89/remote-mcp-hub/protocol"
)

// SessionInfo summarizes a live persistent pipe shell session.
type SessionInfo struct {
	SessionID  string    `json:"session_id"`
	Shell      string    `json:"shell"`
	WorkDir    string    `json:"workdir,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	Alive      bool      `json:"alive"`
}

// SessionExecResult captures a single command executed inside a persistent session.
type SessionExecResult struct {
	SessionID    string `json:"session_id"`
	Stdout       string `json:"stdout"`
	Stderr       string `json:"stderr"`
	ExitCode     int    `json:"exit_code"`
	TimedOut     bool   `json:"timed_out"`
	Truncated    bool   `json:"truncated"`
	DurationMs   int64  `json:"duration_ms"`
	SessionAlive bool   `json:"session_alive"`
}

// SessionManager manages lightweight pipe-based persistent shell sessions.
type SessionManager struct {
	mu             sync.Mutex
	sessions       map[string]*Session
	maxSessions    int
	maxOutputBytes int
}

// NewSessionManager creates a SessionManager with bounded session count and output size.
func NewSessionManager(maxSessions, maxOutputBytes int) *SessionManager {
	if maxSessions <= 0 {
		maxSessions = 8
	}
	if maxOutputBytes <= 0 {
		maxOutputBytes = DefaultMaxOutput
	}
	return &SessionManager{
		sessions:       make(map[string]*Session),
		maxSessions:    maxSessions,
		maxOutputBytes: maxOutputBytes,
	}
}

// Start launches a new persistent shell session and verifies readiness.
func (m *SessionManager) Start(ctx context.Context, sh protocol.ShellInfo, workDir string, extraEnv map[string]string) (*SessionInfo, error) {
	m.mu.Lock()
	// Prune dead sessions before enforcing the cap.
	for id, s := range m.sessions {
		if !s.IsAlive() {
			delete(m.sessions, id)
		}
	}
	if len(m.sessions) >= m.maxSessions {
		m.mu.Unlock()
		return nil, fmt.Errorf("maximum concurrent shell sessions reached (%d); close an existing session first", m.maxSessions)
	}
	m.mu.Unlock()

	sess, err := startSession(ctx, sh, workDir, extraEnv, m.maxOutputBytes)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.sessions[sess.id] = sess
	m.mu.Unlock()

	info := sess.Info()
	return &info, nil
}

// Exec runs a command inside an existing persistent shell session.
func (m *SessionManager) Exec(ctx context.Context, sessionID, command string, timeout time.Duration) (*SessionExecResult, error) {
	m.mu.Lock()
	sess, ok := m.sessions[sessionID]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("shell session %q not found", sessionID)
	}
	res, err := sess.Exec(ctx, command, timeout)
	if res != nil && !res.SessionAlive {
		m.mu.Lock()
		delete(m.sessions, sessionID)
		m.mu.Unlock()
	}
	return res, err
}

// List returns metadata for all active sessions.
func (m *SessionManager) List() []SessionInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SessionInfo, 0, len(m.sessions))
	for id, s := range m.sessions {
		info := s.Info()
		if !info.Alive {
			delete(m.sessions, id)
			continue
		}
		out = append(out, info)
	}
	return out
}

// Count returns the number of currently alive sessions.
func (m *SessionManager) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for id, s := range m.sessions {
		if s.IsAlive() {
			n++
		} else {
			delete(m.sessions, id)
		}
	}
	return n
}

// Close terminates a specific session.
func (m *SessionManager) Close(sessionID string) error {
	m.mu.Lock()
	sess, ok := m.sessions[sessionID]
	delete(m.sessions, sessionID)
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("shell session %q not found", sessionID)
	}
	sess.Close()
	return nil
}

// CloseAll terminates every managed session and cleans up child process trees.
func (m *SessionManager) CloseAll() {
	m.mu.Lock()
	list := make([]*Session, 0, len(m.sessions))
	for id, s := range m.sessions {
		list = append(list, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, s := range list {
		s.Close()
	}
}

type turnCapture struct {
	sentinel   string
	stdout     *limitedBuffer
	stderr     *limitedBuffer
	stdoutDone chan int
	stderrDone chan struct{}
}

// Session represents a single long-lived pipe-backed shell process.
type Session struct {
	id             string
	shell          protocol.ShellInfo
	workDir        string
	createdAt      time.Time
	maxOutputBytes int

	cmd        *exec.Cmd
	stdin      io.WriteCloser
	procHandle *ProcessHandle

	execMu     sync.Mutex // serializes commands on this session
	stateMu    sync.Mutex
	alive      bool
	lastUsedAt time.Time
	activeTurn *turnCapture
	exitCh     chan struct{}
}

func startSession(ctx context.Context, sh protocol.ShellInfo, workDir string, extraEnv map[string]string, maxOutputBytes int) (*Session, error) {
	if sh.Path == "" {
		return nil, errors.New("shell path is empty")
	}

	var args []string
	switch sh.Family {
	case protocol.ShellFamilyPowerShell:
		args = []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", "-"}
	case protocol.ShellFamilyCmd:
		args = []string{"/Q", "/K"}
	case protocol.ShellFamilyPosix:
		switch sh.Name {
		case "bash", "gitbash":
			args = []string{"--noprofile", "--norc", "-s"}
		case "zsh":
			args = []string{"-f", "-s"}
		default:
			args = []string{"-s"}
		}
	default:
		return nil, fmt.Errorf("unsupported shell family %q", sh.Family)
	}

	cmd := exec.Command(sh.Path, args...)
	if workDir != "" {
		cmd.Dir = workDir
	}
	cmd.Env = buildEnvSlice(sh, extraEnv)
	prepareCmd(cmd)

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start persistent %s: %w", sh.Name, err)
	}

	now := time.Now()
	s := &Session{
		id:             "sh_" + randomHex(6),
		shell:          sh,
		workDir:        workDir,
		createdAt:      now,
		lastUsedAt:     now,
		maxOutputBytes: maxOutputBytes,
		cmd:            cmd,
		stdin:          stdinPipe,
		procHandle:     attachProcessTree(cmd),
		alive:          true,
		exitCh:         make(chan struct{}),
	}

	go s.readPipe(stdoutPipe, true)
	go s.readPipe(stderrPipe, false)
	go func() {
		_ = cmd.Wait()
		s.stateMu.Lock()
		s.alive = false
		s.stateMu.Unlock()
		s.procHandle.Release()
		close(s.exitCh)
	}()

	// Warm up UTF-8 console encoding and verify the shell responds cleanly.
	initCmd := ""
	switch sh.Family {
	case protocol.ShellFamilyPowerShell:
		initCmd = "[Console]::InputEncoding=[System.Text.Encoding]::UTF8;[Console]::OutputEncoding=[System.Text.Encoding]::UTF8;$OutputEncoding=[System.Text.Encoding]::UTF8"
	case protocol.ShellFamilyCmd:
		initCmd = "@echo off\r\nchcp 65001 >nul 2>&1"
	case protocol.ShellFamilyPosix:
		initCmd = ":"
	}

	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := s.Exec(initCtx, initCmd, 15*time.Second); err != nil {
		s.Close()
		return nil, fmt.Errorf("initialize persistent %s session: %w", sh.Name, err)
	}

	return s, nil
}

func (s *Session) readPipe(r io.Reader, isStdout bool) {
	br := bufio.NewReaderSize(r, 16*1024)
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			s.handleOutputLine(line, isStdout)
		}
		if err != nil {
			return
		}
	}
}

func (s *Session) handleOutputLine(line string, isStdout bool) {
	s.stateMu.Lock()
	turn := s.activeTurn
	s.stateMu.Unlock()
	if turn == nil {
		return
	}

	trimmed := strings.TrimRight(line, "\r\n ")
	if isStdout {
		prefix := turn.sentinel + ":"
		if idx := strings.Index(trimmed, prefix); idx >= 0 {
			// Preserve any text before the sentinel on the same line (e.g. command without trailing newline).
			if idx > 0 {
				_, _ = turn.stdout.Write([]byte(trimmed[:idx]))
			}
			codeStr := strings.TrimSpace(trimmed[idx+len(prefix):])
			code, parseErr := strconv.Atoi(codeStr)
			if parseErr != nil {
				code = 0
			}
			select {
			case turn.stdoutDone <- code:
			default:
			}
			return
		}
		_, _ = turn.stdout.Write([]byte(line))
	} else {
		if idx := strings.Index(trimmed, turn.sentinel); idx >= 0 {
			if idx > 0 {
				_, _ = turn.stderr.Write([]byte(trimmed[:idx]))
			}
			select {
			case turn.stderrDone <- struct{}{}:
			default:
			}
			return
		}
		_, _ = turn.stderr.Write([]byte(line))
	}
}

// Exec runs a command synchronously inside the persistent shell using dual-stream sentinel framing.
func (s *Session) Exec(ctx context.Context, command string, timeout time.Duration) (*SessionExecResult, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > MaxTimeout {
		timeout = MaxTimeout
	}

	s.execMu.Lock()
	defer s.execMu.Unlock()

	if !s.IsAlive() {
		return &SessionExecResult{SessionID: s.id, SessionAlive: false}, errors.New("shell session is no longer alive")
	}

	sentinel := "__RMCP_DONE_" + randomHex(8) + "__"
	turn := &turnCapture{
		sentinel:   sentinel,
		stdout:     newLimitedBuffer(s.maxOutputBytes),
		stderr:     newLimitedBuffer(s.maxOutputBytes),
		stdoutDone: make(chan int, 1),
		stderrDone: make(chan struct{}, 1),
	}

	s.stateMu.Lock()
	s.activeTurn = turn
	s.lastUsedAt = time.Now()
	s.stateMu.Unlock()

	defer func() {
		s.stateMu.Lock()
		s.activeTurn = nil
		s.stateMu.Unlock()
	}()

	payload := wrapPersistentCommand(s.shell.Family, command, sentinel)
	start := time.Now()
	if _, err := io.WriteString(s.stdin, payload); err != nil {
		s.Close()
		return &SessionExecResult{
			SessionID:    s.id,
			DurationMs:   time.Since(start).Milliseconds(),
			SessionAlive: false,
		}, fmt.Errorf("write to shell stdin: %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var (
		exitCode   int
		gotStdout  bool
		gotStderr  bool
		timedOut   bool
		shellDied  bool
	)

	for !gotStdout || !gotStderr {
		select {
		case code := <-turn.stdoutDone:
			exitCode = code
			gotStdout = true
		case <-turn.stderrDone:
			gotStderr = true
		case <-s.exitCh:
			shellDied = true
			gotStdout = true
			gotStderr = true
		case <-timer.C:
			timedOut = true
			// Terminate the session on timeout so delayed output can never desync future commands.
			s.Close()
			gotStdout = true
			gotStderr = true
		case <-ctx.Done():
			s.Close()
			return nil, ctx.Err()
		}
	}

	rawOut, outTrunc := turn.stdout.Bytes()
	rawErr, errTrunc := turn.stderr.Bytes()

	alive := s.IsAlive()
	if timedOut || shellDied {
		exitCode = -1
		alive = false
	}

	return &SessionExecResult{
		SessionID:    s.id,
		Stdout:       DecodeHostOutput(rawOut),
		Stderr:       DecodeHostOutput(rawErr),
		ExitCode:     exitCode,
		TimedOut:     timedOut,
		Truncated:    outTrunc || errTrunc,
		DurationMs:   time.Since(start).Milliseconds(),
		SessionAlive: alive,
	}, nil
}

func wrapPersistentCommand(family, command, sentinel string) string {
	switch family {
	case protocol.ShellFamilyPowerShell:
		// Encode user command as UTF-8 Base64 and Invoke-Expression in current scope so
		// multi-line scripts, quotes, variables, and blank lines never break -Command - parsing.
		b64 := base64.StdEncoding.EncodeToString([]byte(normalizeLF(command)))
		return fmt.Sprintf(
			"$global:LASTEXITCODE=0;$__rmcp_ok=$true;try{Invoke-Expression ([System.Text.Encoding]::UTF8.GetString([System.Convert]::FromBase64String('%s')))}catch{[Console]::Error.WriteLine($_);$__rmcp_ok=$false};$__rmcp_ec=if($LASTEXITCODE -is [int] -and $LASTEXITCODE -ne 0){$LASTEXITCODE}elseif(-not $__rmcp_ok){1}else{0};[Console]::Out.WriteLine('%s:'+$__rmcp_ec);[Console]::Error.WriteLine('%s')\n",
			b64, sentinel, sentinel,
		)

	case protocol.ShellFamilyCmd:
		body := normalizeCRLF(command)
		if body != "" && !strings.HasSuffix(body, "\r\n") {
			body += "\r\n"
		}
		return fmt.Sprintf("%secho %s:%%ERRORLEVEL%%\r\n>&2 echo %s\r\n", body, sentinel, sentinel)

	default: // POSIX (bash, gitbash, zsh, sh)
		body := normalizeLF(command)
		if body != "" && !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		return fmt.Sprintf("%s__rmcp_ec=$?\nprintf '%%s:%%d\\n' '%s' \"$__rmcp_ec\"\nprintf '%%s\\n' '%s' >&2\n", body, sentinel, sentinel)
	}
}

// IsAlive reports whether the backing shell process is still running.
func (s *Session) IsAlive() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.alive
}

// Info returns a snapshot of session metadata.
func (s *Session) Info() SessionInfo {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return SessionInfo{
		SessionID:  s.id,
		Shell:      s.shell.Name,
		WorkDir:    s.workDir,
		CreatedAt:  s.createdAt,
		LastUsedAt: s.lastUsedAt,
		Alive:      s.alive,
	}
}

// Close forcefully shuts down the shell process and its entire child tree.
func (s *Session) Close() {
	s.stateMu.Lock()
	s.alive = false
	s.stateMu.Unlock()

	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	s.procHandle.Kill()
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
