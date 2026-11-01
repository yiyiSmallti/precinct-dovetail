// Command machofat joins thin 64-bit Mach-O executables (e.g. darwin/arm64
// and darwin/amd64 Go builds) into one universal binary, what lipo -create
// does, so macOS sidecars can be built off a Mac. Each slice keeps its own
// code signature (the Go linker ad-hoc signs darwin/arm64); a Developer ID
// signature is applied to the result on a Mac with codesign.
//
//	machofat -o out thin1 thin2 ...
package main

import (
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"os"
)

const (
	fatMagic  = 0xcafebabe
	thinMagic = 0xfeedfacf // MH_MAGIC_64, little-endian on disk
	alignLog  = 14         // 16 KiB, the arm64 page size; fine for x86_64 too
)

func main() {
	out := flag.String("o", "", "output file")
	flag.Parse()
	if *out == "" || flag.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: machofat -o out thin1 thin2 ...")
		os.Exit(2)
	}
	if err := join(*out, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "machofat:", err)
		os.Exit(1)
	}
}

func join(out string, ins []string) error {
	type slice struct {
		cpu, sub uint32
		data     []byte
	}
	var slices []slice
	for _, in := range ins {
		b, err := os.ReadFile(in)
		if err != nil {
			return err
		}
		if len(b) < 12 || binary.LittleEndian.Uint32(b) != thinMagic {
			return fmt.Errorf("%s is not a thin 64-bit Mach-O file", in)
		}
		s := slice{cpu: binary.LittleEndian.Uint32(b[4:]), sub: binary.LittleEndian.Uint32(b[8:]), data: b}
		for _, o := range slices {
			if o.cpu == s.cpu {
				return errors.New("two inputs share a CPU type")
			}
		}
		slices = append(slices, s)
	}
	const align = 1 << alignLog
	hdr := make([]byte, 8+20*len(slices))
	binary.BigEndian.PutUint32(hdr, fatMagic)
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(slices)))
	off := uint64(align)
	var body []byte
	for i, s := range slices {
		e := hdr[8+20*i:]
		if off+uint64(len(s.data)) > 1<<32-1 {
			return errors.New("result too large for a 32-bit fat header")
		}
		binary.BigEndian.PutUint32(e, s.cpu)
		binary.BigEndian.PutUint32(e[4:], s.sub)
		binary.BigEndian.PutUint32(e[8:], uint32(off))
		binary.BigEndian.PutUint32(e[12:], uint32(len(s.data)))
		binary.BigEndian.PutUint32(e[16:], alignLog)
		pad := int(off) - align - len(body)
		body = append(body, make([]byte, pad)...)
		body = append(body, s.data...)
		off += uint64(len(s.data))
		off = (off + align - 1) &^ (align - 1)
	}
	res := make([]byte, align, align+len(body))
	copy(res, hdr)
	res = append(res, body...)
	return os.WriteFile(out, res, 0o755)
}
