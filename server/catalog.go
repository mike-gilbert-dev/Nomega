package main

// The pack catalogue: the list of official packs the app can install, with an
// install recipe for each one (see docs/design/Pack Store.md in the vault).
//
// We don't host the large files. Each entry carries the exact pack.json that
// gets installed plus where to download every file from (Kiwix, Hugging Face,
// GitHub releases...). The catalogue itself is small and lives in the repo as
// catalog/catalog.json, signed with the release key (catalog.json.sig), so
// the app only trusts a catalogue the maintainer published.
//
// Recipes are data, not code: the only steps are "download this file" and
// "download this zip and take these files out of it". Every file is checked
// against the size and SHA-256 in the manifest, so the manifest stays the
// single source of truth for what ends up on the drive.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"
)

// SupportedCatalogVersion is the catalogVersion this build reads.
const SupportedCatalogVersion = 1

// codeFormats are pack formats whose files the app runs as programs. A
// catalogue entry in one of these formats must say so (runsCode), so the
// store can show the trust note before installing.
var codeFormats = map[string]bool{
	FormatLLMRuntime: true,
}

type Catalog struct {
	CatalogVersion int            `json:"catalogVersion"`
	Updated        string         `json:"updated"`
	Packs          []CatalogEntry `json:"packs"`
}

type CatalogEntry struct {
	PackID    string            `json:"packId"`
	Official  bool              `json:"official"`
	RunsCode  bool              `json:"runsCode"`
	Requires  []string          `json:"requires"`
	SizeBytes int64             `json:"sizeBytes"` // total download size
	Manifest  PackManifest      `json:"manifest"`
	Downloads []CatalogDownload `json:"downloads"`
}

// CatalogDownload is one step of a recipe. Either a plain file (Path set: the
// manifest file it becomes) or a zip archive (Archive "zip"): the files the
// manifest lists under ExtractTo are taken out of the zip by file name, and
// each must match its manifest size and SHA-256.
type CatalogDownload struct {
	Path string   `json:"path,omitempty"`
	URLs []string `json:"urls"`

	Archive   string `json:"archive,omitempty"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	ExtractTo string `json:"extractTo,omitempty"`
}

// FindEntry returns the catalogue entry for a pack, or nil.
func (c *Catalog) FindEntry(id string) *CatalogEntry {
	for i := range c.Packs {
		if c.Packs[i].PackID == id {
			return &c.Packs[i]
		}
	}
	return nil
}

// verifyCatalog checks the signature over the exact catalogue bytes, then
// parses and validates the catalogue.
func verifyCatalog(data, sigText []byte) (*Catalog, error) {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigText)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("the pack list's signature is malformed")
	}
	if !ed25519.Verify(releasePublicKey, data, sig) {
		return nil, errors.New("the pack list's signature doesn't match; it was not published by the Offline Library maintainer")
	}
	return parseCatalog(data)
}

// parseCatalog validates a catalogue without checking its signature. Used by
// verifyCatalog and by the test that guards the committed catalog.json.
func parseCatalog(data []byte) (*Catalog, error) {
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("the pack list can't be read: %w", err)
	}
	if c.CatalogVersion != SupportedCatalogVersion {
		return nil, fmt.Errorf("the pack list uses version %d, but this app reads version %d; a newer version of the app may be needed", c.CatalogVersion, SupportedCatalogVersion)
	}
	if problems := validateCatalog(&c); len(problems) > 0 {
		return nil, fmt.Errorf("the pack list has problems:\n- %s", strings.Join(problems, "\n- "))
	}
	return &c, nil
}

// validateCatalog returns every problem found, prefixed with the pack it
// belongs to, so a broken catalogue can be fixed in one pass.
func validateCatalog(c *Catalog) []string {
	var problems []string
	if len(c.Packs) == 0 {
		problems = append(problems, "the pack list has no packs")
	}
	ids := map[string]bool{}
	for _, e := range c.Packs {
		if ids[e.PackID] {
			problems = append(problems, fmt.Sprintf("%s: listed more than once", e.PackID))
		}
		ids[e.PackID] = true
	}
	for i := range c.Packs {
		e := &c.Packs[i]
		for _, p := range validateCatalogEntry(e, ids) {
			problems = append(problems, fmt.Sprintf("%s: %s", e.PackID, p))
		}
	}
	return problems
}

func validateCatalogEntry(e *CatalogEntry, ids map[string]bool) []string {
	var problems []string
	m := &e.Manifest

	if e.PackID != m.PackID {
		problems = append(problems, fmt.Sprintf("packId doesn't match the manifest's packId %q", m.PackID))
	}
	problems = append(problems, validateManifestForInstall(m)...)
	if codeFormats[m.Format] && !e.RunsCode {
		problems = append(problems, fmt.Sprintf("%q packs run code, so runsCode must be true", m.Format))
	}
	for _, r := range e.Requires {
		switch {
		case r == e.PackID:
			problems = append(problems, "requires itself")
		case !ids[r]:
			problems = append(problems, fmt.Sprintf("requires %q, which isn't in the pack list", r))
		}
	}

	// Every manifest file must come from exactly one download step.
	sizes := map[string]int64{}
	for _, f := range m.Files {
		sizes[f.Path] = f.SizeBytes
	}
	covered := map[string]int{}
	var total int64
	if len(e.Downloads) == 0 {
		problems = append(problems, "downloads must list at least one download")
	}
	for i, d := range e.Downloads {
		where := fmt.Sprintf("downloads[%d]", i)
		problems = append(problems, validateURLs(where, d.URLs)...)
		switch {
		case d.Archive == "" && d.Path != "":
			if d.SHA256 != "" || d.SizeBytes != 0 || d.ExtractTo != "" {
				problems = append(problems, where+": a plain file takes its size and sha256 from the manifest; remove sizeBytes, sha256 and extractTo")
			}
			size, ok := sizes[d.Path]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s: %s is not listed in the manifest's files", where, d.Path))
				continue
			}
			covered[d.Path]++
			total += size
		case d.Archive == "zip":
			if d.Path != "" {
				problems = append(problems, where+": an archive uses extractTo, not path")
			}
			if !sha256Hex.MatchString(d.SHA256) {
				problems = append(problems, where+": an archive needs its sha256 (64 lowercase hex characters)")
			}
			if d.SizeBytes <= 0 {
				problems = append(problems, where+": an archive needs its sizeBytes")
			}
			if !strings.HasSuffix(d.ExtractTo, "/") {
				problems = append(problems, where+`: extractTo must be a folder ending in "/"`)
				continue
			}
			if _, err := SafeJoin(catalogCheckBase, strings.TrimSuffix(d.ExtractTo, "/")); err != nil {
				problems = append(problems, fmt.Sprintf("%s: extractTo %q is not allowed: %v", where, d.ExtractTo, err))
				continue
			}
			n := 0
			for p := range sizes {
				if strings.HasPrefix(p, d.ExtractTo) {
					covered[p]++
					n++
				}
			}
			if n == 0 {
				problems = append(problems, fmt.Sprintf("%s: no manifest files are under %s", where, d.ExtractTo))
			}
			total += d.SizeBytes
		case d.Archive != "":
			problems = append(problems, fmt.Sprintf("%s: archive type %q isn't supported (only \"zip\")", where, d.Archive))
		default:
			problems = append(problems, where+": needs either path (a plain file) or archive")
		}
	}
	var missing, twice []string
	for p := range sizes {
		switch covered[p] {
		case 0:
			missing = append(missing, p)
		case 1:
		default:
			twice = append(twice, p)
		}
	}
	sort.Strings(missing)
	sort.Strings(twice)
	for _, p := range missing {
		problems = append(problems, fmt.Sprintf("no download provides %s", p))
	}
	for _, p := range twice {
		problems = append(problems, fmt.Sprintf("more than one download provides %s", p))
	}
	if e.SizeBytes != total {
		problems = append(problems, fmt.Sprintf("sizeBytes is %d but the downloads add up to %d", e.SizeBytes, total))
	}
	return problems
}

// catalogCheckBase is a stand-in pack folder for checking manifest paths
// before anything exists on disk; SafeJoin's lexical checks are what matter.
const catalogCheckBase = "/catalog-pack"

// validateManifestForInstall checks a manifest before it is installed: the
// same rules a library scan applies, except for the files on disk, plus a
// SHA-256 for every file (optional for hand-made packs, required here).
func validateManifestForInstall(m *PackManifest) []string {
	var problems []string
	if m.SchemaVersion != SupportedSchema {
		problems = append(problems, fmt.Sprintf("manifest uses schema version %d, but this app reads version %d", m.SchemaVersion, SupportedSchema))
	}
	if !packIDPattern.MatchString(m.PackID) {
		problems = append(problems, "packId must be 1–64 lowercase letters, digits, '.', '_' or '-'")
	}
	if strings.TrimSpace(m.Title) == "" {
		problems = append(problems, "title is required")
	}
	if m.Format == "" {
		problems = append(problems, "format is required")
	} else if !supportedFormats[m.Format] {
		problems = append(problems, fmt.Sprintf("format %q isn't one this app can open", m.Format))
	}
	if strings.TrimSpace(m.Version) == "" {
		problems = append(problems, "version is required (the store compares it to spot updates)")
	}
	if len(m.Files) == 0 {
		problems = append(problems, "files must list at least one file")
	}
	declared := map[string]bool{}
	for _, f := range m.Files {
		if declared[f.Path] {
			problems = append(problems, fmt.Sprintf("file %s is listed twice", f.Path))
		}
		declared[f.Path] = true
		if _, err := SafeJoin(catalogCheckBase, f.Path); err != nil {
			problems = append(problems, fmt.Sprintf("file path %q is not allowed: %v", f.Path, err))
		}
		if f.Path == "pack.json" {
			problems = append(problems, "pack.json can't be listed as a content file")
		}
		if f.SizeBytes <= 0 {
			problems = append(problems, fmt.Sprintf("file %s needs a sizeBytes value", f.Path))
		}
		if !sha256Hex.MatchString(f.SHA256) {
			problems = append(problems, fmt.Sprintf("file %s needs its sha256 (64 lowercase hex characters)", f.Path))
		}
	}
	if m.Entrypoint == "" {
		problems = append(problems, "entrypoint is required")
	} else if !declared[m.Entrypoint] {
		problems = append(problems, fmt.Sprintf("entrypoint %q is not listed in files", m.Entrypoint))
	}
	for _, p := range validateFormat(m) {
		problems = append(problems, strings.TrimSuffix(p, "."))
	}
	return problems
}

func validateURLs(where string, urls []string) []string {
	if len(urls) == 0 {
		return []string{where + ": needs at least one URL"}
	}
	var problems []string
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			problems = append(problems, fmt.Sprintf("%s: %q must be a plain https:// address", where, raw))
			continue
		}
		if path.Base(u.Path) == "" || strings.HasSuffix(u.Path, "/") {
			problems = append(problems, fmt.Sprintf("%s: %q points at a folder, not a file", where, raw))
		}
	}
	return problems
}
