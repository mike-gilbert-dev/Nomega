package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestEnsureLibraryCreatesEmptyLibrary(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Nomega")
	created, err := ensureLibrary(root)
	if err != nil || !created {
		t.Fatalf("ensureLibrary = %v, %v; want created", created, err)
	}
	lib := Scan(root)
	if !lib.Available || len(lib.Problems) != 0 || len(lib.Packs) != 0 {
		t.Fatalf("new library should scan cleanly and empty: available=%v problems=%v packs=%d", lib.Available, lib.Problems, len(lib.Packs))
	}
	if lib.Title != newLibraryTitle || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(lib.LibraryID) {
		t.Fatalf("title %q, id %q", lib.Title, lib.LibraryID)
	}

	// A second call leaves the existing library alone.
	before, _ := os.ReadFile(filepath.Join(root, "library.json"))
	created, err = ensureLibrary(root)
	after, _ := os.ReadFile(filepath.Join(root, "library.json"))
	if err != nil || created || string(before) != string(after) {
		t.Fatalf("existing library was changed: created=%v err=%v", created, err)
	}
}

func TestEnsureLibraryKeepsExistingFolder(t *testing.T) {
	// The Store may already have made the folder (pack list cache, downloads).
	root := filepath.Join(t.TempDir(), "Nomega")
	os.MkdirAll(filepath.Join(root, "incoming"), 0o755)
	if created, err := ensureLibrary(root); err != nil || !created {
		t.Fatalf("ensureLibrary = %v, %v; want created", created, err)
	}
	if _, err := os.Stat(filepath.Join(root, "incoming")); err != nil {
		t.Fatal("existing contents were removed")
	}
}

func TestEnsureLibraryNeedsParentFolder(t *testing.T) {
	// Like an unplugged drive: never create the folders above the library.
	missing := filepath.Join(t.TempDir(), "unplugged-drive")
	if _, err := ensureLibrary(filepath.Join(missing, "Nomega")); err == nil {
		t.Fatal("expected an error when the parent folder is missing")
	}
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("the missing parent folder was created")
	}
}
