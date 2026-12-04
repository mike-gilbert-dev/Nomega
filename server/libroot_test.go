package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Drives set up before the rename have an OfflineLibrary folder; new ones
// have Nomega. Both must be found, preferring Nomega.
func TestResolveLibraryRootFindsOldAndNewFolders(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	mk := func(name string) {
		os.MkdirAll(filepath.Join(dir, name), 0o755)
		os.WriteFile(filepath.Join(dir, name, "library.json"), []byte(`{}`), 0o644)
	}
	same := func(a, b string) bool {
		ra, _ := filepath.EvalSymlinks(a)
		rb, _ := filepath.EvalSymlinks(b)
		return ra == rb
	}

	mk("OfflineLibrary")
	if got, err := resolveLibraryRoot(""); err != nil || !same(got, filepath.Join(dir, "OfflineLibrary")) {
		t.Fatalf("old folder: got %q, %v", got, err)
	}
	mk("Nomega")
	if got, err := resolveLibraryRoot(""); err != nil || !same(got, filepath.Join(dir, "Nomega")) {
		t.Fatalf("Nomega should win: got %q, %v", got, err)
	}
}
