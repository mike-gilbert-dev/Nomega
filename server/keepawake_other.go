//go:build !windows && !darwin

package main

// keepAwake does nothing on Linux: desktops differ, and most don't suspend
// while a program is busy on the network.
func keepAwake() (release func()) { return func() {} }

func isDiskFull(error) bool { return false } // ENOSPC is checked directly
