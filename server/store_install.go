package main

// Downloading and installing packs from the store (see store.go and
// docs/design/Pack Store.md in the vault).
//
// One pack downloads at a time, in the background, straight onto the drive:
//
//  1. Files go to Nomega/.incoming/<packId>/, each as "<path>.part"
//     until it is complete. Downloads resume with HTTP range requests, try
//     each mirror in turn, and retry after dropped connections or stalls.
//  2. Every file is checked against the size and SHA-256 in the signed pack
//     list while it streams in. A file that doesn't match is thrown away.
//     Zip downloads (the llama.cpp runtime) are checked as a whole, then the
//     files the manifest lists are taken out by name and checked again.
//  3. When everything checks out, pack.json is written, the folder is
//     validated like any other pack, moved into packs/ (a rename on the same
//     drive), and added to library.json (backed up first). An older copy of
//     the pack is kept until the new one is in place, then removed.
//
// Progress is kept in .incoming/<packId>/job.json, so a download that was
// interrupted (app closed, drive unplugged) shows up as paused next time and
// carries on from where it stopped. Nothing half-downloaded is ever listed
// in library.json.

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Variables so tests can shorten them or point them at a fake server.
var (
	storeHTTPClient = &http.Client{}             // no overall timeout: files can take hours
	storeStallAfter = 2 * time.Minute            // no data for this long: drop the connection and retry
	storeRetryDelay = func(n int) time.Duration { // wait before retry n (1, 2, ...)
		return min(time.Duration(n)*10*time.Second, time.Minute)
	}
	storeMaxRounds = 8 // times to go through the mirror list before giving up
	diskSpaceFn    = diskSpace
)

const incomingDir = ".incoming"

type storeJob struct {
	PackID string `json:"packId"`
	Title  string `json:"title"`
	// queued, downloading, checking, installing, paused, failed, done
	State  string  `json:"state"`
	Done   int64   `json:"done"`
	Total  int64   `json:"total"`
	Speed  float64 `json:"speed"` // bytes per second, smoothed
	Detail string  `json:"detail,omitempty"`
	Error  string  `json:"error,omitempty"`

	entry    *CatalogEntry
	cancel   context.CancelFunc
	stopping string // "pause" or "cancel" while a running job is being stopped
}

type storeManager struct {
	mu      sync.Mutex
	jobs    []*storeJob
	running bool
	loaded  bool // jobs left from an earlier session have been picked up
}

// jobProgress is the part of job.json that survives a restart.
type jobProgress struct {
	PackID   string   `json:"packId"`
	Version  string   `json:"version"`
	Verified []string `json:"verified"` // manifest paths already downloaded and checked

	// Map extracts already made (not in the catalogue's manifest, since
	// their size and checksum aren't known in advance), with the build they
	// came from.
	Extracted map[string]FileEntry `json:"extracted,omitempty"`
	MapBuild  string               `json:"mapBuild,omitempty"`
}

func (s *server) incomingPath(packID string) string {
	return filepath.Join(s.root, incomingDir, packID)
}

// ---- HTTP handlers ----

func (s *server) handleStoreJobs(w http.ResponseWriter, r *http.Request) {
	s.loadLeftoverJobs()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, s.store.snapshot())
}

func (st *storeManager) snapshot() []storeJob {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]storeJob, 0, len(st.jobs))
	for _, j := range st.jobs {
		out = append(out, *j)
	}
	return out
}

func (st *storeManager) find(id string) *storeJob {
	for _, j := range st.jobs {
		if j.PackID == id {
			return j
		}
	}
	return nil
}

func storeFail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(updateError{Error: msg})
}

// handleStoreInstall queues a pack, plus any packs it needs that aren't in
// the library yet, after checking they fit on the drive.
func (s *server) handleStoreInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PackID string `json:"packId"`
	}
	if !readJSONBody(w, r, &req) {
		return
	}
	s.loadLeftoverJobs()
	cat, _, err := s.loadCachedCatalog()
	if err != nil || cat == nil {
		storeFail(w, http.StatusConflict, "Check for new packs first: there's no usable pack list on this drive.")
		return
	}
	target := cat.FindEntry(req.PackID)
	if target == nil {
		storeFail(w, http.StatusNotFound, "That pack isn't in the pack list.")
		return
	}

	// A fresh download of the app has no library yet: make one now, before
	// downloading anything, so a problem shows up straight away.
	if created, err := ensureLibrary(s.root); err != nil {
		storeFail(w, http.StatusConflict, "Couldn't set up a library to install into: "+err.Error()+".")
		return
	} else if created {
		fresh := Scan(s.root)
		s.mu.Lock()
		s.lib = fresh
		s.mu.Unlock()
	}

	s.mu.RLock()
	lib := s.lib
	s.mu.RUnlock()
	installedOK := func(id string) *Pack {
		if lib == nil {
			return nil
		}
		if p := lib.FindPack(id); p != nil && p.Status == StatusOK {
			return p
		}
		return nil
	}
	if p := installedOK(target.PackID); p != nil && p.Manifest.Version == target.Manifest.Version {
		storeFail(w, http.StatusConflict, "This pack is already in the library.")
		return
	}

	// Required packs first (any installed version will do), then the pack.
	var plan []*CatalogEntry
	seen := map[string]bool{}
	var visit func(e *CatalogEntry)
	visit = func(e *CatalogEntry) {
		for _, id := range e.Requires {
			dep := cat.FindEntry(id)
			if dep == nil || seen[id] || installedOK(id) != nil {
				continue
			}
			seen[id] = true
			visit(dep)
			plan = append(plan, dep)
		}
	}
	visit(target)
	plan = append(plan, target)

	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	var add []*CatalogEntry
	var need int64
	for _, e := range plan {
		if j := s.store.find(e.PackID); j != nil && j.State != "failed" && j.State != "done" {
			continue // already queued, running or paused
		}
		add = append(add, e)
		need += e.SizeBytes - s.bytesAlreadyDownloaded(e)
	}
	if len(add) == 0 {
		storeFail(w, http.StatusConflict, "This pack is already downloading.")
		return
	}
	if free, _, err := diskSpaceFn(s.root); err == nil && need > free-storeSpareBytes {
		storeFail(w, http.StatusConflict, fmt.Sprintf("Not enough space on the drive: this needs %s plus %s spare, and %s is free.",
			humanBytes(need), humanBytes(storeSpareBytes), humanBytes(free)))
		return
	}
	for _, e := range add {
		if j := s.store.find(e.PackID); j != nil {
			s.store.remove(j) // replace a failed or finished entry
		}
		s.store.jobs = append(s.store.jobs, &storeJob{
			PackID: e.PackID, Title: e.Manifest.Title, State: "queued", Total: e.SizeBytes, entry: e,
		})
	}
	s.startStoreWorker()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, s.store.snapshotLocked())
}

func (st *storeManager) snapshotLocked() []storeJob {
	out := make([]storeJob, 0, len(st.jobs))
	for _, j := range st.jobs {
		out = append(out, *j)
	}
	return out
}

func (st *storeManager) remove(job *storeJob) {
	for i, j := range st.jobs {
		if j == job {
			st.jobs = append(st.jobs[:i], st.jobs[i+1:]...)
			return
		}
	}
}

// handleStoreJobAction pauses, resumes or cancels a download. Cancel also
// clears finished and failed entries from the list; for anything not yet
// installed it deletes what was downloaded.
func (s *server) handleStoreJobAction(w http.ResponseWriter, r *http.Request) {
	id, action := r.PathValue("id"), r.PathValue("action")
	s.loadLeftoverJobs()
	s.store.mu.Lock()
	j := s.store.find(id)
	if j == nil {
		s.store.mu.Unlock()
		storeFail(w, http.StatusNotFound, "No download for that pack.")
		return
	}
	active := j.State == "downloading" || j.State == "checking"
	var deleteFiles bool
	switch action {
	case "pause":
		switch {
		case active:
			j.stopping = "pause"
			j.cancel()
		case j.State == "queued":
			j.State = "paused"
		default:
			s.store.mu.Unlock()
			storeFail(w, http.StatusConflict, "This download can't be paused now.")
			return
		}
	case "resume":
		if j.State != "paused" && j.State != "failed" {
			s.store.mu.Unlock()
			storeFail(w, http.StatusConflict, "This download isn't paused.")
			return
		}
		j.State, j.Error, j.Speed = "queued", "", 0
		s.startStoreWorker()
	case "cancel":
		switch {
		case j.State == "installing":
			s.store.mu.Unlock()
			storeFail(w, http.StatusConflict, "The pack is being added to the library; it can't be cancelled now.")
			return
		case active:
			j.stopping = "cancel" // the worker deletes the files once it has stopped
			j.cancel()
		default:
			s.store.remove(j)
			deleteFiles = j.State != "done"
		}
	default:
		s.store.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	jobs := s.store.snapshotLocked()
	s.store.mu.Unlock()
	if deleteFiles {
		os.RemoveAll(s.incomingPath(id))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, jobs)
}

// loadLeftoverJobs picks up downloads interrupted in an earlier session, as
// paused jobs (so nothing starts downloading without the user asking).
func (s *server) loadLeftoverJobs() {
	s.store.mu.Lock()
	if s.store.loaded {
		s.store.mu.Unlock()
		return
	}
	s.store.loaded = true
	s.store.mu.Unlock()

	entries, err := os.ReadDir(filepath.Join(s.root, incomingDir))
	if err != nil {
		return
	}
	cat, _, err := s.loadCachedCatalog()
	if err != nil || cat == nil {
		return
	}
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	for _, d := range entries {
		if !d.IsDir() || !packIDPattern.MatchString(d.Name()) {
			continue
		}
		var prog jobProgress
		if readJobFile(filepath.Join(s.root, incomingDir, d.Name(), "job.json"), &prog) != nil {
			continue
		}
		e := cat.FindEntry(prog.PackID)
		if e == nil || prog.PackID != d.Name() || s.store.find(e.PackID) != nil {
			continue
		}
		s.store.jobs = append(s.store.jobs, &storeJob{
			PackID: e.PackID, Title: e.Manifest.Title, State: "paused", Total: e.SizeBytes,
			Done: s.bytesAlreadyDownloaded(e), entry: e,
			Detail: "Interrupted last time. Press Resume to carry on.",
		})
	}
}

// bytesAlreadyDownloaded estimates how much of a pack is already in
// .incoming (verified files plus partial ones), for progress and space.
func (s *server) bytesAlreadyDownloaded(e *CatalogEntry) int64 {
	dir := s.incomingPath(e.PackID)
	var prog jobProgress
	if readJobFile(filepath.Join(dir, "job.json"), &prog) != nil || prog.Version != e.Manifest.Version {
		return 0
	}
	var n int64
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != "job.json" {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return min(n, e.SizeBytes)
}

// ---- The worker ----

// startStoreWorker runs queued jobs one at a time. Call with s.store.mu held.
func (s *server) startStoreWorker() {
	if s.store.running {
		return
	}
	s.store.running = true
	go s.storeWorker()
}

func (s *server) storeWorker() {
	release := keepAwake()
	defer release()
	for {
		s.store.mu.Lock()
		var job *storeJob
		for _, j := range s.store.jobs {
			if j.State == "queued" {
				job = j
				break
			}
		}
		if job == nil {
			s.store.running = false
			s.store.mu.Unlock()
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		job.cancel, job.stopping = cancel, ""
		job.State, job.Error, job.Detail = "downloading", "", ""
		s.store.mu.Unlock()

		err := s.runStoreJob(ctx, job)
		cancel()

		s.store.mu.Lock()
		stop := job.stopping
		job.stopping, job.Speed = "", 0
		switch {
		case stop == "cancel":
			s.store.remove(job)
		case stop == "pause":
			job.State, job.Detail = "paused", ""
		case err != nil:
			job.State, job.Error, job.Detail = "failed", friendlyStoreError(err), ""
		default:
			job.State, job.Detail, job.Done = "done", "", job.Total
		}
		s.store.mu.Unlock()
		if stop == "cancel" {
			os.RemoveAll(s.incomingPath(job.PackID))
		}
	}
}

func (s *server) setJob(job *storeJob, f func(j *storeJob)) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	f(job)
}

// runStoreJob downloads, checks and installs one pack.
func (s *server) runStoreJob(ctx context.Context, job *storeJob) error {
	e := job.entry
	dir := s.incomingPath(e.PackID)
	progPath := filepath.Join(dir, "job.json")

	// Start over if what's here belongs to a different edition.
	var prog jobProgress
	if readJobFile(progPath, &prog) != nil || prog.Version != e.Manifest.Version || prog.PackID != e.PackID {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		prog = jobProgress{PackID: e.PackID, Version: e.Manifest.Version, Verified: []string{}}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeJobFile(progPath, prog); err != nil {
		return err
	}
	verified := map[string]bool{}
	for _, p := range prog.Verified {
		verified[p] = true
	}
	markVerified := func(paths ...string) error {
		for _, p := range paths {
			if !verified[p] {
				verified[p] = true
				prog.Verified = append(prog.Verified, p)
			}
		}
		return writeJobFile(progPath, prog)
	}

	files := map[string]FileEntry{}
	for _, f := range e.Manifest.Files {
		files[f.Path] = f
	}

	// Progress: bytes of finished downloads plus the one in flight.
	var finished int64
	meter := newSpeedMeter()
	progress := func(inFlight int64) {
		speed := meter.update(finished + inFlight)
		s.setJob(job, func(j *storeJob) { j.Done, j.Speed = finished+inFlight, speed })
	}
	detail := func(state, text string) {
		s.setJob(job, func(j *storeJob) { j.State, j.Detail = state, text })
	}

	for i, d := range e.Downloads {
		if d.Extract != "" {
			if _, done := prog.Extracted[d.Path]; done && verified[d.Path] {
				finished += d.SizeBytes
				continue
			}
			fe, build, err := runExtract(ctx, dir, &d, progress, detail)
			if err != nil {
				return err
			}
			if prog.Extracted == nil {
				prog.Extracted = map[string]FileEntry{}
			}
			prog.Extracted[d.Path] = fe
			prog.MapBuild = build
			finished += d.SizeBytes
			if err := markVerified(d.Path); err != nil {
				return err
			}
			continue
		}
		if d.Archive == "" {
			f := files[d.Path]
			if verified[d.Path] {
				finished += f.SizeBytes
				continue
			}
			dest, err := SafeJoin(dir, d.Path)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			if err := fetchVerified(ctx, d.URLs, dest+".part", f.SizeBytes, f.SHA256, path.Base(d.Path), progress, detail); err != nil {
				return err
			}
			if err := os.Rename(dest+".part", dest); err != nil {
				return err
			}
			finished += f.SizeBytes
			if err := markVerified(d.Path); err != nil {
				return err
			}
			continue
		}

		// Zip archive: done when every file it provides is verified.
		var provides []string
		for p := range files {
			if strings.HasPrefix(p, d.ExtractTo) {
				provides = append(provides, p)
			}
		}
		allDone := true
		for _, p := range provides {
			allDone = allDone && verified[p]
		}
		if allDone {
			finished += d.SizeBytes
			continue
		}
		zipPath := filepath.Join(dir, fmt.Sprintf(".download-%d.zip", i))
		if _, err := os.Stat(zipPath); err != nil {
			if err := fetchVerified(ctx, d.URLs, zipPath+".part", d.SizeBytes, d.SHA256, path.Base(d.URLs[0]), progress, detail); err != nil {
				return err
			}
			if err := os.Rename(zipPath+".part", zipPath); err != nil {
				return err
			}
		}
		name := path.Base(d.URLs[0])
		detail("checking", "Unpacking "+name)
		unpacked := func(done, total int) {
			if total > 1 {
				detail("checking", fmt.Sprintf("Unpacking %s (%d of %d files)", name, done, total))
			}
		}
		if err := extractVerified(zipPath, dir, provides, files, unpacked); err != nil {
			os.Remove(zipPath) // a bad archive is downloaded again next time
			return err
		}
		os.Remove(zipPath)
		finished += d.SizeBytes
		if err := markVerified(provides...); err != nil {
			return err
		}
	}
	progress(0)

	detail("installing", "Adding to the library")
	return s.installDownloadedPack(e, dir, prog)
}

// runExtract makes one map extract (download step d) in dir and returns its
// manifest entry and the build it came from. Progress is scaled to the
// step's expected size, so the pack's overall progress stays consistent.
func runExtract(ctx context.Context, dir string, d *CatalogDownload, progress func(int64), detail func(state, text string)) (FileEntry, string, error) {
	dest, err := SafeJoin(dir, d.Path)
	if err != nil {
		return FileEntry{}, "", err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return FileEntry{}, "", err
	}
	detail("downloading", "Finding the latest map")
	url, build, err := resolveMapBuild(ctx, d.Source)
	if err != nil {
		return FileEntry{}, "", err
	}
	_, err = extractPMTiles(ctx, url, *d.Region, d.MinZoom, d.MaxZoom, dest+".part",
		func(done, total int64) {
			if total > 0 {
				progress(min(done, total) * d.SizeBytes / total)
			}
		},
		func(text string) { detail("downloading", text) })
	if err != nil {
		return FileEntry{}, "", err
	}
	detail("checking", "Checking the map")
	f, err := os.Open(dest + ".part")
	if err != nil {
		return FileEntry{}, "", err
	}
	h := sha256.New()
	n, err := io.Copy(h, ctxReader{ctx, f})
	f.Close()
	if err != nil {
		return FileEntry{}, "", err
	}
	if err := os.Rename(dest+".part", dest); err != nil {
		return FileEntry{}, "", err
	}
	return FileEntry{Path: d.Path, SizeBytes: n, SHA256: hex.EncodeToString(h.Sum(nil))}, build, nil
}

// ---- Downloading one file ----

var errHashMismatch = errors.New("the downloaded file doesn't match its checksum")

type httpStatusError struct {
	url    string
	status int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("%s answered %d %s", hostOf(e.url), e.status, http.StatusText(e.status))
}

// fetchVerified downloads urls (mirrors, tried in order) into part, resuming
// whatever part already holds, until it has size bytes with the given
// SHA-256. A file that doesn't match is deleted and downloaded once more.
func fetchVerified(ctx context.Context, urls []string, part string, size int64, sum, label string,
	progress func(int64), detail func(state, text string)) error {
	var lastErr error
	mismatches := 0
	for round := 0; round < storeMaxRounds; round++ {
		for _, u := range urls {
			err := fetchOnce(ctx, u, part, size, sum, label, progress, detail)
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = err
			if errors.Is(err, errHashMismatch) {
				os.Remove(part)
				if mismatches++; mismatches >= 2 {
					return err
				}
			}
			var se *httpStatusError
			if errors.As(err, &se) && se.status >= 400 && se.status < 500 && se.status != http.StatusTooManyRequests && se.status != http.StatusRequestTimeout {
				continue // this mirror doesn't have it: try the next one now
			}
			if isDriveError(err) {
				return err // retrying won't help until the drive is back or has room
			}
		}
		detail("downloading", fmt.Sprintf("Connection problem, trying again shortly (%v)", lastErr))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(storeRetryDelay(round + 1)):
		}
	}
	return lastErr
}

func fetchOnce(ctx context.Context, url, part string, size int64, sum, label string,
	progress func(int64), detail func(state, text string)) error {
	f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	have := st.Size()
	if have > size {
		if err := f.Truncate(0); err != nil {
			return err
		}
		have = 0
	}

	// Re-read what's already here so the checksum covers the whole file.
	h := sha256.New()
	if have > 0 {
		detail("checking", "Checking the part already downloaded of "+label)
		if _, err := io.Copy(h, &packProgressReader{r: io.LimitReader(ctxReader{ctx, f}, have), progress: progress}); err != nil {
			return err
		}
	}
	if have < size {
		detail("downloading", label)
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "nomega/"+version)
		if have > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		}
		// Drop the connection if no data arrives for storeStallAfter.
		reqCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		watchdog := time.AfterFunc(storeStallAfter, cancel)
		defer watchdog.Stop()
		resp, err := storeHTTPClient.Do(req.WithContext(reqCtx))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusPartialContent && have > 0:
		case resp.StatusCode == http.StatusOK:
			if have > 0 { // the server ignored the range: start from the beginning
				have = 0
				h.Reset()
				if err := f.Truncate(0); err != nil {
					return err
				}
			}
		default:
			return &httpStatusError{url: url, status: resp.StatusCode}
		}
		if _, err := f.Seek(have, io.SeekStart); err != nil {
			return err
		}
		body := &packProgressReader{r: io.LimitReader(resp.Body, size-have), progress: func(n int64) {
			watchdog.Reset(storeStallAfter)
			progress(n)
		}, base: have}
		n, err := io.Copy(io.MultiWriter(f, h), body)
		have += n
		if err != nil {
			if reqCtx.Err() != nil && ctx.Err() == nil {
				return fmt.Errorf("the download stalled")
			}
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		if have < size {
			return fmt.Errorf("the connection closed early (%s of %s)", humanBytes(have), humanBytes(size))
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return errHashMismatch
	}
	return nil
}

// packProgressReader reports the running byte count (plus base) after every
// read, so progress is current even when the connection then stalls.
type packProgressReader struct {
	r        io.Reader
	n, base  int64
	progress func(int64)
}

func (p *packProgressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if n > 0 {
		p.progress(p.base + p.n)
	}
	return n, err
}

// ctxReader stops a long local read (re-checking a big partial file) when
// the job is paused or cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

type speedMeter struct {
	lastAt    time.Time
	lastBytes int64
	speed     float64
}

func newSpeedMeter() *speedMeter { return &speedMeter{lastAt: time.Now(), lastBytes: -1} }

func (m *speedMeter) update(total int64) float64 {
	now := time.Now()
	if m.lastBytes < 0 {
		m.lastAt, m.lastBytes = now, total
		return 0
	}
	dt := now.Sub(m.lastAt).Seconds()
	if dt < 1 {
		return m.speed
	}
	rate := float64(total-m.lastBytes) / dt
	if rate < 0 {
		rate = 0
	}
	if m.speed == 0 {
		m.speed = rate
	} else {
		m.speed = 0.7*m.speed + 0.3*rate
	}
	m.lastAt, m.lastBytes = now, total
	return m.speed
}

// ---- Unpacking a zip ----

// extractVerified takes each wanted manifest file out of the zip, matched by
// file name, and keeps it only if its size and SHA-256 match the manifest.
// onFile, if set, is called after each file with the count so far.
func extractVerified(zipPath, dir string, wanted []string, files map[string]FileEntry, onFile func(done, total int)) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("the downloaded archive can't be opened: %w", err)
	}
	defer zr.Close()
	byName := map[string][]*zip.File{}
	for _, zf := range zr.File {
		if !zf.FileInfo().IsDir() {
			name := path.Base(strings.ReplaceAll(zf.Name, "\\", "/"))
			byName[name] = append(byName[name], zf)
		}
	}
	for i, p := range wanted {
		want := files[p]
		dest, err := SafeJoin(dir, p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		ok := false
		// Several entries can share a name (e.g. LICENSE); the checksum decides.
		for _, zf := range byName[path.Base(p)] {
			if int64(zf.UncompressedSize64) != want.SizeBytes {
				continue
			}
			if err := extractOne(zf, dest, want); err == nil {
				ok = true
				break
			} else if isDriveError(err) {
				return err
			}
		}
		if !ok {
			return fmt.Errorf("%s in the downloaded archive is missing or doesn't match its checksum", path.Base(p))
		}
		if onFile != nil {
			onFile(i+1, len(wanted))
		}
	}
	return nil
}

func extractOne(zf *zip.File, dest string, want FileEntry) error {
	rc, err := zf.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	tmp := dest + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(rc, want.SizeBytes+1))
	if serr := out.Sync(); err == nil {
		err = serr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && (n != want.SizeBytes || hex.EncodeToString(h.Sum(nil)) != want.SHA256) {
		err = errHashMismatch
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dest)
}

// ---- Adding the finished pack to the library ----

func (s *server) installDownloadedPack(e *CatalogEntry, dir string, prog jobProgress) error {
	// Map extracts join the manifest now that their size and checksum are
	// known; the pack's content date is the map build's.
	m := e.Manifest
	if len(prog.Extracted) > 0 {
		m.Files = append([]FileEntry(nil), m.Files...)
		for _, d := range e.Downloads {
			if fe, ok := prog.Extracted[d.Path]; ok && d.Extract != "" {
				m.Files = append(m.Files, fe)
			}
		}
		if b := prog.MapBuild; len(b) == 8 {
			m.ContentDate = b[0:4] + "-" + b[4:6] + "-" + b[6:8]
		}
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, "pack.json"), append(manifest, '\n')); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, "job.json")); err != nil {
		return err
	}
	return s.addPackFolder(e.PackID, dir, "the downloaded pack")
}

// addPackFolder moves a finished pack from dir (.incoming/<packID>, with its
// pack.json written) to packs/<packID> and lists it in library.json, in
// place of any installed copy. what names the pack in error messages.
func (s *server) addPackFolder(packID, dir, what string) error {
	// Check it exactly as a library scan will, before it goes anywhere.
	if p := scanPack(s.root, incomingDir+"/"+packID+"/pack.json"); p.Status != StatusOK {
		return fmt.Errorf("%s didn't pass its check: %s", what, strings.Join(p.Problems, " "))
	}

	newRel := "packs/" + packID + "/pack.json"
	target := filepath.Join(s.root, "packs", packID)

	// An older copy may be open (a ZIM being read, Chat running); Windows
	// won't move its folder until it's closed.
	s.mu.RLock()
	have := s.lib.FindPack(packID)
	s.mu.RUnlock()
	if have != nil {
		s.releasePack(have)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// An installed copy (any version, wherever it lives) is moved aside and
	// only deleted once the new one is listed.
	var oldRel, aside string
	moved := map[string]string{} // aside path -> original path
	if s.lib != nil {
		if have := s.lib.FindPack(packID); have != nil {
			oldRel = have.ManifestPath
		}
	}
	restore := func() {
		for from, to := range moved {
			os.Rename(from, to)
		}
	}
	moveAside := func(p string) error {
		if _, err := os.Stat(p); err != nil {
			return nil
		}
		aside = filepath.Join(s.root, incomingDir, packID+".old")
		if err := os.RemoveAll(aside); err != nil {
			return err
		}
		if err := os.Rename(p, aside); err != nil {
			return err
		}
		moved[aside] = p
		return nil
	}
	if oldRel != "" {
		if oldManifest, err := SafeJoin(s.root, oldRel); err == nil {
			if err := moveAside(filepath.Dir(oldManifest)); err != nil {
				return err
			}
		}
	}
	if err := moveAside(target); err != nil { // an unlisted folder in the way
		restore()
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		restore()
		return err
	}
	if err := os.Rename(dir, target); err != nil {
		restore()
		return err
	}
	if err := s.addToLibraryJSON(newRel, oldRel); err != nil {
		os.Rename(target, dir)
		restore()
		return err
	}
	if aside != "" {
		os.RemoveAll(aside)
	}
	s.lib = Scan(s.root)
	return nil
}

// addToLibraryJSON lists newRel in library.json (in place of oldRel, if
// given), after saving a backup to library.json.bak.
func (s *server) addToLibraryJSON(newRel, oldRel string) error {
	// Jobs started before the library existed (or after it was deleted).
	if _, err := ensureLibrary(s.root); err != nil {
		return err
	}
	return s.editLibraryPacks(func(packs []string) []string {
		out := make([]string, 0, len(packs)+1)
		added := false
		for _, p := range packs {
			if p == newRel || (oldRel != "" && p == oldRel) {
				if !added {
					out = append(out, newRel)
					added = true
				}
				continue
			}
			out = append(out, p)
		}
		if !added {
			out = append(out, newRel)
		}
		return out
	})
}

// editLibraryPacks rewrites library.json's pack list with edit, keeping its
// other fields, after saving the current file to library.json.bak.
func (s *server) editLibraryPacks(edit func([]string) []string) error {
	path := filepath.Join(s.root, "library.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(trimBOM(data), &doc); err != nil {
		return fmt.Errorf("library.json can't be read: %w", err)
	}
	var packs []string
	if raw, ok := doc["packs"]; ok {
		if err := json.Unmarshal(raw, &packs); err != nil {
			return fmt.Errorf("library.json can't be read: %w", err)
		}
	}
	raw, err := json.Marshal(edit(packs))
	if err != nil {
		return err
	}
	doc["packs"] = raw
	updated, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(path+".bak", data); err != nil {
		return err
	}
	return writeFileAtomic(path, append(updated, '\n'))
}

// ---- Small helpers ----

func trimBOM(b []byte) []byte { return []byte(strings.TrimPrefix(string(b), "\xef\xbb\xbf")) }

func readJobFile(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(trimBOM(data), v)
}

func writeJobFile(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data)
}

func hostOf(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.IndexByte(u, '/'); i >= 0 {
		u = u[:i]
	}
	return u
}

func humanBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	if f < 10 {
		return fmt.Sprintf("%.1f %s", f, units[i])
	}
	return fmt.Sprintf("%.0f %s", f, units[i])
}

// isDriveError reports problems writing to the drive (full, unplugged,
// read-only), where retrying the download won't help.
func isDriveError(err error) bool {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return true
	}
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EROFS)
}

func friendlyStoreError(err error) string {
	switch {
	case errors.Is(err, syscall.ENOSPC) || isDiskFull(err):
		return "The drive is full. Free up some space, then press Retry."
	case errors.Is(err, errHashMismatch):
		return "The downloaded file didn't match its checksum, even after downloading it again, so it wasn't used. The source may have changed the file; try again later."
	case isDriveError(err):
		return "Couldn't write to the drive. Check it's still plugged in, then press Retry. (" + err.Error() + ")"
	}
	var se *httpStatusError
	if errors.As(err, &se) && se.status == http.StatusNotFound {
		return "The file is no longer available from " + hostOf(se.url) + ". The pack list may need updating."
	}
	return "The download didn't finish: " + err.Error() + ". Press Retry to carry on from where it stopped."
}
