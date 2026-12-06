package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeRelease serves a release (tag, assets) like GitHub's API, with a
// manifest signed by a throwaway key. tamper lets a test corrupt an asset
// after the manifest was made.
type fakeRelease struct {
	tag      string
	files    map[string][]byte
	manifest []byte
	sig      []byte
	tamper   map[string][]byte
	served   map[string]int
}

func newFakeRelease(t *testing.T, tag string, files map[string][]byte) *fakeRelease {
	return newFakeReleaseWithApps(t, tag, files, nil)
}

// newFakeReleaseWithApps also ships app bundles: apps maps an app name
// ("Nomega.app") to its zip, served as the asset "<name>.zip".
func newFakeReleaseWithApps(t *testing.T, tag string, files, apps map[string][]byte) *fakeRelease {
	t.Helper()
	sign := withTestKey(t)
	m := releaseManifest{Schema: 1, Version: tag, Files: map[string]releaseFile{}}
	for name, data := range files {
		sum := sha256.Sum256(data)
		m.Files[name] = releaseFile{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	}
	served := map[string][]byte{}
	for name, data := range files {
		served[name] = data
	}
	if len(apps) > 0 {
		m.Apps = map[string]releaseApp{}
	}
	for name, data := range apps {
		sum := sha256.Sum256(data)
		m.Apps[name] = releaseApp{Asset: name + ".zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
		served[name+".zip"] = data
	}
	files = served
	manifest, _ := json.Marshal(m)
	r := &fakeRelease{tag: tag, files: files, manifest: manifest, sig: sign(manifest), tamper: map[string][]byte{}, served: map[string]int{}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/repos/"+updateRepo+"/releases/tags/"+r.tag:
			var assets []releaseAsset
			add := func(name string) {
				assets = append(assets, releaseAsset{Name: name, URL: "http://" + req.Host + "/asset/" + name})
			}
			for name := range r.files {
				add(name)
			}
			if r.manifest != nil {
				add("release.json")
			}
			if r.sig != nil {
				add("release.json.sig")
			}
			json.NewEncoder(w).Encode(releaseInfo{TagName: r.tag, Assets: assets})
		case strings.HasPrefix(req.URL.Path, "/asset/"):
			name := strings.TrimPrefix(req.URL.Path, "/asset/")
			if req.Header.Get("Accept") != "application/octet-stream" {
				t.Errorf("asset %s requested without octet-stream Accept", name)
			}
			r.served[name]++
			switch {
			case name == "release.json":
				w.Write(r.manifest)
			case name == "release.json.sig":
				w.Write(r.sig)
			case r.tamper[name] != nil:
				w.Write(r.tamper[name])
			default:
				w.Write(r.files[name])
			}
		default:
			http.NotFound(w, req)
		}
	}))
	old := githubAPI
	githubAPI = srv.URL
	borrowGHToken = false
	t.Setenv("OLIB_UPDATE_API", "")
	t.Setenv("OLIB_GITHUB_TOKEN", "")
	t.Cleanup(func() { githubAPI = old; borrowGHToken = true; srv.Close() })
	return r
}

// installDir creates a folder with "old" launchers and a library folder.
func installDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"start-windows.exe", "start-linux"} {
		os.WriteFile(filepath.Join(dir, name), []byte("old "+name), 0o755)
	}
	os.MkdirAll(filepath.Join(dir, "OfflineLibrary"), 0o755)
	os.WriteFile(filepath.Join(dir, "OfflineLibrary", "library.json"), []byte(`{"packs":[]}`), 0o644)
	return dir
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func install(t *testing.T, dir string) error {
	return installRelease(context.Background(), "v0.3.0", dir, "start-windows.exe", func(int64, int64) {}, func() {})
}

// A drive from before the rename (start-* launchers) updating to a release
// that carries both the new nomega-* names and copies under the old names.
// A drive set up after the rename gets no copies under the old names.
func TestInstallReleaseSkipsOldNamesOnNewDrives(t *testing.T) {
	newFakeRelease(t, "v0.3.0", map[string][]byte{
		"nomega-windows.exe": []byte("new windows launcher"),
		"start-windows.exe":  []byte("new windows launcher"),
	})
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "nomega-windows.exe"), []byte("old"), 0o755)
	if err := installRelease(context.Background(), "v0.3.0", dir, "nomega-windows.exe", func(int64, int64) {}, func() {}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "nomega-windows.exe")); got != "new windows launcher" {
		t.Fatalf("nomega-windows.exe = %q", got)
	}
	if got := read(t, filepath.Join(dir, "start-windows.exe")); got != "<missing>" {
		t.Fatalf("start-windows.exe should not be added to a new drive, got %q", got)
	}
}

func TestInstallRelease(t *testing.T) {
	newFakeRelease(t, "v0.3.0", map[string][]byte{
		"start-windows.exe":  []byte("new windows launcher"),
		"start-linux":        []byte("new linux launcher"),
		"start-mac-intel":    []byte("new mac launcher"), // old name, not on this drive: skipped
		"nomega-windows.exe": []byte("new windows launcher"),
		"nomega-mac-intel":   []byte("new mac launcher"), // replaced by Nomega.app: only where it already is
	})
	dir := installDir(t)
	if err := install(t, dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"start-windows.exe":           "new windows launcher",
		"start-linux":                 "new linux launcher",
		"start-mac-intel":             "<missing>",
		"nomega-windows.exe":          "new windows launcher",
		"nomega-mac-intel":            "<missing>",
		"start-windows.exe.old":       "old start-windows.exe",
		"start-linux.old":             "old start-linux",
		"OfflineLibrary/library.json": `{"packs":[]}`,
		"start-windows.exe.download":  "<missing>",
		"start-mac-intel.old":         "<missing>",
	} {
		if got := read(t, filepath.Join(dir, name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	cleanupAfterUpdate(dir, "start-windows.exe")
	if _, err := os.Stat(filepath.Join(dir, "start-windows.exe.old")); err == nil {
		t.Error("cleanup should remove .old files")
	}
	if got := read(t, filepath.Join(dir, "OfflineLibrary", "library.json")); got != `{"packs":[]}` {
		t.Error("cleanup must not touch the library")
	}
}

// Every failure must leave the existing launchers exactly as they were.
func assertUntouched(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, ","); got != "OfflineLibrary,start-linux,start-windows.exe" {
		t.Errorf("folder changed: %s", got)
	}
	if read(t, filepath.Join(dir, "start-windows.exe")) != "old start-windows.exe" {
		t.Error("launcher was modified")
	}
}

func TestInstallRejectsTamperedFile(t *testing.T) {
	r := newFakeRelease(t, "v0.3.0", map[string][]byte{
		"start-windows.exe": []byte("new windows launcher"),
		"start-linux":       []byte("new linux launcher"),
	})
	r.tamper["start-linux"] = []byte("evil linux launcher") // same size, different bytes
	dir := installDir(t)
	if err := install(t, dir); err == nil || !strings.Contains(err.Error(), "checksum") && !strings.Contains(err.Error(), "size") {
		t.Fatalf("want checksum/size error, got %v", err)
	}
	assertUntouched(t, dir)
}

func TestInstallRejectsBadSignature(t *testing.T) {
	r := newFakeRelease(t, "v0.3.0", map[string][]byte{"start-windows.exe": []byte("new")})
	r.manifest = []byte(strings.Replace(string(r.manifest), `"v0.3.0"`, `"v0.3.0" `, 1)) // any change breaks it
	dir := installDir(t)
	if err := install(t, dir); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("want signature error, got %v", err)
	}
	if r.served["start-windows.exe"] != 0 {
		t.Error("launchers must not be downloaded before the manifest verifies")
	}
	assertUntouched(t, dir)
}

func TestInstallRequiresSignature(t *testing.T) {
	r := newFakeRelease(t, "v0.3.0", map[string][]byte{"start-windows.exe": []byte("new")})
	r.sig = nil
	dir := installDir(t)
	if err := install(t, dir); err == nil || !strings.Contains(err.Error(), "verified") {
		t.Fatalf("want missing-signature error, got %v", err)
	}
	assertUntouched(t, dir)
}

func TestInstallRequiresRunningLauncher(t *testing.T) {
	newFakeRelease(t, "v0.3.0", map[string][]byte{"start-linux": []byte("new")})
	dir := installDir(t)
	if err := install(t, dir); err == nil || !strings.Contains(err.Error(), "start-windows.exe") {
		t.Fatalf("want error naming the running launcher, got %v", err)
	}
	assertUntouched(t, dir)
}

func TestSwapRollsBack(t *testing.T) {
	dir := installDir(t)
	os.WriteFile(filepath.Join(dir, "start-windows.exe.download"), []byte("new"), 0o755)
	// start-linux.download is missing, so its swap fails after Windows' succeeded.
	if err := swapFiles(dir, []string{"start-windows.exe", "start-linux"}); err == nil {
		t.Fatal("expected failure")
	}
	os.Remove(filepath.Join(dir, "start-windows.exe.download"))
	assertUntouched(t, dir)
}

func TestRestartArgs(t *testing.T) {
	got := strings.Join(restartArgs([]string{"-library", "X", "-restarted", "-dev"}), " ")
	if got != "-library X -dev -restarted" {
		t.Fatalf("got %q", got)
	}
}

// appZip builds a zipped app bundle the way distpack does: entries under
// "<app>/", with Unix modes (executables 0755).
func appZip(t *testing.T, app string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		if strings.HasSuffix(name, "/") {
			h.SetMode(fs.ModeDir | 0o755)
		} else if strings.Contains(name, "/MacOS/") {
			h.SetMode(0o755)
		} else {
			h.SetMode(0o644)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(content))
	}
	zw.Close()
	return buf.Bytes()
}

func writeApp(t *testing.T, dir, version string) {
	t.Helper()
	for rel, content := range map[string]string{
		"Contents/Info.plist":   version + " plist",
		"Contents/MacOS/nomega": version + " app launcher",
	} {
		p := filepath.Join(dir, "Nomega.app", filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), 0o755)
	}
}

var newAppFiles = map[string]string{
	"Nomega.app/":                          "",
	"Nomega.app/Contents/Info.plist":       "new plist",
	"Nomega.app/Contents/MacOS/nomega":     "new app launcher",
	"Nomega.app/Contents/Resources/x.icns": "icon",
}

// An update run from Windows replaces Nomega.app as a whole folder, keeps
// updating the bare Mac launcher this drive still has, and once the new
// version starts, cleanup removes the old app and the replaced launcher.
func TestInstallReleaseInstallsApp(t *testing.T) {
	newFakeReleaseWithApps(t, "v0.6.0", map[string][]byte{
		"nomega-windows.exe": []byte("new windows launcher"),
		"nomega-mac-intel":   []byte("new mac launcher"),
		"nomega-linux":       []byte("new linux launcher"),
	}, map[string][]byte{"Nomega.app": appZip(t, "Nomega.app", newAppFiles)})
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "nomega-windows.exe"), []byte("old"), 0o755)
	os.WriteFile(filepath.Join(dir, "nomega-mac-intel"), []byte("old"), 0o755)
	os.WriteFile(filepath.Join(dir, "Start Nomega.command"), []byte("old"), 0o755)
	writeApp(t, dir, "old")
	os.MkdirAll(filepath.Join(dir, "Nomega"), 0o755)
	os.WriteFile(filepath.Join(dir, "Nomega", "library.json"), []byte(`{"packs":[]}`), 0o644)

	if err := installRelease(context.Background(), "v0.6.0", dir, "nomega-windows.exe", func(int64, int64) {}, func() {}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"nomega-windows.exe":                      "new windows launcher",
		"nomega-mac-intel":                        "new mac launcher",
		"nomega-linux":                            "new linux launcher",
		"Nomega.app/Contents/MacOS/nomega":        "new app launcher",
		"Nomega.app/Contents/Resources/x.icns":    "icon",
		"Nomega.app.old/Contents/MacOS/nomega":    "old app launcher",
		"Nomega.app.download/Contents/Info.plist": "<missing>",
		"Nomega.app.zip.download":                 "<missing>",
	} {
		if got := read(t, filepath.Join(dir, filepath.FromSlash(name))); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(filepath.Join(dir, "Nomega.app", "Contents", "MacOS", "nomega"))
		if st == nil || st.Mode().Perm()&0o111 == 0 {
			t.Error("the app's launcher lost its executable bit")
		}
		st, _ = os.Stat(filepath.Join(dir, "Nomega.app", "Contents", "Info.plist"))
		if st == nil || st.Mode().Perm()&0o111 != 0 {
			t.Error("Info.plist should not be executable")
		}
	}

	cleanupAfterUpdate(dir, "nomega-windows.exe")
	for name, want := range map[string]string{
		"Nomega.app.old/Contents/MacOS/nomega": "<missing>",
		"nomega-mac-intel":                     "<missing>",
		"Start Nomega.command":                 "<missing>",
		"nomega-windows.exe":                   "new windows launcher",
		"nomega-linux":                         "new linux launcher",
		"Nomega.app/Contents/MacOS/nomega":     "new app launcher",
		"Nomega/library.json":                  `{"packs":[]}`,
	} {
		if got := read(t, filepath.Join(dir, filepath.FromSlash(name))); got != want {
			t.Errorf("after cleanup: %s = %q, want %q", name, got, want)
		}
	}
}

// A drive without Nomega.app gets it from the first update that carries it,
// and doesn't gain bare Mac launchers it never had.
func TestInstallReleaseAddsAppToNewerDrive(t *testing.T) {
	newFakeReleaseWithApps(t, "v0.6.0", map[string][]byte{
		"nomega-windows.exe":       []byte("new windows launcher"),
		"nomega-mac-apple-silicon": []byte("new mac launcher"),
	}, map[string][]byte{"Nomega.app": appZip(t, "Nomega.app", newAppFiles)})
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "nomega-windows.exe"), []byte("old"), 0o755)
	if err := installRelease(context.Background(), "v0.6.0", dir, "nomega-windows.exe", func(int64, int64) {}, func() {}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, "Nomega.app", "Contents", "MacOS", "nomega")); got != "new app launcher" {
		t.Errorf("Nomega.app not installed: %q", got)
	}
	if got := read(t, filepath.Join(dir, "nomega-mac-apple-silicon")); got != "<missing>" {
		t.Errorf("bare Mac launcher should not be added: %q", got)
	}
}

// Running as Nomega.app, the release must contain the app.
func TestInstallAsAppRequiresApp(t *testing.T) {
	newFakeRelease(t, "v0.6.0", map[string][]byte{"nomega-windows.exe": []byte("new")})
	dir := t.TempDir()
	writeApp(t, dir, "old")
	err := installRelease(context.Background(), "v0.6.0", dir, "Nomega.app", func(int64, int64) {}, func() {})
	if err == nil || !strings.Contains(err.Error(), "Nomega.app") {
		t.Fatalf("want error naming Nomega.app, got %v", err)
	}
	if got := read(t, filepath.Join(dir, "Nomega.app", "Contents", "MacOS", "nomega")); got != "old app launcher" {
		t.Error("the app was changed")
	}
}

// A failed app install (here: an incomplete bundle) leaves everything as it was.
func TestInstallRejectsBrokenApp(t *testing.T) {
	newFakeReleaseWithApps(t, "v0.6.0", map[string][]byte{
		"nomega-windows.exe": []byte("new windows launcher"),
	}, map[string][]byte{"Nomega.app": appZip(t, "Nomega.app", map[string]string{"Nomega.app/Contents/MacOS/nomega": "no plist"})})
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "nomega-windows.exe"), []byte("old"), 0o755)
	writeApp(t, dir, "old")
	if err := installRelease(context.Background(), "v0.6.0", dir, "nomega-windows.exe", func(int64, int64) {}, func() {}); err == nil {
		t.Fatal("expected an error for an incomplete app")
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, ","); got != "Nomega.app,nomega-windows.exe" {
		t.Errorf("folder changed: %s", got)
	}
	if read(t, filepath.Join(dir, "nomega-windows.exe")) != "old" || read(t, filepath.Join(dir, "Nomega.app", "Contents", "MacOS", "nomega")) != "old app launcher" {
		t.Error("existing files were modified")
	}
}

func TestUnzipAppRejectsUnsafeEntries(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"outside the app": {"Nomega.app/Contents/Info.plist": "x", "Other/evil": "x"},
		"parent folder":   {"Nomega.app/Contents/Info.plist": "x", "Nomega.app/../evil": "x"},
		"absolute":        {"Nomega.app/Contents/Info.plist": "x", "Nomega.app//etc/evil": "x"},
		"drive or stream": {"Nomega.app/Contents/Info.plist": "x", "Nomega.app/C:evil": "x"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			zipPath := filepath.Join(dir, "app.zip")
			os.WriteFile(zipPath, appZip(t, "Nomega.app", files), 0o644)
			if err := unzipApp(zipPath, filepath.Join(dir, "Nomega.app.download"), "Nomega.app"); err == nil {
				t.Fatal("expected an error")
			}
			if _, err := os.Stat(filepath.Join(dir, "evil")); err == nil {
				t.Fatal("a file was written outside the app")
			}
		})
	}
}

// A bare Mac launcher that is running right now is left alone; Nomega.app
// removes it the next time it starts.
func TestCleanupKeepsRunningLegacyLauncher(t *testing.T) {
	dir := t.TempDir()
	writeApp(t, dir, "new")
	os.WriteFile(filepath.Join(dir, "nomega-mac-intel"), []byte("running"), 0o755)
	os.WriteFile(filepath.Join(dir, "nomega-mac-apple-silicon"), []byte("x"), 0o755)
	cleanupAfterUpdate(dir, "nomega-mac-intel")
	if read(t, filepath.Join(dir, "nomega-mac-intel")) != "running" {
		t.Error("the running launcher was removed")
	}
	if read(t, filepath.Join(dir, "nomega-mac-apple-silicon")) != "<missing>" {
		t.Error("the other bare Mac launcher should be removed")
	}
}

// Without Nomega.app on the drive, the bare Mac launchers stay.
func TestCleanupKeepsMacLaunchersWithoutApp(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "nomega-mac-intel"), []byte("x"), 0o755)
	cleanupAfterUpdate(dir, "nomega-windows.exe")
	if read(t, filepath.Join(dir, "nomega-mac-intel")) != "x" {
		t.Error("bare Mac launcher removed although there's no Nomega.app")
	}
}

func TestVerifyManifestRejectsUnsafeApp(t *testing.T) {
	sign := withTestKey(t)
	sum := strings.Repeat("a", 64)
	for _, apps := range []string{
		`{"../Evil.app":{"asset":"x.zip","sha256":"` + sum + `","size":1}}`,
		`{"Nomega":{"asset":"x.zip","sha256":"` + sum + `","size":1}}`,
		`{"Nomega.app":{"asset":"../x.zip","sha256":"` + sum + `","size":1}}`,
		`{"Nomega.app":{"asset":"x.zip","sha256":"nope","size":1}}`,
	} {
		m := []byte(`{"schema":1,"version":"v0.6.0","files":{"nomega-linux":{"sha256":"` + sum + `","size":1}},"apps":` + apps + `}`)
		if _, err := verifyReleaseManifest(m, sign(m), "v0.6.0"); err == nil {
			t.Errorf("accepted apps %s", apps)
		}
	}
}
