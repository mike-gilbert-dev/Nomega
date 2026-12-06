package main

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// thinMachO returns a minimal valid 64-bit Mach-O executable header for cpu,
// followed by some payload so slices are distinguishable.
func thinMachO(cpu macho.Cpu, sub uint32, payload string) []byte {
	var b bytes.Buffer
	le := binary.LittleEndian
	for _, v := range []uint32{macho.Magic64, uint32(cpu), sub, uint32(macho.TypeExec), 0, 0, 0, 0} {
		binary.Write(&b, le, v)
	}
	b.WriteString(payload)
	return b.Bytes()
}

func TestMakeFat(t *testing.T) {
	arm := thinMachO(macho.CpuArm64, 0, "arm64 slice")
	x86 := thinMachO(macho.CpuAmd64, 3, "x86_64 slice")
	fat, err := makeFat([][]byte{arm, x86})
	if err != nil {
		t.Fatal(err)
	}
	ff, err := macho.NewFatFile(bytes.NewReader(fat))
	if err != nil {
		t.Fatalf("not a valid universal binary: %v", err)
	}
	if len(ff.Arches) != 2 {
		t.Fatalf("got %d slices, want 2", len(ff.Arches))
	}
	want := map[macho.Cpu][]byte{macho.CpuArm64: arm, macho.CpuAmd64: x86}
	for _, a := range ff.Arches {
		if a.Offset%(1<<a.Align) != 0 {
			t.Errorf("%v slice at %d isn't aligned to 2^%d", a.Cpu, a.Offset, a.Align)
		}
		if got := fat[a.Offset : a.Offset+a.Size]; !bytes.Equal(got, want[a.Cpu]) {
			t.Errorf("%v slice content differs", a.Cpu)
		}
	}
	if ff.Arches[0].Align != 14 || ff.Arches[1].Align != 12 {
		t.Errorf("alignments %d/%d, want 14 (arm64) / 12 (x86_64)", ff.Arches[0].Align, ff.Arches[1].Align)
	}
}

func TestMakeFatRejects(t *testing.T) {
	arm := thinMachO(macho.CpuArm64, 0, "a")
	if _, err := makeFat([][]byte{arm}); err == nil {
		t.Error("one input should be rejected")
	}
	if _, err := makeFat([][]byte{arm, arm}); err == nil {
		t.Error("duplicate architecture should be rejected")
	}
	if _, err := makeFat([][]byte{arm, []byte("MZ not a mach-o")}); err == nil {
		t.Error("non-Mach-O input should be rejected")
	}
}

func TestWriteZipPermissions(t *testing.T) {
	dir := t.TempDir()
	write := func(rel string) {
		p := filepath.Join(dir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(rel), 0o644) // Windows has no exec bit; the zip must add it
	}
	write("Nomega.app/Contents/MacOS/nomega")
	write("Nomega.app/Contents/Info.plist")
	write("nomega-linux")
	write("Start Nomega.command")
	write("SHA256SUMS.txt")

	var buf bytes.Buffer
	inputs := []string{
		filepath.Join(dir, "Nomega.app"),
		filepath.Join(dir, "nomega-linux"),
		filepath.Join(dir, "Start Nomega.command"),
		filepath.Join(dir, "SHA256SUMS.txt"),
	}
	if err := writeZip(&buf, inputs); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]fs.FileMode{
		"Nomega.app/":                      fs.ModeDir | 0o755,
		"Nomega.app/Contents/":             fs.ModeDir | 0o755,
		"Nomega.app/Contents/MacOS/":       fs.ModeDir | 0o755,
		"Nomega.app/Contents/MacOS/nomega": 0o755,
		"Nomega.app/Contents/Info.plist":   0o644,
		"nomega-linux":                     0o755,
		"Start Nomega.command":             0o755,
		"SHA256SUMS.txt":                   0o644,
	}
	got := map[string]bool{}
	for _, f := range zr.File {
		got[f.Name] = true
		m, ok := want[f.Name]
		if !ok {
			t.Errorf("unexpected entry %q", f.Name)
			continue
		}
		if f.Mode() != m {
			t.Errorf("%s: mode %v, want %v", f.Name, f.Mode(), m)
		}
		if f.CreatorVersion>>8 != 3 {
			t.Errorf("%s: not marked as made on Unix, so unzip tools would ignore its permissions", f.Name)
		}
	}
	for name := range want {
		if !got[name] {
			t.Errorf("missing entry %q", name)
		}
	}
}
