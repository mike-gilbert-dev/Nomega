package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// newLibraryTitle is the title of a library the app creates itself.
const newLibraryTitle = "Nomega Library"

// ensureLibrary creates an empty library (the Nomega folder and its
// library.json) at root if there's no library.json yet. A fresh download of
// the app has no library: it's made when the first pack is installed from the
// Store.
//
// It only creates the Nomega folder itself, never the folders above it, so
// if the drive the library should be on isn't there, it fails instead of
// writing somewhere else. created reports whether a new library was made.
func ensureLibrary(root string) (created bool, err error) {
	path := filepath.Join(root, "library.json")
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	parent := filepath.Dir(root)
	if st, err := os.Stat(parent); err != nil || !st.IsDir() {
		return false, fmt.Errorf("the folder %s isn't there, so there's nowhere to create the library. If it's on an external drive, check that the drive is connected", parent)
	}
	if err := os.Mkdir(root, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return false, err
	}

	doc, err := json.MarshalIndent(LibraryManifest{
		SchemaVersion: SupportedSchema,
		LibraryID:     newLibraryID(),
		Title:         newLibraryTitle,
		Packs:         []string{},
	}, "", "  ")
	if err != nil {
		return false, err
	}
	// O_EXCL: if another request created it a moment ago, keep that one.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := f.Write(append(doc, '\n')); err != nil {
		f.Close()
		os.Remove(path)
		return false, err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return false, err
	}
	return true, nil
}

// newLibraryID returns a random (version 4) UUID.
func newLibraryID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand doesn't fail on supported platforms
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
