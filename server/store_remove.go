package main

// Removing a pack from the library (Store page → Remove).
//
// The pack's folder is first renamed aside into .incoming (instant, and it
// fails cleanly if a file is still in use), then it is taken out of
// library.json (backed up first), and only then deleted. If any step fails,
// the earlier ones are undone, so the library never lists a half-deleted
// pack.
//
// Packs other installed packs need (the Chat runtime for the models) are
// only removed when the user confirms. A folder shared with another listed
// pack, or the library folder itself, is never deleted.

import (
	"fmt"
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
		PackID string `json:"packId"`
		Force  bool   `json:"force"` // remove even though other packs need it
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
	pack := lib.FindPack(req.PackID)
	if pack == nil {
		storeFail(w, http.StatusNotFound, "That pack isn't in the library.")
		return
	}
	if !req.Force {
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
	for _, other := range s.lib.Packs {
		if other == pack {
			continue
		}
		if m, err := SafeJoin(s.root, other.ManifestPath); err == nil && within(dir, m) {
			return "", fmt.Errorf("its folder also holds %s; remove it by hand", other.ManifestPath)
		}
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
