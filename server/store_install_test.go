package main

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSite serves files over HTTPS with range support and records requests.
type fakeSite struct {
	*httptest.Server
	mu     sync.Mutex
	files  map[string][]byte
	ranges []string        // Range headers received, in order
	hold   chan struct{}   // if set, /slow/ files send half, then wait on this
	fail   map[string]bool // paths that answer 404
}

func newFakeSite(t *testing.T) *fakeSite {
	t.Helper()
	fs := &fakeSite{files: map[string][]byte{}, fail: map[string]bool{}}
	fs.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.mu.Lock()
		data, ok := fs.files[r.URL.Path]
		failed := fs.fail[r.URL.Path]
		fs.ranges = append(fs.ranges, r.Header.Get("Range"))
		hold := fs.hold
		fs.mu.Unlock()
		if !ok || failed {
			http.NotFound(w, r)
			return
		}
		if hold != nil && strings.HasPrefix(r.URL.Path, "/slow/") {
			w.Header().Set("Content-Length", itoa(len(data)))
			w.Write(data[:len(data)/2])
			w.(http.Flusher).Flush()
			select {
			case <-hold:
			case <-r.Context().Done():
			}
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(fs.Close)
	saved := storeHTTPClient
	storeHTTPClient = fs.Client()
	savedDelay := storeRetryDelay
	storeRetryDelay = func(int) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(func() { storeHTTPClient, storeRetryDelay = saved, savedDelay })
	return fs
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// zimPack is a catalogue entry for a one-file pack served at url.
func zimPack(id, version string, data []byte, urls ...string) CatalogEntry {
	file := "content/" + id + ".zim"
	return CatalogEntry{
		PackID: id, Official: true, SizeBytes: int64(len(data)),
		Manifest: PackManifest{
			SchemaVersion: 1, PackID: id, Title: "Pack " + id, Format: "zim", Version: version,
			Entrypoint: file, Files: []FileEntry{{Path: file, SizeBytes: int64(len(data)), SHA256: sha(data)}},
		},
		Downloads: []CatalogDownload{{Path: file, URLs: urls}},
	}
}

// storeLibrary makes a library with the given catalogue saved and signed
// (with a test key), and the given packs already installed.
func storeLibrary(t *testing.T, cat *Catalog, installed ...CatalogEntry) *server {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	saved := releasePublicKey
	releasePublicKey = pub
	t.Cleanup(func() { releasePublicKey = saved })

	root := t.TempDir()
	lib := LibraryManifest{SchemaVersion: 1, LibraryID: "test", Title: "Test", Packs: []string{}}
	for _, e := range installed {
		dir := filepath.Join(root, "packs", e.PackID)
		for _, f := range e.Manifest.Files {
			p := filepath.Join(dir, filepath.FromSlash(f.Path))
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, bytes.Repeat([]byte("x"), int(f.SizeBytes)), 0o644)
		}
		m, _ := json.Marshal(e.Manifest)
		os.WriteFile(filepath.Join(dir, "pack.json"), m, 0o644)
		lib.Packs = append(lib.Packs, "packs/"+e.PackID+"/pack.json")
	}
	lj, _ := json.Marshal(lib)
	os.WriteFile(filepath.Join(root, "library.json"), lj, 0o644)

	data := mustJSON(t, cat)
	if _, err := parseCatalog(data); err != nil {
		t.Fatalf("test catalogue is invalid: %v", err)
	}
	os.MkdirAll(filepath.Join(root, "data"), 0o755)
	os.WriteFile(filepath.Join(root, "data", "catalog.json"), data, 0o644)
	os.WriteFile(filepath.Join(root, "data", "catalog.json.sig"), []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, data))), 0o644)

	s := &server{root: root, dev: true}
	s.lib = Scan(root)
	return s
}

func installPack(t *testing.T, s *server, id string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, s.routes(), "POST", "/api/store/install", `{"packId":"`+id+`"}`)
}

// waitJobs waits until no job is queued or running and returns the jobs.
func waitJobs(t *testing.T, s *server) map[string]storeJob {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		jobs := s.store.snapshot()
		busy := false
		out := map[string]storeJob{}
		for _, j := range jobs {
			out[j.PackID] = j
			busy = busy || j.State == "queued" || j.State == "downloading" || j.State == "checking" || j.State == "installing"
		}
		if !busy {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("downloads didn't finish: %+v", jobs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func libraryPacks(t *testing.T, s *server) []string {
	t.Helper()
	var lib LibraryManifest
	data, err := os.ReadFile(filepath.Join(s.root, "library.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &lib); err != nil {
		t.Fatal(err)
	}
	return lib.Packs
}

func TestStoreInstallsPack(t *testing.T) {
	site := newFakeSite(t)
	data := bytes.Repeat([]byte("wiki"), 5000)
	site.files["/wikimed.zim"] = data
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{zimPack("wikimed", "2026-10", data, site.URL+"/wikimed.zim")}})

	if rec := installPack(t, s, "wikimed"); rec.Code != 200 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	jobs := waitJobs(t, s)
	if j := jobs["wikimed"]; j.State != "done" || j.Done != int64(len(data)) {
		t.Fatalf("job: %+v", j)
	}
	if p := s.lib.FindPack("wikimed"); p == nil || p.Status != StatusOK {
		t.Fatalf("pack not in the library: %+v", p)
	}
	if got := libraryPacks(t, s); len(got) != 1 || got[0] != "packs/wikimed/pack.json" {
		t.Fatalf("library.json packs: %v", got)
	}
	if _, err := os.Stat(filepath.Join(s.root, "library.json.bak")); err != nil {
		t.Fatal("library.json was not backed up")
	}
	if _, err := os.Stat(s.incomingPath("wikimed")); err == nil {
		t.Fatal(".incoming folder left behind")
	}
	if rec := installPack(t, s, "wikimed"); rec.Code != http.StatusConflict {
		t.Fatalf("installing again should be refused: %d", rec.Code)
	}
}

func TestStoreResumesPartialDownload(t *testing.T) {
	site := newFakeSite(t)
	data := bytes.Repeat([]byte("0123456789"), 3000)
	site.files["/big.zim"] = data
	e := zimPack("big", "1", data, site.URL+"/big.zim")
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{e}})

	// Half of the file is already on the drive from an earlier session.
	dir := s.incomingPath("big")
	os.MkdirAll(filepath.Join(dir, "content"), 0o755)
	os.WriteFile(filepath.Join(dir, "content", "big.zim.part"), data[:12000], 0o644)
	os.WriteFile(filepath.Join(dir, "job.json"), []byte(`{"packId":"big","version":"1","verified":[]}`), 0o644)

	// It shows up as paused, and resuming carries on from byte 12000.
	jobs := s.store.snapshot()
	do(t, s.routes(), "GET", "/api/store/jobs", "")
	if jobs = s.store.snapshot(); len(jobs) != 1 || jobs[0].State != "paused" || jobs[0].Done != 12000 {
		t.Fatalf("leftover job: %+v", jobs)
	}
	if rec := do(t, s.routes(), "POST", "/api/store/jobs/big/resume", ""); rec.Code != 200 {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}
	if j := waitJobs(t, s)["big"]; j.State != "done" {
		t.Fatalf("job: %+v", j)
	}
	if len(site.ranges) != 1 || site.ranges[0] != "bytes=12000-" {
		t.Fatalf("expected one ranged request, got %q", site.ranges)
	}
	got, _ := os.ReadFile(filepath.Join(s.root, "packs", "big", "content", "big.zim"))
	if !bytes.Equal(got, data) {
		t.Fatal("resumed file is wrong")
	}
}

func TestStoreTriesNextMirror(t *testing.T) {
	site := newFakeSite(t)
	data := []byte("mirror two has it")
	site.files["/b/p.zim"] = data
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{zimPack("p", "1", data, site.URL+"/a/p.zim", site.URL+"/b/p.zim")}})
	installPack(t, s, "p")
	if j := waitJobs(t, s)["p"]; j.State != "done" {
		t.Fatalf("job: %+v", j)
	}
}

func TestStoreRejectsWrongChecksum(t *testing.T) {
	site := newFakeSite(t)
	good := []byte("the real file")
	site.files["/p.zim"] = []byte("a tampered!!!") // same length, different bytes
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{zimPack("p", "1", good, site.URL+"/p.zim")}})
	installPack(t, s, "p")
	j := waitJobs(t, s)["p"]
	if j.State != "failed" || !strings.Contains(j.Error, "checksum") {
		t.Fatalf("want a checksum failure: %+v", j)
	}
	if len(libraryPacks(t, s)) != 0 || s.lib.FindPack("p") != nil {
		t.Fatal("a bad download must not be added to the library")
	}
	if _, err := os.Stat(filepath.Join(s.incomingPath("p"), "content", "p.zim.part")); err == nil {
		t.Fatal("the bad file should be deleted")
	}
}

func TestStoreInstallsZipRuntimeBeforeModel(t *testing.T) {
	site := newFakeSite(t)
	server, dll, license := []byte("llama-server program"), []byte("a dll"), []byte("MIT licence")

	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	for name, body := range map[string][]byte{
		"build/bin/llama-server.exe": server, "build/bin/ggml.dll": dll, "build/bin/LICENSE": license,
		"build/bin/llama-cli.exe": []byte("not wanted"), "LICENSE": []byte("a different licence file"),
	} {
		w, _ := zw.Create(name)
		w.Write(body)
	}
	zw.Close()
	site.files["/runtime.zip"] = zbuf.Bytes()

	runtime := CatalogEntry{
		PackID: "llm-runtime", Official: true, RunsCode: true, SizeBytes: int64(zbuf.Len()),
		Manifest: PackManifest{
			SchemaVersion: 1, PackID: "llm-runtime", Title: "Runtime", Format: FormatLLMRuntime, Version: "b1",
			Entrypoint: "content/windows-x64/llama-server.exe",
			Files: []FileEntry{
				{Path: "content/windows-x64/llama-server.exe", SizeBytes: int64(len(server)), SHA256: sha(server)},
				{Path: "content/windows-x64/ggml.dll", SizeBytes: int64(len(dll)), SHA256: sha(dll)},
				{Path: "content/windows-x64/LICENSE", SizeBytes: int64(len(license)), SHA256: sha(license)},
			},
			Viewer: json.RawMessage(`{"platforms":{"windows-x64":"content/windows-x64/llama-server.exe"}}`),
		},
		Downloads: []CatalogDownload{{Archive: "zip", URLs: []string{site.URL + "/runtime.zip"}, SizeBytes: int64(zbuf.Len()), SHA256: sha(zbuf.Bytes()), ExtractTo: "content/windows-x64/"}},
	}
	weights := []byte("model weights")
	site.files["/model.gguf"] = weights
	model := CatalogEntry{
		PackID: "model", Official: true, Requires: []string{"llm-runtime"}, SizeBytes: int64(len(weights)),
		Manifest: PackManifest{
			SchemaVersion: 1, PackID: "model", Title: "Model", Format: FormatLLM, Version: "1",
			Entrypoint: "content/model.gguf",
			Files:      []FileEntry{{Path: "content/model.gguf", SizeBytes: int64(len(weights)), SHA256: sha(weights)}},
			Viewer:     json.RawMessage(`{"requirements":[{"mode":"cpu","minRamGB":8}]}`),
		},
		Downloads: []CatalogDownload{{Path: "content/model.gguf", URLs: []string{site.URL + "/model.gguf"}}},
	}
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{runtime, model}})

	rec := installPack(t, s, "model")
	var queued []storeJob
	json.Unmarshal(rec.Body.Bytes(), &queued)
	if rec.Code != 200 || len(queued) != 2 || queued[0].PackID != "llm-runtime" {
		t.Fatalf("the runtime should be queued first: %d %s", rec.Code, rec.Body)
	}
	jobs := waitJobs(t, s)
	if jobs["llm-runtime"].State != "done" || jobs["model"].State != "done" {
		t.Fatalf("jobs: %+v", jobs)
	}
	for _, id := range []string{"llm-runtime", "model"} {
		if p := s.lib.FindPack(id); p == nil || p.Status != StatusOK {
			t.Fatalf("%s not installed: %+v", id, p)
		}
	}
	got, _ := os.ReadFile(filepath.Join(s.root, "packs", "llm-runtime", "content", "windows-x64", "LICENSE"))
	if !bytes.Equal(got, license) {
		t.Fatalf("the wrong LICENSE was taken from the zip: %q", got)
	}
	if _, err := os.Stat(filepath.Join(s.root, "packs", "llm-runtime", "content", "windows-x64", "llama-cli.exe")); err == nil {
		t.Fatal("files not in the manifest must not be extracted")
	}
}

func TestStoreUpdateReplacesOldEdition(t *testing.T) {
	site := newFakeSite(t)
	data := []byte("the 2026-10 edition")
	site.files["/new.zim"] = data
	old := zimPack("wiki", "2026-01", []byte("old!"), "https://example.com/old.zim")
	old.Manifest.Files[0].Path, old.Manifest.Entrypoint = "content/old.zim", "content/old.zim"
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{zimPack("wiki", "2026-10", data, site.URL+"/new.zim")}}, old)

	installPack(t, s, "wiki")
	if j := waitJobs(t, s)["wiki"]; j.State != "done" {
		t.Fatalf("job: %+v", j)
	}
	if p := s.lib.FindPack("wiki"); p == nil || p.Status != StatusOK || p.Manifest.Version != "2026-10" {
		t.Fatalf("not updated: %+v", p)
	}
	if _, err := os.Stat(filepath.Join(s.root, "packs", "wiki", "content", "old.zim")); err == nil {
		t.Fatal("the old edition should be gone")
	}
	if got := libraryPacks(t, s); len(got) != 1 {
		t.Fatalf("library.json should list the pack once: %v", got)
	}
	if _, err := os.Stat(filepath.Join(s.root, incomingDir, "wiki.old")); err == nil {
		t.Fatal("the old copy should be removed after the update")
	}
}

func TestStoreRefusesWhenDriveIsFull(t *testing.T) {
	site := newFakeSite(t)
	data := bytes.Repeat([]byte("x"), 1000)
	site.files["/p.zim"] = data
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{zimPack("p", "1", data, site.URL+"/p.zim")}})
	saved := diskSpaceFn
	diskSpaceFn = func(string) (int64, int64, error) { return storeSpareBytes + 10, 1 << 40, nil }
	t.Cleanup(func() { diskSpaceFn = saved })
	if rec := installPack(t, s, "p"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Not enough space") {
		t.Fatalf("want a space error: %d %s", rec.Code, rec.Body)
	}
}

func TestStorePauseAndCancel(t *testing.T) {
	site := newFakeSite(t)
	data := bytes.Repeat([]byte("slow"), 10000)
	site.files["/slow/p.zim"] = data
	site.hold = make(chan struct{})
	defer close(site.hold)
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{zimPack("p", "1", data, site.URL+"/slow/p.zim")}})
	h := s.routes()

	waitFor := func(what string, ok func([]storeJob) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !ok(s.store.snapshot()) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s: %+v", what, s.store.snapshot())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	installPack(t, s, "p")
	waitFor("half the file", func(j []storeJob) bool { return len(j) == 1 && j[0].Done >= int64(len(data)/2) })

	do(t, h, "POST", "/api/store/jobs/p/pause", "")
	waitFor("pause", func(j []storeJob) bool { return len(j) == 1 && j[0].State == "paused" })
	if _, err := os.Stat(filepath.Join(s.incomingPath("p"), "content", "p.zim.part")); err != nil {
		t.Fatal("pausing must keep what was downloaded")
	}

	do(t, h, "POST", "/api/store/jobs/p/resume", "")
	waitFor("downloading again", func(j []storeJob) bool { return len(j) == 1 && j[0].State == "downloading" })
	do(t, h, "POST", "/api/store/jobs/p/cancel", "")
	waitFor("cancel", func(j []storeJob) bool { return len(j) == 0 })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(s.incomingPath("p")); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cancelling should delete the partial download")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(libraryPacks(t, s)) != 0 {
		t.Fatal("nothing should be installed")
	}
}

func TestExtractVerifiedReportsEachFile(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "a.zip")
	f, _ := os.Create(zipPath)
	zw := zip.NewWriter(f)
	files := map[string]FileEntry{}
	var wanted []string
	for _, name := range []string{"one.txt", "two.txt", "three.txt"} {
		w, _ := zw.Create("assets/" + name)
		w.Write([]byte(name))
		sum := sha256.Sum256([]byte(name))
		p := "assets/" + name
		files[p] = FileEntry{Path: p, SizeBytes: int64(len(name)), SHA256: hex.EncodeToString(sum[:])}
		wanted = append(wanted, p)
	}
	zw.Close()
	f.Close()

	var got []string
	err := extractVerified(zipPath, filepath.Join(dir, "out"), wanted, files, func(done, total int) {
		got = append(got, fmt.Sprintf("%d/%d", done, total))
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "1/3 2/3 3/3" {
		t.Fatalf("progress: %v", got)
	}
}
