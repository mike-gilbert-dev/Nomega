// Command distpack does the two packaging steps that Windows has no tool for:
//
//	distpack fat -o OUT IN...   merge thin Mach-O launchers (arm64, amd64) into
//	                            one universal binary, like Apple's lipo
//	distpack zip -o OUT IN...   zip files and folders with Unix permissions, so
//	                            launchers and Nomega.app stay runnable after
//	                            unzipping on a Mac or Linux (Compress-Archive
//	                            drops the executable bit)
//
// Used by scripts/build.ps1 and scripts/release.ps1. Standard library only.
package main

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	fl := flag.NewFlagSet(cmd, flag.ExitOnError)
	out := fl.String("o", "", "output file")
	fl.Parse(args)
	if *out == "" || fl.NArg() == 0 {
		usage()
	}
	var err error
	switch cmd {
	case "fat":
		err = makeFatFile(*out, fl.Args())
	case "zip":
		err = makeZipFile(*out, fl.Args())
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "distpack:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: distpack fat -o OUT THIN... | distpack zip -o OUT.zip PATH...")
	os.Exit(2)
}

// ---- universal (fat) Mach-O ----

const fatMagic = 0xcafebabe

// sliceAlign is the log2 alignment of each architecture's slice, matching
// what Apple's lipo uses (16 KB pages on arm64, 4 KB on x86_64).
func sliceAlign(cpu macho.Cpu) uint32 {
	if cpu == macho.CpuArm64 {
		return 14
	}
	return 12
}

func makeFatFile(out string, inputs []string) error {
	var thins [][]byte
	for _, in := range inputs {
		b, err := os.ReadFile(in)
		if err != nil {
			return err
		}
		thins = append(thins, b)
	}
	fat, err := makeFat(thins)
	if err != nil {
		return err
	}
	return os.WriteFile(out, fat, 0o755)
}

func makeFat(thins [][]byte) ([]byte, error) {
	if len(thins) < 2 {
		return nil, errors.New("need at least two thin binaries")
	}
	type arch struct {
		cpu    macho.Cpu
		sub    uint32
		align  uint32
		offset uint32
		data   []byte
	}
	var archs []arch
	seen := map[macho.Cpu]bool{}
	for i, b := range thins {
		f, err := macho.NewFile(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf("input %d is not a thin Mach-O file: %w", i+1, err)
		}
		if f.Magic != macho.Magic64 {
			return nil, fmt.Errorf("input %d is not a 64-bit Mach-O file", i+1)
		}
		if seen[f.Cpu] {
			return nil, fmt.Errorf("input %d repeats architecture %v", i+1, f.Cpu)
		}
		seen[f.Cpu] = true
		archs = append(archs, arch{cpu: f.Cpu, sub: f.SubCpu, align: sliceAlign(f.Cpu), data: b})
	}

	offset := uint64(8 + 20*len(archs))
	for i := range archs {
		a := uint64(1) << archs[i].align
		offset = (offset + a - 1) &^ (a - 1)
		if offset+uint64(len(archs[i].data)) > 1<<32-1 {
			return nil, errors.New("universal binary would be larger than 4 GB")
		}
		archs[i].offset = uint32(offset)
		offset += uint64(len(archs[i].data))
	}

	buf := make([]byte, offset)
	be := binary.BigEndian
	be.PutUint32(buf[0:], fatMagic)
	be.PutUint32(buf[4:], uint32(len(archs)))
	for i, a := range archs {
		h := buf[8+20*i:]
		be.PutUint32(h[0:], uint32(a.cpu))
		be.PutUint32(h[4:], a.sub)
		be.PutUint32(h[8:], a.offset)
		be.PutUint32(h[12:], uint32(len(a.data)))
		be.PutUint32(h[16:], a.align)
		copy(buf[a.offset:], a.data)
	}
	return buf, nil
}

// ---- zip with Unix permissions ----

// isExecutable decides which entries get mode 0755: the launchers, the macOS
// double-click helper, and anything in an app bundle's Contents/MacOS.
func isExecutable(rel string) bool {
	base := filepath.Base(rel)
	return strings.HasPrefix(base, "nomega-") || strings.HasPrefix(base, "start-") ||
		strings.HasSuffix(base, ".command") ||
		filepath.Base(filepath.Dir(rel)) == "MacOS"
}

func makeZipFile(out string, inputs []string) error {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	if err := writeZip(f, inputs); err != nil {
		f.Close()
		os.Remove(out)
		return err
	}
	return f.Close()
}

// writeZip adds each input (a file, or a folder and everything in it) at the
// top level of the archive under its own name.
func writeZip(w io.Writer, inputs []string) error {
	zw := zip.NewWriter(w)
	for _, in := range inputs {
		parent := filepath.Dir(filepath.Clean(in))
		err := filepath.WalkDir(in, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(parent, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			hdr, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			hdr.Name = filepath.ToSlash(rel)
			switch {
			case d.IsDir():
				hdr.Name += "/"
				hdr.Method = zip.Store
				hdr.SetMode(fs.ModeDir | 0o755)
			case !info.Mode().IsRegular():
				return fmt.Errorf("%s: only files and folders can be zipped", path)
			default:
				hdr.Method = zip.Deflate
				mode := fs.FileMode(0o644)
				if isExecutable(rel) {
					mode = 0o755
				}
				hdr.SetMode(mode) // also marks the entry as made on Unix
			}
			fw, err := zw.CreateHeader(hdr)
			if err != nil || d.IsDir() {
				return err
			}
			src, err := os.Open(path)
			if err != nil {
				return err
			}
			defer src.Close()
			_, err = io.Copy(fw, src)
			return err
		})
		if err != nil {
			return err
		}
	}
	return zw.Close()
}
