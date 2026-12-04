package main

import (
	"os"
	"os/exec"
	"strconv"
)

// keepAwake stops the Mac sleeping while packs download, using the built-in
// caffeinate tool tied to this process (it exits if the launcher does).
func keepAwake() (release func()) {
	cmd := exec.Command("caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if cmd.Start() != nil {
		return func() {}
	}
	return func() {
		cmd.Process.Kill()
		cmd.Wait()
	}
}

func isDiskFull(error) bool { return false } // ENOSPC is checked directly
