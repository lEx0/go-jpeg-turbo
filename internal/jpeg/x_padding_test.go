// The MIT License (MIT)
//
// Copyright (c) 2026 Amangeldy Kadyl
//
// Permission is hereby granted, free of charge, to any person obtaining a copy of
// this software and associated documentation files (the "Software"), to deal in
// the Software without restriction, including without limitation the rights to
// use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of
// the Software, and to permit persons to whom the Software is furnished to do so,
// subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS
// FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR
// COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER
// IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN
// CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

package jpeg

import (
	"bytes"
	"fmt"
	"image"
	"path/filepath"
	"slices"
	"testing"
)

// TestXSpare checks xSpare against go-webp v2.1.0's cases of spare
// (decoder/into_test.go): every position of data relative to p.
func TestXSpare(t *testing.T) {
	buf := make([]byte, 100)
	for _, tc := range []struct {
		name    string
		p, data []byte
		want    int
	}{
		{"disjoint, data after", buf[:10:40], buf[50:60], 40},
		{"disjoint, data before", buf[50:60], buf[:10], 50},
		{"adjacent after", buf[:10:50], buf[50:60], 50},
		{"adjacent before", buf[50:60], buf[40:50], 50},
		{"data inside p", buf[:10:80], buf[30:40], 30},
		{"data inside len(p)", buf[:50], buf[20:30], 20},
		{"data at p's start", buf[20:30], buf[20:25], 0},
		{"data before and into p", buf[20:30], buf[10:25], 0},
		{"data covers p", buf[20:30], buf[:100], 0},
		{"empty data", buf[:10:40], buf[5:5], 40},
		{"nil data", buf[:10:40], nil, 40},
		{"nil p", nil, buf[:10], 0},
		{"empty p with capacity", buf[60:60:80], buf[:10], 20},
		{"empty p over data", buf[0:0:80], buf[70:90], 70},
	} {
		if got := xSpare(tc.p, tc.data); got != tc.want {
			t.Errorf("%s: xSpare = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestXFit checks xOverlap and xFit's rules: a plane takes p's memory
// if it fits before the input and overlaps no plane taken before it.
func TestXFit(t *testing.T) {
	buf := make([]byte, 100)
	for _, tc := range []struct {
		a, b []byte
		want bool
	}{
		{buf[:10], buf[10:20], false},
		{buf[:11], buf[10:20], true},
		{buf[15:16], buf[10:20], true},
		{buf[:100], buf[99:100], true},
		{buf[:0], buf[:10], false},
		{buf[:10:50], buf[20:30], false}, // capacity does not count
		{nil, buf, false},
	} {
		if got := xOverlap(tc.a, tc.b); got != tc.want {
			t.Errorf("xOverlap(buf[%d:+%d], buf[%d:+%d]) = %v", xOff(buf, tc.a), len(tc.a), xOff(buf, tc.b), len(tc.b), got)
		}
		if got := xOverlap(tc.b, tc.a); got != tc.want {
			t.Errorf("xOverlap is not symmetric")
		}
	}

	same := func(a, b []byte) bool { return a != nil && b != nil && &a[0] == &b[0] }
	if q := xFit(buf[:10:40], 40, nil); len(q) != 40 || !same(q, buf) {
		t.Errorf("xFit with capacity 40 for 40 bytes: %d bytes", len(q))
	}
	if q := xFit(buf[:10:40], 41, nil); q != nil {
		t.Error("xFit took 41 bytes of a capacity of 40")
	}
	if q := xFit(buf[:10:40], 0, nil); q != nil {
		t.Error("xFit took 0 bytes: a plane of no bytes needs no memory")
	}
	if q := xFit(buf[:10:80], 30, buf[30:40]); len(q) != 30 {
		t.Error("xFit refused the bytes before the input")
	}
	if q := xFit(buf[:10:80], 31, buf[30:40]); q != nil {
		t.Error("xFit took bytes of the input")
	}
	if q := xFit(buf[40:40:80], 20, nil, buf[:40], buf[60:100]); len(q) != 20 {
		t.Error("xFit refused memory between two taken planes")
	}
	if q := xFit(buf[40:40:80], 21, nil, buf[:40], buf[60:100]); q != nil {
		t.Error("xFit took memory of a taken plane")
	}
}

// xOff returns the offset of b's memory in buf, for messages.
func xOff(buf, b []byte) int {
	if cap(b) == 0 {
		return -1
	}
	return int(cap(buf) - cap(b))
}

// TestXFull checks which first scans xFull trusts to write every byte:
// gray frames, and sequential scans that name every component.
func TestXFull(t *testing.T) {
	for _, tc := range []struct {
		file string
		want bool
	}{
		{"../../testdata/video-005.gray.jpeg", true},
		{"../../testdata/video-005.gray.q50.progressive.jpeg", true},
		{"../../testdata/corpus/photo17x15_gray22.jpeg", true},
		{"../../testdata/video-001.q50.420.jpeg", true},
		{"../../testdata/video-001.q50.221122.jpeg", true},
		{"../../testdata/video-001.cmyk.jpeg", true},
		{"../../testdata/corpus/photo33x31_420_seqscans0.jpeg", false},
		{"../../testdata/video-001.separate.dc.progression.jpeg", false},
		{"../../testdata/video-001.q50.420.progressive.jpeg", false},
		{"../../testdata/corpus/video001cmyk_scans21.jpeg", false},
	} {
		x := NewXDecoder()
		var got []bool
		probe := &xFullProbe{extState: &x.ext, got: &got}
		x.d.ext = probe
		if _, err := x.decode(bytes.NewReader(readFile(t, tc.file))); err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s: xFull %v, want [%v]", filepath.Base(tc.file), got, tc.want)
		}
	}
}

// xFullProbe records xFull at the makeImg hook.
type xFullProbe struct {
	*extState
	got *[]bool
}

func (p *xFullProbe) makeImg(d *decoder, mxx, myy int) error {
	*p.got = append(*p.got, xFull(d))
	return p.extState.makeImg(d, mxx, myy)
}

// TestXPadding decodes, into memory dirtied with 0xA5, the frames whose
// decode leaves bytes of the padded planes unwritten: odd sizes with
// non-interleaved sequential scans, progressive odd sizes, and frames
// with a component that no scan names (xDropScans), sequential and
// progressive, through each kind of reused memory (DecodeIntoNative's
// dst, the kept planes of RGB and 4-component frames and of DecodeInto);
// every result must be Decode's.
func TestXPadding(t *testing.T) {
	var inputs []xInput
	for _, f := range []string{
		"../../testdata/corpus/photo33x31_420_seqscans0.jpeg",
		"../../testdata/corpus/photo33x31_420_seqscans1.jpeg",
		"../../testdata/corpus/photo33x31_420_seqscans2.jpeg",
		"../../testdata/video-001.separate.dc.progression.jpeg",
		"../../testdata/video-001.separate.dc.progression.progressive.jpeg",
		"../../testdata/corpus/photo17x15_420_prog.jpeg",
		"../../testdata/corpus/photo7x5_410_prog.jpeg",
		"../../testdata/corpus/photo9x17_412111_prog.jpeg",
		"../../testdata/corpus/photo17x15_rgbprog.jpeg",
		"../../testdata/corpus/video001cmyk_scans21.jpeg",
		"../../testdata/corpus/video001cmyk_scans43.jpeg",
	} {
		data := readFile(t, f)
		name := filepath.Base(f)
		inputs = append(inputs, xInput{name, data})
		for _, v := range xDropVariants(t, data) {
			inputs = append(inputs, xInput{name + "/" + v.name, v.data})
		}
	}
	dropped := 0
	for _, in := range inputs {
		if bytes.Contains([]byte(in.name), []byte("/drop")) {
			dropped++
		}
	}
	if dropped < 6 {
		t.Fatalf("only %d inputs with a component that no scan names", dropped)
	}

	x := NewXDecoder()
	for _, in := range inputs {
		want := decodeOurs(bytes.NewReader(in.data))
		x.ResetBytes(in.data)
		for _, dst := range xDirtyDsts(want.img, 0xA5) {
			got := xCall(x, xModeNative, dst)
			if d := diffDecode(got, want); d != "" {
				t.Errorf("%s: DecodeIntoNative(%T): %s", in.name, dst, d)
			}
		}
		// The kept planes, dirtied by the decode before.
		xDirtyKept(x, 0xA5)
		if d := diffDecode(xCall(x, xModeNew, nil), want); d != "" {
			t.Errorf("%s: Decode: %s", in.name, d)
		}
		xDirtyKept(x, 0xA5)
		got := xCall(x, xModePacked, &image.NRGBA{Pix: slices.Repeat([]byte{0xA5}, 1<<16)})
		if d := xDiffPacked(got, want, false); d != "" {
			t.Errorf("%s: DecodeInto: %s", in.name, d)
		}
	}
}

// xDirtyKept fills the memory that x keeps between decodes with v.
func xDirtyKept(x *XDecoder, v byte) {
	s := &x.ext
	for i := range s.pl {
		xFill(s.pl[i][:cap(s.pl[i])], v)
	}
	for i := range s.coef {
		c := s.coef[i][:cap(s.coef[i])]
		for j := range c {
			for k := range c[j] {
				c[j][k] = int32(v)<<8 | int32(k)
			}
		}
		nz := s.nz[i][:cap(s.nz[i])]
		for j := range nz {
			nz[j] = ^uint64(0)
		}
	}
}

func xFill(b []byte, v byte) {
	for i := range b {
		b[i] = v
	}
}

// xDropVariants returns data with the scans of one component removed, for
// each component that some scan names alone: the frame then has a
// component that no scan, or only some scans, name. Variants that Decode
// rejects are kept too: their errors must match as well.
func xDropVariants(tb testing.TB, data []byte) []xInput {
	tb.Helper()
	sof := xFindSOF(tb, data)
	if sof == nil {
		return nil
	}
	var out []xInput
	for _, id := range sof.ids {
		if d := xDropScans(tb, data, id); d != nil {
			out = append(out, xInput{fmt.Sprintf("drop%d", id), d})
		}
	}
	return out
}

func TestXDropScans(t *testing.T) {
	// The variants of a file with a separate DC scan per component: the
	// dropped component is never scanned, and Decode leaves its plane at
	// zero (128 is what a scanned flat block gives).
	data := readFile(t, "../../testdata/video-001.separate.dc.progression.progressive.jpeg")
	vs := xDropVariants(t, data)
	if len(vs) != 3 {
		t.Fatalf("%d variants, want 3", len(vs))
	}
	for i, v := range vs {
		m, err := Decode(bytes.NewReader(v.data))
		if err != nil {
			t.Fatalf("%s: %v", v.name, err)
		}
		plane := [][]byte{m.(*image.YCbCr).Y, m.(*image.YCbCr).Cb, m.(*image.YCbCr).Cr}[i]
		if slices.ContainsFunc(plane, func(b byte) bool { return b != 0 }) {
			t.Errorf("%s: the plane of the dropped component is not zero", v.name)
		}
	}
}
