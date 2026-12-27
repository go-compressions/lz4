package lz4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"
)

func TestDecompressOneFrame(t *testing.T) {
	first, second := []byte("first first first first"), []byte("second second second")
	skip := []byte{0x53, 0x2A, 0x4D, 0x18, 3, 0, 0, 0, 1, 2, 3}
	sums := FrameOptions{ContentChecksum: true, BlockChecksum: true}
	noSize := mkFrame(0x60, 0x40, nil, [][]byte{blk(first, true)}, endMark)

	for _, f := range []struct {
		name  string
		frame []byte
		want  []byte
	}{
		{"plain", CompressFrame(first), first},
		{"checksums", CompressFrameOptions(first, sums), first},
		{"no content size", noSize, first},
		{"empty content", CompressFrame(nil), nil},
		{"empty content with checksums", CompressFrameOptions(nil, sums), nil},
	} {
		for _, r := range []struct {
			name string
			rest []byte
		}{
			{"nothing", nil},
			{"a zero byte", []byte{0}},
			{"four zero bytes", endMark},
			{"garbage", []byte("xy")},
			{"half a magic", []byte{0x04, 0x22}},
			{"a second frame", CompressFrame(second)},
			{"an empty frame", CompressFrame(nil)},
			{"a skippable frame", skip},
		} {
			in := append(bytes.Clone(f.frame), r.rest...)
			// The ceiling is the first frame's size exactly: what follows it is
			// not decoded, so it does not count.
			out, rest, err := DecompressOneFrame(in, len(f.want))
			if err != nil || !bytes.Equal(out, f.want) || !bytes.Equal(rest, r.rest) {
				t.Errorf("%s then %s: out %q rest % x err %v", f.name, r.name, out, rest, err)
			}
		}
		if len(f.want) == 0 {
			continue
		}
		if out, rest, err := DecompressOneFrame(f.frame, len(f.want)-1); out != nil || rest != nil || !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s one byte past the ceiling: out %q rest % x err %v", f.name, out, rest, err)
		}
	}
}

func TestDecompressOneFrameRefuses(t *testing.T) {
	good := CompressFrameOptions([]byte("hello hello hello hello"), FrameOptions{ContentChecksum: true, BlockChecksum: true})
	skip := []byte{0x50, 0x2A, 0x4D, 0x18, 0, 0, 0, 0}
	// One compressed block and no declared size, so that the ceiling reaches the
	// block decoder: below -decodeSlack it would size a buffer negatively.
	unsized := mkFrame(0x60, 0x40, nil, [][]byte{blk([]byte{0x30, 'x', 'y', 'z'}, false)}, endMark)
	// A short input is refused by an error, never by a slice out of range.
	refuses := func(name string, in []byte) {
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("%s: panicked: %v", name, p)
			}
		}()
		if out, rest, err := DecompressOneFrame(in, 1<<20); out != nil || rest != nil || !errors.Is(err, ErrFrame) {
			t.Errorf("%s: out %q rest % x err %v", name, out, rest, err)
		}
	}
	refuses("nil", nil)
	for n := range good {
		refuses(fmt.Sprintf("cut to %d of %d bytes", n, len(good)), good[:n:n])
	}
	// Everything after the magic is a frame that decodes, so only the magic can
	// be what is refused.
	for bit := range 32 {
		in := bytes.Clone(good)
		in[bit/8] ^= 1 << (bit % 8)
		refuses(fmt.Sprintf("bit %d of the magic flipped", bit), in)
	}
	for _, c := range []struct {
		name string
		in   []byte
		max  int
		want error
	}{
		{"another magic", []byte("bv41\x00\x00\x00\x00"), 1 << 20, ErrFrame},
		{"the legacy magic", []byte{0x02, 0x21, 0x4C, 0x18, 0, 0, 0, 0}, 1 << 20, ErrFrame},
		{"a skippable frame alone", skip, 1 << 20, ErrFrame},
		{"a skippable frame first", append(bytes.Clone(skip), good...), 1 << 20, ErrFrame},
		{"a negative ceiling", good, -5, ErrTooLarge},
		{"a ceiling past the slack below zero", unsized, -decodeSlack - 1, ErrTooLarge},
		{"the lowest ceiling", unsized, -maxInt - 1, ErrTooLarge},
		{"a declared size past the ceiling", mkFrame(0x68, 0x70, sz(1<<40), nil, endMark), 1 << 20, ErrTooLarge},
	} {
		if out, rest, err := DecompressOneFrame(c.in, c.max); out != nil || rest != nil || !errors.Is(err, c.want) {
			t.Errorf("%s: out %q rest % x err %v, want %v", c.name, out, rest, err, c.want)
		}
	}
	// The largest int is a ceiling like another.
	if out, rest, err := DecompressOneFrame(good, maxInt); err != nil || len(rest) != 0 || string(out) != "hello hello hello hello" {
		t.Errorf("no ceiling: out %q rest % x err %v", out, rest, err)
	}
}

// Only the header 0x00000000 ends a frame. 0x80000000 is a stored block of no
// bytes, and the blocks after it count, although U-Boot's ulz4fn stops there.
func TestDecompressOneFrameReadsPastAnEmptyStoredBlock(t *testing.T) {
	in := mkFrame(0x60, 0x40, nil, [][]byte{
		blk([]byte("before"), true), blk(nil, true), blk([]byte(" after"), true),
	}, endMark)
	out, rest, err := DecompressOneFrame(in, 1<<20)
	if err != nil || string(out) != "before after" || len(rest) != 0 {
		t.Errorf("out %q rest % x err %v", out, rest, err)
	}
}

// FuzzDecompressOneFrame holds DecompressOneFrame to DecompressFrameLimit: the
// bytes it consumed are one frame with the same content, and whatever the
// latter reads from a standard frame on starts with that content.
func FuzzDecompressOneFrame(f *testing.F) {
	data := bytes.Repeat([]byte("0123456789"), 40)
	one := CompressFrameOptions(data, FrameOptions{ContentChecksum: true, BlockChecksum: true})
	f.Add(one, 1<<20)
	f.Add(append(bytes.Clone(one), one...), 1<<20)
	f.Add(append(bytes.Clone(one), one...), len(data))
	f.Add(append(CompressFrame(nil), 0), 0)
	f.Add(append([]byte("\x50\x2a\x4d\x18\x00\x00\x00\x00"), one...), 1<<20)
	f.Fuzz(func(t *testing.T, src []byte, maxOut int) {
		maxOut = max(0, min(maxOut, 1<<22))
		out, rest, err := DecompressOneFrame(src, maxOut)
		all, allErr := DecompressFrameLimit(src, maxOut)
		if err != nil {
			if out != nil || rest != nil {
				t.Fatalf("error %v came with %d bytes and a rest of %d", err, len(out), len(rest))
			}
			if allErr == nil && binary.LittleEndian.Uint32(src) == frameMagic {
				t.Fatalf("refused (%v) a first frame DecompressFrameLimit reads", err)
			}
			return
		}
		if len(out) > maxOut {
			t.Fatalf("returned %d bytes past the %d ceiling", len(out), maxOut)
		}
		if !bytes.HasSuffix(src, rest) || len(rest) == len(src) {
			t.Fatalf("the rest (%d bytes) is not a proper tail of the input (%d bytes)", len(rest), len(src))
		}
		used := src[:len(src)-len(rest)]
		if got, err := DecompressFrameLimit(used, maxOut); err != nil || !bytes.Equal(got, out) {
			t.Fatalf("the %d bytes consumed decode to %d bytes, err %v; want %d bytes", len(used), len(got), err, len(out))
		}
		if allErr == nil && !bytes.HasPrefix(all, out) {
			t.Fatal("the whole input does not start with the first frame's content")
		}
	})
}
