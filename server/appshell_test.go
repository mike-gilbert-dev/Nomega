package main

import (
	"path/filepath"
	"testing"
)

func TestLauncherDir(t *testing.T) {
	root := filepath.Join(string(filepath.Separator)+"Volumes", "NOMEGA")
	cases := []struct {
		name, exe, wantDir, wantApp string
	}{
		{"bare launcher", filepath.Join(root, "nomega-mac-intel"), root, ""},
		{"app bundle", filepath.Join(root, "Nomega.app", "Contents", "MacOS", "nomega"), root, filepath.Join(root, "Nomega.app")},
		{"app bundle, any case", filepath.Join(root, "Nomega.APP", "Contents", "MacOS", "nomega"), root, filepath.Join(root, "Nomega.APP")},
		{"MacOS folder outside an app", filepath.Join(root, "Stuff", "Contents", "MacOS", "nomega"), filepath.Join(root, "Stuff", "Contents", "MacOS"), ""},
		{"windows launcher", filepath.Join(root, "nomega-windows.exe"), root, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := launcherDir(c.exe); got != c.wantDir {
				t.Errorf("launcherDir = %q, want %q", got, c.wantDir)
			}
			if got := appBundlePath(c.exe); got != c.wantApp {
				t.Errorf("appBundlePath = %q, want %q", got, c.wantApp)
			}
		})
	}
}

func TestAppShellBeforeReady(t *testing.T) {
	var sh appShell
	sh.openLibrary() // must not panic before the server is up
	if sh.requestQuit() {
		t.Fatal("requestQuit should report false before the server is up")
	}
	quit, opened := false, false
	sh.setActions(func() { opened = true }, func() { quit = true }, "/lib")
	sh.openLibrary()
	if !sh.requestQuit() || !quit || !opened || sh.libraryRoot() != "/lib" {
		t.Fatalf("actions not wired: quit=%v opened=%v root=%q", quit, opened, sh.libraryRoot())
	}
}
