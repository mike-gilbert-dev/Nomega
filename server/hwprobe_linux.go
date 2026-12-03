package main

import "os"

// totalRAM returns the computer's physical memory in bytes.
func totalRAM() (uint64, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	return parseMeminfo(string(data))
}
