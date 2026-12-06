package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRegionCoverageBBox(t *testing.T) {
	// The north-east quarter of the world, z0-2.
	r := mapRegion{BBox: [4]float64{1, 1, 179, 84}}
	ids, err := r.tileIDs(0, 2)
	if err != nil {
		t.Fatal(err)
	}
	got := map[[3]uint32]bool{}
	for _, id := range ids {
		z, x, y := tileIDToZxy(id)
		got[[3]uint32{uint32(z), x, y}] = true
	}
	for _, want := range [][3]uint32{{0, 0, 0}, {1, 1, 0}, {2, 2, 0}, {2, 3, 0}, {2, 2, 1}, {2, 3, 1}} {
		if !got[want] {
			t.Errorf("missing %v", want)
		}
	}
	if len(got) != 6 {
		t.Errorf("got %d tiles, want 6: %v", len(got), got)
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] <= ids[i-1] {
			t.Fatal("tile IDs must be sorted and unique")
		}
	}
}

func TestRegionCoveragePolygon(t *testing.T) {
	// A thin diagonal triangle across the north-east quarter: at z3 it
	// touches far fewer tiles than its bounding box.
	tri := [][2]float64{{1, 1}, {170, 80}, {1, 10}}
	r := mapRegion{BBox: [4]float64{1, 1, 170, 80}, Polygons: [][][][2]float64{{tri}}}
	withPoly, _ := r.tileIDs(3, 3)
	box, _ := (&mapRegion{BBox: r.BBox}).tileIDs(3, 3)
	if len(withPoly) == 0 || len(withPoly) >= len(box) {
		t.Fatalf("polygon %d tiles, bbox %d: the polygon should cover fewer", len(withPoly), len(box))
	}
	// The tile holding a corner of the triangle must be included.
	if !containsID(withPoly, zxyToTileID(3, 4, 3)) { // lon 0-45, lat 0-41
		t.Error("tile with a polygon corner is missing")
	}
	// A tile far from the triangle's edge must not be.
	if containsID(withPoly, zxyToTileID(3, 7, 3)) { // lon 135-180, lat 0-41
		t.Error("tile outside the polygon is included")
	}
}

func TestRegionInsideShortcut(t *testing.T) {
	// A polygon covering a whole z1 tile: everything under it is inside.
	sq := [][2]float64{{-1, -1}, {181, -1}, {181, 86}, {-1, 86}}
	r := mapRegion{BBox: [4]float64{0, 0, 180, 85}, Polygons: [][][][2]float64{{sq}}}
	ids, err := r.tileIDs(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 8*8 {
		t.Fatalf("got %d tiles, want 64 (the whole north-east quarter at z4)", len(ids))
	}
}

func TestRegionTooLarge(t *testing.T) {
	old := maxExtractTiles
	maxExtractTiles = 1000
	defer func() { maxExtractTiles = old }()
	r := mapRegion{BBox: [4]float64{-180, -85, 180, 85}}
	if _, err := r.tileIDs(0, 8); err == nil {
		t.Fatal("expected a too-large error")
	}
}

func TestRegionValidate(t *testing.T) {
	for _, r := range []mapRegion{
		{BBox: [4]float64{10, 0, 5, 1}},
		{BBox: [4]float64{0, 0, 200, 1}},
		{BBox: [4]float64{0, 0, 1, 1}, Polygons: [][][][2]float64{{{{0, 0}, {1, 1}}}}},
	} {
		if r.validate() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}

func containsID(ids []uint64, id uint64) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

// fakeMapServer serves data with range support, like the Protomaps CDN.
func fakeMapServer(t *testing.T, data []byte) (*httptest.Server, *int) {
	t.Helper()
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.ServeContent(w, r, "world.pmtiles", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(srv.Close)
	oldDelay := storeRetryDelay
	storeRetryDelay = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { storeRetryDelay = oldDelay })
	return srv, &requests
}

func TestExtractPMTiles(t *testing.T) {
	world := allTiles(6) // z6 has "ocean" repeats, stored once as runs
	src, err := os.ReadFile(testArchive(t, world, 9, [4]float64{-180, -85, 180, 85}, 0, 6))
	if err != nil {
		t.Fatal(err)
	}
	srv, requests := fakeMapServer(t, src)

	region := mapRegion{BBox: [4]float64{10, 10, 60, 50}}
	out := filepath.Join(t.TempDir(), "region.pmtiles")
	var lastDone, lastTotal int64
	stats, err := extractPMTiles(context.Background(), srv.URL+"/world.pmtiles", region, 0, 6, out,
		func(done, total int64) { lastDone, lastTotal = done, total }, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if lastDone != lastTotal || lastTotal <= 0 {
		t.Errorf("progress ended at %d of %d", lastDone, lastTotal)
	}

	a, err := openPMTiles(out)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.header.MinZoom != 0 || a.header.MaxZoom != 6 || a.header.MinLon != 10 || a.header.MaxLat != 50 {
		t.Fatalf("header: %+v", a.header)
	}
	ids, _ := region.tileIDs(0, 6)
	want := map[uint64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	if stats.Tiles != len(ids) {
		t.Errorf("stats say %d tiles, region has %d", stats.Tiles, len(ids))
	}
	for k, content := range world {
		id := zxyToTileID(uint8(k[0]), k[1], k[2])
		got, err := a.Tile(uint8(k[0]), k[1], k[2])
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case want[id] && string(got) != content:
			t.Fatalf("%v: %q, want %q", k, got, content)
		case !want[id] && got != nil:
			t.Fatalf("%v is outside the region but was copied", k)
		}
	}
	// Repeated tiles are stored once.
	if a.header.TileDataLength >= uint64(stats.Tiles)*uint64(len("tile 6/10/10")) {
		t.Errorf("tile data %d bytes: repeated tiles weren't stored once", a.header.TileDataLength)
	}
	// Only the needed parts were read: a handful of requests, not one per tile.
	if *requests > 20 {
		t.Errorf("%d requests for %d tiles", *requests, stats.Tiles)
	}
}

func TestExtractNeedsRangeSupport(t *testing.T) {
	src, _ := os.ReadFile(testArchive(t, allTiles(3), 0, [4]float64{-180, -85, 180, 85}, 0, 3))
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Write(src) // ignores Range: always the whole file
	}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "x.pmtiles")
	_, err := extractPMTiles(context.Background(), srv.URL+"/w.pmtiles", mapRegion{BBox: [4]float64{0, 0, 10, 10}}, 0, 3, out, func(int64, int64) {}, func(string) {})
	if !errors.Is(err, errNoRanges) {
		t.Fatalf("want errNoRanges, got %v", err)
	}
	if requests != 1 {
		t.Errorf("%d requests: a server that ignores ranges must not be retried", requests)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a failed extract must not leave a file behind")
	}
}

func TestExtractStopsWhenCancelled(t *testing.T) {
	src, _ := os.ReadFile(testArchive(t, allTiles(4), 0, [4]float64{-180, -85, 180, 85}, 0, 4))
	srv, _ := fakeMapServer(t, src)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := extractPMTiles(ctx, srv.URL+"/w.pmtiles", mapRegion{BBox: [4]float64{0, 0, 10, 10}}, 0, 4, filepath.Join(t.TempDir(), "x"), func(int64, int64) {}, func(string) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func TestBuildDirectoriesSplitsLargeRoots(t *testing.T) {
	// Irregular IDs and sizes, like a real map (regular ones compress too well).
	var entries []pmtilesEntry
	var id, off uint64
	seed := uint64(12345)
	for i := 0; i < 200_000; i++ {
		seed = seed*6364136223846793005 + 1442695040888963407
		id += 1 + seed>>60
		length := uint32(100 + seed>>40%50000)
		entries = append(entries, pmtilesEntry{TileID: id, Offset: off, Length: length, RunLength: 1})
		off += uint64(length)
	}
	root, leaves := buildDirectories(entries)
	if len(root) > 16384-pmtilesHeaderLen {
		t.Fatalf("root directory is %d bytes; it must fit in the first 16 KB", len(root))
	}
	if len(leaves) == 0 {
		t.Fatal("200,000 entries should need leaf directories")
	}
	dec, _ := decompress(root, pmtilesCompressionGzip, maxDirectoryBytes)
	rootEntries, err := parseDirectory(dec)
	if err != nil {
		t.Fatal(err)
	}
	var all []pmtilesEntry
	for _, re := range rootEntries {
		if re.RunLength != 0 {
			t.Fatal("root entries should all point to leaves")
		}
		d, _ := decompress(leaves[re.Offset:re.Offset+uint64(re.Length)], pmtilesCompressionGzip, maxDirectoryBytes)
		leaf, err := parseDirectory(d)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, leaf...)
	}
	if len(all) != len(entries) || all[12345] != entries[12345] {
		t.Fatalf("leaf directories don't hold the entries (%d of %d)", len(all), len(entries))
	}
}

func TestResolveMapBuild(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[
			{"key":"20261201.pmtiles","version":"4.15.2","size":100},
			{"key":"20261206.pmtiles","version":"4.15.2","size":100},
			{"key":"20261207.pmtiles","version":"5.0.0","size":100},
			{"key":"20261208.pmtiles","version":"4.15.3","size":0},
			{"key":"latest.pmtiles","version":"4.15.2","size":100},
			{"key":"20230918.pmtiles","version":"3.0.0","size":100}
		]`))
	}))
	defer srv.Close()
	old := mapSources["protomaps-v4"]
	mapSources["protomaps-v4"] = mapSource{BuildsIndex: srv.URL + "/builds.json", BuildBase: "https://build.example/", Major: "4"}
	defer func() { mapSources["protomaps-v4"] = old }()

	url, build, err := resolveMapBuild(context.Background(), "protomaps-v4")
	if err != nil || build != "20261206" || url != "https://build.example/20261206.pmtiles" {
		t.Fatalf("got %q %q %v; want the newest 4.x build with a size", url, build, err)
	}
	if _, _, err := resolveMapBuild(context.Background(), "elsewhere"); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("unknown source: %v", err)
	}
}

func TestResolveMapBuildRetriesAStalledList(t *testing.T) {
	oldStall, oldDelay := storeStallAfter, storeRetryDelay
	storeStallAfter, storeRetryDelay = 100*time.Millisecond, func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { storeStallAfter, storeRetryDelay = oldStall, oldDelay })

	var calls atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			// The first answer never comes.
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.Write([]byte(`[{"key":"20261206.pmtiles","version":"4.15.2","size":100}]`))
	}))
	defer srv.Close()
	defer close(release)
	old := mapSources["protomaps-v4"]
	mapSources["protomaps-v4"] = mapSource{BuildsIndex: srv.URL + "/builds.json", BuildBase: "https://build.example/", Major: "4"}
	defer func() { mapSources["protomaps-v4"] = old }()

	done := make(chan error, 1)
	go func() {
		_, build, err := resolveMapBuild(context.Background(), "protomaps-v4")
		if err == nil && build != "20261206" {
			err = fmt.Errorf("build %q", build)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled list of builds hung the install")
	}
	if calls.Load() < 2 {
		t.Fatal("the stalled request wasn't retried")
	}
}

// TestLiveExtract extracts a small real region (Washington, D.C.) from the
// current Protomaps build. It needs the internet, so it only runs when asked:
//
//	$env:NOMEGA_LIVE_MAP_TEST = "1"; go test -run TestLiveExtract -v .
//
// Set NOMEGA_LIVE_MAP_OUT to a file path to keep the result.
func TestLiveExtract(t *testing.T) {
	if os.Getenv("NOMEGA_LIVE_MAP_TEST") == "" {
		t.Skip("set NOMEGA_LIVE_MAP_TEST=1 to run (needs the internet)")
	}
	ctx := context.Background()
	url, build, err := resolveMapBuild(ctx, "protomaps-v4")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("build %s", build)
	out := os.Getenv("NOMEGA_LIVE_MAP_OUT")
	if out == "" {
		out = filepath.Join(t.TempDir(), "dc.pmtiles")
	}
	region := mapRegion{BBox: [4]float64{-77.12, 38.79, -76.91, 38.996}}
	start := time.Now()
	stats, err := extractPMTiles(ctx, url, region, 0, 14, out, func(int64, int64) {}, func(s string) { t.Log(s) })
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d tiles, %.1f MB in %s -> %s", stats.Tiles, float64(stats.Bytes)/1e6, time.Since(start).Round(time.Millisecond), out)
	a, err := openPMTiles(out)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	// The tile over the National Mall at z14.
	data, err := a.Tile(14, 4685, 6268)
	if err != nil || len(data) == 0 {
		t.Fatalf("downtown tile missing: %v", err)
	}
	if raw, err := decompress(data, a.header.TileCompression, maxTileBytes); err != nil || len(raw) == 0 || raw[0] != 0x1a {
		t.Fatalf("downtown tile isn't a vector tile: %v", err)
	}
}
