package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for llama-server: the runner tests
// start it as a child with FAKE_LLAMA_SERVER=1.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_LLAMA_SERVER") == "1" {
		fakeLlamaServer()
		return
	}
	os.Exit(m.Run())
}

// fakeLlamaServer behaves like llama-server as far as the runner can tell.
// FAKE_LLAMA_MODE: "" (works), "crash" (fails to load) or "hang" (never ready).
func fakeLlamaServer() {
	args := os.Args[1:]
	if f := os.Getenv("FAKE_LLAMA_ARGS_FILE"); f != "" {
		_ = os.WriteFile(f, []byte(strings.Join(args, "\n")), 0o644)
	}
	port := ""
	for i, a := range args {
		if a == "--port" && i+1 < len(args) {
			port = args[i+1]
		}
	}
	switch os.Getenv("FAKE_LLAMA_MODE") {
	case "crash":
		fmt.Fprintln(os.Stderr, "llama_model_load: error loading model: tensor data is not within file bounds")
		os.Exit(1)
	}
	key := os.Getenv("LLAMA_ARG_API_KEY")
	readyAt := time.Now().Add(300 * time.Millisecond) // "loading the model"
	hang := os.Getenv("FAKE_LLAMA_MODE") == "hang"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if hang || time.Now().Before(readyAt) {
			http.Error(w, `{"error":"Loading model"}`, http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case key == "" || r.Header.Get("Authorization") != "Bearer "+key:
			http.Error(w, "invalid api key", http.StatusUnauthorized)
			return
		case r.Header.Get("Cookie") != "":
			http.Error(w, "the app's cookie must not reach llama-server", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, tok := range []string{"Hel", "lo"} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", tok)
			w.(http.Flusher).Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	_ = http.ListenAndServe("127.0.0.1:"+port, mux)
}

func testExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func waitRunner(t *testing.T, r *llmRunner, want string) RunnerInfo {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if st := r.status(); st.State == want {
			return st
		} else if st.State != RunnerStarting {
			t.Fatalf("runner is %+v, want %s", st, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("runner still %+v, want %s", r.status(), want)
	return RunnerInfo{}
}

func TestRunnerStartChatStop(t *testing.T) {
	t.Setenv("FAKE_LLAMA_SERVER", "1")
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	t.Setenv("FAKE_LLAMA_ARGS_FILE", argsFile)

	s := &server{dev: true, lib: &Library{}}
	defer s.runner.stop()
	if err := s.runner.start(llmLaunch{Exe: testExe(t), Model: "model.gguf", PackID: "m", Mode: LLMModeCPU, ContextTokens: 8192}); err != nil {
		t.Fatal(err)
	}
	waitRunner(t, &s.runner, RunnerReady)

	args, _ := os.ReadFile(argsFile)
	got := strings.ReplaceAll(string(args), "\n", " ")
	for _, want := range []string{"--model model.gguf", "--host 127.0.0.1", "--load-mode none", "--ctx-size 8192", "--device none", "--no-webui"} {
		if !strings.Contains(got, want) {
			t.Errorf("command line %q should contain %q", got, want)
		}
	}
	if _, key, _ := s.runner.endpoint(); strings.Contains(got, key) {
		t.Error("the API key must not be on the command line")
	}
	if err := tieChildToUs(s.runner.cmd); err != nil {
		t.Errorf("tying the runtime to the launcher: %v", err)
	}

	req := httptest.NewRequest("POST", "/api/llm/chat", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	req.Header.Set("Cookie", "olib_session=secret")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Hel"`) || !strings.Contains(rec.Body.String(), "[DONE]") {
		t.Fatalf("chat: %d %q", rec.Code, rec.Body.String())
	}

	done := s.runner.done
	s.runner.stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("llama-server still running after stop")
	}
	if st := s.runner.status(); st.State != RunnerStopped {
		t.Errorf("after stop: %+v", st)
	}
	if rec := do(t, s.routes(), "POST", "/api/llm/chat", "{}"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("chat after stop: %d, want 503", rec.Code)
	}
}

func TestRunnerReportsLoadFailure(t *testing.T) {
	t.Setenv("FAKE_LLAMA_SERVER", "1")
	t.Setenv("FAKE_LLAMA_MODE", "crash")
	var r llmRunner
	defer r.stop()
	if err := r.start(llmLaunch{Exe: testExe(t), Model: "model.gguf", PackID: "m", Mode: LLMModeGPU}); err != nil {
		t.Fatal(err)
	}
	st := waitRunner(t, &r, RunnerFailed)
	if !strings.Contains(st.Problem, "couldn't be loaded") {
		t.Errorf("problem %q should explain the model failed to load", st.Problem)
	}
}

func TestRunnerGivesUpOnSlowLoad(t *testing.T) {
	t.Setenv("FAKE_LLAMA_SERVER", "1")
	t.Setenv("FAKE_LLAMA_MODE", "hang")
	old := llmLoadTimeout
	llmLoadTimeout = time.Second
	defer func() { llmLoadTimeout = old }()

	var r llmRunner
	defer r.stop()
	if err := r.start(llmLaunch{Exe: testExe(t), Model: "model.gguf", PackID: "m", Mode: LLMModeGPU}); err != nil {
		t.Fatal(err)
	}
	done := r.done
	st := waitRunner(t, &r, RunnerFailed)
	if !strings.Contains(st.Problem, "didn't finish loading") {
		t.Errorf("problem %q", st.Problem)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a runtime that never loaded should have been ended")
	}
	if st := r.status(); st.State != RunnerFailed {
		t.Errorf("the expected exit after the kill should not change the problem: %+v", st)
	}
}

func TestTailBuffer(t *testing.T) {
	b := newTailBuffer(2)
	fmt.Fprint(b, "one\r\ntwo\nthr")
	fmt.Fprint(b, "ee\nfour")
	if got := strings.Join(b.lines(), "|"); got != "three|four" {
		t.Errorf("got %q", got)
	}
}

// TestLLMStartEndpoint goes the whole way: a library whose runtime pack holds
// (a copy of) the fake llama-server with real checksums, started through the
// API with the model the probe picked.
func TestLLMStartEndpoint(t *testing.T) {
	platform := platformKeyFor(runtime.GOOS, runtime.GOARCH)
	if platform == "" {
		t.Skip("no runtime platform key for", runtime.GOOS, runtime.GOARCH)
	}
	t.Setenv("FAKE_LLAMA_SERVER", "1")
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	t.Setenv("FAKE_LLAMA_ARGS_FILE", argsFile)

	root := t.TempDir()
	name := "llama-server"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	program, err := os.ReadFile(testExe(t))
	if err != nil {
		t.Fatal(err)
	}
	rel := "content/" + platform + "/" + name
	abs := filepath.Join(root, "packs", "runtime", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, program, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(program)
	writeJSONFile(t, filepath.Join(root, "packs", "runtime", "pack.json"), map[string]any{
		"schemaVersion": 1, "packId": "runtime", "title": "Runtime", "format": "llm-runtime",
		"entrypoint": rel,
		"files":      []map[string]any{{"path": rel, "sizeBytes": len(program), "sha256": hex.EncodeToString(sum[:])}},
		"viewer":     map[string]any{"platforms": map[string]string{platform: rel}},
	})
	write(t, filepath.Join(root, "packs", "model", "content", "model.gguf"), "GGUF fake model")
	writeJSONFile(t, filepath.Join(root, "packs", "model", "pack.json"), map[string]any{
		"schemaVersion": 1, "packId": "model", "title": "Model", "format": "llm",
		"entrypoint": "content/model.gguf",
		"files":      []map[string]any{{"path": "content/model.gguf", "sizeBytes": len("GGUF fake model")}},
		"viewer": map[string]any{"contextTokens": 4096, "requirements": []map[string]any{
			{"mode": "gpu", "minVramGB": 4}, {"mode": "cpu", "minRamGB": 8},
		}},
	})
	writeJSONFile(t, filepath.Join(root, "library.json"), map[string]any{
		"schemaVersion": 1, "libraryId": "test", "packs": []string{"packs/runtime/pack.json", "packs/model/pack.json"},
	})

	s := &server{root: root, dev: true}
	s.lib = Scan(root)
	defer s.runner.stop()
	s.probe = hwProbe{ // a computer without a graphics card
		totalRAM:    func() (uint64, error) { return 16 * gib, nil },
		listDevices: func(context.Context, string) (string, error) { return "Available devices:\n", nil },
	}
	h := s.routes()

	if rec := do(t, h, "POST", "/api/llm/start", ""); rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	waitRunner(t, &s.runner, RunnerReady)

	var st struct {
		Choice *ModelOption `json:"choice"`
		Runner RunnerInfo   `json:"runner"`
	}
	rec := do(t, h, "GET", "/api/llm/status", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Runner.State != RunnerReady || st.Runner.PackID != "model" || st.Runner.Mode != LLMModeCPU {
		t.Errorf("status runner %+v", st.Runner)
	}
	args, _ := os.ReadFile(argsFile)
	if got := string(args); !strings.Contains(got, "model.gguf") || !strings.Contains(got, "4096") {
		t.Errorf("command line %q should use the model file and its context size", got)
	}
	if rec := do(t, h, "POST", "/api/llm/stop", ""); rec.Code != 200 || s.runner.status().State != RunnerStopped {
		t.Errorf("stop: %d %+v", rec.Code, s.runner.status())
	}
}

func TestLLMStartWithoutModel(t *testing.T) {
	s := &server{root: t.TempDir(), dev: true, lib: &Library{}}
	s.probe = hwProbe{
		totalRAM:    func() (uint64, error) { return 16 * gib, nil },
		listDevices: func(context.Context, string) (string, error) { return "", nil },
	}
	rec := do(t, s.routes(), "POST", "/api/llm/start", "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "isn't installed") {
		t.Fatalf("start with nothing installed: %d %s", rec.Code, rec.Body)
	}
}
