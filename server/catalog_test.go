package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const hashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// sampleCatalog has one plain-file pack and one runtime pack installed from a zip.
func sampleCatalog() *Catalog {
	return &Catalog{
		CatalogVersion: 1,
		Updated:        "2026-12-04",
		Packs: []CatalogEntry{
			{
				PackID:    "wikimed-en",
				Official:  true,
				SizeBytes: 1000,
				Manifest: PackManifest{
					SchemaVersion: 1, PackID: "wikimed-en", Title: "WikiMed", Format: "zim", Version: "2026-10",
					Entrypoint: "content/wikimed.zim",
					Files:      []FileEntry{{Path: "content/wikimed.zim", SizeBytes: 1000, SHA256: hashA}},
				},
				Downloads: []CatalogDownload{{Path: "content/wikimed.zim", URLs: []string{"https://download.kiwix.org/zim/wikipedia/wikimed.zim"}}},
			},
			{
				PackID:    "llm-runtime",
				Official:  true,
				RunsCode:  true,
				SizeBytes: 500,
				Manifest: PackManifest{
					SchemaVersion: 1, PackID: "llm-runtime", Title: "Runtime", Format: FormatLLMRuntime, Version: "b1",
					Entrypoint: "content/windows-x64/llama-server.exe",
					Files: []FileEntry{
						{Path: "content/windows-x64/llama-server.exe", SizeBytes: 300, SHA256: hashA},
						{Path: "content/windows-x64/ggml.dll", SizeBytes: 100, SHA256: hashB},
					},
					Viewer: json.RawMessage(`{"platforms":{"windows-x64":"content/windows-x64/llama-server.exe"}}`),
				},
				Downloads: []CatalogDownload{{
					Archive: "zip", URLs: []string{"https://github.com/ggml-org/llama.cpp/releases/download/b1/win.zip"},
					SizeBytes: 500, SHA256: hashB, ExtractTo: "content/windows-x64/",
				}},
			},
		},
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSampleCatalogIsValid(t *testing.T) {
	if p := validateCatalog(sampleCatalog()); len(p) > 0 {
		t.Fatalf("unexpected problems: %v", p)
	}
}

func TestCatalogProblems(t *testing.T) {
	cases := []struct {
		name   string
		change func(c *Catalog)
		want   string
	}{
		{"duplicate pack", func(c *Catalog) { c.Packs = append(c.Packs, c.Packs[0]) }, "listed more than once"},
		{"id mismatch", func(c *Catalog) { c.Packs[0].PackID = "other" }, "doesn't match the manifest"},
		{"missing hash", func(c *Catalog) { c.Packs[0].Manifest.Files[0].SHA256 = "" }, "needs its sha256"},
		{"unsafe path", func(c *Catalog) {
			c.Packs[0].Manifest.Files[0].Path = "../evil.zim"
			c.Packs[0].Manifest.Entrypoint = "../evil.zim"
			c.Packs[0].Downloads[0].Path = "../evil.zim"
		}, "is not allowed"},
		{"http url", func(c *Catalog) { c.Packs[0].Downloads[0].URLs = []string{"http://example.com/a.zim"} }, "plain https://"},
		{"no url", func(c *Catalog) { c.Packs[0].Downloads[0].URLs = nil }, "at least one URL"},
		{"uncovered file", func(c *Catalog) { c.Packs[0].Downloads[0].Path = "content/other.zim" }, "no download provides content/wikimed.zim"},
		{"covered twice", func(c *Catalog) { c.Packs[0].Downloads = append(c.Packs[0].Downloads, c.Packs[0].Downloads[0]) }, "more than one download"},
		{"wrong total", func(c *Catalog) { c.Packs[0].SizeBytes = 1 }, "add up to 1000"},
		{"runtime must say runsCode", func(c *Catalog) { c.Packs[1].RunsCode = false }, "runsCode must be true"},
		{"unknown requirement", func(c *Catalog) { c.Packs[0].Requires = []string{"nope"} }, `requires "nope"`},
		{"self requirement", func(c *Catalog) { c.Packs[0].Requires = []string{"wikimed-en"} }, "requires itself"},
		{"archive without hash", func(c *Catalog) { c.Packs[1].Downloads[0].SHA256 = "" }, "archive needs its sha256"},
		{"archive folder", func(c *Catalog) { c.Packs[1].Downloads[0].ExtractTo = "content/windows-x64" }, `ending in "/"`},
		{"archive type", func(c *Catalog) { c.Packs[1].Downloads[0].Archive = "tar" }, "isn't supported"},
		{"unsupported format", func(c *Catalog) { c.Packs[0].Manifest.Format = "epub" }, "isn't one this app can open"},
		{"no version", func(c *Catalog) { c.Packs[0].Manifest.Version = "" }, "version is required"},
		{"pack.json as content", func(c *Catalog) {
			c.Packs[0].Manifest.Files[0].Path = "pack.json"
			c.Packs[0].Manifest.Entrypoint = "pack.json"
			c.Packs[0].Downloads[0].Path = "pack.json"
		}, "can't be listed as a content file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := sampleCatalog()
			tc.change(c)
			problems := strings.Join(validateCatalog(c), "\n")
			if !strings.Contains(problems, tc.want) {
				t.Fatalf("want a problem containing %q, got:\n%s", tc.want, problems)
			}
		})
	}
}

func TestCatalogVersion(t *testing.T) {
	c := sampleCatalog()
	for _, v := range []int{1, 2} {
		c.CatalogVersion = v
		if _, err := parseCatalog(mustJSON(t, c)); err != nil {
			t.Fatalf("version %d should be read: %v", v, err)
		}
	}
	c.CatalogVersion = 3
	if _, err := parseCatalog(mustJSON(t, c)); err == nil || !strings.Contains(err.Error(), "version 3") {
		t.Fatalf("want a version error, got %v", err)
	}
}

func TestVerifyCatalogSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	saved := releasePublicKey
	releasePublicKey = pub
	t.Cleanup(func() { releasePublicKey = saved })

	data := mustJSON(t, sampleCatalog())
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, data)) + "\n")

	c, err := verifyCatalog(data, sig)
	if err != nil {
		t.Fatalf("valid catalogue rejected: %v", err)
	}
	if c.FindEntry("llm-runtime") == nil || c.FindEntry("missing") != nil {
		t.Fatal("FindEntry returned the wrong result")
	}

	tampered := []byte(strings.Replace(string(data), "2026-10", "2026-11", 1))
	if _, err := verifyCatalog(tampered, sig); err == nil || !strings.Contains(err.Error(), "doesn't match") {
		t.Fatalf("tampered catalogue accepted: %v", err)
	}
	if _, err := verifyCatalog(data, []byte("not base64!")); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("bad signature accepted: %v", err)
	}
}

// TestCommittedCatalog guards catalog/catalog.json in the repo: it must
// always be valid, and if it has a signature, the signature must match the
// release key compiled into the app (re-run scripts/make-catalog.ps1 after
// any change).
func TestCommittedCatalog(t *testing.T) {
	for _, name := range []string{"catalog.json", "catalog-v2.json"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join("..", "catalog")
			data, err := os.ReadFile(filepath.Join(dir, name))
			if errors.Is(err, fs.ErrNotExist) {
				t.Skip("no catalog/" + name + " yet")
			}
			if err != nil {
				t.Fatal(err)
			}
			c, err := parseCatalog(data)
			if err != nil {
				t.Fatal(err)
			}
			if name == "catalog.json" {
				// Read by v0.5.1 and older, which reject the whole list if
				// any step is one they don't know.
				if c.CatalogVersion != 1 {
					t.Fatalf("catalog.json must stay at catalogVersion 1, got %d", c.CatalogVersion)
				}
				for _, e := range c.Packs {
					for _, d := range e.Downloads {
						if d.Extract != "" {
							t.Fatalf("%s: catalog.json must not contain map extracts (they go in catalog-v2.json)", e.PackID)
						}
					}
				}
			}
			sig, err := os.ReadFile(filepath.Join(dir, name+".sig"))
			if errors.Is(err, fs.ErrNotExist) {
				t.Log(name + " is not signed yet; run scripts/make-catalog.ps1 to sign it")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := verifyCatalog(data, sig); err != nil {
				t.Fatalf("%v (%s changed after signing? re-run scripts/make-catalog.ps1)", err, name)
			}
		})
	}
}
