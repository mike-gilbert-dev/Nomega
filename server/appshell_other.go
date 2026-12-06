//go:build !darwin

package main

import (
	"errors"
	"os"
)

// runApp runs the launcher. Only macOS has an app shell (the Dock).
func runApp(serve func(*appShell) int) {
	os.Exit(serve(&appShell{}))
}

// restartApp is only used for Nomega.app, which only runs on macOS.
func restartApp(string, []string) error { return errors.New("app bundles only run on macOS") }

// originalAppPath only does something on macOS (App Translocation).
func originalAppPath(exe string) string { return exe }
