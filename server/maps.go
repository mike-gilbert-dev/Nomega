package main

// Maps: every installed map pack (format "pmtiles") shown as one map.
//
// The page asks /api/maps which map packs are installed and which pack's
// style to use, then reads all tiles from /api/maps/tiles/{z}/{x}/{y}. For
// each tile the launcher uses an installed pack that has it, preferring the
// most detailed pack. Regional extracts contain whole tiles (low-zoom tiles
// include the area around the region), so any pack that has a tile has all
// of it, and packs can be combined freely.

import (
	"math"
	"net/http"
	"sort"
	"strconv"
	"sync"
)

// FormatPMTiles is the pack format of map packs.
const FormatPMTiles = "pmtiles"

// mapSet keeps map archives open between tile requests, keyed by pack ID.
type mapSet struct {
	mu   sync.Mutex
	open map[string]*pmtilesArchive
}

func (ms *mapSet) get(pack *Pack) (*pmtilesArchive, error) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	id := pack.Manifest.PackID
	if a, ok := ms.open[id]; ok {
		return a, nil
	}
	path, ok := pack.files[pack.Manifest.Entrypoint]
	if !ok {
		return nil, errMapUnavailable
	}
	a, err := openPMTiles(path)
	if err != nil {
		return nil, err
	}
	if ms.open == nil {
		ms.open = map[string]*pmtilesArchive{}
	}
	ms.open[id] = a
	return a, nil
}

// drop closes one pack's archive (before it's replaced or removed: Windows
// won't move an open file).
func (ms *mapSet) drop(id string) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if a, ok := ms.open[id]; ok {
		a.Close()
		delete(ms.open, id)
	}
}

func (ms *mapSet) closeAll() {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for id, a := range ms.open {
		a.Close()
		delete(ms.open, id)
	}
}

// mapLayer is one installed map pack, ready to serve tiles.
type mapLayer struct {
	pack    *Pack
	archive *pmtilesArchive
}

// mapLayers returns the usable map packs, most detailed first (or least
// detailed first with coarseFirst), then by pack ID so the order is stable.
// Packs that can't be opened, or that aren't vector tile maps, are left out.
func (s *server) mapLayers(coarseFirst ...bool) []mapLayer {
	s.mu.RLock()
	lib := s.lib
	s.mu.RUnlock()
	if lib == nil {
		return nil
	}
	var layers []mapLayer
	for _, p := range lib.Packs {
		if p.Status != StatusOK || p.Manifest == nil || p.Manifest.Format != FormatPMTiles {
			continue
		}
		a, err := s.maps.get(p)
		if err != nil || a.header.TileType != pmtilesTypeMVT {
			continue
		}
		layers = append(layers, mapLayer{pack: p, archive: a})
	}
	sort.SliceStable(layers, func(i, j int) bool {
		hi, hj := layers[i].archive.header, layers[j].archive.header
		if hi.MaxZoom != hj.MaxZoom {
			return (hi.MaxZoom > hj.MaxZoom) != (len(coarseFirst) > 0 && coarseFirst[0])
		}
		return layers[i].pack.Manifest.PackID < layers[j].pack.Manifest.PackID
	})
	return layers
}

type mapPackInfo struct {
	PackID  string     `json:"packId"`
	Title   string     `json:"title"`
	Bounds  [4]float64 `json:"bounds"` // west, south, east, north
	MinZoom int        `json:"minZoom"`
	MaxZoom int        `json:"maxZoom"`
}

type mapsInfo struct {
	Packs   []mapPackInfo `json:"packs"`
	Assets  string        `json:"assets"`  // pack with the map fonts and icons, or ""
	MaxZoom int           `json:"maxZoom"` // highest detail of any installed pack
}

// mapAssetFiles are the files a pack needs to provide the map's fonts and
// icons (the style itself is built into the app).
var mapAssetFiles = []string{
	"assets/sprites/light.json", "assets/sprites/light.png",
	"assets/sprites/dark.json", "assets/sprites/dark.png",
	"assets/fonts/Noto Sans Regular/0-255.pbf",
}

func hasMapAssets(p *Pack) bool {
	for _, f := range mapAssetFiles {
		if _, ok := p.files[f]; !ok {
			return false
		}
	}
	return true
}

func (s *server) handleMaps(w http.ResponseWriter, r *http.Request) {
	info := mapsInfo{Packs: []mapPackInfo{}}
	for _, l := range s.mapLayers() {
		h := l.archive.header
		id := l.pack.Manifest.PackID
		info.Packs = append(info.Packs, mapPackInfo{
			PackID:  id,
			Title:   l.pack.Manifest.Title,
			Bounds:  [4]float64{h.MinLon, h.MinLat, h.MaxLon, h.MaxLat},
			MinZoom: int(h.MinZoom),
			MaxZoom: int(h.MaxZoom),
		})
		info.MaxZoom = max(info.MaxZoom, int(h.MaxZoom))
		// The world overview carries the shared fonts and icons; otherwise
		// use the most detailed pack that has them.
		if hasMapAssets(l.pack) && (info.Assets == "" || id == "maps-world") {
			info.Assets = id
		}
	}
	writeJSON(w, info)
}

// handleMapTile serves one vector tile from the installed map packs. A tile
// no pack has is "204 No Content", which MapLibre draws as empty.
//
// The page draws the base (?coarse=1: the world overview, which MapLibre
// enlarges past its last zoom level) and, on top, one detail layer per level
// of detail (?maxzoom=14: only packs that go to zoom 14), so each region is
// enlarged from its own most detailed level instead of going blank.
func (s *server) handleMapTile(w http.ResponseWriter, r *http.Request) {
	z, errZ := strconv.ParseUint(r.PathValue("z"), 10, 8)
	x, errX := strconv.ParseUint(r.PathValue("x"), 10, 32)
	y, errY := strconv.ParseUint(r.PathValue("y"), 10, 32)
	if errZ != nil || errX != nil || errY != nil || z > 24 || x >= 1<<z || y >= 1<<z {
		http.Error(w, "bad tile address", http.StatusBadRequest)
		return
	}
	west, south, east, north := tileBounds(uint8(z), uint32(x), uint32(y))
	onlyMaxZoom := -1
	if v := r.URL.Query().Get("maxzoom"); v != "" {
		if n, err := strconv.ParseUint(v, 10, 8); err == nil {
			onlyMaxZoom = int(n)
		}
	}
	for _, l := range s.mapLayers(r.URL.Query().Get("coarse") == "1") {
		h := l.archive.header
		if onlyMaxZoom >= 0 && int(h.MaxZoom) != onlyMaxZoom {
			continue
		}
		if uint8(z) < h.MinZoom || uint8(z) > h.MaxZoom || east < h.MinLon || west > h.MaxLon || north < h.MinLat || south > h.MaxLat {
			continue
		}
		data, err := l.archive.Tile(uint8(z), uint32(x), uint32(y))
		if err != nil {
			// A pack that can't be read right now (drive removed): try the
			// others, and close it so it's reopened on the next request.
			s.maps.drop(l.pack.Manifest.PackID)
			continue
		}
		if data == nil {
			continue
		}
		data, encoding, err := tileForBrowser(data, h.TileCompression)
		if err != nil {
			continue
		}
		w.Header().Set("Content-Type", "application/vnd.mapbox-vector-tile")
		if encoding != "" {
			w.Header().Set("Content-Encoding", encoding)
		}
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Write(data)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.WriteHeader(http.StatusNoContent)
}

// tileBounds returns a web-mercator tile's extent in degrees.
func tileBounds(z uint8, x, y uint32) (west, south, east, north float64) {
	n := float64(uint64(1) << z)
	lon := func(x float64) float64 { return x/n*360 - 180 }
	lat := func(y float64) float64 { return math.Atan(math.Sinh(math.Pi*(1-2*y/n))) * 180 / math.Pi }
	return lon(float64(x)), lat(float64(y) + 1), lon(float64(x) + 1), lat(float64(y))
}
