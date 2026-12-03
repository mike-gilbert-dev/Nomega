package main

import (
	"os/exec"
	"syscall"
)

// prepareChild asks the kernel to kill llama-server if the launcher exits.
func prepareChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

func tieChildToUs(cmd *exec.Cmd) error { return nil }
