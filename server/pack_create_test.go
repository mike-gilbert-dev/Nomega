package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type upload struct {
	name string
	data []byte
}

func createPackRequest(t *testing.T, s *server, meta map[string]any, files []upload) *httptest.ResponseRecorder {
	t.Helper()
	if _, ok := meta["files"]; !ok {
		var list []map[string]any
		for _, f := range files {
			list = append(list, map[string]any{"name": f.name, "size": len(f.data)})
		}
		meta["files"] = list
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mj, _ := json.Marshal(meta)
	mw.WriteField("meta", string(mj))
	for _, f := range files {
		w, _ := mw.CreateFormFile("file", f.name)
		w.Write(f.data)
	}
	mw.Close()
	req := httptest.NewRequest("POST", "/api/packs/create", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

// A fresh drive: the app is in a folder with no library yet.
func newCustomServer(t *testing.T) *server {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Nomega")
	s := &server{root: root, dev: true}
	s.lib = Scan(root)
	return s
}

func TestCreatePDFPack(t *testing.T) {
	s := newCustomServer(t)
	rec := createPackRequest(t, s, map[string]any{
		"title": "Garden Manuals", "description": "Seed saving and more", "category": "Manuals",
		"language": "en", "source": map[string]any{"name": "Extension office", "url": "https://example.com"},
	}, []upload{{"Seed Saving.pdf", []byte("%PDF-1 seeds")}, {"../../evil:name?.pdf", []byte("%PDF-1 evil")}, {"Seed Saving.pdf", []byte("%PDF-1 again")}})
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var res customPackResult
	json.Unmarshal(rec.Body.Bytes(), &res)
	if res.PackID != "custom-garden-manuals" {
		t.Fatalf("pack id %q", res.PackID)
	}
	p := s.lib.FindPack("custom-garden-manuals")
	if p == nil || p.Status != StatusOK {
		t.Fatalf("pack should be in the library and ready: %+v", p)
	}
	m := p.Manifest
	if m.Format != "pdf" || m.Category != "manuals" || m.Entrypoint != "content/Seed Saving.pdf" || len(m.Languages) != 1 || m.ContentDate == "" {
		t.Fatalf("manifest: %+v", m)
	}
	var names []string
	for _, f := range m.Files {
		names = append(names, f.Path)
		if len(f.SHA256) != 64 {
			t.Fatalf("%s has no checksum", f.Path)
		}
	}
	if strings.Join(names, "|") != "content/Seed Saving.pdf|content/evil_name_.pdf|content/Seed Saving (2).pdf" {
		t.Fatalf("file names: %v", names)
	}
	data, _ := os.ReadFile(filepath.Join(s.root, "packs", "custom-garden-manuals", "content", "Seed Saving (2).pdf"))
	if string(data) != "%PDF-1 again" {
		t.Fatalf("wrong content: %q", data)
	}
	if got := libraryPacks(t, s); len(got) != 1 || got[0] != "packs/custom-garden-manuals/pack.json" {
		t.Fatalf("library.json: %v", got)
	}

	// Same title again: a second pack, not a replacement.
	rec = createPackRequest(t, s, map[string]any{"title": "Garden manuals"}, []upload{{"b.pdf", []byte("%PDF-1 b")}})
	json.Unmarshal(rec.Body.Bytes(), &res)
	if rec.Code != 200 || res.PackID != "custom-garden-manuals-2" || len(libraryPacks(t, s)) != 2 {
		t.Fatalf("second pack: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCreateZIMPack(t *testing.T) {
	s := newCustomServer(t)
	rec := createPackRequest(t, s, map[string]any{"title": "Ünïcode wiki!"}, []upload{{"wiki.zim", []byte("ZIM data")}})
	if rec.Code != 200 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	p := s.lib.FindPack("custom-unicode-wiki")
	if p == nil || p.Manifest.Format != "zim" || p.Manifest.Entrypoint != "content/wiki.zim" {
		t.Fatalf("zim pack: %+v", p)
	}
}

func TestCreatePackRejectsBadInput(t *testing.T) {
	s := newCustomServer(t)
	cases := []struct {
		name  string
		meta  map[string]any
		files []upload
		want  string
	}{
		{"no title", map[string]any{"title": " "}, []upload{{"a.pdf", []byte("x")}}, "title"},
		{"no files", map[string]any{"title": "T", "files": []any{}}, nil, "at least one file"},
		{"wrong type", map[string]any{"title": "T"}, []upload{{"run.exe", []byte("MZ")}}, "isn't a PDF or ZIM"},
		{"zim and pdf", map[string]any{"title": "T"}, []upload{{"a.zim", []byte("z")}, {"b.pdf", []byte("p")}}, "one .zim"},
		{"empty file", map[string]any{"title": "T"}, []upload{{"a.pdf", nil}}, "empty"},
		{"bad link", map[string]any{"title": "T", "source": map[string]any{"url": "javascript:alert(1)"}}, []upload{{"a.pdf", []byte("x")}}, "https://"},
		{"size mismatch", map[string]any{"title": "T", "files": []map[string]any{{"name": "a.pdf", "size": 99}}}, []upload{{"a.pdf", []byte("short")}}, "should be 99"},
		{"missing file", map[string]any{"title": "T", "files": []map[string]any{{"name": "a.pdf", "size": 1}, {"name": "b.pdf", "size": 1}}}, []upload{{"a.pdf", []byte("x")}}, "stopped before b.pdf"},
	}
	for _, c := range cases {
		rec := createPackRequest(t, s, c.meta, c.files)
		if rec.Code == 200 || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
	}
	if s.lib != nil && len(s.lib.Packs) != 0 {
		t.Fatalf("nothing should be added: %d packs", len(s.lib.Packs))
	}
	if entries, _ := os.ReadDir(filepath.Join(s.root, incomingDir)); len(entries) != 0 {
		t.Fatalf("partial uploads should be deleted: %v", entries)
	}
}

func TestCreatePackNeedsTheDrive(t *testing.T) {
	s := &server{root: filepath.Join(t.TempDir(), "unplugged", "Nomega"), dev: true}
	s.lib = Scan(s.root)
	rec := createPackRequest(t, s, map[string]any{"title": "T"}, []upload{{"a.pdf", []byte("x")}})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestCleanCustomStaging(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"custom-left-over", "wiki"} {
		os.MkdirAll(filepath.Join(root, incomingDir, d), 0o755)
	}
	cleanCustomStaging(root)
	if _, err := os.Stat(filepath.Join(root, incomingDir, "custom-left-over")); err == nil {
		t.Fatal("a leftover upload should be deleted")
	}
	if _, err := os.Stat(filepath.Join(root, incomingDir, "wiki")); err != nil {
		t.Fatal("store downloads must be kept")
	}
}
