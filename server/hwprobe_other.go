//go:build !windows && !linux && !darwin

package main

import "errors"

func totalRAM() (uint64, error) {
	return 0, errors.New("not supported on this system")
}
