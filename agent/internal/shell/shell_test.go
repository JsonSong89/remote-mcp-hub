package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/JsonSong89/remote-mcp-hub/agent/internal/env"
)

func TestExecOneShotAcrossDetectedShells(t *testing.T) {
	host, err := env.Detect(nil, "")
	if err != nil {
		t.Fatalf("Detect failed: %v", err)
	}

	for _, sh := range host.Shells {
		sh := sh
		t.Run(sh.Name, func(t *testing.T) {
			var cmd string
			switch sh.Family {
			case "powershell":
				cmd = "Write-Output '你好-RMCP'; [Console]::Error.WriteLine('err-line')"
			case "cmd":
				cmd = "echo 你好-RMCP & echo err-line 1>&2"
			default:
				cmd = "printf '你好-RMCP\\n'; printf 'err-line\\n' >&2"
			}

			res, err := ExecOneShot(context.Background(), ExecOptions{
				Shell:   sh,
				Command: cmd,
				Timeout: 10 * time.Second,
			})
			if err != nil {
				t.Fatalf("ExecOneShot(%s) failed: %v", sh.Name, err)
			}
			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d (stderr=%q)", res.ExitCode, res.Stderr)
			}
			if !strings.Contains(res.Stdout, "你好-RMCP") {
				t.Fatalf("expected UTF-8 stdout, got %q", res.Stdout)
			}
			if !strings.Contains(res.Stderr, "err-line") {
				t.Fatalf("expected stderr 'err-line', got %q", res.Stderr)
			}
		})
	}
}

func TestExecOneShotTimeoutAndTruncation(t *testing.T) {
	host, err := env.Detect(nil, "")
	if err != nil {
		t.Fatalf("Detect failed: %v", err)
	}
	sh, _ := host.FindShell("")

	// Timeout test
	var sleepCmd string
	switch sh.Family {
	case "powershell":
		sleepCmd = "Start-Sleep -Seconds 10"
	case "cmd":
		sleepCmd = "ping -n 10 127.0.0.1 >nul"
	default:
		sleepCmd = "sleep 10"
	}

	res, err := ExecOneShot(context.Background(), ExecOptions{
		Shell:   sh,
		Command: sleepCmd,
		Timeout: 800 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("ExecOneShot timeout test error: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected TimedOut=true, got %+v", res)
	}

	// Truncation test
	var bigCmd string
	switch sh.Family {
	case "powershell":
		bigCmd = "Write-Output ('A' * 2048)"
	case "cmd":
		bigCmd = "for /L %i in (1,1,100) do @echo 12345678901234567890"
	default:
		bigCmd = "head -c 2048 /dev/zero | tr '\\0' 'A'"
	}
	res2, err := ExecOneShot(context.Background(), ExecOptions{
		Shell:          sh,
		Command:        bigCmd,
		Timeout:        10 * time.Second,
		MaxOutputBytes: 128,
	})
	if err != nil {
		t.Fatalf("ExecOneShot truncation test error: %v", err)
	}
	if !res2.Truncated || len(res2.Stdout) > 128 {
		t.Fatalf("expected truncated output <= 128 bytes, got truncated=%v len=%d", res2.Truncated, len(res2.Stdout))
	}
}

func TestPersistentSessionsPreserveState(t *testing.T) {
	host, err := env.Detect(nil, "")
	if err != nil {
		t.Fatalf("Detect failed: %v", err)
	}

	mgr := NewSessionManager(4, 64*1024)
	defer mgr.CloseAll()

	for _, sh := range host.Shells {
		sh := sh
		t.Run(sh.Name, func(t *testing.T) {
			info, err := mgr.Start(context.Background(), sh, t.TempDir(), nil)
			if err != nil {
				t.Fatalf("Start(%s) failed: %v", sh.Name, err)
			}
			defer func() { _ = mgr.Close(info.SessionID) }()

			var setCmd, getCmd string
			switch sh.Family {
			case "powershell":
				setCmd = "$myTestVar = 'persisted-42'"
				getCmd = "Write-Output $myTestVar"
			case "cmd":
				setCmd = "set MY_TEST_VAR=persisted-42"
				getCmd = "echo %MY_TEST_VAR%"
			default:
				setCmd = "MY_TEST_VAR=persisted-42"
				getCmd = "echo \"$MY_TEST_VAR\""
			}

			r1, err := mgr.Exec(context.Background(), info.SessionID, setCmd, 10*time.Second)
			if err != nil || r1.ExitCode != 0 {
				t.Fatalf("step1 failed: res=%+v err=%v", r1, err)
			}

			r2, err := mgr.Exec(context.Background(), info.SessionID, getCmd, 10*time.Second)
			if err != nil || r2.ExitCode != 0 {
				t.Fatalf("step2 failed: res=%+v err=%v", r2, err)
			}
			if !strings.Contains(r2.Stdout, "persisted-42") {
				t.Fatalf("expected persisted state 'persisted-42', got stdout=%q stderr=%q", r2.Stdout, r2.Stderr)
			}
		})
	}
}
