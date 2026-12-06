package main

// Custom packs made in the app from the user's own files (the "New pack"
// page). The browser uploads the files to the launcher, which copies them
// onto the drive under .incoming/<pack id>/content/, writes pack.json, checks
// the pack the same way a library scan does and moves it into packs/.
//
// One request: POST /api/packs/create, multipart/form-data with a "meta"
// part (JSON, first) followed by one "file" part per file, in the order
// listed in meta.files. Files are streamed to the drive, never held in
// memory, so a multi-gigabyte ZIM is fine. If the upload stops part way
// (tab closed, Cancel pressed, drive full), nothing is added and the
// partial copy is deleted.
//
// Supported to start with: PDF packs (one or more .pdf files) and ZIM packs
// (one .zim file). Custom packs never contain runnable code.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const (
	maxCustomFiles     = 200
	maxCustomMetaBytes = 64 << 10
	customSpareBytes   = 64 << 20 // left free on the drive after copying
	customIDPrefix     = "custom-"
)

// customPackMeta is what the New pack form sends.
type customPackMeta struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Category    string `json:"category"`
	Language    string `json:"language"`
	ContentDate string `json:"contentDate"`
	Source      Source `json:"source"`
	Files       []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	} `json:"files"`
}

type customPackResult struct {
	PackID string `json:"packId"`
	Title  string `json:"title"`
}

var (
	categoryPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9 -]{0,39}$`)
	languagePattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})?$`)
	datePattern     = regexp.MustCompile(`^\d{4}(-\d{2}(-\d{2})?)?$`)
)

// validate checks the form and returns the pack format, or a message for
// the user.
func (m *customPackMeta) validate() (format string, msg string) {
	m.Title = strings.TrimSpace(m.Title)
	m.Description = strings.TrimSpace(m.Description)
	m.Category = strings.ToLower(strings.TrimSpace(m.Category))
	m.Language = strings.TrimSpace(m.Language)
	m.ContentDate = strings.TrimSpace(m.ContentDate)
	switch {
	case m.Title == "":
		return "", "Give the pack a title."
	case len(m.Title) > 200:
		return "", "The title is too long (200 characters at most)."
	case len(m.Description) > 2000:
		return "", "The description is too long (2,000 characters at most)."
	case m.Category != "" && !categoryPattern.MatchString(m.Category):
		return "", "The category can only use letters, digits, spaces and dashes (40 characters at most)."
	case m.Language != "" && !languagePattern.MatchString(m.Language):
		return "", `The language should be a code like "en" or "es".`
	case m.ContentDate != "" && !datePattern.MatchString(m.ContentDate):
		return "", "The content date should look like 2026-12-06."
	case len(m.Files) == 0:
		return "", "Add at least one file."
	case len(m.Files) > maxCustomFiles:
		return "", fmt.Sprintf("A pack can have at most %d files.", maxCustomFiles)
	}
	for _, s := range []string{m.Source.Name, m.Source.URL, m.Source.License, m.Source.Attribution} {
		if len(s) > 500 {
			return "", "The source details are too long."
		}
	}
	if u := strings.TrimSpace(m.Source.URL); u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return "", "The source link should start with https://."
	}
	pdfs, zims := 0, 0
	for _, f := range m.Files {
		if f.Size <= 0 {
			return "", fmt.Sprintf("%s is empty.", f.Name)
		}
		switch strings.ToLower(filepath.Ext(f.Name)) {
		case ".pdf":
			pdfs++
		case ".zim":
			zims++
		default:
			return "", fmt.Sprintf("%s isn't a PDF or ZIM file. Packs can hold PDFs or one ZIM file for now.", f.Name)
		}
	}
	switch {
	case zims > 0 && (zims > 1 || pdfs > 0):
		return "", "A ZIM pack holds just one .zim file. Make a separate pack for each."
	case zims == 1:
		return "zim", ""
	}
	return "pdf", ""
}

// customFileName makes a safe, readable file name for the pack folder.
func customFileName(name string, taken map[string]bool) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	ext := strings.ToLower(filepath.Ext(name))
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	var b strings.Builder
	for _, r := range stem {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' || r == ' ':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	stem = strings.Trim(b.String(), " .")
	if stem == "" {
		stem = "file"
	}
	if len(stem) > 120 {
		stem = strings.TrimRight(stem[:120], " .")
	}
	candidate := stem + ext
	for i := 2; taken[strings.ToLower(candidate)]; i++ {
		candidate = fmt.Sprintf("%s (%d)%s", stem, i, ext)
	}
	taken[strings.ToLower(candidate)] = true
	return candidate
}

// plainLetters spells common accented letters without accents for pack IDs.
var plainLetters = func() map[rune]string {
	m := map[rune]string{'ß': "ss", 'æ': "ae", 'œ': "oe", 'ø': "o", 'ł': "l", 'đ': "d"}
	for plain, accented := range map[string]string{
		"a": "àáâãäåāăą", "c": "çćč", "e": "èéêëēėęě", "i": "ìíîïīį", "n": "ñńň",
		"o": "òóôõöōő", "u": "ùúûüūůű", "y": "ýÿ", "s": "śšş", "z": "źżž", "r": "ř", "t": "ť", "g": "ğ",
	} {
		for _, r := range accented {
			m[r] = plain
		}
	}
	return m
}()

// customPackSlug turns a title into the part of the pack ID after "custom-".
func customPackSlug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		plain, ok := plainLetters[r]
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
			dash = false
		case ok:
			b.WriteString(plain)
			dash = false
		case unicode.IsLetter(r) || unicode.IsMark(r):
			// Other scripts: left out of the ID (the title keeps them).
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if max := 64 - len(customIDPrefix) - 4; len(slug) > max { // room for "-999"
		slug = strings.Trim(slug[:max], "-")
	}
	if slug == "" {
		slug = "pack"
	}
	return slug
}

// reserveCustomPack picks an unused pack ID and creates its staging folder.
func (s *server) reserveCustomPack(title string) (id, dir string, err error) {
	base := customIDPrefix + customPackSlug(title)
	if err := os.MkdirAll(filepath.Join(s.root, incomingDir), 0o755); err != nil {
		return "", "", err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := 1; i < 1000; i++ {
		id = base
		if i > 1 {
			id = fmt.Sprintf("%s-%d", base, i)
		}
		if s.lib != nil && s.lib.FindPack(id) != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.root, "packs", id)); err == nil {
			continue
		}
		dir = filepath.Join(s.root, incomingDir, id)
		// Mkdir fails if the folder exists, so two uploads can't share one.
		if err := os.Mkdir(dir, 0o755); err == nil {
			return id, dir, nil
		} else if !errors.Is(err, os.ErrExist) {
			return "", "", err
		}
	}
	return "", "", errors.New("couldn't find a free name for the pack")
}

func (s *server) handleCreatePack(w http.ResponseWriter, r *http.Request) {
	if !libraryCanBeCreated(s.root) {
		storeFail(w, http.StatusServiceUnavailable, "The library drive isn't available. Reconnect it and try again.")
		return
	}

	mr, err := r.MultipartReader()
	if err != nil {
		storeFail(w, http.StatusBadRequest, "The upload wasn't in the expected form.")
		return
	}
	part, err := mr.NextPart()
	if err != nil || part.FormName() != "meta" {
		storeFail(w, http.StatusBadRequest, "The upload should start with the pack details.")
		return
	}
	var meta customPackMeta
	if err := json.NewDecoder(io.LimitReader(part, maxCustomMetaBytes)).Decode(&meta); err != nil {
		storeFail(w, http.StatusBadRequest, "The pack details can't be read.")
		return
	}
	format, msg := meta.validate()
	if msg != "" {
		storeFail(w, http.StatusBadRequest, msg)
		return
	}
	var total int64
	for _, f := range meta.Files {
		total += f.Size
	}
	if d := s.driveSpace(); d.Known && d.FreeBytes < total+customSpareBytes {
		storeFail(w, http.StatusInsufficientStorage, fmt.Sprintf("There isn't enough space on the drive: these files need %s and %s is free.", humanBytes(total), humanBytes(d.FreeBytes)))
		return
	}
	if _, err := ensureLibrary(s.root); err != nil {
		storeFail(w, http.StatusInternalServerError, "The library couldn't be set up: "+err.Error())
		return
	}

	id, dir, err := s.reserveCustomPack(meta.Title)
	if err != nil {
		storeFail(w, http.StatusInternalServerError, err.Error())
		return
	}
	done := false
	defer func() {
		if !done {
			os.RemoveAll(dir)
		}
	}()

	taken := map[string]bool{}
	var files []FileEntry
	for _, want := range meta.Files {
		part, err := mr.NextPart()
		if err != nil {
			storeFail(w, http.StatusBadRequest, fmt.Sprintf("The upload stopped before %s arrived.", want.Name))
			return
		}
		if part.FormName() != "file" {
			storeFail(w, http.StatusBadRequest, "The upload has an unexpected part.")
			return
		}
		rel := "content/" + customFileName(want.Name, taken)
		fe, err := saveCustomFile(part, filepath.Join(dir, filepath.FromSlash(rel)), want.Size)
		if err != nil {
			status := http.StatusBadRequest
			if isDriveError(err) {
				status = http.StatusInternalServerError
			}
			storeFail(w, status, fmt.Sprintf("%s couldn't be copied: %v", want.Name, err))
			return
		}
		fe.Path = rel
		files = append(files, fe)
	}

	m := PackManifest{
		SchemaVersion: SupportedSchema,
		PackID:        id,
		Title:         meta.Title,
		Description:   meta.Description,
		Category:      meta.Category,
		Format:        format,
		Version:       "1",
		ContentDate:   meta.ContentDate,
		Entrypoint:    files[0].Path,
		Files:         files,
		Source: Source{
			Name:        strings.TrimSpace(meta.Source.Name),
			URL:         strings.TrimSpace(meta.Source.URL),
			License:     strings.TrimSpace(meta.Source.License),
			Attribution: strings.TrimSpace(meta.Source.Attribution),
		},
	}
	if meta.Language != "" {
		m.Languages = []string{meta.Language}
	}
	if m.ContentDate == "" {
		m.ContentDate = time.Now().Format("2006-01-02")
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		storeFail(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := writeFileAtomic(filepath.Join(dir, "pack.json"), append(manifest, '\n')); err != nil {
		storeFail(w, http.StatusInternalServerError, "The pack couldn't be saved: "+err.Error())
		return
	}
	if err := s.addPackFolder(id, dir, "the new pack"); err != nil {
		storeFail(w, http.StatusInternalServerError, err.Error())
		return
	}
	done = true
	writeJSON(w, customPackResult{PackID: id, Title: m.Title})
}

// saveCustomFile copies one uploaded file to dest, checking it's the size
// the form said, and returns its size and SHA-256.
func saveCustomFile(part *multipart.Part, dest string, size int64) (FileEntry, error) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return FileEntry{}, err
	}
	out, err := os.Create(dest)
	if err != nil {
		return FileEntry{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(part, size+1))
	if serr := out.Sync(); err == nil {
		err = serr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return FileEntry{}, err
	}
	if n != size {
		return FileEntry{}, fmt.Errorf("it arrived as %d bytes but should be %d (was it changed while uploading?)", n, size)
	}
	return FileEntry{SizeBytes: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// libraryCanBeCreated reports whether a new library could go at root: its
// parent folder (next to the app) exists.
func libraryCanBeCreated(root string) bool {
	st, err := os.Stat(filepath.Dir(root))
	return err == nil && st.IsDir()
}

// cleanCustomStaging deletes uploads left in .incoming when the app stopped
// mid-upload. Called at startup, when no upload can be running.
func cleanCustomStaging(root string) {
	entries, err := os.ReadDir(filepath.Join(root, incomingDir))
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), customIDPrefix) && packIDPattern.MatchString(e.Name()) {
			os.RemoveAll(filepath.Join(root, incomingDir, e.Name()))
		}
	}
}
