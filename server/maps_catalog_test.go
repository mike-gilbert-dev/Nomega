package main

// Generating catalog/maps.json: the map packs in the store (the world
// overview and the US states). It runs as a test because it uses the same
// region and size-estimate code the app does, and it needs the internet, so
// it only runs when asked (scripts/make-map-catalog.ps1 does this):
//
//	$env:NOMEGA_MAKE_MAP_CATALOG = "1"; go test -run TestMakeMapCatalog -v .
//
// It writes:
//   - ../catalog/maps.json: one recipe per map pack, with its manifest inline
//     (catalogbuild merges it into catalog.json);
//   - ../dist/map-assets/<mapAssetsZip>: the map fonts and icons, to publish
//     once as a GitHub release (mapAssetsRelease). The world pack downloads it.

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	mapAssetsRelease = "map-assets-v1"
	mapAssetsZip     = "nomega-map-assets-v1.zip"
	mapAssetsURL     = "https://github.com/mike-gilbert-dev/nomega/releases/download/" + mapAssetsRelease + "/" + mapAssetsZip

	worldMaxZoom  = 7  // 191 MB for the whole world (measured 2026-12-06)
	regionMinZoom = 8  // the world overview covers 0-7
	regionMaxZoom = 15 // full detail: streets, buildings, shops, restaurants, house numbers (~2.2x the size of 14)
	// regionAreas counts changes to catalog/regions/us-states.json that call
	// for re-extracting installed packs. 2: coastal water and islands added.
	regionAreas = 2
)

var mapSourceInfo = Source{
	Name:        "OpenStreetMap, via the Protomaps basemap",
	URL:         "https://maps.protomaps.com/builds/",
	License:     "ODbL 1.0 (map data); fonts OFL 1.1",
	Attribution: "© OpenStreetMap contributors · Protomaps",
}

type mapRecipe struct {
	PackID    string            `json:"packId"`
	Requires  []string          `json:"requires"`
	Downloads []CatalogDownload `json:"downloads"`
	Manifest  PackManifest      `json:"manifest"`
}

func TestMakeMapCatalog(t *testing.T) {
	if os.Getenv("NOMEGA_MAKE_MAP_CATALOG") == "" {
		t.Skip("set NOMEGA_MAKE_MAP_CATALOG=1 to run (needs the internet)")
	}
	assetsDir := os.Getenv("NOMEGA_MAP_ASSETS")
	if assetsDir == "" {
		assetsDir = filepath.Join("..", "test-drive", "Nomega", "packs", "regional-maps", "assets")
	}
	ctx := context.Background()
	url, build, err := resolveMapBuild(ctx, "protomaps-v4")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sizes from build %s", build)

	// 1. The fonts and icons zip, and the manifest entries for its files.
	zipPath := filepath.Join("..", "dist", "map-assets", mapAssetsZip)
	assetFiles, err := writeMapAssetsZip(assetsDir, zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zipData, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d files, %.1f MB", zipPath, len(assetFiles), float64(len(zipData))/1e6)

	// 2. The world overview.
	world := mapRegion{BBox: [4]float64{-180, -85.0511, 180, 85.0511}}
	worldSize, _, err := estimateExtract(ctx, url, world, 0, worldMaxZoom)
	if err != nil {
		t.Fatal(err)
	}
	recipes := []mapRecipe{{
		PackID:   "maps-world",
		Requires: []string{},
		Downloads: []CatalogDownload{
			{Archive: "zip", URLs: []string{mapAssetsURL}, SizeBytes: int64(len(zipData)), SHA256: sha(zipData), ExtractTo: "assets/"},
			{Path: "content/map.pmtiles", Extract: "pmtiles", Source: "protomaps-v4", Region: &world, MinZoom: 0, MaxZoom: worldMaxZoom, SizeBytes: worldSize},
		},
		Manifest: mapManifest("maps-world", "protomaps-v4", "World overview map",
			"The whole world at a glance: countries, states, cities, major roads and rivers. Also provides the map's place names and icons, which every regional map uses.",
			assetFiles),
	}}
	t.Logf("maps-world: %.0f MB", float64(worldSize)/1e6)

	// 3. The US states.
	var regions struct {
		Regions []struct {
			Postal   string           `json:"postal"`
			Name     string           `json:"name"`
			BBox     [4]float64       `json:"bbox"`
			Polygons [][][][2]float64 `json:"polygons"`
		} `json:"regions"`
	}
	data, err := os.ReadFile(filepath.Join("..", "catalog", "regions", "us-states.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &regions); err != nil {
		t.Fatal(err)
	}
	for _, r := range regions.Regions {
		region := mapRegion{BBox: r.BBox, Polygons: r.Polygons}
		size, tiles, err := estimateExtract(ctx, url, region, regionMinZoom, regionMaxZoom)
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		id := "maps-us-" + strings.ToLower(r.Postal)
		recipes = append(recipes, mapRecipe{
			PackID:   id,
			Requires: []string{"maps-world"},
			Downloads: []CatalogDownload{{
				Path: "content/map.pmtiles", Extract: "pmtiles", Source: "protomaps-v4",
				Region: &region, MinZoom: regionMinZoom, MaxZoom: regionMaxZoom, SizeBytes: size,
			}},
			// The version names the detail level and the area, so packs made
			// at another level or with an older outline are offered as an update.
			Manifest: mapManifest(id, fmt.Sprintf("protomaps-v4-z%d-a%d", regionMaxZoom, regionAreas), r.Name+" map",
				fmt.Sprintf("Detailed map of %s: streets, buildings, shops, restaurants and other places, for the Maps page. Uses the World overview map for place names and icons.", r.Name),
				nil),
		})
		t.Logf("%-22s %7.0f MB  %8d tiles", r.Name, float64(size)/1e6, tiles)
	}

	// 4. Check every entry with the app's own rules, then write.
	cat := &Catalog{CatalogVersion: 1}
	for _, r := range recipes {
		var total int64
		for _, d := range r.Downloads {
			total += d.SizeBytes
		}
		cat.Packs = append(cat.Packs, CatalogEntry{PackID: r.PackID, Official: true, Requires: r.Requires, SizeBytes: total, Manifest: r.Manifest, Downloads: r.Downloads})
	}
	if problems := validateCatalog(cat); len(problems) > 0 {
		t.Fatalf("generated map packs have problems:\n%s", strings.Join(problems, "\n"))
	}
	out, err := json.MarshalIndent(map[string]any{
		"note":  "Generated by scripts/make-map-catalog.ps1 (TestMakeMapCatalog) from catalog/regions/. Don't edit by hand. Sizes are estimates from build " + build + ".",
		"packs": recipes,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("..", "catalog", "maps.json"), append(out, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote ../catalog/maps.json (%d map packs)", len(recipes))
}

func mapManifest(id, version, title, description string, files []FileEntry) PackManifest {
	if files == nil {
		files = []FileEntry{}
	}
	return PackManifest{
		SchemaVersion: SupportedSchema, PackID: id, Title: title, Description: description,
		Category: "maps", Format: FormatPMTiles, Version: version, Languages: []string{"en"},
		Entrypoint: "content/map.pmtiles", Files: files, Source: mapSourceInfo,
	}
}

// writeMapAssetsZip zips the fonts and sprites under dir as "assets/…" and
// returns the manifest entries for the files (paths as they'll be in the pack).
func writeMapAssetsZip(dir, zipPath string) ([]FileEntry, error) {
	var files []FileEntry
	var paths []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "fonts/") || strings.HasPrefix(rel, "sprites/") {
			paths = append(paths, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, fmt.Errorf("no fonts or sprites under %s", dir)
	}
	if err := os.MkdirAll(filepath.Dir(zipPath), 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(zipPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, rel := range paths {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		h := &zip.FileHeader{Name: "assets/" + rel, Method: zip.Deflate}
		h.SetMode(0o644)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(w, strings.NewReader(string(data))); err != nil {
			return nil, err
		}
		files = append(files, FileEntry{Path: "assets/" + rel, SizeBytes: int64(len(data)), SHA256: sha(data)})
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return files, f.Close()
}
