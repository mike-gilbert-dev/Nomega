package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Hardware probe and model choice for Chat.
//
// System memory comes from the operating system (hwprobe_<os>.go). Graphics
// cards come from the runtime pack itself: `llama-server --list-devices`
// reports exactly the devices llama.cpp can use, with their memory, so there
// is no separate GPU detection to keep in step with it.

// GPUInfo is one device llama.cpp can run a model on.
type GPUInfo struct {
	ID       string `json:"id"` // llama.cpp's device name, e.g. "Vulkan0"
	Name     string `json:"name"`
	TotalMiB int64  `json:"totalMiB"`
	FreeMiB  int64  `json:"freeMiB"`
}

// Hardware is what the probe found.
type Hardware struct {
	RAMBytes uint64    `json:"ramBytes"` // 0 if it couldn't be read
	GPUs     []GPUInfo `json:"gpus"`
}

// ModelOption is one installed model and whether it fits this computer.
type ModelOption struct {
	PackID    string `json:"packId"`
	Title     string `json:"title"`
	SizeBytes int64  `json:"sizeBytes"`
	Mode      string `json:"mode,omitempty"`  // the first requirement that fits: gpu, split or cpu
	Needs     string `json:"needs,omitempty"` // when it doesn't fit, what it would need, in plain words
	// ContextTokens is how much conversation the model is started with (0 =
	// the model's own default); Chat trims older messages to fit.
	ContextTokens int `json:"contextTokens,omitempty"`
}

// LLMStatus is what GET /api/llm/status reports.
type LLMStatus struct {
	Platform  string        `json:"platform"`  // e.g. "windows-x64"; empty if no runtime is built for it
	RuntimeOK bool          `json:"runtimeOk"` // the runtime pack is present, has a program for this platform and passed its checksums
	Hardware  Hardware      `json:"hardware"`
	Models    []ModelOption `json:"models"` // largest first
	Choice    *ModelOption  `json:"choice"` // the model Chat will use, or null
	Problems  []string      `json:"problems"`
}

// ---- Parsing ----

// deviceLine matches one device in `llama-server --list-devices` output, e.g.
//
//	Vulkan0: NVIDIA GeForce RTX 3090 (24539 MiB, 23752 MiB free)
var deviceLine = regexp.MustCompile(`^\s*([A-Za-z][A-Za-z0-9_-]*):\s+(.+?)\s+\((\d+) MiB, (\d+) MiB free\)\s*$`)

// parseListDevices reads the devices out of `llama-server --list-devices`.
// llama.cpp also prints log lines to the same output; those are skipped. The
// processor is not listed: it is always available.
func parseListDevices(out string) []GPUInfo {
	gpus := []GPUInfo{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := deviceLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		total, err1 := strconv.ParseInt(m[3], 10, 64)
		free, err2 := strconv.ParseInt(m[4], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		gpus = append(gpus, GPUInfo{ID: m[1], Name: m[2], TotalMiB: total, FreeMiB: free})
	}
	return gpus
}

// parseMeminfo reads MemTotal from Linux's /proc/meminfo.
func parseMeminfo(data string) (uint64, error) {
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			kb, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil {
				return 0, fmt.Errorf("MemTotal is not a number: %q", fields[1])
			}
			return kb * 1024, nil
		}
	}
	return 0, errors.New("MemTotal not found")
}

// platformKeyFor maps Go's OS and architecture to the platform keys runtime
// packs use (see llmPlatforms). It returns "" for platforms without a build.
func platformKeyFor(goos, goarch string) string {
	osName := map[string]string{"windows": "windows", "darwin": "macos", "linux": "linux"}[goos]
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[goarch]
	key := osName + "-" + arch
	if osName == "" || arch == "" || !llmPlatforms[key] {
		return ""
	}
	return key
}

// ---- Choosing a model ----

// Devices report a little less than their labelled size (a 24 GB card shows
// about 24,539 MiB; a 16 GB computer often shows 15.9 GB), so memory is
// compared after rounding to the nearest whole GB.
func roundGB(bytes float64) float64 { return math.Round(bytes / (1 << 30)) }

func fits(r LLMRequirement, hw Hardware) bool {
	ramGB := roundGB(float64(hw.RAMBytes))
	// The largest single card: models are not split across cards for now.
	var vramGB float64
	for _, g := range hw.GPUs {
		vramGB = math.Max(vramGB, roundGB(float64(g.TotalMiB)*(1<<20)))
	}
	switch r.Mode {
	case LLMModeGPU:
		return vramGB > 0 && vramGB >= r.MinVramGB
	case LLMModeSplit:
		return vramGB > 0 && vramGB >= r.MinVramGB && ramGB >= r.MinRamGB
	case LLMModeCPU:
		return ramGB >= r.MinRamGB
	}
	return false
}

func gb(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) + " GB" }

func describeRequirement(r LLMRequirement) string {
	switch r.Mode {
	case LLMModeGPU:
		return "a graphics card with " + gb(r.MinVramGB)
	case LLMModeSplit:
		return "a graphics card with " + gb(r.MinVramGB) + " and " + gb(r.MinRamGB) + " of memory"
	case LLMModeCPU:
		return gb(r.MinRamGB) + " of memory"
	}
	return "hardware this app doesn't recognise"
}

// rankModels lists the ok model packs largest first (a larger model is the
// more capable one) and picks the first that fits. Within a model, its
// requirements are listed best first, so the first that fits is the mode it
// runs in.
func rankModels(models []*Pack, hw Hardware) ([]ModelOption, *ModelOption) {
	sorted := append([]*Pack(nil), models...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].TotalBytes != sorted[j].TotalBytes {
			return sorted[i].TotalBytes > sorted[j].TotalBytes
		}
		return sorted[i].Manifest.PackID < sorted[j].Manifest.PackID
	})

	options := []ModelOption{}
	choice := -1
	for _, p := range sorted {
		o := ModelOption{PackID: p.Manifest.PackID, Title: p.Manifest.Title, SizeBytes: p.TotalBytes}
		settings, err := modelSettings(p.Manifest)
		if err == nil {
			o.ContextTokens = settings.ContextTokens
			for _, r := range settings.Requirements {
				if fits(r, hw) {
					o.Mode = r.Mode
					break
				}
			}
			if o.Mode == "" && len(settings.Requirements) > 0 {
				// The last requirement is the least demanding one.
				o.Needs = "Needs " + describeRequirement(settings.Requirements[len(settings.Requirements)-1]) + "."
			}
		}
		if o.Mode != "" && choice < 0 {
			choice = len(options)
		}
		options = append(options, o)
	}
	if choice < 0 {
		return options, nil
	}
	c := options[choice]
	return options, &c
}

// ---- Probing ----

// hwProbe holds the parts that touch the machine, so tests can replace them.
type hwProbe struct {
	totalRAM    func() (uint64, error)
	listDevices func(ctx context.Context, exe string) (string, error)
}

var systemProbe = hwProbe{totalRAM: totalRAM, listDevices: runListDevices}

// runListDevices runs `llama-server --list-devices`. Only call it on a
// program that has passed verifyChecksums.
func runListDevices(ctx context.Context, exe string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--list-devices")
	cmd.Dir = filepath.Dir(exe)
	cmd.Env = browserEnv(os.Environ()) // don't pass the launcher's own OLIB_ settings on
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("it didn't answer within 30 seconds")
		}
		return "", fmt.Errorf("%v (%s)", err, lastLine(string(out)))
	}
	return string(out), nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// buildLLMStatus checks what Chat has to work with: the runtime, the models
// and the hardware, and picks a model.
func buildLLMStatus(ctx context.Context, lib *Library, platform string, probe hwProbe) *LLMStatus {
	st := &LLMStatus{Platform: platform, Hardware: Hardware{GPUs: []GPUInfo{}}, Models: []ModelOption{}, Problems: []string{}}

	var models []*Pack
	var rt *Pack
	for _, p := range lib.Packs {
		if p.Status != StatusOK || p.Manifest == nil {
			continue
		}
		switch p.Manifest.Format {
		case FormatLLM:
			models = append(models, p)
		case FormatLLMRuntime:
			if rt == nil {
				rt = p
			}
		}
	}

	if ram, err := probe.totalRAM(); err != nil {
		st.Problems = append(st.Problems, fmt.Sprintf("Couldn't read how much memory this computer has: %v.", err))
	} else {
		st.Hardware.RAMBytes = ram
	}

	switch exe, err := runtimeProgram(rt, platform); {
	case err != nil:
		st.Problems = append(st.Problems, err.Error())
	default:
		st.RuntimeOK = true
		out, err := probe.listDevices(ctx, exe)
		if err != nil {
			st.Problems = append(st.Problems, fmt.Sprintf("Couldn't ask the Chat runtime about graphics cards: %v. Chat will use the processor only.", err))
		} else {
			st.Hardware.GPUs = parseListDevices(out)
		}
	}

	st.Models, st.Choice = rankModels(models, st.Hardware)
	switch {
	case len(models) == 0:
		st.Problems = append(st.Problems, "No chat model is installed. Add a model pack to the library.")
	case st.Choice == nil:
		st.Problems = append(st.Problems, "None of the installed chat models fits this computer. A smaller model pack may work.")
	}
	if !st.RuntimeOK {
		st.Choice = nil // a model that fits is no use without a runtime to run it
	}
	return st
}

// runtimeProgram finds the runtime pack's llama-server for this platform and
// checks every file of the pack against its SHA-256 before it may be run.
func runtimeProgram(rt *Pack, platform string) (string, error) {
	if rt == nil {
		return "", errors.New("The Chat runtime pack isn't installed, so Chat can't run.")
	}
	if platform == "" {
		return "", fmt.Errorf("Chat isn't available for this kind of computer (%s/%s) yet.", runtime.GOOS, runtime.GOARCH)
	}
	var s LLMRuntimeSettings
	if err := unmarshalViewer(rt.Manifest, &s); err != nil {
		return "", fmt.Errorf("The Chat runtime pack's settings can't be read: %v.", err)
	}
	path, ok := s.Platforms[platform]
	if !ok {
		return "", fmt.Errorf("The Chat runtime pack has no program for this computer (%s).", platform)
	}
	exe, ok := rt.files[path]
	if !ok {
		return "", fmt.Errorf("The Chat runtime program %s is missing.", path)
	}
	if err := verifyChecksums(rt); err != nil {
		return "", fmt.Errorf("The Chat runtime failed its safety check (%v), so it won't be started. Copy the %s pack to the drive again.", err, rt.Manifest.PackID)
	}
	return exe, nil
}

// ---- Server ----

// llmProbeCache keeps the last status: probing runs a program and hashes the
// runtime, so it is done on first use, after a rescan, or when asked.
type llmProbeCache struct {
	mu     sync.Mutex // also keeps two probes from running at once
	status *LLMStatus
}

func (c *llmProbeCache) reset() {
	c.mu.Lock()
	c.status = nil
	c.mu.Unlock()
}

// handleLLMStatus reports the (cached) probe and the runner's live state.
func (s *server) handleLLMStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, struct {
		*LLMStatus
		Runner RunnerInfo `json:"runner"`
	}{s.llmStatus(r.URL.Query().Has("refresh")), s.runner.status()})
}

// llmStatus returns the cached probe result, probing first if there is none
// or refresh is set.
func (s *server) llmStatus(refresh bool) *LLMStatus {
	s.llm.mu.Lock()
	defer s.llm.mu.Unlock()
	if s.llm.status == nil || refresh {
		s.mu.RLock()
		lib := s.lib
		s.mu.RUnlock()
		probe := s.probe
		if probe.totalRAM == nil {
			probe = systemProbe
		}
		// Not tied to the request: a closed browser tab shouldn't leave a
		// half-finished probe cached.
		s.llm.status = buildLLMStatus(context.Background(), lib, platformKeyFor(runtime.GOOS, runtime.GOARCH), probe)
	}
	return s.llm.status
}
