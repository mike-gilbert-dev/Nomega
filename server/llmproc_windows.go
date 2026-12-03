package main

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

// On Windows the runtime is put in a job object that kills everything in it
// when its last handle closes. This process holds that handle until it exits,
// so llama-server ends with the launcher even if the launcher crashes or is
// ended from Task Manager.

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
)

const (
	jobInfoClassExtendedLimit    = 9
	jobObjectLimitKillOnJobClose = 0x2000
	processSetQuota              = 0x0100
	processTerminate             = 0x0001
)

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

type ioCounters struct {
	ReadOperationCount, WriteOperationCount, OtherOperationCount uint64
	ReadTransferCount, WriteTransferCount, OtherTransferCount    uint64
}

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	jobOnce   sync.Once
	jobHandle syscall.Handle
	jobErr    error
)

// childJob creates the kill-on-close job once. Its handle is never closed.
func childJob() (syscall.Handle, error) {
	jobOnce.Do(func() {
		h, _, err := procCreateJobObjectW.Call(0, 0)
		if h == 0 {
			jobErr = fmt.Errorf("CreateJobObject: %v", err)
			return
		}
		info := jobObjectExtendedLimitInformation{}
		info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
		if ok, _, err := procSetInformationJobObject.Call(h, jobInfoClassExtendedLimit,
			uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); ok == 0 {
			syscall.CloseHandle(syscall.Handle(h))
			jobErr = fmt.Errorf("SetInformationJobObject: %v", err)
			return
		}
		jobHandle = syscall.Handle(h)
	})
	return jobHandle, jobErr
}

func prepareChild(cmd *exec.Cmd) {}

// tieChildToUs puts the started process in the job.
func tieChildToUs(cmd *exec.Cmd) error {
	job, err := childJob()
	if err != nil {
		return err
	}
	ph, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(cmd.Process.Pid))
	if err != nil {
		return fmt.Errorf("OpenProcess: %v", err)
	}
	defer syscall.CloseHandle(ph)
	if ok, _, err := procAssignProcessToJobObject.Call(uintptr(job), uintptr(ph)); ok == 0 {
		return fmt.Errorf("AssignProcessToJobObject: %v", err)
	}
	return nil
}
