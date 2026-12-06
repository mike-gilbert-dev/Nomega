package main

// The Store page's API: the signed pack list (see catalog.go) merged with
// what this library already has and how much room the drive has left.
//
// Like the update check, the list is fetched only when the user asks
// ("Check for new packs"). The last good copy is kept on the drive in
// data/catalog.json (+ .sig) so the store can be browsed offline; it is
// verified again every time it is read.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// catalog-v2.json is the full list, including map packs. catalog.json (the
// same list without them) is what v0.5.1 and older read.
const catalogRepoURL = "https://raw.githubusercontent.com/" + updateRepo + "/main/catalog/catalog-v2.json"

// catalogURL is where "Check for new packs" downloads the list from. Set
// OLIB_CATALOG_URL to test against another copy (it must still be signed).
func catalogURL() string {
	if v := strings.TrimSpace(os.Getenv("OLIB_CATALOG_URL")); v != "" {
		return v
	}
	return catalogRepoURL
}

const maxCatalogBytes = 4 << 20

// Free space kept in reserve when checking whether a pack fits.
const storeSpareBytes = 2 << 30

type StorePack struct {
	PackID      string   `json:"packId"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Category    string   `json:"category"`
	Format      string   `json:"format"`
	Version     string   `json:"version"`
	ContentDate string   `json:"contentDate"`
	Languages   []string `json:"languages"`
	SizeBytes   int64    `json:"sizeBytes"`
	Official    bool     `json:"official"`
	RunsCode    bool     `json:"runsCode"`
	Requires    []string `json:"requires"`
	Source      Source   `json:"source"`

	// State on this library: "available", "installed", "update" (another
	// version is installed) or "damaged" (installed but incomplete or broken).
	State            string `json:"state"`
	InstalledVersion string `json:"installedVersion,omitempty"`
	InstalledBytes   int64  `json:"installedBytes,omitempty"` // space freed by removing it
	// Titles of installed packs that need this one (e.g. models need the runtime).
	NeededBy []string `json:"neededBy"`
}

type StoreDrive struct {
	Known      bool  `json:"known"`
	FreeBytes  int64 `json:"freeBytes"`
	TotalBytes int64 `json:"totalBytes"`
	SpareBytes int64 `json:"spareBytes"` // kept free when deciding whether a pack fits
}

type StoreView struct {
	HasCatalog bool        `json:"hasCatalog"`
	Updated    string      `json:"updated,omitempty"`   // date the pack list was published
	CheckedAt  *time.Time  `json:"checkedAt,omitempty"` // when this library last downloaded it
	Problem    string      `json:"problem,omitempty"`   // why the saved list can't be used
	Packs      []StorePack `json:"packs"`
	Drive      StoreDrive  `json:"drive"`
}

func (s *server) catalogCachePath() string { return filepath.Join(s.root, "data", "catalog.json") }

// loadCachedCatalog reads and verifies the saved pack list. A missing list
// is not an error (returns nil, nil).
func (s *server) loadCachedCatalog() (*Catalog, time.Time, error) {
	path := s.catalogCachePath()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	sig, err := os.ReadFile(path + ".sig")
	if err != nil {
		return nil, time.Time{}, errors.New("the saved pack list has no signature")
	}
	cat, err := verifyCatalog(data, sig)
	if err != nil {
		return nil, time.Time{}, err
	}
	var checked time.Time
	if st, err := os.Stat(path); err == nil {
		checked = st.ModTime()
	}
	return cat, checked, nil
}

func (s *server) storeView() StoreView {
	view := StoreView{Packs: []StorePack{}, Drive: s.driveSpace()}
	cat, checked, err := s.loadCachedCatalog()
	if err != nil {
		view.Problem = fmt.Sprintf("The saved pack list can't be used (%v). Press \"Check for new packs\" to download it again.", err)
		return view
	}
	if cat == nil {
		return view
	}
	view.HasCatalog = true
	view.Updated = cat.Updated
	if !checked.IsZero() {
		view.CheckedAt = &checked
	}

	s.mu.RLock()
	lib := s.lib
	s.mu.RUnlock()
	for _, e := range cat.Packs {
		m := e.Manifest
		p := StorePack{
			PackID: e.PackID, Title: m.Title, Description: m.Description, Category: m.Category,
			Format: m.Format, Version: m.Version, ContentDate: m.ContentDate, Languages: m.Languages,
			SizeBytes: e.SizeBytes, Official: e.Official, RunsCode: e.RunsCode, Requires: e.Requires,
			Source: m.Source, State: "available", NeededBy: []string{},
		}
		if p.Languages == nil {
			p.Languages = []string{}
		}
		if p.Requires == nil {
			p.Requires = []string{}
		}
		if lib != nil {
			if have := lib.FindPack(e.PackID); have != nil && have.Manifest != nil {
				p.InstalledVersion = have.Manifest.Version
				p.InstalledBytes = have.TotalBytes
				switch {
				case have.Status != StatusOK:
					p.State = "damaged"
				case have.Manifest.Version != m.Version:
					p.State = "update"
				default:
					p.State = "installed"
				}
			}
		}
		view.Packs = append(view.Packs, p)
	}

	// Which installed packs need which: shown before removing one.
	index := map[string]int{}
	for i, p := range view.Packs {
		index[p.PackID] = i
	}
	for _, e := range cat.Packs {
		i, ok := index[e.PackID]
		if !ok || view.Packs[i].State == "available" {
			continue
		}
		for _, r := range e.Requires {
			if j, ok := index[r]; ok {
				view.Packs[j].NeededBy = append(view.Packs[j].NeededBy, view.Packs[i].Title)
			}
		}
	}
	return view
}

func (s *server) driveSpace() StoreDrive {
	d := StoreDrive{SpareBytes: storeSpareBytes}
	if free, total, err := diskSpace(s.root); err == nil {
		d.Known, d.FreeBytes, d.TotalBytes = true, free, total
	}
	return d
}

func (s *server) handleStore(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, s.storeView())
}

// handleStoreRefresh downloads the pack list, verifies it and saves it.
// A list that fails verification is never saved, so the last good copy
// stays in place.
func (s *server) handleStoreRefresh(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	fail := func(status int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(updateError{Error: msg})
	}

	data, err := fetchSmall(ctx, catalogURL())
	if err == nil {
		var sig []byte
		if sig, err = fetchSmall(ctx, catalogURL()+".sig"); err == nil {
			if _, err = verifyCatalog(data, sig); err == nil {
				path := s.catalogCachePath()
				if err = writeFileAtomic(path, data); err == nil {
					err = writeFileAtomic(path+".sig", sig)
				}
				if err != nil {
					fail(http.StatusInternalServerError, "The pack list was downloaded but couldn't be saved to the drive: "+err.Error())
					return
				}
				writeJSON(w, s.storeView())
				return
			}
			fail(http.StatusBadGateway, "The downloaded pack list was rejected: "+err.Error())
			return
		}
	}
	fail(http.StatusBadGateway, friendlyFetchError(err))
}

type fetchError struct {
	status int
	err    error
}

func (e *fetchError) Error() string { return e.err.Error() }

// fetchSmall downloads a small file (the pack list or its signature).
func fetchSmall(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "nomega/"+version)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, &fetchError{err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &fetchError{status: resp.StatusCode, err: fmt.Errorf("the server returned %s", resp.Status)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if err != nil {
		return nil, &fetchError{err: err}
	}
	if len(data) > maxCatalogBytes {
		return nil, errors.New("the pack list is unexpectedly large")
	}
	return data, nil
}

func friendlyFetchError(err error) string {
	var fe *fetchError
	if !errors.As(err, &fe) {
		return "Couldn't get the pack list: " + err.Error()
	}
	switch {
	case fe.status == http.StatusNotFound:
		return "The pack list wasn't found online. It may not have been published yet."
	case fe.status == http.StatusForbidden || fe.status == http.StatusTooManyRequests:
		return "The server is limiting requests right now. Try again in a little while."
	case fe.status >= 500:
		return "The server had a problem answering. Try again later."
	case fe.status == 0:
		var netErr interface{ Timeout() bool }
		if errors.As(fe.err, &netErr) && netErr.Timeout() {
			return "Checking for packs timed out. Check the internet connection and try again."
		}
		return "Couldn't connect. Checking for new packs needs an internet connection."
	default:
		return "Couldn't get the pack list: " + fe.Error()
	}
}
