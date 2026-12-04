// Command catalogbuild writes catalog/catalog.json, the list of official
// packs the app can install.
//
//	catalogbuild -library "F:\Offline Library\OfflineLibrary" -recipes ../catalog/recipes.json -out ../catalog/catalog.json
//
// recipes.json is the hand-edited part: which packs are in the store, where
// each file downloads from, and what each pack requires. Everything else
// (titles, versions, file sizes, SHA-256 checksums) is copied from the
// pack.json of a finished, checked copy of the pack in a real library, so
// the catalogue always describes a pack that is known to work.
//
// The output is validated again by `go test -run TestCommittedCatalog` and
// signed with cmd/releasesign; scripts/make-catalog.ps1 runs all three.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Formats whose files the app runs as programs (see codeFormats in the server).
var codeFormats = map[string]bool{"llm-runtime": true}

type recipes struct {
	Note  string   `json:"note,omitempty"`
	Packs []recipe `json:"packs"`
}

type recipe struct {
	PackID    string            `json:"packId"`
	Note      string            `json:"note,omitempty"`
	Requires  []string          `json:"requires"`
	Downloads []json.RawMessage `json:"downloads"`
}

// download mirrors the server's CatalogDownload, for size totals.
type download struct {
	Path      string `json:"path"`
	Archive   string `json:"archive"`
	SizeBytes int64  `json:"sizeBytes"`
}

// manifestInfo is the part of pack.json this command reads; the manifest
// itself is copied into the catalogue unchanged.
type manifestInfo struct {
	PackID string `json:"packId"`
	Format string `json:"format"`
	Files  []struct {
		Path      string `json:"path"`
		SizeBytes int64  `json:"sizeBytes"`
		SHA256    string `json:"sha256"`
	} `json:"files"`
}

type entry struct {
	PackID    string            `json:"packId"`
	Official  bool              `json:"official"`
	RunsCode  bool              `json:"runsCode"`
	Requires  []string          `json:"requires"`
	SizeBytes int64             `json:"sizeBytes"`
	Manifest  json.RawMessage   `json:"manifest"`
	Downloads []json.RawMessage `json:"downloads"`
}

type catalog struct {
	CatalogVersion int     `json:"catalogVersion"`
	Updated        string  `json:"updated"`
	Packs          []entry `json:"packs"`
}

func main() {
	library := flag.String("library", "", "OfflineLibrary folder that holds checked copies of the packs")
	recipesPath := flag.String("recipes", "../catalog/recipes.json", "recipes file")
	out := flag.String("out", "../catalog/catalog.json", "catalogue to write")
	flag.Parse()
	if *library == "" {
		fmt.Fprintln(os.Stderr, "catalogbuild: -library is required")
		os.Exit(2)
	}
	if err := run(*library, *recipesPath, *out); err != nil {
		fmt.Fprintln(os.Stderr, "catalogbuild:", err)
		os.Exit(1)
	}
}

func run(library, recipesPath, out string) error {
	var rs recipes
	if err := readJSON(recipesPath, &rs, true); err != nil {
		return err
	}
	manifests, err := libraryManifests(library)
	if err != nil {
		return err
	}

	cat := catalog{CatalogVersion: 1, Updated: time.Now().Format("2006-01-02")}
	for _, r := range rs.Packs {
		raw, ok := manifests[r.PackID]
		if !ok {
			return fmt.Errorf("%s is in %s but not in the library at %s", r.PackID, recipesPath, library)
		}
		var info manifestInfo
		if err := json.Unmarshal(raw, &info); err != nil {
			return fmt.Errorf("%s: pack.json: %w", r.PackID, err)
		}
		for _, f := range info.Files {
			if f.SHA256 == "" {
				return fmt.Errorf("%s: %s has no sha256 in pack.json; store packs need one for every file", r.PackID, f.Path)
			}
		}
		sizes := map[string]int64{}
		for _, f := range info.Files {
			sizes[f.Path] = f.SizeBytes
		}
		var total int64
		for i, d := range r.Downloads {
			var dl download
			if err := json.Unmarshal(d, &dl); err != nil {
				return fmt.Errorf("%s: downloads[%d]: %w", r.PackID, i, err)
			}
			if dl.Archive != "" {
				total += dl.SizeBytes
			} else {
				total += sizes[dl.Path] // a wrong path is reported by the validation test
			}
		}
		requires := r.Requires
		if requires == nil {
			requires = []string{}
		}
		cat.Packs = append(cat.Packs, entry{
			PackID:    r.PackID,
			Official:  true,
			RunsCode:  codeFormats[info.Format],
			Requires:  requires,
			SizeBytes: total,
			Manifest:  raw,
			Downloads: r.Downloads,
		})
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cat); err != nil {
		return err
	}
	tmp := out + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, out); err != nil {
		return err
	}
	fmt.Printf("wrote %s (%d packs)\n", out, len(cat.Packs))
	return nil
}

// libraryManifests maps packId to the raw pack.json of every pack listed in
// the library's library.json.
func libraryManifests(library string) (map[string]json.RawMessage, error) {
	var lib struct {
		Packs []string `json:"packs"`
	}
	if err := readJSON(filepath.Join(library, "library.json"), &lib, false); err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, rel := range lib.Packs {
		data, err := os.ReadFile(filepath.Join(library, filepath.FromSlash(rel)))
		if errors.Is(err, os.ErrNotExist) {
			continue // the library scan reports these; they just can't be catalogued
		}
		if err != nil {
			return nil, err
		}
		data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
		var info manifestInfo
		if json.Unmarshal(data, &info) != nil || info.PackID == "" {
			continue
		}
		// Re-encode compactly so the catalogue's own indentation applies.
		var compact bytes.Buffer
		if err := json.Compact(&compact, data); err != nil {
			return nil, fmt.Errorf("%s: %w", rel, err)
		}
		out[info.PackID] = json.RawMessage(compact.Bytes())
	}
	return out, nil
}

// readJSON decodes a file; strict rejects unknown fields (catches typos in
// the hand-edited recipes file).
func readJSON(path string, v any, strict bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	dec := json.NewDecoder(bytes.NewReader(data))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %s", path, strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}
