package main

import (
	"errors"
	"runtime"
	"syscall"
)

var procSetThreadExecutionState = syscall.NewLazyDLL("kernel32.dll").NewProc("SetThreadExecutionState")

// keepAwake stops Windows going to sleep while packs download (the screen
// may still turn off). The request belongs to one OS thread, so it is made
// from a dedicated, locked goroutine and cleared when release is called.
func keepAwake() (release func()) {
	const esContinuous, esSystemRequired = 0x80000000, 0x00000001
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		procSetThreadExecutionState.Call(uintptr(esContinuous | esSystemRequired))
		<-done
		procSetThreadExecutionState.Call(uintptr(esContinuous))
	}()
	return func() { close(done) }
}

// isDiskFull recognises Windows' own "disk full" errors.
func isDiskFull(err error) bool {
	return errors.Is(err, syscall.Errno(112)) || errors.Is(err, syscall.Errno(39)) // ERROR_DISK_FULL, ERROR_HANDLE_DISK_FULL
}
