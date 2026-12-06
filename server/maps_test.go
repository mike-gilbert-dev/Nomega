package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// mapPack makes a listed, verified map pack around a test archive,
// optionally with the map fonts and icons.
func mapPack(id, archive string, withAssets bool) *Pack {
	m := &PackManifest{PackID: id, Title: id, Format: FormatPMTiles, Entrypoint: "content/map.pmtiles"}
	files := map[string]string{"content/map.pmtiles": archive}
	if withAssets {
		for _, f := range mapAssetFiles {
			files[f] = "x"
		}
	}
	return &Pack{Status: StatusOK, Manifest: m, files: files}
}

func mapsServer(t *testing.T, packs ...*Pack) http.Handler {
	t.Helper()
	s := &server{lib: &Library{Available: true, Packs: packs}}
	t.Cleanup(s.maps.closeAll)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/maps", s.handleMaps)
	mux.HandleFunc("GET /api/maps/tiles/{z}/{x}/{y}", s.handleMapTile)
	return mux
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func TestCombinedMap(t *testing.T) {
	// A coarse "world" (z0-2, everything) and a detailed region (z0-4) in
	// the north-east quarter whose tiles say "region".
	world := map[[3]uint32]string{}
	for z := uint32(0); z <= 2; z++ {
		for x := uint32(0); x < 1<<z; x++ {
			for y := uint32(0); y < 1<<z; y++ {
				world[[3]uint32{z, x, y}] = "world"
			}
		}
	}
	region := map[[3]uint32]string{{0, 0, 0}: "region", {1, 1, 0}: "region", {2, 2, 1}: "region", {3, 5, 2}: "region", {4, 10, 6}: "region"}
	h := mapsServer(t,
		mapPack("maps-world", testArchive(t, world, 0, [4]float64{-180, -85, 180, 85}, 0, 2), true),
		mapPack("maps-region", testArchive(t, region, 0, [4]float64{45, 22, 67, 45}, 0, 4), true),
		&Pack{Status: StatusOK, Manifest: &PackManifest{PackID: "wiki", Format: "zim"}}, // not a map
	)

	var info mapsInfo
	rec := get(t, h, "/api/maps")
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if len(info.Packs) != 2 || info.Packs[0].PackID != "maps-region" || info.Packs[1].PackID != "maps-world" {
		t.Fatalf("packs (most detailed first): %+v", info.Packs)
	}
	if info.MaxZoom != 4 || info.Packs[0].Bounds != [4]float64{45, 22, 67, 45} {
		t.Fatalf("info: %+v", info)
	}
	if info.Assets != "maps-world" {
		t.Fatalf("the world pack's fonts and icons should be used, got %q", info.Assets)
	}

	for path, want := range map[string]string{
		"/api/maps/tiles/2/2/1":  "region", // both have it: the more detailed pack wins
		"/api/maps/tiles/2/0/0":  "world",  // only the world has it
		"/api/maps/tiles/4/10/6": "region",
	} {
		rec := get(t, h, path)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%s: %d %q, want %q", path, rec.Code, rec.Body.String(), want)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/vnd.mapbox-vector-tile" {
			t.Errorf("%s: content type %q", path, ct)
		}
	}
	// The base layer asks for the least detailed pack first.
	if rec := get(t, h, "/api/maps/tiles/2/2/1?coarse=1"); rec.Body.String() != "world" {
		t.Errorf("coarse: %q, want world", rec.Body.String())
	}
	if rec := get(t, h, "/api/maps/tiles/4/10/6?coarse=1"); rec.Body.String() != "region" {
		t.Errorf("coarse, only the region has it: %q", rec.Body.String())
	}
	// A detail layer only gets packs of its level.
	if rec := get(t, h, "/api/maps/tiles/2/2/1?maxzoom=2"); rec.Body.String() != "world" {
		t.Errorf("maxzoom=2: %q, want world", rec.Body.String())
	}
	if rec := get(t, h, "/api/maps/tiles/2/2/1?maxzoom=4"); rec.Body.String() != "region" {
		t.Errorf("maxzoom=4: %q, want region", rec.Body.String())
	}
	if rec := get(t, h, "/api/maps/tiles/2/0/0?maxzoom=4"); rec.Code != http.StatusNoContent {
		t.Errorf("maxzoom=4 outside the region: %d, want 204", rec.Code)
	}
	for _, path := range []string{"/api/maps/tiles/4/0/0", "/api/maps/tiles/3/5/3"} { // nobody has these
		if rec := get(t, h, path); rec.Code != http.StatusNoContent {
			t.Errorf("%s: %d, want 204", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/maps/tiles/1/2/0", "/api/maps/tiles/25/0/0", "/api/maps/tiles/x/0/0"} {
		if rec := get(t, h, path); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", path, rec.Code)
		}
	}
}

func TestCombinedMapAssetsFallback(t *testing.T) {
	// Without maps-world, a pack that has the fonts and icons provides them.
	tiles := map[[3]uint32]string{{0, 0, 0}: "a"}
	h := mapsServer(t,
		mapPack("maps-a", testArchive(t, tiles, 0, [4]float64{-1, -1, 1, 1}, 0, 0), false),
		mapPack("maps-b", testArchive(t, tiles, 0, [4]float64{-1, -1, 1, 1}, 0, 0), true),
	)
	var info mapsInfo
	json.Unmarshal(get(t, h, "/api/maps").Body.Bytes(), &info)
	if info.Assets != "maps-b" {
		t.Fatalf("assets: %q", info.Assets)
	}
}

func TestCombinedMapEmpty(t *testing.T) {
	h := mapsServer(t)
	rec := get(t, h, "/api/maps")
	if rec.Body.String() != "{\"packs\":[],\"assets\":\"\",\"maxZoom\":0}\n" {
		t.Fatalf("got %s", rec.Body.String())
	}
	if rec := get(t, h, "/api/maps/tiles/0/0/0"); rec.Code != http.StatusNoContent {
		t.Fatalf("tile with no maps: %d", rec.Code)
	}
}

func TestTileForBrowser(t *testing.T) {
	if _, enc, _ := tileForBrowser([]byte("x"), pmtilesCompressionGzip); enc != "gzip" {
		t.Errorf("gzip tiles are sent as-is with Content-Encoding gzip, got %q", enc)
	}
	if _, enc, _ := tileForBrowser([]byte("x"), pmtilesCompressionNone); enc != "" {
		t.Errorf("uncompressed tiles: %q", enc)
	}
}
