package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseListDevices(t *testing.T) {
	// Real output from the b11785 Vulkan build, with llama.cpp's log lines
	// mixed in as they are when stderr is captured too.
	out := "ggml_vulkan: Found 2 Vulkan devices:\n" +
		"ggml_vulkan: 0 = NVIDIA GeForce RTX 3090 (NVIDIA) | uma: 0 | fp16: 1\n" +
		"Available devices:\r\n" +
		"  Vulkan0: NVIDIA GeForce RTX 3090 (24539 MiB, 23752 MiB free)\r\n" +
		"  Vulkan1: AMD Radeon(TM) Graphics (2048 MiB, 1900 MiB free)\n"
	got := parseListDevices(out)
	want := []GPUInfo{
		{ID: "Vulkan0", Name: "NVIDIA GeForce RTX 3090", TotalMiB: 24539, FreeMiB: 23752},
		{ID: "Vulkan1", Name: "AMD Radeon(TM) Graphics", TotalMiB: 2048, FreeMiB: 1900},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("device %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	if got := parseListDevices("Available devices:\n"); len(got) != 0 {
		t.Errorf("no devices: got %+v", got)
	}
}

func TestParseMeminfo(t *testing.T) {
	got, err := parseMeminfo("MemTotal:       16303000 kB\nMemFree:  100 kB\n")
	if err != nil || got != 16303000*1024 {
		t.Fatalf("got %d, %v", got, err)
	}
	if _, err := parseMeminfo("MemFree: 1 kB\n"); err == nil {
		t.Error("missing MemTotal should be an error")
	}
}

func TestPlatformKeyFor(t *testing.T) {
	for _, c := range []struct{ goos, goarch, want string }{
		{"windows", "amd64", "windows-x64"},
		{"darwin", "arm64", "macos-arm64"},
		{"darwin", "amd64", "macos-x64"},
		{"linux", "amd64", "linux-x64"},
		{"windows", "arm64", ""}, // no runtime build for it
		{"freebsd", "amd64", ""},
	} {
		if got := platformKeyFor(c.goos, c.goarch); got != c.want {
			t.Errorf("%s/%s: got %q, want %q", c.goos, c.goarch, got, c.want)
		}
	}
}

// modelPack builds an in-memory ok model pack for rankModels.
func modelPack(id string, size int64, reqs ...LLMRequirement) *Pack {
	viewer, _ := json.Marshal(LLMModelSettings{Requirements: reqs})
	return &Pack{Status: StatusOK, TotalBytes: size, Manifest: &PackManifest{PackID: id, Title: id, Format: FormatLLM, Viewer: viewer}}
}

const gib = 1 << 30

func TestRankModels(t *testing.T) {
	big := modelPack("big", 17*gib,
		LLMRequirement{Mode: "gpu", MinVramGB: 20},
		LLMRequirement{Mode: "split", MinVramGB: 8, MinRamGB: 32},
		LLMRequirement{Mode: "cpu", MinRamGB: 64})
	small := modelPack("small", 3*gib,
		LLMRequirement{Mode: "gpu", MinVramGB: 4},
		LLMRequirement{Mode: "cpu", MinRamGB: 8})
	models := []*Pack{small, big}
	gpu := func(mib int64) []GPUInfo { return []GPUInfo{{ID: "Vulkan0", TotalMiB: mib}} }

	cases := []struct {
		name       string
		hw         Hardware
		wantID     string // "" means no choice
		wantMode   string
		smallNeeds string // expected Needs on the small model, if it doesn't fit
	}{
		{"rtx 3090, 64 GB", Hardware{RAMBytes: 64 * gib, GPUs: gpu(24539)}, "big", "gpu", ""},
		// An "8 GB" card reports a little under 8 GiB; it must still count as 8.
		{"8 GB card, 32 GB", Hardware{RAMBytes: 32*gib - 100<<20, GPUs: gpu(8151)}, "big", "split", ""},
		{"4 GB card, 16 GB", Hardware{RAMBytes: 16 * gib, GPUs: gpu(4096)}, "small", "gpu", ""},
		{"no card, 16 GB", Hardware{RAMBytes: 16 * gib}, "small", "cpu", ""},
		{"no card, 4 GB", Hardware{RAMBytes: 4 * gib}, "", "", "Needs 8 GB of memory."},
		{"largest card counts", Hardware{RAMBytes: 8 * gib, GPUs: []GPUInfo{{TotalMiB: 2048}, {TotalMiB: 24576}}}, "big", "gpu", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			options, choice := rankModels(models, c.hw)
			if len(options) != 2 || options[0].PackID != "big" {
				t.Fatalf("options should list both, largest first: %+v", options)
			}
			switch {
			case c.wantID == "" && choice != nil:
				t.Fatalf("got choice %+v, want none", choice)
			case c.wantID != "" && (choice == nil || choice.PackID != c.wantID || choice.Mode != c.wantMode):
				t.Fatalf("got choice %+v, want %s in %s mode", choice, c.wantID, c.wantMode)
			}
			if options[1].Needs != c.smallNeeds {
				t.Errorf("small needs %q, want %q", options[1].Needs, c.smallNeeds)
			}
		})
	}
}

// writeProbeLibrary writes a library with a small model and a runtime pack
// whose checksums are real, so verifyChecksums can pass or fail for real.
func writeProbeLibrary(t *testing.T, tamper bool) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "packs", "model", "content", "model.gguf"), "GGUF fake model")
	writeJSONFile(t, filepath.Join(root, "packs", "model", "pack.json"), map[string]any{
		"schemaVersion": 1, "packId": "model", "title": "Model", "format": "llm",
		"entrypoint": "content/model.gguf",
		"files":      []map[string]any{{"path": "content/model.gguf", "sizeBytes": len("GGUF fake model")}},
		"viewer": map[string]any{"requirements": []map[string]any{
			{"mode": "gpu", "minVramGB": 4}, {"mode": "cpu", "minRamGB": 8},
		}},
	})

	files := map[string]string{
		"content/windows-x64/llama-server.exe": "MZ fake server",
		"content/windows-x64/ggml.dll":         "MZ fake dll",
	}
	var entries []map[string]any
	for path, content := range files {
		sum := sha256.Sum256([]byte(content))
		write(t, filepath.Join(root, "packs", "runtime", filepath.FromSlash(path)), content)
		entries = append(entries, map[string]any{"path": path, "sizeBytes": len(content), "sha256": hex.EncodeToString(sum[:])})
	}
	if tamper {
		// Same size, different bytes: only the checksum can catch it.
		write(t, filepath.Join(root, "packs", "runtime", "content", "windows-x64", "ggml.dll"), "MZ evil dll")
	}
	writeJSONFile(t, filepath.Join(root, "packs", "runtime", "pack.json"), map[string]any{
		"schemaVersion": 1, "packId": "runtime", "title": "Runtime", "format": "llm-runtime",
		"entrypoint": "content/windows-x64/llama-server.exe",
		"files":      entries,
		"viewer":     map[string]any{"platforms": map[string]string{"windows-x64": "content/windows-x64/llama-server.exe"}},
	})
	writeJSONFile(t, filepath.Join(root, "library.json"), map[string]any{
		"schemaVersion": 1, "libraryId": "test",
		"packs": []string{"packs/model/pack.json", "packs/runtime/pack.json"},
	})
	return root
}

// fakeProbe records whether the runtime was run.
func fakeProbe(ran *bool, devices string, err error) hwProbe {
	return hwProbe{
		totalRAM: func() (uint64, error) { return 16 * gib, nil },
		listDevices: func(_ context.Context, exe string) (string, error) {
			*ran = true
			if !strings.HasSuffix(filepath.ToSlash(exe), "packs/runtime/content/windows-x64/llama-server.exe") {
				return "", errors.New("wrong program: " + exe)
			}
			return devices, err
		},
	}
}

func TestBuildLLMStatus(t *testing.T) {
	t.Run("picks gpu mode on a machine with a card", func(t *testing.T) {
		var ran bool
		lib := Scan(writeProbeLibrary(t, false))
		st := buildLLMStatus(context.Background(), lib, "windows-x64", fakeProbe(&ran, "  Vulkan0: Card (8192 MiB, 8000 MiB free)\n", nil))
		if !ran || !st.RuntimeOK || st.Choice == nil || st.Choice.PackID != "model" || st.Choice.Mode != "gpu" {
			t.Fatalf("got %+v", st)
		}
		if len(st.Problems) != 0 || st.Hardware.RAMBytes != 16*gib || len(st.Hardware.GPUs) != 1 {
			t.Errorf("got %+v", st)
		}
	})

	t.Run("tampered runtime is never run", func(t *testing.T) {
		var ran bool
		lib := Scan(writeProbeLibrary(t, true))
		if p := lib.FindPack("runtime"); p == nil || p.Status != StatusOK {
			t.Fatalf("a same-size change still scans as ok; the checksum check is what stops it: %+v", p)
		}
		st := buildLLMStatus(context.Background(), lib, "windows-x64", fakeProbe(&ran, "", nil))
		if ran {
			t.Fatal("a runtime that fails its checksums must not be started")
		}
		if st.RuntimeOK || st.Choice != nil || !strings.Contains(strings.Join(st.Problems, "\n"), "safety check") {
			t.Fatalf("got %+v", st)
		}
	})

	t.Run("device listing fails: processor only", func(t *testing.T) {
		var ran bool
		lib := Scan(writeProbeLibrary(t, false))
		st := buildLLMStatus(context.Background(), lib, "windows-x64", fakeProbe(&ran, "", errors.New("exit status 1")))
		if st.Choice == nil || st.Choice.Mode != "cpu" || !strings.Contains(strings.Join(st.Problems, "\n"), "processor only") {
			t.Fatalf("got %+v", st)
		}
	})

	t.Run("no program for this platform", func(t *testing.T) {
		var ran bool
		lib := Scan(writeProbeLibrary(t, false))
		st := buildLLMStatus(context.Background(), lib, "linux-x64", fakeProbe(&ran, "", nil))
		if ran || st.RuntimeOK || st.Choice != nil || !strings.Contains(strings.Join(st.Problems, "\n"), "no program for this computer") {
			t.Fatalf("got %+v", st)
		}
	})

	t.Run("nothing installed", func(t *testing.T) {
		var ran bool
		st := buildLLMStatus(context.Background(), &Library{}, "windows-x64", fakeProbe(&ran, "", nil))
		joined := strings.Join(st.Problems, "\n")
		if ran || st.Choice != nil || !strings.Contains(joined, "runtime pack isn't installed") || !strings.Contains(joined, "No chat model") {
			t.Fatalf("got %+v", st)
		}
	})
}

func TestLLMStatusEndpointCachesUntilRescan(t *testing.T) {
	root := writeProbeLibrary(t, false)
	runs := 0
	s := &server{root: root, dev: true}
	s.lib = Scan(root)
	s.probe = hwProbe{
		totalRAM:    func() (uint64, error) { return 16 * gib, nil },
		listDevices: func(context.Context, string) (string, error) { runs++; return "", nil },
	}
	h := s.routes()
	for range 2 {
		if rec := do(t, h, "GET", "/api/llm/status", ""); rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
	}
	wantRuns := 1
	if platformKeyFor(runtime.GOOS, runtime.GOARCH) != "windows-x64" {
		wantRuns = 0 // the test runtime only has a Windows program
	}
	if runs != wantRuns {
		t.Fatalf("probe ran %d times for two requests, want %d (cached)", runs, wantRuns)
	}
	do(t, h, "POST", "/api/rescan", "")
	do(t, h, "GET", "/api/llm/status", "")
	if runs != 2*wantRuns {
		t.Fatalf("after a rescan the probe should run again: %d runs", runs)
	}
}
