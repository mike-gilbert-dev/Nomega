//go:build !windows && !linux

package main

import "os/exec"

// macOS has no simple equivalent of Linux's parent-death signal; the
// launcher stops llama-server on every normal exit (main's shutdown).
func prepareChild(cmd *exec.Cmd) {}

func tieChildToUs(cmd *exec.Cmd) error { return nil }
