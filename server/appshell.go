package main

import (
	"path/filepath"
	"strings"
	"sync"
)

// appShell connects the running launcher to the platform's app shell. On
// macOS, when the launcher runs as Nomega.app, that's the Dock icon and the
// app menu (appshell_darwin.go). On other platforms nothing uses it.
type appShell struct {
	mu   sync.Mutex
	open func() // opens the library in the browser
	quit func() // asks the launcher to stop
	root string // the library folder
}

// setActions is called by serve once the servers are listening.
func (a *appShell) setActions(open, quit func(), root string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.open, a.quit, a.root = open, quit, root
}

// openLibrary opens the library in the browser, if the launcher is ready.
func (a *appShell) openLibrary() {
	a.mu.Lock()
	open := a.open
	a.mu.Unlock()
	if open != nil {
		open()
	}
}

// requestQuit asks the launcher to stop. It reports false if the launcher
// isn't ready yet, in which case the caller should simply exit.
func (a *appShell) requestQuit() bool {
	a.mu.Lock()
	quit := a.quit
	a.mu.Unlock()
	if quit == nil {
		return false
	}
	quit()
	return true
}

func (a *appShell) libraryRoot() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.root
}

// appBundlePath returns the .app folder when exe is a Mac app bundle's
// executable (…/Nomega.app/Contents/MacOS/nomega), else "".
func appBundlePath(exe string) string {
	macos := filepath.Dir(exe)
	contents := filepath.Dir(macos)
	app := filepath.Dir(contents)
	if filepath.Base(macos) == "MacOS" && filepath.Base(contents) == "Contents" &&
		strings.HasSuffix(strings.ToLower(filepath.Base(app)), ".app") {
		return app
	}
	return ""
}

// launcherDir is the folder the launcher counts as "next to it": normally
// the executable's own folder, but for Nomega.app the folder holding the app.
func launcherDir(exe string) string {
	if app := appBundlePath(exe); app != "" {
		return filepath.Dir(app)
	}
	return filepath.Dir(exe)
}
