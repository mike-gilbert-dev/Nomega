package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The LLM runner starts the runtime pack's llama-server with the chosen model
// on a private loopback port, and passes Chat requests on to it.
//
// llama-server listens on 127.0.0.1 only and requires a random API key that
// only this process knows, so other programs on the computer can't use it;
// the browser reaches it only through POST /api/llm/chat, behind the app's
// own session check. The child process is tied to this one (llmproc_*.go) so
// it can't outlive the launcher holding gigabytes of memory.

// Runner states.
const (
	RunnerStopped  = "stopped"
	RunnerStarting = "starting" // loading the model; this can take a minute from a USB drive
	RunnerReady    = "ready"
	RunnerFailed   = "failed"
)

// llmLoadTimeout is how long a model may take to load before the runner gives
// up. A 17 GB model from a slow USB drive needs several minutes.
var llmLoadTimeout = 10 * time.Minute

// RunnerInfo is the runner's state as the UI sees it.
type RunnerInfo struct {
	State   string `json:"state"`
	PackID  string `json:"packId,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// llmLaunch is everything needed to start llama-server.
type llmLaunch struct {
	Exe           string // verified llama-server program
	Model         string // the .gguf file
	PackID        string
	Mode          string // gpu, split or cpu
	ContextTokens int    // 0 = the model's default
}

type llmRunner struct {
	mu   sync.Mutex
	info RunnerInfo
	cmd  *exec.Cmd
	done chan struct{} // closed when the process has exited
	base string        // e.g. http://127.0.0.1:53817
	key  string
	gen  int // bumped on every start and stop, so stale goroutines can't change newer state
	log  *tailBuffer
}

func (r *llmRunner) status() RunnerInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.info.State == "" {
		return RunnerInfo{State: RunnerStopped}
	}
	return r.info
}

// endpoint returns where to reach llama-server, if it is ready.
func (r *llmRunner) endpoint() (base, key string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.base, r.key, r.info.State == RunnerReady
}

// llamaArgs builds the command line. The API key is passed in the
// environment instead, where other users' process listings can't see it.
func llamaArgs(l llmLaunch, port int) []string {
	args := []string{
		"--model", l.Model,
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(port),
		"--parallel", "1", // one person chatting: don't reserve memory for more
		"--no-webui",
		// Read the whole model into memory instead of mapping the file, so
		// unplugging the drive mid-chat can't crash the runtime.
		"--load-mode", "none",
	}
	if l.ContextTokens > 0 {
		args = append(args, "--ctx-size", strconv.Itoa(l.ContextTokens))
	}
	if l.Mode == LLMModeCPU {
		args = append(args, "--device", "none")
	}
	// gpu and split: llama.cpp's --fit (on by default) puts as many layers
	// on the graphics card as fit and the rest in system memory.
	return args
}

// start launches llama-server unless it is already running or starting with
// the same model. It returns once the process has started; the model loads
// in the background (watch status()).
func (r *llmRunner) start(l llmLaunch) error {
	r.mu.Lock()
	if (r.info.State == RunnerStarting || r.info.State == RunnerReady) && r.info.PackID == l.PackID {
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()
	r.stop() // a different model, or a failed run

	port, err := freePort()
	if err != nil {
		return fmt.Errorf("no free local port for Chat: %v", err)
	}
	key := randomToken()
	logs := newTailBuffer(40)
	cmd := exec.Command(l.Exe, llamaArgs(l, port)...)
	cmd.Dir = filepath.Dir(l.Exe)
	cmd.Env = append(browserEnv(os.Environ()), "LLAMA_ARG_API_KEY="+key)
	cmd.Stdout, cmd.Stderr = logs, logs
	prepareChild(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("the Chat runtime couldn't be started: %v", err)
	}
	if err := tieChildToUs(cmd); err != nil {
		// Still usable; it just might outlive a crashed launcher.
		fmt.Println("Note: Chat runtime is not tied to the launcher:", err)
	}

	r.mu.Lock()
	r.gen++
	gen := r.gen
	done := make(chan struct{})
	r.cmd, r.done, r.log = cmd, done, logs
	r.base, r.key = "http://127.0.0.1:"+strconv.Itoa(port), key
	r.info = RunnerInfo{State: RunnerStarting, PackID: l.PackID, Mode: l.Mode}
	base := r.base
	r.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		close(done)
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.gen == gen && r.info.State != RunnerStopped {
			r.info.State = RunnerFailed
			r.info.Problem = "Chat stopped unexpectedly. " + explainLog(logs.lines())
		}
	}()
	go r.waitReady(gen, base, done)
	return nil
}

// waitReady polls llama-server's /health until the model has loaded.
func (r *llmRunner) waitReady(gen int, base string, done chan struct{}) {
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(llmLoadTimeout)
	for time.Now().Before(deadline) {
		select {
		case <-done:
			return // the Wait goroutine reports why
		case <-time.After(300 * time.Millisecond):
		}
		resp, err := client.Get(base + "/health")
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			r.mu.Lock()
			if r.gen == gen && r.info.State == RunnerStarting {
				r.info.State = RunnerReady
			}
			r.mu.Unlock()
			return
		}
	}
	r.mu.Lock()
	stale := r.gen != gen
	if !stale {
		r.info = RunnerInfo{State: RunnerFailed, PackID: r.info.PackID, Mode: r.info.Mode,
			Problem: fmt.Sprintf("The model didn't finish loading within %s. The drive may be too slow, or the computer short of memory.", llmLoadTimeout)}
		r.gen++ // the exit that follows the kill is expected
		_ = r.cmd.Process.Kill()
	}
	r.mu.Unlock()
}

// stop ends llama-server, if it is running, and waits briefly for it to go.
func (r *llmRunner) stop() {
	r.mu.Lock()
	cmd, done := r.cmd, r.done
	r.gen++
	r.cmd, r.done, r.base, r.key = nil, nil, "", ""
	r.info = RunnerInfo{State: RunnerStopped}
	r.mu.Unlock()
	if cmd == nil {
		return
	}
	_ = cmd.Process.Kill()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// explainLog turns llama-server's last log lines into a short hint.
func explainLog(lines []string) string {
	joined := strings.ToLower(strings.Join(lines, "\n"))
	switch {
	case strings.Contains(joined, "out of memory") || strings.Contains(joined, "failed to allocate"):
		return "The computer ran out of memory for this model."
	case strings.Contains(joined, "failed to load model") || strings.Contains(joined, "error loading model"):
		return "The model file couldn't be loaded. Copy the model pack to the drive again."
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return "Last message from the runtime: " + l
		}
	}
	return ""
}

// tailBuffer keeps the last n lines written to it (llama-server's log), for
// explaining failures. It is safe for concurrent writes.
type tailBuffer struct {
	mu      sync.Mutex
	n       int
	partial string
	buf     []string
}

func newTailBuffer(n int) *tailBuffer { return &tailBuffer{n: n} }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	parts := strings.Split(t.partial+strings.ReplaceAll(string(p), "\r", ""), "\n")
	t.partial = parts[len(parts)-1]
	t.buf = append(t.buf, parts[:len(parts)-1]...)
	if over := len(t.buf) - t.n; over > 0 {
		t.buf = append([]string(nil), t.buf[over:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := append([]string(nil), t.buf...)
	if t.partial != "" {
		out = append(out, t.partial)
	}
	if len(out) > t.n {
		out = out[len(out)-t.n:]
	}
	return out
}

// ---- Server ----

// launchFor works out how to start Chat from the current status: the chosen
// model, its file and settings, and the runtime program (checksums verified
// again, since the drive may have changed since the status was cached).
func (s *server) launchFor(st *LLMStatus) (llmLaunch, error) {
	if st.Choice == nil {
		if len(st.Problems) > 0 {
			return llmLaunch{}, errors.New(st.Problems[0])
		}
		return llmLaunch{}, errors.New("No chat model can run on this computer.")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var rt, model *Pack
	for _, p := range s.lib.Packs {
		if p.Status != StatusOK || p.Manifest == nil {
			continue
		}
		switch {
		case p.Manifest.Format == FormatLLMRuntime && rt == nil:
			rt = p
		case p.Manifest.Format == FormatLLM && p.Manifest.PackID == st.Choice.PackID:
			model = p
		}
	}
	if model == nil {
		return llmLaunch{}, errors.New("The chosen model pack is no longer in the library. Press Rescan.")
	}
	modelFile, ok := model.files[model.Manifest.Entrypoint]
	if !ok {
		return llmLaunch{}, errors.New("The model file is missing. Copy the model pack to the drive again.")
	}
	exe, err := runtimeProgram(rt, st.Platform)
	if err != nil {
		return llmLaunch{}, err
	}
	settings, _ := modelSettings(model.Manifest)
	return llmLaunch{Exe: exe, Model: modelFile, PackID: model.Manifest.PackID, Mode: st.Choice.Mode, ContextTokens: settings.ContextTokens}, nil
}

// handleLLMStart starts Chat with the chosen model. It answers at once; the
// UI polls GET /api/llm/status until runner.state is "ready" or "failed".
func (s *server) handleLLMStart(w http.ResponseWriter, r *http.Request) {
	l, err := s.launchFor(s.llmStatus(false))
	if err == nil {
		err = s.runner.start(l)
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		writeJSON(w, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, s.runner.status())
}

func (s *server) handleLLMStop(w http.ResponseWriter, r *http.Request) {
	s.runner.stop()
	writeJSON(w, s.runner.status())
}

// maxChatRequest bounds a chat request body (the conversation so far).
const maxChatRequest = 8 << 20

// handleLLMChat passes an OpenAI-style chat completion request on to
// llama-server, streaming the answer back as it is generated.
func (s *server) handleLLMChat(w http.ResponseWriter, r *http.Request) {
	base, key, ok := s.runner.endpoint()
	if !ok {
		http.Error(w, "Chat isn't running yet. Start it and wait until the model has loaded.", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxChatRequest)
	host := strings.TrimPrefix(base, "http://")
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = host
			pr.Out.URL.Path = "/v1/chat/completions"
			pr.Out.URL.RawPath = ""
			pr.Out.URL.RawQuery = ""
			pr.Out.Host = host
			// Only what llama-server needs: never the app's session cookie.
			for _, h := range []string{"Cookie", "Origin", "Referer", "Authorization"} {
				pr.Out.Header.Del(h)
			}
			pr.Out.Header.Set("Authorization", "Bearer "+key)
		},
		FlushInterval: -1, // stream each generated token straight through
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return // the user closed the page or stopped the answer
			}
			http.Error(w, "Chat stopped responding. Try again, or restart Chat.", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}
