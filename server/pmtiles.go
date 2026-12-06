package main

// A small reader for PMTiles v3 archives (https://github.com/protomaps/PMTiles/blob/main/spec/v3/spec.md),
// enough to serve tiles from a local file: the header, root and leaf
// directories, and tile lookup by z/x/y. Reads use ReadAt, so one open
// archive serves concurrent requests.

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"sync"

	"github.com/klauspost/compress/zstd"
)

const (
	pmtilesHeaderLen = 127

	pmtilesCompressionNone = 1
	pmtilesCompressionGzip = 2
	pmtilesCompressionBr   = 3
	pmtilesCompressionZstd = 4

	pmtilesTypeMVT = 1

	maxDirectoryBytes = 64 << 20 // sanity limit for one (decompressed) directory
	maxTileBytes      = 32 << 20 // sanity limit for one tile
	leafCacheSize     = 64       // leaf directories kept in memory per archive
)

var errMapUnavailable = errors.New("map file not available")

type pmtilesHeader struct {
	RootDirOffset, RootDirLength   uint64
	MetadataOffset, MetadataLength uint64
	LeafDirsOffset, LeafDirsLength uint64
	TileDataOffset, TileDataLength uint64
	InternalCompression            uint8
	TileCompression                uint8
	TileType                       uint8
	MinZoom, MaxZoom               uint8
	MinLon, MinLat, MaxLon, MaxLat float64
	CenterZoom                     uint8
	CenterLon, CenterLat           float64
}

type pmtilesEntry struct {
	TileID    uint64
	Offset    uint64
	Length    uint32
	RunLength uint32
}

type pmtilesArchive struct {
	f      *os.File
	size   int64
	header pmtilesHeader
	root   []pmtilesEntry

	mu     sync.Mutex
	leaves map[uint64][]pmtilesEntry // by offset within the leaf directory section
	order  []uint64                  // insertion order, for simple eviction
}

func openPMTiles(path string) (*pmtilesArchive, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	a, err := newPMTiles(f)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return a, nil
}

func newPMTiles(f *os.File) (*pmtilesArchive, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	buf := make([]byte, pmtilesHeaderLen)
	if _, err := f.ReadAt(buf, 0); err != nil {
		return nil, fmt.Errorf("not a PMTiles archive: %w", err)
	}
	h, err := parsePMTilesHeader(buf)
	if err != nil {
		return nil, err
	}
	a := &pmtilesArchive{f: f, size: st.Size(), header: h, leaves: map[uint64][]pmtilesEntry{}}
	if a.root, err = a.readDirectory(h.RootDirOffset, h.RootDirLength); err != nil {
		return nil, fmt.Errorf("root directory: %w", err)
	}
	return a, nil
}

func (a *pmtilesArchive) Close() error { return a.f.Close() }

func parsePMTilesHeader(b []byte) (pmtilesHeader, error) {
	var h pmtilesHeader
	if len(b) < pmtilesHeaderLen || string(b[0:7]) != "PMTiles" {
		return h, errors.New("not a PMTiles archive")
	}
	if b[7] != 3 {
		return h, fmt.Errorf("PMTiles version %d isn't supported (only 3)", b[7])
	}
	le := binary.LittleEndian
	u64 := func(o int) uint64 { return le.Uint64(b[o:]) }
	deg := func(o int) float64 { return float64(int32(le.Uint32(b[o:]))) / 1e7 }
	h.RootDirOffset, h.RootDirLength = u64(8), u64(16)
	h.MetadataOffset, h.MetadataLength = u64(24), u64(32)
	h.LeafDirsOffset, h.LeafDirsLength = u64(40), u64(48)
	h.TileDataOffset, h.TileDataLength = u64(56), u64(64)
	h.InternalCompression, h.TileCompression, h.TileType = b[97], b[98], b[99]
	h.MinZoom, h.MaxZoom = b[100], b[101]
	h.MinLon, h.MinLat, h.MaxLon, h.MaxLat = deg(102), deg(106), deg(110), deg(114)
	h.CenterZoom = b[118]
	h.CenterLon, h.CenterLat = deg(119), deg(123)
	if h.MinZoom > h.MaxZoom || h.MaxZoom > 31 {
		return h, errors.New("PMTiles header has invalid zoom levels")
	}
	return h, nil
}

// readAt reads length bytes at offset, checking they're inside the file.
func (a *pmtilesArchive) readAt(offset, length uint64, limit uint64) ([]byte, error) {
	if length > limit || offset > uint64(a.size) || length > uint64(a.size)-offset {
		return nil, errors.New("PMTiles archive is damaged or incomplete")
	}
	buf := make([]byte, length)
	if _, err := a.f.ReadAt(buf, int64(offset)); err != nil {
		return nil, err
	}
	return buf, nil
}

func (a *pmtilesArchive) readDirectory(offset, length uint64) ([]pmtilesEntry, error) {
	raw, err := a.readAt(offset, length, maxDirectoryBytes)
	if err != nil {
		return nil, err
	}
	data, err := decompress(raw, a.header.InternalCompression, maxDirectoryBytes)
	if err != nil {
		return nil, err
	}
	return parseDirectory(data)
}

// parseDirectory decodes a serialized directory: the entry count, then the
// tile IDs (delta-coded), run lengths, lengths and offsets, all as varints.
// An offset of 0 means "right after the previous entry".
func parseDirectory(b []byte) ([]pmtilesEntry, error) {
	r := bytes.NewReader(b)
	next := func() (uint64, error) { return binary.ReadUvarint(r) }
	n, err := next()
	if err != nil {
		return nil, errors.New("PMTiles directory is damaged")
	}
	if n > uint64(len(b)) { // every entry takes at least 4 bytes
		return nil, errors.New("PMTiles directory is damaged")
	}
	entries := make([]pmtilesEntry, n)
	var id uint64
	for i := range entries {
		d, err := next()
		if err != nil {
			return nil, errors.New("PMTiles directory is damaged")
		}
		id += d
		entries[i].TileID = id
	}
	for i := range entries {
		v, err := next()
		if err != nil || v > math32 {
			return nil, errors.New("PMTiles directory is damaged")
		}
		entries[i].RunLength = uint32(v)
	}
	for i := range entries {
		v, err := next()
		if err != nil || v > math32 {
			return nil, errors.New("PMTiles directory is damaged")
		}
		entries[i].Length = uint32(v)
	}
	for i := range entries {
		v, err := next()
		if err != nil {
			return nil, errors.New("PMTiles directory is damaged")
		}
		switch {
		case v > 0:
			entries[i].Offset = v - 1
		case i > 0:
			entries[i].Offset = entries[i-1].Offset + uint64(entries[i-1].Length)
		default:
			return nil, errors.New("PMTiles directory is damaged")
		}
	}
	return entries, nil
}

const math32 = 1<<32 - 1

// findEntry returns the entry covering tileID: a tile (RunLength > 0) whose
// run includes it, or a leaf directory (RunLength == 0) that may contain it.
func findEntry(entries []pmtilesEntry, tileID uint64) (pmtilesEntry, bool) {
	i := sort.Search(len(entries), func(i int) bool { return entries[i].TileID > tileID }) - 1
	if i < 0 {
		return pmtilesEntry{}, false
	}
	e := entries[i]
	if e.RunLength == 0 || tileID-e.TileID < uint64(e.RunLength) {
		return e, true
	}
	return pmtilesEntry{}, false
}

func (a *pmtilesArchive) leaf(offset, length uint64) ([]pmtilesEntry, error) {
	a.mu.Lock()
	if d, ok := a.leaves[offset]; ok {
		a.mu.Unlock()
		return d, nil
	}
	a.mu.Unlock()
	if offset > a.header.LeafDirsLength {
		return nil, errors.New("PMTiles archive is damaged")
	}
	d, err := a.readDirectory(a.header.LeafDirsOffset+offset, length)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.leaves[offset]; !ok {
		if len(a.order) >= leafCacheSize {
			delete(a.leaves, a.order[0])
			a.order = a.order[1:]
		}
		a.leaves[offset] = d
		a.order = append(a.order, offset)
	}
	return d, nil
}

// Tile returns the stored (possibly compressed) bytes of tile z/x/y, or nil
// if the archive doesn't have it.
func (a *pmtilesArchive) Tile(z uint8, x, y uint32) ([]byte, error) {
	if z < a.header.MinZoom || z > a.header.MaxZoom {
		return nil, nil
	}
	id := zxyToTileID(z, x, y)
	dir := a.root
	for depth := 0; depth < 4; depth++ { // the spec allows at most 3 levels of leaves
		e, ok := findEntry(dir, id)
		if !ok {
			return nil, nil
		}
		if e.RunLength > 0 {
			if e.Offset > a.header.TileDataLength {
				return nil, errors.New("PMTiles archive is damaged")
			}
			return a.readAt(a.header.TileDataOffset+e.Offset, uint64(e.Length), maxTileBytes)
		}
		var err error
		if dir, err = a.leaf(e.Offset, uint64(e.Length)); err != nil {
			return nil, err
		}
	}
	return nil, errors.New("PMTiles directories are nested too deeply")
}

// zxyToTileID numbers tiles as PMTiles does: all tiles of lower zoom levels
// first, then a Hilbert curve over the z level.
func zxyToTileID(z uint8, x, y uint32) uint64 {
	id := (uint64(1)<<(2*uint(z)) - 1) / 3
	for s := uint32(1) << z >> 1; s > 0; s >>= 1 {
		var rx, ry uint32
		if x&s != 0 {
			rx = 1
		}
		if y&s != 0 {
			ry = 1
		}
		id += uint64(s) * uint64(s) * uint64((3*rx)^ry)
		if ry == 0 {
			if rx == 1 {
				x = s - 1 - x
				y = s - 1 - y
			}
			x, y = y, x
		}
	}
	return id
}

// tileIDToZxy is the inverse of zxyToTileID.
func tileIDToZxy(id uint64) (z uint8, x, y uint32) {
	var acc uint64
	for z = 0; z < 32; z++ {
		n := uint64(1) << (2 * uint(z))
		if id < acc+n {
			break
		}
		acc += n
	}
	t := id - acc
	for s := uint32(1); s < uint32(1)<<z; s <<= 1 {
		rx := uint32(1 & (t / 2))
		ry := uint32(1 & (t ^ uint64(rx)))
		if ry == 0 {
			if rx == 1 {
				x = s - 1 - x
				y = s - 1 - y
			}
			x, y = y, x
		}
		x += s * rx
		y += s * ry
		t /= 4
	}
	return z, x, y
}

func decompress(b []byte, compression uint8, limit int64) ([]byte, error) {
	switch compression {
	case pmtilesCompressionNone, 0:
		return b, nil
	case pmtilesCompressionGzip:
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return readLimited(zr, limit)
	case pmtilesCompressionZstd:
		zr, err := zstd.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return readLimited(zr, limit)
	}
	return nil, fmt.Errorf("PMTiles compression %d isn't supported", compression)
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("PMTiles data is unexpectedly large")
	}
	return data, nil
}

// tileForBrowser returns a tile's bytes and the Content-Encoding to send
// them with. Browsers decode gzip and brotli themselves; zstd tiles are
// decompressed here, since not every browser accepts zstd.
func tileForBrowser(data []byte, compression uint8) ([]byte, string, error) {
	switch compression {
	case pmtilesCompressionGzip:
		return data, "gzip", nil
	case pmtilesCompressionBr:
		return data, "br", nil
	case pmtilesCompressionZstd:
		raw, err := decompress(data, compression, maxTileBytes)
		return raw, "", err
	}
	return data, "", nil
}

// ---- Writing ----

// encodeDirectory serializes directory entries (the inverse of
// parseDirectory), without compression.
func encodeDirectory(entries []pmtilesEntry) []byte {
	var b bytes.Buffer
	var tmp [binary.MaxVarintLen64]byte
	put := func(v uint64) { b.Write(tmp[:binary.PutUvarint(tmp[:], v)]) }
	put(uint64(len(entries)))
	var last uint64
	for _, e := range entries {
		put(e.TileID - last)
		last = e.TileID
	}
	for _, e := range entries {
		put(uint64(e.RunLength))
	}
	for _, e := range entries {
		put(uint64(e.Length))
	}
	for i, e := range entries {
		if i > 0 && e.Offset == entries[i-1].Offset+uint64(entries[i-1].Length) {
			put(0)
		} else {
			put(e.Offset + 1)
		}
	}
	return b.Bytes()
}

func gzipBytes(b []byte) []byte {
	var out bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&out, gzip.BestCompression)
	zw.Write(b)
	zw.Close()
	return out.Bytes()
}

// buildDirectories turns tile entries (sorted by tile ID) into a gzipped
// root directory and leaf directories. The header and root directory must
// fit in the first 16 KB of the file (so a reader can fetch them in one
// request); when the entries don't fit, they go into leaf directories,
// whose size grows until the root fits.
func buildDirectories(entries []pmtilesEntry) (root, leaves []byte) {
	const rootLimit = 16384 - pmtilesHeaderLen
	if root = gzipBytes(encodeDirectory(entries)); len(root) <= rootLimit {
		return root, nil
	}
	for leafSize := 4096; ; leafSize *= 2 {
		var rootEntries []pmtilesEntry
		var leafData bytes.Buffer
		for i := 0; i < len(entries); i += leafSize {
			chunk := entries[i:min(i+leafSize, len(entries))]
			leaf := gzipBytes(encodeDirectory(chunk))
			rootEntries = append(rootEntries, pmtilesEntry{TileID: chunk[0].TileID, Offset: uint64(leafData.Len()), Length: uint32(len(leaf))})
			leafData.Write(leaf)
		}
		if root = gzipBytes(encodeDirectory(rootEntries)); len(root) <= rootLimit {
			return root, leafData.Bytes()
		}
	}
}

// encodePMTilesHeader writes the 127-byte header for h. The counts are the
// number of tiles addressed, directory entries, and distinct tile contents.
func encodePMTilesHeader(h pmtilesHeader, clustered bool, addressed, entries, contents uint64) []byte {
	b := make([]byte, pmtilesHeaderLen)
	copy(b, "PMTiles")
	b[7] = 3
	le := binary.LittleEndian
	for i, v := range []uint64{
		h.RootDirOffset, h.RootDirLength, h.MetadataOffset, h.MetadataLength,
		h.LeafDirsOffset, h.LeafDirsLength, h.TileDataOffset, h.TileDataLength,
		addressed, entries, contents,
	} {
		le.PutUint64(b[8+8*i:], v)
	}
	if clustered {
		b[96] = 1
	}
	b[97], b[98], b[99] = h.InternalCompression, h.TileCompression, h.TileType
	b[100], b[101] = h.MinZoom, h.MaxZoom
	e7 := func(o int, deg float64) { le.PutUint32(b[o:], uint32(int32(math.Round(deg*1e7)))) }
	e7(102, h.MinLon)
	e7(106, h.MinLat)
	e7(110, h.MaxLon)
	e7(114, h.MaxLat)
	b[118] = h.CenterZoom
	e7(119, h.CenterLon)
	e7(123, h.CenterLat)
	return b
}
