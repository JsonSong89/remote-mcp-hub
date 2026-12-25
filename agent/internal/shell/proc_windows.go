//go:build windows

package shell

import (
	"os/exec"
	"strconv"
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW     = kernel32.NewProc("CreateJobObjectW")
	procSetInfoJobObject     = kernel32.NewProc("SetInformationJobObject")
	procAssignProcToJob      = kernel32.NewProc("AssignProcessToJobObject")
	procOpenProcess          = kernel32.NewProc("OpenProcess")
	procMultiByteToWideChar  = kernel32.NewProc("MultiByteToWideChar")
)

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x00002000
	processAllAccess                  = 0x001F0FFF
	cpACP                             = 0
)

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobObjectExtendedLimitInformationStruct struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// ProcessHandle manages process-tree cleanup on Windows via a Job Object,
// with taskkill /T /F fallback for older environments with nested-job restrictions.
type ProcessHandle struct {
	pid int
	job syscall.Handle
}

func prepareCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow: true,
	}
}

func attachProcessTree(cmd *exec.Cmd) *ProcessHandle {
	h := &ProcessHandle{}
	if cmd.Process == nil {
		return h
	}
	h.pid = cmd.Process.Pid

	job, _, _ := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return h
	}
	var info jobObjectExtendedLimitInformationStruct
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r, _, _ := procSetInfoJobObject.Call(
		job,
		uintptr(jobObjectExtendedLimitInformation),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r == 0 {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return h
	}

	procHandle, _, _ := procOpenProcess.Call(uintptr(processAllAccess), 0, uintptr(h.pid))
	if procHandle == 0 {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return h
	}
	defer syscall.CloseHandle(syscall.Handle(procHandle))

	assigned, _, _ := procAssignProcToJob.Call(job, procHandle)
	if assigned == 0 {
		_ = syscall.CloseHandle(syscall.Handle(job))
		return h
	}

	h.job = syscall.Handle(job)
	return h
}

// Kill terminates the process and its entire child tree.
func (h *ProcessHandle) Kill() {
	if h == nil {
		return
	}
	if h.job != 0 {
		// Closing a Job Object with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE kills all processes in it.
		_ = syscall.CloseHandle(h.job)
		h.job = 0
		return
	}
	if h.pid > 0 {
		killCmd := exec.Command("taskkill.exe", "/T", "/F", "/PID", strconv.Itoa(h.pid))
		killCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = killCmd.Run()
	}
}

// Release frees the Job Object handle after the process has already exited.
func (h *ProcessHandle) Release() {
	if h != nil && h.job != 0 {
		_ = syscall.CloseHandle(h.job)
		h.job = 0
	}
}

// DecodeHostOutput returns UTF-8 text. If raw bytes are not valid UTF-8 (for example,
// GBK/CP936 output from legacy Windows CLI utilities), it converts from Windows CP_ACP.
func DecodeHostOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	n, _, _ := procMultiByteToWideChar.Call(
		uintptr(cpACP),
		0,
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		0,
		0,
	)
	if n == 0 {
		return string(raw)
	}
	wbuf := make([]uint16, n)
	n2, _, _ := procMultiByteToWideChar.Call(
		uintptr(cpACP),
		0,
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		uintptr(unsafe.Pointer(&wbuf[0])),
		uintptr(len(wbuf)),
	)
	if n2 == 0 {
		return string(raw)
	}
	return string(utf16.Decode(wbuf[:n2]))
}
