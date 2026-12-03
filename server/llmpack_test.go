package main

import (
	"path/filepath"
	"strings"
	"testing"
)

const fakeSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// writeLLMPack writes a pack folder whose files all exist with the right size.
func writeLLMPack(t *testing.T, root, dir string, manifest map[string]any, files map[string]string) {
	t.Helper()
	var entries []map[string]any
	for path, content := range files {
		write(t, filepath.Join(root, "packs", dir, filepath.FromSlash(path)), content)
		e := map[string]any{"path": path, "sizeBytes": len(content)}
		if sha, ok := manifest["_sha"].(bool); !ok || sha {
			e["sha256"] = fakeSHA
		}
		entries = append(entries, e)
	}
	delete(manifest, "_sha")
	manifest["schemaVersion"] = 1
	manifest["packId"] = dir
	manifest["title"] = dir
	manifest["files"] = entries
	writeJSONFile(t, filepath.Join(root, "packs", dir, "pack.json"), manifest)
}

func scanOne(t *testing.T, root, dir string) *Pack {
	t.Helper()
	writeJSONFile(t, filepath.Join(root, "library.json"), map[string]any{
		"schemaVersion": 1, "libraryId": "test", "packs": []string{"packs/" + dir + "/pack.json"},
	})
	lib := Scan(root)
	if len(lib.Packs) != 1 {
		t.Fatalf("got %d packs", len(lib.Packs))
	}
	return lib.Packs[0]
}

func modelManifest(viewer any) map[string]any {
	m := map[string]any{"format": "llm", "entrypoint": "content/model.gguf"}
	if viewer != nil {
		m["viewer"] = viewer
	}
	return m
}

func TestLLMModelPack(t *testing.T) {
	good := map[string]any{
		"family": "gemma-4", "contextTokens": 16384,
		"requirements": []map[string]any{
			{"mode": "gpu", "minVramGB": 20},
			{"mode": "split", "minVramGB": 8, "minRamGB": 32},
			{"mode": "cpu", "minRamGB": 8},
		},
	}
	cases := []struct {
		name     string
		manifest map[string]any
		want     PackStatus
		problem  string // substring expected in Problems when not ok
	}{
		{"valid", modelManifest(good), StatusOK, ""},
		{"no viewer", modelManifest(nil), StatusInvalid, "viewer.requirements is required"},
		{"empty requirements", modelManifest(map[string]any{"requirements": []any{}}), StatusInvalid, "at least one way"},
		{"bad mode", modelManifest(map[string]any{"requirements": []map[string]any{{"mode": "tpu", "minRamGB": 8}}}), StatusInvalid, "mode must be"},
		{"gpu without vram", modelManifest(map[string]any{"requirements": []map[string]any{{"mode": "gpu"}}}), StatusInvalid, "needs minVramGB"},
		{"split missing ram", modelManifest(map[string]any{"requirements": []map[string]any{{"mode": "split", "minVramGB": 8}}}), StatusInvalid, "needs both"},
		{"cpu without ram", modelManifest(map[string]any{"requirements": []map[string]any{{"mode": "cpu"}}}), StatusInvalid, "needs minRamGB"},
		{"negative memory", modelManifest(map[string]any{"requirements": []map[string]any{{"mode": "cpu", "minRamGB": -1}}}), StatusInvalid, "out of range"},
		{"tiny context", modelManifest(map[string]any{"contextTokens": 10, "requirements": []map[string]any{{"mode": "cpu", "minRamGB": 8}}}), StatusInvalid, "contextTokens"},
		{"viewer wrong type", modelManifest([]int{1}), StatusInvalid, "not valid"},
		{"entrypoint not gguf", map[string]any{"format": "llm", "entrypoint": "content/model.gguf.txt", "viewer": good}, StatusInvalid, ".gguf"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			entry := c.manifest["entrypoint"].(string)
			c.manifest["_sha"] = false // model packs don't require checksums
			writeLLMPack(t, root, "model", c.manifest, map[string]string{entry: "GGUF fake model"})
			p := scanOne(t, root, "model")
			if p.Status != c.want {
				t.Fatalf("status %q, want %q (problems: %v)", p.Status, c.want, p.Problems)
			}
			if c.problem != "" && !strings.Contains(strings.Join(p.Problems, "\n"), c.problem) {
				t.Errorf("problems %v should mention %q", p.Problems, c.problem)
			}
		})
	}
}

func TestLLMRuntimePack(t *testing.T) {
	files := map[string]string{
		"content/windows-x64/llama-server.exe": "MZ fake",
		"content/linux-x64/llama-server":       "ELF fake",
	}
	platforms := map[string]any{"platforms": map[string]string{
		"windows-x64": "content/windows-x64/llama-server.exe",
		"linux-x64":   "content/linux-x64/llama-server",
	}}
	runtime := func(viewer any, sha bool) map[string]any {
		m := map[string]any{"format": "llm-runtime", "entrypoint": "content/linux-x64/llama-server", "_sha": sha}
		if viewer != nil {
			m["viewer"] = viewer
		}
		return m
	}
	cases := []struct {
		name     string
		manifest map[string]any
		want     PackStatus
		problem  string
	}{
		{"valid", runtime(platforms, true), StatusOK, ""},
		{"missing checksums", runtime(platforms, false), StatusInvalid, "needs a sha256"},
		{"no viewer", runtime(nil, true), StatusInvalid, "viewer.platforms is required"},
		{"no platforms", runtime(map[string]any{"platforms": map[string]string{}}, true), StatusInvalid, "at least one platform"},
		{"unknown platform", runtime(map[string]any{"platforms": map[string]string{"amiga-68k": "content/linux-x64/llama-server"}}, true), StatusInvalid, "unknown platform"},
		{"undeclared program", runtime(map[string]any{"platforms": map[string]string{"macos-arm64": "content/macos-arm64/llama-server"}}, true), StatusInvalid, "not listed in files"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			writeLLMPack(t, root, "runtime", c.manifest, files)
			p := scanOne(t, root, "runtime")
			if p.Status != c.want {
				t.Fatalf("status %q, want %q (problems: %v)", p.Status, c.want, p.Problems)
			}
			if c.problem != "" && !strings.Contains(strings.Join(p.Problems, "\n"), c.problem) {
				t.Errorf("problems %v should mention %q", p.Problems, c.problem)
			}
		})
	}
}

func TestLLMIncompleteModelIsIncomplete(t *testing.T) {
	// A half-copied model (wrong size) must show as incomplete, not invalid,
	// so the user knows to copy it again.
	root := t.TempDir()
	writeJSONFile(t, filepath.Join(root, "packs", "model", "pack.json"), map[string]any{
		"schemaVersion": 1, "packId": "model", "title": "model", "format": "llm",
		"entrypoint": "content/model.gguf",
		"files":      []map[string]any{{"path": "content/model.gguf", "sizeBytes": 1000}},
		"viewer":     map[string]any{"requirements": []map[string]any{{"mode": "cpu", "minRamGB": 8}}},
	})
	write(t, filepath.Join(root, "packs", "model", "content", "model.gguf"), "short")
	if p := scanOne(t, root, "model"); p.Status != StatusIncomplete {
		t.Fatalf("status %q, want incomplete (problems: %v)", p.Status, p.Problems)
	}
}

func TestContentRefusesLLMPacks(t *testing.T) {
	// The model and runtime files are only for the server's runner; /content/
	// must not hand them to the browser even when the pack is ok.
	root := t.TempDir()
	writeLLMPack(t, root, "model", map[string]any{
		"format": "llm", "entrypoint": "content/model.gguf", "_sha": false,
		"viewer": map[string]any{"requirements": []map[string]any{{"mode": "cpu", "minRamGB": 8}}},
	}, map[string]string{"content/model.gguf": "GGUF fake model"})
	write(t, filepath.Join(root, "packs", "manual", "content", "a.pdf"), "%PDF-1.4 fake")
	writePack(t, root, "manual", "manual", "pdf", "content/a.pdf", int64(len("%PDF-1.4 fake")))
	writeJSONFile(t, filepath.Join(root, "library.json"), map[string]any{
		"schemaVersion": 1, "libraryId": "test",
		"packs": []string{"packs/model/pack.json", "packs/manual/pack.json"},
	})

	s := &server{root: root, dev: true}
	s.lib = Scan(root)
	if p := s.lib.FindPack("model"); p == nil || p.Status != StatusOK {
		t.Fatalf("model pack should scan as ok: %+v", p)
	}
	h := s.routes()
	if rec := do(t, h, "GET", "/content/model/content/model.gguf", ""); rec.Code != 404 {
		t.Errorf("model file served with status %d, want 404", rec.Code)
	}
	if rec := do(t, h, "GET", "/content/manual/content/a.pdf", ""); rec.Code != 200 {
		t.Errorf("pdf from a normal pack: status %d, want 200", rec.Code)
	}
}
