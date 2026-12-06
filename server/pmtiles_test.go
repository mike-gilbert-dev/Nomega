package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// Known PMTiles IDs (from the spec's examples and the reference implementation).
func TestTileIDs(t *testing.T) {
	for _, c := range []struct {
		z    uint8
		x, y uint32
		id   uint64
	}{
		{0, 0, 0, 0},
		{1, 0, 0, 1}, {1, 0, 1, 2}, {1, 1, 1, 3}, {1, 1, 0, 4},
		{2, 0, 0, 5},
		{12, 3423, 1763, 19078479},
	} {
		if got := zxyToTileID(c.z, c.x, c.y); got != c.id {
			t.Errorf("%d/%d/%d: id %d, want %d", c.z, c.x, c.y, got, c.id)
		}
		if z, x, y := tileIDToZxy(c.id); z != c.z || x != c.x || y != c.y {
			t.Errorf("id %d: %d/%d/%d, want %d/%d/%d", c.id, z, x, y, c.z, c.x, c.y)
		}
	}
	for z := uint8(0); z <= 6; z++ {
		for x := uint32(0); x < 1<<z; x++ {
			for y := uint32(0); y < 1<<z; y++ {
				if z2, x2, y2 := tileIDToZxy(zxyToTileID(z, x, y)); z2 != z || x2 != x || y2 != y {
					t.Fatalf("round trip %d/%d/%d", z, x, y)
				}
			}
		}
	}
}

// ---- building test archives ----

func serializeDir(entries []pmtilesEntry) []byte { return gzipBytes(encodeDirectory(entries)) }

// testArchive writes a PMTiles file holding tiles (z/x/y -> content). With
// leafSize > 0, tile entries go into leaf directories of that many entries,
// and the root directory points to the leaves.
func testArchive(t *testing.T, tiles map[[3]uint32]string, leafSize int, bounds [4]float64, minZ, maxZ uint8) string {
	t.Helper()
	type tile struct {
		id   uint64
		data []byte
	}
	var list []tile
	for k, v := range tiles {
		list = append(list, tile{zxyToTileID(uint8(k[0]), k[1], k[2]), []byte(v)})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id })
	var data bytes.Buffer
	var entries []pmtilesEntry
	for _, tl := range list {
		// Identical neighbouring tiles share one entry (run length), like real archives.
		if n := len(entries); n > 0 && entries[n-1].TileID+uint64(entries[n-1].RunLength) == tl.id &&
			bytes.Equal(data.Bytes()[entries[n-1].Offset:entries[n-1].Offset+uint64(entries[n-1].Length)], tl.data) {
			entries[n-1].RunLength++
			continue
		}
		entries = append(entries, pmtilesEntry{TileID: tl.id, Offset: uint64(data.Len()), Length: uint32(len(tl.data)), RunLength: 1})
		data.Write(tl.data)
	}
	var root, leaves []byte
	if leafSize <= 0 {
		root = serializeDir(entries)
	} else {
		var rootEntries []pmtilesEntry
		for i := 0; i < len(entries); i += leafSize {
			chunk := entries[i:min(i+leafSize, len(entries))]
			leaf := serializeDir(chunk)
			rootEntries = append(rootEntries, pmtilesEntry{TileID: chunk[0].TileID, Offset: uint64(len(leaves)), Length: uint32(len(leaf))})
			leaves = append(leaves, leaf...)
		}
		root = serializeDir(rootEntries)
	}
	off := uint64(pmtilesHeaderLen)
	hd := pmtilesHeader{
		RootDirOffset: off, RootDirLength: uint64(len(root)),
		MetadataOffset: off + uint64(len(root)),
		LeafDirsOffset: off + uint64(len(root)), LeafDirsLength: uint64(len(leaves)),
		TileDataOffset: off + uint64(len(root)) + uint64(len(leaves)), TileDataLength: uint64(data.Len()),
		InternalCompression: pmtilesCompressionGzip, TileCompression: pmtilesCompressionNone, TileType: pmtilesTypeMVT,
		MinZoom: minZ, MaxZoom: maxZ, MinLon: bounds[0], MinLat: bounds[1], MaxLon: bounds[2], MaxLat: bounds[3],
	}
	h := encodePMTilesHeader(hd, true, uint64(len(tiles)), uint64(len(entries)), uint64(len(entries)))
	path := filepath.Join(t.TempDir(), "test.pmtiles")
	var file bytes.Buffer
	file.Write(h)
	file.Write(root)
	file.Write(leaves)
	file.Write(data.Bytes())
	if err := os.WriteFile(path, file.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func allTiles(maxZ uint8) map[[3]uint32]string {
	tiles := map[[3]uint32]string{}
	for z := uint32(0); z <= uint32(maxZ); z++ {
		for x := uint32(0); x < 1<<z; x++ {
			for y := uint32(0); y < 1<<z; y++ {
				content := fmt.Sprintf("tile %d/%d/%d", z, x, y)
				if z == uint32(maxZ) && x%2 == 0 {
					content = "ocean" // repeated tiles, stored once as runs
				}
				tiles[[3]uint32{z, x, y}] = content
			}
		}
	}
	return tiles
}

func TestPMTilesLookup(t *testing.T) {
	tiles := allTiles(5)
	world := [4]float64{-180, -85, 180, 85}
	for _, leafSize := range []int{0, 7} { // root only, and root + leaf directories
		t.Run(fmt.Sprintf("leafSize=%d", leafSize), func(t *testing.T) {
			a, err := openPMTiles(testArchive(t, tiles, leafSize, world, 0, 5))
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if a.header.MaxZoom != 5 || a.header.MinLon != -180 || a.header.MaxLat != 85 {
				t.Fatalf("header: %+v", a.header)
			}
			for k, want := range tiles {
				got, err := a.Tile(uint8(k[0]), k[1], k[2])
				if err != nil || string(got) != want {
					t.Fatalf("%v: %q, %v; want %q", k, got, err, want)
				}
			}
			if got, err := a.Tile(6, 0, 0); got != nil || err != nil {
				t.Fatal("a zoom level the archive doesn't have should be absent")
			}
		})
	}
}

func TestPMTilesMissingTiles(t *testing.T) {
	tiles := map[[3]uint32]string{{3, 2, 3}: "a", {3, 5, 1}: "b"}
	a, err := openPMTiles(testArchive(t, tiles, 1, [4]float64{-10, -10, 10, 10}, 3, 3))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if got, _ := a.Tile(3, 5, 1); string(got) != "b" {
		t.Fatalf("got %q", got)
	}
	for _, k := range [][3]uint32{{3, 0, 0}, {3, 7, 7}, {3, 2, 2}} {
		if got, err := a.Tile(uint8(k[0]), k[1], k[2]); got != nil || err != nil {
			t.Fatalf("%v should be absent", k)
		}
	}
}

func TestPMTilesRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string][]byte{
		"empty":       {},
		"not pmtiles": []byte("hello world, this is not a map file at all, but it is long enough to be a header" + string(make([]byte, 64))),
		"version 2":   append([]byte("PMTiles\x02"), make([]byte, 200)...),
	} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, content, 0o644)
		if _, err := openPMTiles(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A header whose root directory points past the end of the file.
	h := make([]byte, pmtilesHeaderLen)
	copy(h, "PMTiles\x03")
	binary.LittleEndian.PutUint64(h[8:], 127)
	binary.LittleEndian.PutUint64(h[16:], 1<<20)
	p := filepath.Join(dir, "truncated")
	os.WriteFile(p, h, 0o644)
	if _, err := openPMTiles(p); err == nil {
		t.Error("truncated: accepted")
	}
}

func TestTileBounds(t *testing.T) {
	w, s, e, n := tileBounds(0, 0, 0)
	if w != -180 || e != 180 || n < 85.05 || n > 85.06 || s > -85.05 {
		t.Fatalf("world tile: %v %v %v %v", w, s, e, n)
	}
	w, s, e, n = tileBounds(1, 1, 0)
	if w != 0 || e != 180 || s != 0 || n < 85 {
		t.Fatalf("north-east quarter: %v %v %v %v", w, s, e, n)
	}
}
