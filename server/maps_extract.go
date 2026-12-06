package main

// Extracting a map region from a remote PMTiles archive (the Protomaps
// world build) onto the drive, the way `pmtiles extract` does, but inside
// the launcher so the Store can install regional map packs without anyone
// hosting files (see docs/design/Maps.md in the vault).
//
//  1. Work out which tiles cover the region, zoom by zoom.
//  2. Read the remote archive's header and directories with HTTP range
//     requests, only the parts those tiles need.
//  3. Download the tiles' bytes in a few large ranges (nearby tiles are next
//     to each other in the file) and write a new archive: header, root
//     directory, metadata, leaf directories, tile data.
//  4. Open the new archive and check every tile is there with the right size.
//
// There is no published checksum for an extract (every one is unique), so
// step 4 is what checks the result. The installer then records the file's
// size and SHA-256 in pack.json like any other file.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- Regions ----

// mapRegion is the area a map pack covers: a bounding box, optionally
// narrowed to polygons (lon/lat; the first ring of each polygon is its
// outline. Further rings are holes and are ignored: a little extra is fine).
type mapRegion struct {
	BBox     [4]float64       `json:"bbox"` // west, south, east, north
	Polygons [][][][2]float64 `json:"polygons,omitempty"`
}

const (
	regionOutside = iota
	regionPartly
	regionInside
)

// maxExtractTiles stops a region/zoom combination that would be far too big
// (the whole world at street level is over a billion tiles). A variable so
// tests can lower it.
var maxExtractTiles = 20_000_000

func (r *mapRegion) validate() error {
	b := r.BBox
	if !(b[0] >= -180 && b[2] <= 180 && b[1] >= -90 && b[3] <= 90 && b[0] < b[2] && b[1] < b[3]) {
		return errors.New("the map region's bbox is invalid")
	}
	for _, poly := range r.Polygons {
		if len(poly) == 0 || len(poly[0]) < 3 {
			return errors.New("a map region polygon needs at least 3 points")
		}
	}
	return nil
}

// classify says whether a lon/lat rectangle is outside the region, partly
// in it, or entirely inside it.
func (r *mapRegion) classify(w, s, e, n float64) int {
	b := r.BBox
	// Touching the box only along an edge doesn't count.
	if e <= b[0] || w >= b[2] || n <= b[1] || s >= b[3] {
		return regionOutside
	}
	if len(r.Polygons) == 0 {
		if w >= b[0] && e <= b[2] && s >= b[1] && n <= b[3] {
			return regionInside
		}
		return regionPartly
	}
	result := regionOutside
	for _, poly := range r.Polygons {
		switch rectAndRing(w, s, e, n, poly[0]) {
		case regionInside:
			return regionInside
		case regionPartly:
			result = regionPartly
		}
	}
	return result
}

// rectAndRing classifies a rectangle against one polygon outline.
func rectAndRing(w, s, e, n float64, ring [][2]float64) int {
	for i := range ring {
		a, b := ring[i], ring[(i+1)%len(ring)]
		if segmentTouchesRect(a, b, w, s, e, n) {
			return regionPartly
		}
	}
	// No edge comes near the rectangle: it's either all inside or all outside.
	if pointInRing((w+e)/2, (s+n)/2, ring) {
		return regionInside
	}
	return regionOutside
}

// segmentTouchesRect reports whether any part of segment a-b lies in the
// rectangle (Liang–Barsky clipping).
func segmentTouchesRect(a, b [2]float64, w, s, e, n float64) bool {
	t0, t1 := 0.0, 1.0
	dx, dy := b[0]-a[0], b[1]-a[1]
	for _, c := range [4][2]float64{{-dx, a[0] - w}, {dx, e - a[0]}, {-dy, a[1] - s}, {dy, n - a[1]}} {
		p, q := c[0], c[1]
		if p == 0 {
			if q < 0 {
				return false
			}
			continue
		}
		t := q / p
		if p < 0 {
			if t > t1 {
				return false
			}
			t0 = math.Max(t0, t)
		} else {
			if t < t0 {
				return false
			}
			t1 = math.Min(t1, t)
		}
	}
	return t0 <= t1
}

func pointInRing(x, y float64, ring [][2]float64) bool {
	in := false
	for i, j := 0, len(ring)-1; i < len(ring); j, i = i, i+1 {
		a, b := ring[i], ring[j]
		if (a[1] > y) != (b[1] > y) && x < (b[0]-a[0])*(y-a[1])/(b[1]-a[1])+a[0] {
			in = !in
		}
	}
	return in
}

// tileIDs returns the sorted IDs of the tiles that cover the region at zoom
// levels minZ..maxZ. It walks down from the world tile, skipping everything
// under a tile that's outside the region and not re-checking under a tile
// that's entirely inside it.
func (r *mapRegion) tileIDs(minZ, maxZ uint8) ([]uint64, error) {
	var ids []uint64
	var walk func(z uint8, x, y uint32, inside bool) error
	walk = func(z uint8, x, y uint32, inside bool) error {
		if !inside {
			switch r.classify(tileBounds(z, x, y)) {
			case regionOutside:
				return nil
			case regionInside:
				inside = true
			}
		}
		if z >= minZ {
			if len(ids) >= maxExtractTiles {
				return errors.New("this map region is too large at this level of detail")
			}
			ids = append(ids, zxyToTileID(z, x, y))
		}
		if z == maxZ {
			return nil
		}
		for _, d := range [4][2]uint32{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
			if err := walk(z+1, 2*x+d[0], 2*y+d[1], inside); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(0, 0, 0, false); err != nil {
		return nil, err
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

// ---- Where the world map comes from ----

// mapSource is a known place to extract maps from. Catalogue entries name a
// source; they can't point the app at arbitrary servers.
type mapSource struct {
	BuildsIndex string // JSON list of builds ([{key, version, size}])
	BuildBase   string // a build's URL is BuildBase + key
	Major       string // style compatibility: only builds of this major version
}

var mapSources = map[string]mapSource{
	"protomaps-v4": {
		BuildsIndex: "https://build-metadata.protomaps.dev/builds.json",
		BuildBase:   "https://build.protomaps.com/",
		Major:       "4",
	},
}

// resolveMapBuild returns the URL and name (e.g. "20261206") of the newest
// build of a source. Protomaps keeps daily builds for a week and fewer after
// that, so the build is picked when the download starts.
func resolveMapBuild(ctx context.Context, sourceName string) (url, build string, err error) {
	src, ok := mapSources[sourceName]
	if !ok {
		return "", "", fmt.Errorf("unknown map source %q", sourceName)
	}
	var builds []struct {
		Key     string `json:"key"`
		Version string `json:"version"`
		Size    int64  `json:"size"`
	}
	// The list is small: give each try a time limit so a stalled connection
	// is retried instead of hanging the install.
	err = withRetries(ctx, func() error {
		reqCtx, cancel := context.WithTimeout(ctx, storeStallAfter)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, "GET", src.BuildsIndex, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "nomega/"+version)
		resp, err := storeHTTPClient.Do(req)
		if err != nil {
			if reqCtx.Err() != nil && ctx.Err() == nil {
				return errors.New("couldn't get the list of map builds: the connection stalled")
			}
			return fmt.Errorf("couldn't get the list of map builds: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return &httpStatusError{status: resp.StatusCode, url: src.BuildsIndex}
		}
		builds = builds[:0]
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&builds); err != nil {
			if reqCtx.Err() != nil && ctx.Err() == nil {
				return errors.New("couldn't get the list of map builds: the connection stalled")
			}
			return fmt.Errorf("the list of map builds can't be read: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	best := ""
	for _, b := range builds {
		name := strings.TrimSuffix(b.Key, ".pmtiles")
		if len(name) != 8 || name+".pmtiles" != b.Key || b.Size <= 0 || !strings.HasPrefix(b.Version, src.Major+".") {
			continue
		}
		if _, err := strconv.Atoi(name); err == nil && name > best {
			best = name
		}
	}
	if best == "" {
		return "", "", errors.New("no suitable map build is available right now")
	}
	return src.BuildBase + best + ".pmtiles", best, nil
}

// ---- Reading the remote archive ----

// fetchRange downloads length bytes at offset from url, retrying dropped
// connections. The server must answer with exactly that range.
func fetchRange(ctx context.Context, url string, offset, length uint64) ([]byte, error) {
	var buf []byte
	err := withRetries(ctx, func() error {
		out := make([]byte, 0, length)
		w := &sliceWriter{buf: &out}
		if err := fetchRangeTo(ctx, url, offset, length, w, nil); err != nil {
			return err
		}
		buf = out
		return nil
	})
	return buf, err
}

type sliceWriter struct{ buf *[]byte }

func (s *sliceWriter) Write(p []byte) (int, error) {
	*s.buf = append(*s.buf, p...)
	return len(p), nil
}

// errNoRanges means the server ignored the Range header; downloading the
// whole world map instead would be a disaster, so this isn't retried.
var errNoRanges = errors.New("the map server didn't send just the requested part of the file")

// fetchRangeTo streams one byte range of url into w.
func fetchRangeTo(ctx context.Context, url string, offset, length uint64, w io.Writer, progress func(n int64)) error {
	if length == 0 {
		return nil
	}
	// Drop the connection if no data arrives for storeStallAfter.
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchdog := time.AfterFunc(storeStallAfter, cancel)
	defer watchdog.Stop()
	req, err := http.NewRequestWithContext(reqCtx, "GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "nomega/"+version)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	resp, err := storeHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent:
	case http.StatusOK:
		return errNoRanges
	default:
		return &httpStatusError{status: resp.StatusCode, url: url}
	}
	// A range that runs past the end of the file comes back shorter
	// ("bytes 0-9999/10000"); that's only fine when it reaches the end.
	if start, end, size, ok := parseContentRange(resp.Header.Get("Content-Range")); ok && start == offset && end+1 == size && end-start+1 < length {
		length = end - start + 1
	}
	n, err := io.Copy(w, &packProgressReader{r: io.LimitReader(resp.Body, int64(length)), progress: func(n int64) {
		watchdog.Reset(storeStallAfter)
		if progress != nil {
			progress(n)
		}
	}})
	if err != nil {
		if reqCtx.Err() != nil && ctx.Err() == nil {
			return errors.New("the download stalled")
		}
		return err
	}
	if uint64(n) != length {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// parseContentRange reads "bytes start-end/size".
func parseContentRange(v string) (start, end, size uint64, ok bool) {
	var err error
	rest, found := strings.CutPrefix(v, "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	rng, total, found := strings.Cut(rest, "/")
	a, b, found2 := strings.Cut(rng, "-")
	if !found || !found2 {
		return 0, 0, 0, false
	}
	if start, err = strconv.ParseUint(a, 10, 64); err != nil {
		return 0, 0, 0, false
	}
	if end, err = strconv.ParseUint(b, 10, 64); err != nil || end < start {
		return 0, 0, 0, false
	}
	if size, err = strconv.ParseUint(total, 10, 64); err != nil {
		return 0, 0, 0, false
	}
	return start, end, size, true
}

// withRetries runs f until it succeeds, the job is stopped, or it has
// failed storeMaxRounds times. Errors that won't go away aren't retried.
func withRetries(ctx context.Context, f func() error) error {
	var err error
	for attempt := 1; attempt <= storeMaxRounds; attempt++ {
		if err = f(); err == nil || ctx.Err() != nil || errors.Is(err, errNoRanges) {
			break
		}
		var se *httpStatusError
		if errors.As(err, &se) && se.status >= 400 && se.status < 500 && se.status != http.StatusTooManyRequests {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(storeRetryDelay(attempt)):
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// remoteTile is one tile to copy: where its bytes are in the source's tile
// data section.
type remoteTile struct {
	id     uint64
	offset uint64
	length uint32
}

// collectRemoteTiles finds the source location of every wanted tile that
// the archive has, reading leaf directories (in batches) as needed.
// onLeaves, if set, reports leaf directory requests done and planned so far.
func collectRemoteTiles(ctx context.Context, url string, h pmtilesHeader, root []pmtilesEntry, ids []uint64, onLeaves func(done, total int)) ([]remoteTile, error) {
	var tiles []remoteTile
	leavesDone, leavesTotal := 0, 0
	type dirIDs struct {
		entries []pmtilesEntry
		ids     []uint64
	}
	level := []dirIDs{{root, ids}}
	for depth := 0; len(level) > 0; depth++ {
		if depth > 3 {
			return nil, errors.New("the map's directories are nested too deeply")
		}
		// Leaf directories needed at this level, with the IDs to look up in each.
		type leafKey struct{ offset, length uint64 }
		wanted := map[leafKey][]uint64{}
		for _, d := range level {
			for _, id := range d.ids {
				e, ok := findEntry(d.entries, id)
				switch {
				case !ok:
				case e.RunLength > 0:
					tiles = append(tiles, remoteTile{id: id, offset: e.Offset, length: e.Length})
				default:
					k := leafKey{e.Offset, uint64(e.Length)}
					wanted[k] = append(wanted[k], id)
				}
			}
		}
		keys := make([]leafKey, 0, len(wanted))
		for k := range wanted {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i].offset < keys[j].offset })
		level = nil
		leavesTotal += len(keys)
		// Fetch leaves that are close together in one request.
		for i := 0; i < len(keys); {
			j := i + 1
			end := keys[i].offset + keys[i].length
			for j < len(keys) && keys[j].offset <= end+64<<10 && keys[j].offset+keys[j].length-keys[i].offset <= 32<<20 {
				end = max(end, keys[j].offset+keys[j].length)
				j++
			}
			if keys[i].offset > h.LeafDirsLength {
				return nil, errors.New("the map's directories are damaged")
			}
			data, err := fetchRange(ctx, url, h.LeafDirsOffset+keys[i].offset, end-keys[i].offset)
			if err != nil {
				return nil, err
			}
			for _, k := range keys[i:j] {
				raw := data[k.offset-keys[i].offset : k.offset-keys[i].offset+k.length]
				dec, err := decompress(raw, h.InternalCompression, maxDirectoryBytes)
				if err != nil {
					return nil, err
				}
				entries, err := parseDirectory(dec)
				if err != nil {
					return nil, err
				}
				level = append(level, dirIDs{entries, wanted[k]})
			}
			leavesDone += j - i
			if onLeaves != nil {
				onLeaves(leavesDone, leavesTotal)
			}
			i = j
		}
	}
	sort.Slice(tiles, func(i, j int) bool { return tiles[i].id < tiles[j].id })
	return tiles, nil
}

// ---- Extracting ----

// extractStats describes a finished extract.
type extractStats struct {
	Tiles int    // tiles in the new archive
	Bytes int64  // size of the new archive
	Build string // which build it came from, if known
}

// extractPMTiles copies the tiles of region (zoom minZ..maxZ) from the
// archive at url into a new archive at out. progress reports downloaded
// bytes against the expected total; detail describes the current step.
func extractPMTiles(ctx context.Context, url string, region mapRegion, minZ, maxZ uint8, out string,
	progress func(done, total int64), detail func(string)) (extractStats, error) {
	var stats extractStats
	if err := region.validate(); err != nil {
		return stats, err
	}
	detail("Reading the map's index")
	h, root, err := remoteIndex(ctx, url)
	if err != nil {
		return stats, err
	}
	minZ, maxZ = max(minZ, h.MinZoom), min(maxZ, h.MaxZoom)
	if minZ > maxZ {
		return stats, errors.New("the source has no tiles at the requested zoom levels")
	}

	ids, err := region.tileIDs(minZ, maxZ)
	if err != nil {
		return stats, err
	}
	tiles, err := collectRemoteTiles(ctx, url, h, root, ids, func(done, total int) {
		detail(fmt.Sprintf("Reading the map's index (%d of %d parts)", done, total))
	})
	if err != nil {
		return stats, err
	}
	if len(tiles) == 0 {
		return stats, errors.New("the map has no tiles in this region")
	}

	// Each distinct tile content is stored once (ocean tiles repeat), in
	// source order, which for a clustered source is also tile ID order.
	type content struct {
		srcOffset uint64
		length    uint32
		dstOffset uint64
	}
	bySrc := map[uint64]*content{}
	var contents []*content
	for _, t := range tiles {
		if t.offset > h.TileDataLength || uint64(t.length) > maxTileBytes {
			return stats, errors.New("the map's directories are damaged")
		}
		if c, ok := bySrc[t.offset]; ok {
			if c.length != t.length {
				return stats, errors.New("the map's directories are damaged")
			}
			continue
		}
		c := &content{srcOffset: t.offset, length: t.length}
		bySrc[t.offset] = c
		contents = append(contents, c)
	}
	sort.Slice(contents, func(i, j int) bool { return contents[i].srcOffset < contents[j].srcOffset })
	var dataLen uint64
	for _, c := range contents {
		c.dstOffset = dataLen
		dataLen += uint64(c.length)
	}

	// Directory entries for the new archive, with runs of identical tiles merged.
	var entries []pmtilesEntry
	for _, t := range tiles {
		dst := bySrc[t.offset].dstOffset
		if n := len(entries); n > 0 && entries[n-1].TileID+uint64(entries[n-1].RunLength) == t.id && entries[n-1].Offset == dst {
			entries[n-1].RunLength++
			continue
		}
		entries = append(entries, pmtilesEntry{TileID: t.id, Offset: dst, Length: t.length, RunLength: 1})
	}
	rootDir, leafDirs := buildDirectories(entries)

	var metadata []byte
	if h.MetadataLength > 0 && h.MetadataLength < 16<<20 {
		if metadata, err = fetchRange(ctx, url, h.MetadataOffset, h.MetadataLength); err != nil {
			return stats, err
		}
	}

	// Download ranges: neighbouring tiles merged into one request when the
	// gap between them is small.
	type chunk struct {
		offset, length uint64
		contents       []*content
	}
	var chunks []chunk
	var total int64
	for _, c := range contents {
		end := c.srcOffset + uint64(c.length)
		if n := len(chunks); n > 0 {
			last := &chunks[n-1]
			if c.srcOffset <= last.offset+last.length+256<<10 && end-last.offset <= 64<<20 {
				total += int64(end - (last.offset + last.length))
				last.length = end - last.offset
				last.contents = append(last.contents, c)
				continue
			}
		}
		chunks = append(chunks, chunk{offset: c.srcOffset, length: uint64(c.length), contents: []*content{c}})
		total += int64(c.length)
	}

	nh := h
	nh.InternalCompression = pmtilesCompressionGzip
	nh.MinZoom, nh.MaxZoom = minZ, maxZ
	nh.MinLon, nh.MinLat = math.Max(region.BBox[0], -180), math.Max(region.BBox[1], -85.0511)
	nh.MaxLon, nh.MaxLat = math.Min(region.BBox[2], 180), math.Min(region.BBox[3], 85.0511)
	nh.CenterLon, nh.CenterLat = (nh.MinLon+nh.MaxLon)/2, (nh.MinLat+nh.MaxLat)/2
	nh.CenterZoom = minZ
	nh.RootDirOffset = pmtilesHeaderLen
	nh.RootDirLength = uint64(len(rootDir))
	nh.MetadataOffset = nh.RootDirOffset + nh.RootDirLength
	nh.MetadataLength = uint64(len(metadata))
	if len(metadata) > 0 && h.InternalCompression != pmtilesCompressionGzip {
		// Metadata keeps the source's compression; directories are gzip.
		if dec, err := decompress(metadata, h.InternalCompression, 16<<20); err == nil {
			metadata = gzipBytes(dec)
			nh.MetadataLength = uint64(len(metadata))
		} else {
			metadata, nh.MetadataLength = nil, 0
		}
	}
	nh.LeafDirsOffset = nh.MetadataOffset + nh.MetadataLength
	nh.LeafDirsLength = uint64(len(leafDirs))
	nh.TileDataOffset = nh.LeafDirsOffset + nh.LeafDirsLength
	nh.TileDataLength = dataLen

	f, err := os.Create(out)
	if err != nil {
		return stats, fmt.Errorf("can't write to the drive: %w", err)
	}
	ok := false
	defer func() {
		f.Close()
		if !ok {
			os.Remove(out)
		}
	}()
	bw := bufio.NewWriterSize(f, 1<<20)
	for _, part := range [][]byte{
		encodePMTilesHeader(nh, true, uint64(len(tiles)), uint64(len(entries)), uint64(len(contents))),
		rootDir, metadata, leafDirs,
	} {
		if _, err := bw.Write(part); err != nil {
			return stats, fmt.Errorf("can't write to the drive: %w", err)
		}
	}

	detail("Downloading map tiles")
	var done int64
	progress(0, total)
	for _, ch := range chunks {
		buf := make([]byte, 0, ch.length)
		err := withRetries(ctx, func() error {
			buf = buf[:0]
			return fetchRangeTo(ctx, url, h.TileDataOffset+ch.offset, ch.length, &sliceWriter{buf: &buf}, func(n int64) {
				progress(done+n, total)
			})
		})
		if err != nil {
			return stats, err
		}
		if uint64(len(buf)) != ch.length {
			return stats, errors.New("the map's tile data is damaged or incomplete")
		}
		for _, c := range ch.contents {
			start := c.srcOffset - ch.offset
			if _, err := bw.Write(buf[start : start+uint64(c.length)]); err != nil {
				return stats, fmt.Errorf("can't write to the drive: %w", err)
			}
		}
		done += int64(ch.length)
		progress(done, total)
	}
	if err := bw.Flush(); err != nil {
		return stats, fmt.Errorf("can't write to the drive: %w", err)
	}
	if err := f.Sync(); err != nil {
		return stats, fmt.Errorf("can't write to the drive: %w", err)
	}
	if err := f.Close(); err != nil {
		return stats, fmt.Errorf("can't write to the drive: %w", err)
	}

	detail("Checking the map")
	if err := verifyExtract(out, tiles); err != nil {
		return stats, err
	}
	st, err := os.Stat(out)
	if err != nil {
		return stats, err
	}
	ok = true
	return extractStats{Tiles: len(tiles), Bytes: st.Size()}, nil
}

// verifyExtract opens the new archive and checks every tile is there with
// the expected size.
func verifyExtract(path string, tiles []remoteTile) error {
	a, err := openPMTiles(path)
	if err != nil {
		return fmt.Errorf("the extracted map can't be opened: %w", err)
	}
	defer a.Close()
	for _, t := range tiles {
		z, x, y := tileIDToZxy(t.id)
		data, err := a.Tile(z, x, y)
		if err != nil || uint32(len(data)) != t.length {
			return fmt.Errorf("the extracted map is missing tile %d/%d/%d", z, x, y)
		}
	}
	return nil
}

// remoteIndex reads a remote archive's header and root directory (usually
// one request: both are in the first 16 KB).
func remoteIndex(ctx context.Context, url string) (pmtilesHeader, []pmtilesEntry, error) {
	head, err := fetchRange(ctx, url, 0, 16384)
	if err != nil {
		return pmtilesHeader{}, nil, fmt.Errorf("couldn't read the map: %w", err)
	}
	h, err := parsePMTilesHeader(head)
	if err != nil {
		return h, nil, err
	}
	if h.TileType != pmtilesTypeMVT {
		return h, nil, errors.New("the source isn't a vector tile map")
	}
	var rootRaw []byte
	if h.RootDirOffset+h.RootDirLength <= uint64(len(head)) {
		rootRaw = head[h.RootDirOffset : h.RootDirOffset+h.RootDirLength]
	} else if rootRaw, err = fetchRange(ctx, url, h.RootDirOffset, h.RootDirLength); err != nil {
		return h, nil, err
	}
	rootDec, err := decompress(rootRaw, h.InternalCompression, maxDirectoryBytes)
	if err != nil {
		return h, nil, err
	}
	root, err := parseDirectory(rootDec)
	return h, root, err
}

// estimateExtract works out how big an extract would be without downloading
// any tiles (only the directories), like `pmtiles extract --dry-run`.
func estimateExtract(ctx context.Context, url string, region mapRegion, minZ, maxZ uint8) (bytes int64, tiles int, err error) {
	if err := region.validate(); err != nil {
		return 0, 0, err
	}
	h, root, err := remoteIndex(ctx, url)
	if err != nil {
		return 0, 0, err
	}
	minZ, maxZ = max(minZ, h.MinZoom), min(maxZ, h.MaxZoom)
	ids, err := region.tileIDs(minZ, maxZ)
	if err != nil {
		return 0, 0, err
	}
	found, err := collectRemoteTiles(ctx, url, h, root, ids, nil)
	if err != nil {
		return 0, 0, err
	}
	seen := map[uint64]bool{}
	for _, t := range found {
		if !seen[t.offset] {
			seen[t.offset] = true
			bytes += int64(t.length)
		}
	}
	// Directories take roughly 2 bytes per tile once compressed.
	return bytes + int64(len(found))*2 + 16384, len(found), nil
}
