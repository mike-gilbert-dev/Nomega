package main

// Removing a pack from the library: Store packs from the Store page, and
// any pack (including hand-made ones and damaged or missing ones) from its
// card on the library page.
//
// The pack's folder is first renamed aside into .incoming (instant, and it
// fails cleanly if a file is still in use), then it is taken out of
// library.json (backed up first), and only then deleted. If any step fails,
// the earlier ones are undone, so the library never lists a half-deleted
// pack.
//
// Packs other installed packs need (the Chat runtime for the models) are
// only removed when the user confirms. A folder shared with another listed
// pack, the library folder itself, and the library's own data and download
// folders are never deleted. A pack whose folder is already gone is just
// taken off the list.

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type storeRemoveResult struct {
	StoreView
	Message string `json:"message,omitempty"`
}

func (s *server) handleStoreRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PackID       string `json:"packId"`
		ManifestPath string `json:"manifestPath"` // for packs without a readable pack.json (no pack ID)
		Force        bool   `json:"force"`        // remove even though other packs need it
	}
	if !readJSONBody(w, r, &req) {
		return
	}

	s.store.mu.Lock()
	if j := s.store.find(req.PackID); j != nil && j.State != "done" && j.State != "failed" && j.State != "paused" {
		s.store.mu.Unlock()
		storeFail(w, http.StatusConflict, "This pack is downloading. Cancel the download first.")
		return
	}
	s.store.mu.Unlock()

	s.mu.RLock()
	lib := s.lib
	s.mu.RUnlock()
	var pack *Pack
	if req.PackID != "" {
		pack = lib.FindPack(req.PackID)
	} else if req.ManifestPath != "" {
		for _, p := range lib.Packs {
			if p.ManifestPath == req.ManifestPath {
				pack = p
				break
			}
		}
	}
	if pack == nil {
		storeFail(w, http.StatusNotFound, "That pack isn't in the library.")
		return
	}
	if !req.Force && pack.Manifest != nil {
		if needed := s.packsNeeding(req.PackID); len(needed) > 0 {
			storeFail(w, http.StatusConflict, fmt.Sprintf("%s need this pack. Remove anyway?", strings.Join(needed, " and ")))
			return
		}
	}

	// Close anything holding its files open (Windows won't move them otherwise).
	s.releasePack(pack)

	msg, err := s.removePack(pack)
	if err != nil {
		storeFail(w, http.StatusInternalServerError, "Couldn't remove the pack: "+err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, storeRemoveResult{StoreView: s.storeView(), Message: msg})
}

// packsNeeding lists the titles of other installed packs whose catalogue
// entry requires id.
func (s *server) packsNeeding(id string) []string {
	cat, _, err := s.loadCachedCatalog()
	if err != nil || cat == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	for _, p := range s.lib.Packs {
		if p.Manifest == nil || p.Manifest.PackID == id {
			continue
		}
		if e := cat.FindEntry(p.Manifest.PackID); e != nil {
			for _, r := range e.Requires {
				if r == id {
					out = append(out, p.Manifest.Title)
				}
			}
		}
	}
	return out
}

// releasePack closes the pack's open ZIM archive and stops Chat if it is
// running from this pack (a model, or the runtime every model uses).
func (s *server) releasePack(p *Pack) {
	if p.Manifest == nil {
		return
	}
	s.archives.drop(p.Manifest.PackID)
	s.maps.drop(p.Manifest.PackID)
	st := s.runner.status()
	if st.State == RunnerStarting || st.State == RunnerReady {
		if st.PackID == p.Manifest.PackID || p.Manifest.Format == FormatLLMRuntime {
			s.runner.stop()
		}
	}
}

// removePack deletes a listed pack's folder and takes it out of
// library.json. The returned message, if any, explains leftovers.
func (s *server) removePack(pack *Pack) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	manifest, err := SafeJoin(s.root, pack.ManifestPath)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(manifest)
	if !within(s.root, dir) || filepath.Clean(dir) == filepath.Clean(s.root) {
		return "", fmt.Errorf("its pack.json isn't in a folder of its own, so it can't be removed from here")
	}
	for _, keep := range []string{"data", incomingDir} {
		if k := filepath.Join(s.root, keep); within(k, dir) || within(dir, k) {
			return "", fmt.Errorf("it's inside the library's %s folder, so it can't be removed from here", keep)
		}
	}
	for _, other := range s.lib.Packs {
		if other == pack {
			continue
		}
		if m, err := SafeJoin(s.root, other.ManifestPath); err == nil && within(dir, m) {
			return "", fmt.Errorf("its folder also holds %s; remove it by hand", other.ManifestPath)
		}
	}

	// Already gone (deleted by hand, or a drive that was copied without it):
	// just take it off the list.
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := s.removeFromLibraryJSON(pack.ManifestPath); err != nil {
			return "", err
		}
		s.lib = Scan(s.root)
		return "", nil
	}

	id := filepath.Base(dir)
	if pack.Manifest != nil {
		id = pack.Manifest.PackID
	}
	aside := filepath.Join(s.root, incomingDir, fmt.Sprintf("%s.removing-%d", id, time.Now().UnixNano()))
	if err := os.MkdirAll(filepath.Dir(aside), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(dir, aside); err != nil {
		return "", fmt.Errorf("its files are in use or the drive is read-only (%v). Close anything using the pack and try again", err)
	}
	if err := s.removeFromLibraryJSON(pack.ManifestPath); err != nil {
		os.Rename(aside, dir)
		return "", err
	}
	s.lib = Scan(s.root)

	if err := os.RemoveAll(aside); err != nil {
		return fmt.Sprintf("The pack was removed from the library, but some files couldn't be deleted. You can delete %s yourself.", aside), nil
	}
	return "", nil
}

// removeFromLibraryJSON takes rel out of library.json's pack list, after
// saving a backup to library.json.bak.
func (s *server) removeFromLibraryJSON(rel string) error {
	return s.editLibraryPacks(func(packs []string) []string {
		out := packs[:0]
		for _, p := range packs {
			if p != rel {
				out = append(out, p)
			}
		}
		return out
	})
}
