package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func removePack(t *testing.T, s *server, id string, force bool) (*storeRemoveResult, int, string) {
	t.Helper()
	body := `{"packId":"` + id + `"}`
	if force {
		body = `{"packId":"` + id + `","force":true}`
	}
	rec := do(t, s.routes(), "POST", "/api/store/remove", body)
	if rec.Code != 200 {
		return nil, rec.Code, rec.Body.String()
	}
	var res storeRemoveResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return &res, rec.Code, rec.Body.String()
}

func TestStoreRemovesPack(t *testing.T) {
	wiki := zimPack("wiki", "1", []byte("wiki"), "https://example.com/wiki.zim")
	med := zimPack("med", "1", []byte("med"), "https://example.com/med.zim")
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{wiki, med}}, wiki, med)

	v, _ := getStore(t, s.routes(), "GET", "/api/store")
	for _, p := range v.Packs {
		if p.State != "installed" || p.InstalledBytes <= 0 {
			t.Fatalf("both packs should be installed with a size: %+v", p)
		}
	}

	res, code, body := removePack(t, s, "wiki", false)
	if code != 200 {
		t.Fatalf("remove: %d %s", code, body)
	}
	if res.Message != "" {
		t.Fatalf("unexpected message: %s", res.Message)
	}
	if _, err := os.Stat(filepath.Join(s.root, "packs", "wiki")); err == nil {
		t.Fatal("the pack folder should be deleted")
	}
	if got := libraryPacks(t, s); len(got) != 1 || got[0] != "packs/med/pack.json" {
		t.Fatalf("library.json packs: %v", got)
	}
	if s.lib.FindPack("wiki") != nil || s.lib.FindPack("med") == nil {
		t.Fatal("the library wasn't rescanned")
	}
	for _, p := range res.Packs {
		if p.PackID == "wiki" && p.State != "available" {
			t.Fatalf("a removed pack should be offered again: %+v", p)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(s.root, incomingDir)); len(entries) != 0 {
		t.Fatalf("nothing should be left in .incoming: %v", entries)
	}
	if _, code, _ := removePack(t, s, "wiki", false); code != http.StatusNotFound {
		t.Fatalf("removing twice: want 404, got %d", code)
	}
}

func TestStoreRemoveWarnsAboutPacksThatNeedIt(t *testing.T) {
	runtime := zimPack("llm-runtime", "1", []byte("rt"), "https://example.com/rt.zim")
	model := zimPack("model", "1", []byte("model"), "https://example.com/m.zim")
	model.Requires = []string{"llm-runtime"}
	model.Manifest.Title = "Small model"
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{runtime, model}}, runtime, model)

	v, _ := getStore(t, s.routes(), "GET", "/api/store")
	for _, p := range v.Packs {
		if p.PackID == "llm-runtime" && (len(p.NeededBy) != 1 || p.NeededBy[0] != "Small model") {
			t.Fatalf("runtime should be marked as needed by the model: %+v", p)
		}
	}

	if _, code, body := removePack(t, s, "llm-runtime", false); code != http.StatusConflict || !strings.Contains(body, "Small model need") {
		t.Fatalf("want a warning naming the model: %d %s", code, body)
	}
	if s.lib.FindPack("llm-runtime") == nil {
		t.Fatal("nothing should be removed without confirming")
	}
	if _, code, body := removePack(t, s, "llm-runtime", true); code != 200 {
		t.Fatalf("confirmed remove: %d %s", code, body)
	}
	if s.lib.FindPack("llm-runtime") != nil {
		t.Fatal("runtime should be gone after confirming")
	}
}

func TestStoreRemoveRefusesSharedFolders(t *testing.T) {
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{zimPack("x", "1", []byte("x"), "https://example.com/x.zim")}})
	// Two hand-made packs, one nested inside the other's folder.
	write := func(rel, body string) {
		p := filepath.Join(s.root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	write("books/a.pdf", "%PDF")
	write("books/pack.json", `{"schemaVersion":1,"packId":"outer","title":"Outer","format":"pdf","version":"1","entrypoint":"a.pdf","files":[{"path":"a.pdf","sizeBytes":4}]}`)
	write("books/inner/b.pdf", "%PDF")
	write("books/inner/pack.json", `{"schemaVersion":1,"packId":"inner","title":"Inner","format":"pdf","version":"1","entrypoint":"b.pdf","files":[{"path":"b.pdf","sizeBytes":4}]}`)
	write("library.json", `{"schemaVersion":1,"libraryId":"t","packs":["books/pack.json","books/inner/pack.json"]}`)
	s.lib = Scan(s.root)

	if _, code, body := removePack(t, s, "outer", false); code != http.StatusInternalServerError || !strings.Contains(body, "also holds") {
		t.Fatalf("want a refusal for a shared folder: %d %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(s.root, "books", "inner", "b.pdf")); err != nil {
		t.Fatal("the other pack's files must not be touched")
	}
	// The inner one has a folder of its own and can go.
	if _, code, body := removePack(t, s, "inner", false); code != 200 {
		t.Fatalf("inner: %d %s", code, body)
	}
	if _, err := os.Stat(filepath.Join(s.root, "books", "a.pdf")); err != nil {
		t.Fatal("removing the inner pack must not touch the outer one")
	}
}

func TestStoreRemoveRefusesWhileDownloading(t *testing.T) {
	site := newFakeSite(t)
	data := make([]byte, 40000)
	site.files["/slow/p.zim"] = data
	site.hold = make(chan struct{})
	defer close(site.hold)
	old := zimPack("p", "1", []byte("old"), "https://example.com/old.zim")
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{zimPack("p", "2", data, site.URL+"/slow/p.zim")}}, old)

	installPack(t, s, "p")
	if _, code, body := removePack(t, s, "p", true); code != http.StatusConflict || !strings.Contains(body, "Cancel the download") {
		t.Fatalf("want a refusal while updating: %d %s", code, body)
	}
	do(t, s.routes(), "POST", "/api/store/jobs/p/cancel", "")
	waitJobs(t, s)
}
