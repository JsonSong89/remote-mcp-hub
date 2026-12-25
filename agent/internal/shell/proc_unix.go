//go:build !windows

package shell

import (
	"os/exec"
	"syscall"
)

// ProcessHandle manages Unix process-group termination.
type ProcessHandle struct {
	pid int
}

func prepareCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

func attachProcessTree(cmd *exec.Cmd) *ProcessHandle {
	if cmd.Process == nil {
		return &ProcessHandle{}
	}
	return &ProcessHandle{pid: cmd.Process.Pid}
}

// Kill sends SIGKILL to the entire process group.
func (h *ProcessHandle) Kill() {
	if h == nil || h.pid <= 0 {
		return
	}
	_ = syscall.Kill(-h.pid, syscall.SIGKILL)
}

// Release is a no-op on Unix.
func (h *ProcessHandle) Release() {}

// DecodeHostOutput returns raw output as UTF-8 string on Unix systems.
func DecodeHostOutput(raw []byte) string {
	return string(raw)
}
