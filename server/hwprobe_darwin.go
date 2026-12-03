package main

import (
	"os/exec"
	"strconv"
	"strings"
)

// totalRAM returns the computer's physical memory in bytes.
func totalRAM() (uint64, error) {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.memsize").Output()
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
}
