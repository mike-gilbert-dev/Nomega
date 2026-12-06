package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mapEntry is a catalogue entry for a map pack extracted from source.
func mapEntry(id string, region mapRegion, maxZoom uint8, extraFiles ...FileEntry) CatalogEntry {
	return CatalogEntry{
		PackID: id, Official: true, Requires: []string{}, SizeBytes: 50_000,
		Manifest: PackManifest{
			SchemaVersion: 1, PackID: id, Title: "Map " + id, Category: "maps", Format: FormatPMTiles, Version: "protomaps-v4",
			Entrypoint: "content/map.pmtiles", Files: extraFiles,
		},
		Downloads: []CatalogDownload{{
			Path: "content/map.pmtiles", Extract: "pmtiles", Source: "protomaps-v4",
			Region: &region, MinZoom: 0, MaxZoom: maxZoom, SizeBytes: 50_000,
		}},
	}
}

func TestStoreInstallsMapPack(t *testing.T) {
	site := newFakeSite(t)
	world := allTiles(5)
	src, err := os.ReadFile(testArchive(t, world, 11, [4]float64{-180, -85, 180, 85}, 0, 5))
	if err != nil {
		t.Fatal(err)
	}
	site.files["/builds.json"] = []byte(`[{"key":"20261205.pmtiles","version":"4.15.2","size":1},{"key":"20261206.pmtiles","version":"4.15.2","size":1}]`)
	site.files["/20261206.pmtiles"] = src
	saved := mapSources["protomaps-v4"]
	mapSources["protomaps-v4"] = mapSource{BuildsIndex: site.URL + "/builds.json", BuildBase: site.URL + "/", Major: "4"}
	t.Cleanup(func() { mapSources["protomaps-v4"] = saved })

	region := mapRegion{BBox: [4]float64{10, 10, 60, 50}}
	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{mapEntry("maps-test", region, 5)}})
	// Viewing tiles opens the map file; close it before the temp folder is
	// removed (Windows can't delete an open file).
	t.Cleanup(s.maps.closeAll)
	if rec := installPack(t, s, "maps-test"); rec.Code != 200 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	if j := waitJobs(t, s)["maps-test"]; j.State != "done" {
		t.Fatalf("job: %+v", j)
	}
	p := s.lib.FindPack("maps-test")
	if p == nil || p.Status != StatusOK {
		t.Fatalf("pack not in the library: %+v", p)
	}

	// pack.json lists the extracted file with its real size and checksum,
	// and the map build as the content date.
	var m PackManifest
	data, _ := os.ReadFile(filepath.Join(s.root, "packs", "maps-test", "pack.json"))
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	file, _ := os.ReadFile(filepath.Join(s.root, "packs", "maps-test", "content", "map.pmtiles"))
	if len(m.Files) != 1 || m.Files[0].Path != "content/map.pmtiles" || m.Files[0].SizeBytes != int64(len(file)) || m.Files[0].SHA256 != sha(file) {
		t.Fatalf("pack.json files: %+v", m.Files)
	}
	if m.ContentDate != "2026-12-06" {
		t.Errorf("content date %q, want the build date 2026-12-06", m.ContentDate)
	}

	// The new pack shows on the combined map.
	rec := do(t, s.routes(), "GET", "/api/maps/tiles/3/4/3", "") // lon 0-45, lat 0-41: in the region
	if rec.Code != 200 || rec.Body.String() != world[[3]uint32{3, 4, 3}] {
		t.Fatalf("tile: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(t, s.routes(), "GET", "/api/maps/tiles/3/0/0", ""); rec.Code != 204 {
		t.Fatalf("tile outside the region: %d", rec.Code)
	}
	if _, err := os.Stat(s.incomingPath("maps-test")); err == nil {
		t.Fatal(".incoming folder left behind")
	}
}

func TestStoreMapPackFailsCleanlyWithoutBuilds(t *testing.T) {
	site := newFakeSite(t)
	site.files["/builds.json"] = []byte(`[]`)
	saved := mapSources["protomaps-v4"]
	mapSources["protomaps-v4"] = mapSource{BuildsIndex: site.URL + "/builds.json", BuildBase: site.URL + "/", Major: "4"}
	t.Cleanup(func() { mapSources["protomaps-v4"] = saved })

	s := storeLibrary(t, &Catalog{CatalogVersion: 1, Packs: []CatalogEntry{mapEntry("maps-test", mapRegion{BBox: [4]float64{0, 0, 1, 1}}, 3)}})
	installPack(t, s, "maps-test")
	j := waitJobs(t, s)["maps-test"]
	if j.State != "failed" || !strings.Contains(j.Error, "map") {
		t.Fatalf("job: %+v", j)
	}
	if s.lib.FindPack("maps-test") != nil {
		t.Fatal("a failed map must not be listed")
	}
}

func TestCatalogValidatesMapExtracts(t *testing.T) {
	ok := mapEntry("maps-ok", mapRegion{BBox: [4]float64{0, 0, 1, 1}}, 14)
	if problems := validateCatalog(&Catalog{CatalogVersion: 1, Packs: []CatalogEntry{ok}}); len(problems) > 0 {
		t.Fatalf("valid map entry rejected: %v", problems)
	}
	for name, c := range map[string]struct {
		change func(e *CatalogEntry)
		want   string
	}{
		"unknown source":  {func(e *CatalogEntry) { e.Downloads[0].Source = "elsewhere" }, "unknown map source"},
		"urls":            {func(e *CatalogEntry) { e.Downloads[0].URLs = []string{"https://x.example/a"} }, "remove urls"},
		"too detailed":    {func(e *CatalogEntry) { e.Downloads[0].MaxZoom = 16 }, "zoom levels"},
		"no region":       {func(e *CatalogEntry) { e.Downloads[0].Region = nil }, "needs region"},
		"bad region":      {func(e *CatalogEntry) { e.Downloads[0].Region = &mapRegion{BBox: [4]float64{5, 0, 1, 1}} }, "bbox"},
		"no size":         {func(e *CatalogEntry) { e.Downloads[0].SizeBytes = 0; e.SizeBytes = 0 }, "needs sizeBytes"},
		"wrong format":    {func(e *CatalogEntry) { e.Manifest.Format = "zim" }, "only for pmtiles"},
		"unknown extract": {func(e *CatalogEntry) { e.Downloads[0].Extract = "mbtiles" }, "isn't supported"},
		"listed in files": {func(e *CatalogEntry) {
			e.Manifest.Files = []FileEntry{{Path: "content/map.pmtiles", SizeBytes: 1, SHA256: strings.Repeat("a", 64)}}
		}, "can't also be listed"},
	} {
		t.Run(name, func(t *testing.T) {
			e := mapEntry("maps-x", mapRegion{BBox: [4]float64{0, 0, 1, 1}}, 14)
			e.Downloads[0].Region = &mapRegion{BBox: [4]float64{0, 0, 1, 1}}
			c.change(&e)
			problems := strings.Join(validateCatalog(&Catalog{CatalogVersion: 1, Packs: []CatalogEntry{e}}), "\n")
			if !strings.Contains(problems, c.want) {
				t.Fatalf("want a problem mentioning %q, got:\n%s", c.want, problems)
			}
		})
	}
}
