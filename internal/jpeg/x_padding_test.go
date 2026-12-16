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
	"path/filepath"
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
