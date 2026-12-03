package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
)

// Local LLM packs (see claude/llm-module-design.md in the project notes).
//
// Two formats work together:
//
//   - "llm-runtime": the llama.cpp llama-server program for each platform.
//     This is the first pack the app will ever *execute*, so every file must
//     carry a SHA-256 checksum. The runner verifies them before starting it.
//   - "llm": one model (a .gguf file) plus the hardware it needs.
//
// Neither format is opened in a viewer or served over /content/: the files
// are only ever used by the server's LLM runner.

const (
	FormatLLM        = "llm"
	FormatLLMRuntime = "llm-runtime"
)

// isLLMFormat reports whether a pack format belongs to the LLM module.
func isLLMFormat(format string) bool {
	return format == FormatLLM || format == FormatLLMRuntime
}

// ---- "llm" packs ----

// LLMModelSettings is the viewer block of an "llm" pack.
type LLMModelSettings struct {
	Family        string           `json:"family,omitempty"`
	ContextTokens int              `json:"contextTokens,omitempty"`
	Requirements  []LLMRequirement `json:"requirements"`
}

// LLMRequirement is one way a model can run, with the hardware that needs.
// Requirements are listed best first; the app uses the first that fits.
type LLMRequirement struct {
	Mode      string  `json:"mode"`                // "gpu", "split" (GPU + system RAM) or "cpu"
	MinVramGB float64 `json:"minVramGB,omitempty"` // graphics memory
	MinRamGB  float64 `json:"minRamGB,omitempty"`  // system memory
}

const (
	LLMModeGPU   = "gpu"
	LLMModeSplit = "split"
	LLMModeCPU   = "cpu"
)

const (
	minContextTokens = 512
	maxContextTokens = 1 << 20
	maxMemoryGB      = 4096 // anything above this is a typo, not a real machine
)

// ---- "llm-runtime" packs ----

// LLMRuntimeSettings is the viewer block of an "llm-runtime" pack: which
// declared file is the llama-server program on each platform.
type LLMRuntimeSettings struct {
	Platforms map[string]string `json:"platforms"`
}

// llmPlatforms are the platform keys a runtime pack may provide. They match
// the launchers the build produces.
var llmPlatforms = map[string]bool{
	"windows-x64": true,
	"macos-arm64": true,
	"macos-x64":   true,
	"linux-x64":   true,
}

var sha256Pattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// validateFormat runs format-specific manifest checks. It returns problems
// that make the pack invalid. Formats without extra rules return nothing.
func validateFormat(m *PackManifest) []string {
	switch m.Format {
	case FormatLLM:
		return validateLLMModel(m)
	case FormatLLMRuntime:
		return validateLLMRuntime(m)
	}
	return nil
}

func validateLLMModel(m *PackManifest) []string {
	var problems []string
	if m.Entrypoint != "" && !strings.HasSuffix(strings.ToLower(m.Entrypoint), ".gguf") {
		problems = append(problems, fmt.Sprintf("entrypoint %q should be the model's .gguf file.", m.Entrypoint))
	}

	var s LLMModelSettings
	if len(m.Viewer) == 0 {
		return append(problems, "viewer.requirements is required for llm packs (the hardware the model needs).")
	}
	if err := json.Unmarshal(m.Viewer, &s); err != nil {
		return append(problems, fmt.Sprintf("viewer settings are not valid: %v", err))
	}
	if s.ContextTokens != 0 && (s.ContextTokens < minContextTokens || s.ContextTokens > maxContextTokens) {
		problems = append(problems, fmt.Sprintf("viewer.contextTokens must be between %d and %d.", minContextTokens, maxContextTokens))
	}
	if len(s.Requirements) == 0 {
		problems = append(problems, "viewer.requirements must list at least one way to run the model.")
	}
	for i, r := range s.Requirements {
		where := fmt.Sprintf("viewer.requirements[%d]", i)
		if r.MinVramGB < 0 || r.MinRamGB < 0 || r.MinVramGB > maxMemoryGB || r.MinRamGB > maxMemoryGB {
			problems = append(problems, fmt.Sprintf("%s has a memory value out of range.", where))
			continue
		}
		switch r.Mode {
		case LLMModeGPU:
			if r.MinVramGB <= 0 {
				problems = append(problems, fmt.Sprintf("%s (gpu) needs minVramGB.", where))
			}
		case LLMModeSplit:
			if r.MinVramGB <= 0 || r.MinRamGB <= 0 {
				problems = append(problems, fmt.Sprintf("%s (split) needs both minVramGB and minRamGB.", where))
			}
		case LLMModeCPU:
			if r.MinRamGB <= 0 {
				problems = append(problems, fmt.Sprintf("%s (cpu) needs minRamGB.", where))
			}
		default:
			problems = append(problems, fmt.Sprintf("%s mode must be \"gpu\", \"split\" or \"cpu\".", where))
		}
	}
	return problems
}

func validateLLMRuntime(m *PackManifest) []string {
	var problems []string

	// Every file must have a checksum: these are programs the app will run.
	declared := map[string]bool{}
	for _, f := range m.Files {
		declared[f.Path] = true
		if !sha256Pattern.MatchString(f.SHA256) {
			problems = append(problems, fmt.Sprintf("File %s needs a sha256 checksum (64 hex digits), because llm-runtime files are programs.", f.Path))
		}
	}

	var s LLMRuntimeSettings
	if len(m.Viewer) == 0 {
		return append(problems, "viewer.platforms is required for llm-runtime packs.")
	}
	if err := json.Unmarshal(m.Viewer, &s); err != nil {
		return append(problems, fmt.Sprintf("viewer settings are not valid: %v", err))
	}
	if len(s.Platforms) == 0 {
		problems = append(problems, "viewer.platforms must name the llama-server program for at least one platform.")
	}
	platforms := make([]string, 0, len(s.Platforms))
	for platform := range s.Platforms {
		platforms = append(platforms, platform)
	}
	sort.Strings(platforms) // stable problem order
	for _, platform := range platforms {
		path := s.Platforms[platform]
		if !llmPlatforms[platform] {
			problems = append(problems, fmt.Sprintf("viewer.platforms has an unknown platform %q (use windows-x64, macos-arm64, macos-x64 or linux-x64).", platform))
			continue
		}
		if !declared[path] {
			problems = append(problems, fmt.Sprintf("viewer.platforms[%q] points to %q, which is not listed in files.", platform, path))
		}
	}
	return problems
}

// ---- Helpers for packs that passed validation ----

func unmarshalViewer(m *PackManifest, v any) error {
	if len(m.Viewer) == 0 {
		return errors.New("no viewer settings")
	}
	return json.Unmarshal(m.Viewer, v)
}

func modelSettings(m *PackManifest) (LLMModelSettings, error) {
	var s LLMModelSettings
	err := unmarshalViewer(m, &s)
	return s, err
}

// verifyChecksums hashes every file of an ok pack that declares a sha256 and
// compares it. Runtime packs declare one for every file (validateLLMRuntime),
// so this must pass before any of their programs is started.
func verifyChecksums(p *Pack) error {
	for _, f := range p.Manifest.Files {
		if f.SHA256 == "" {
			continue
		}
		abs, ok := p.files[f.Path]
		if !ok {
			return fmt.Errorf("%s is missing", f.Path)
		}
		sum, err := fileSHA256(abs)
		if err != nil {
			return fmt.Errorf("%s can't be read: %v", f.Path, err)
		}
		if !strings.EqualFold(sum, f.SHA256) {
			return fmt.Errorf("%s has changed since the pack was made", f.Path)
		}
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
