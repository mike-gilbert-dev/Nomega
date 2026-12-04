package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// storeServer is a library with WikiMed installed at an older version, plus
// a fake website serving a pack list signed with a test key.
func storeServer(t *testing.T, catalog []byte, sign bool) (*server, http.Handler, *httptest.Server) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	saved := releasePublicKey
	releasePublicKey = pub
	t.Cleanup(func() { releasePublicKey = saved })

	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, catalog)) + "\n"
	if !sign {
		sig = base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)) + "\n"
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/catalog.json":
			w.Write(catalog)
		case "/catalog.json.sig":
			w.Write([]byte(sig))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	t.Setenv("OLIB_CATALOG_URL", site.URL+"/catalog.json")

	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("library.json", `{"schemaVersion":1,"libraryId":"x","packs":["packs/wikimed-en/pack.json"]}`)
	write("packs/wikimed-en/content/wikimed.zim", "zim!")
	write("packs/wikimed-en/pack.json", `{"schemaVersion":1,"packId":"wikimed-en","title":"WikiMed","format":"zim",
		"version":"2026-01","entrypoint":"content/wikimed.zim","files":[{"path":"content/wikimed.zim","sizeBytes":4}]}`)

	s := &server{root: root, dev: true}
	s.lib = Scan(root)
	return s, s.routes(), site
}

func getStore(t *testing.T, h http.Handler, method, url string) (StoreView, *httptest.ResponseRecorder) {
	t.Helper()
	rec := do(t, h, method, url, "")
	var v StoreView
	if rec.Code == 200 {
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
	}
	return v, rec
}

func TestStoreRefreshAndState(t *testing.T) {
	s, h, _ := storeServer(t, mustJSON(t, sampleCatalog()), true)

	// Before any check: no list, but the drive space is known.
	v, rec := getStore(t, h, "GET", "/api/store")
	if rec.Code != 200 || v.HasCatalog || len(v.Packs) != 0 {
		t.Fatalf("before refresh: %d %+v", rec.Code, v)
	}
	if !v.Drive.Known || v.Drive.TotalBytes <= 0 {
		t.Fatalf("drive space not reported: %+v", v.Drive)
	}

	v, rec = getStore(t, h, "POST", "/api/store/refresh")
	if rec.Code != 200 || !v.HasCatalog || len(v.Packs) != 2 || v.CheckedAt == nil {
		t.Fatalf("after refresh: %d %s", rec.Code, rec.Body)
	}
	states := map[string]StorePack{}
	for _, p := range v.Packs {
		states[p.PackID] = p
	}
	if p := states["wikimed-en"]; p.State != "update" || p.InstalledVersion != "2026-01" || p.Version != "2026-10" {
		t.Fatalf("wikimed should have an update: %+v", p)
	}
	if p := states["llm-runtime"]; p.State != "available" || !p.RunsCode {
		t.Fatalf("runtime should be available and marked runsCode: %+v", p)
	}

	// The saved copy is used from now on, offline.
	if _, err := os.Stat(filepath.Join(s.root, "data", "catalog.json.sig")); err != nil {
		t.Fatal("signature not saved")
	}
	t.Setenv("OLIB_CATALOG_URL", "http://127.0.0.1:1/catalog.json")
	if v, _ = getStore(t, h, "GET", "/api/store"); !v.HasCatalog || len(v.Packs) != 2 {
		t.Fatalf("saved list not used: %+v", v)
	}
}

func TestStoreRejectsBadSignature(t *testing.T) {
	s, h, _ := storeServer(t, mustJSON(t, sampleCatalog()), false)
	_, rec := getStore(t, h, "POST", "/api/store/refresh")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "rejected") {
		t.Fatalf("want a rejection, got %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(filepath.Join(s.root, "data", "catalog.json")); err == nil {
		t.Fatal("a rejected list must not be saved")
	}
}

func TestStoreTamperedCacheIsReported(t *testing.T) {
	s, h, _ := storeServer(t, mustJSON(t, sampleCatalog()), true)
	if _, rec := getStore(t, h, "POST", "/api/store/refresh"); rec.Code != 200 {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body)
	}
	path := filepath.Join(s.root, "data", "catalog.json")
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), "2026-10", "2026-11", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	v, _ := getStore(t, h, "GET", "/api/store")
	if v.HasCatalog || !strings.Contains(v.Problem, "can't be used") {
		t.Fatalf("tampered list should be refused: %+v", v)
	}
}

func TestStoreOffline(t *testing.T) {
	_, h, site := storeServer(t, mustJSON(t, sampleCatalog()), true)
	site.Close()
	_, rec := getStore(t, h, "POST", "/api/store/refresh")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "internet connection") {
		t.Fatalf("want a friendly offline message, got %d %s", rec.Code, rec.Body)
	}
}
