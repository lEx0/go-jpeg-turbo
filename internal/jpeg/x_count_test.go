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
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// xCounterNames names the counters in test messages and benchmark output.
var xCounterNames = [xNumCounters]string{
	xCntSeqCore:    "seqCore",
	xCntProgCore:   "progCore",
	xCntProgKern:   "progKern",
	xCntReconCore:  "reconCore",
	xCntReconBands: "reconBands",
	xCntConvCore:   "convCore",
	xCntConvBands:  "convBands",
	xCntHelpers:    "helpers",
}

// snapshot returns the counts.
func (c *xCounts) snapshot() (s [xNumCounters]uint64) {
	for k := range c {
		s[k] = c[k].Load()
	}
	return s
}

// String lists the counts that are not 0.
func (c *xCounts) String() string {
	var b strings.Builder
	for k, n := range c.snapshot() {
		if n != 0 {
			fmt.Fprintf(&b, " %s=%d", xCounterNames[k], n)
		}
	}
	if b.Len() == 0 {
		return "{}"
	}
	return "{" + b.String()[1:] + "}"
}

// TestXCounts tests the G7 mechanism: a decoder with a set attached counts
// what its hooks did, per decode, and one without counts nothing.
func TestXCounts(t *testing.T) {
	for k, name := range xCounterNames {
		if name == "" {
			t.Errorf("counter %d has no name", k)
		}
	}
	var none *xCounts
	none.add(xCntSeqCore) // Does nothing.

	for _, tc := range []struct {
		file        string
		progressive bool
		scans       int
	}{
		{"../../testdata/bench/photo-960x1280-q75-420.jpg", false, 1},
		{"../../testdata/corpus/photo33x31_420_seqscans0.jpeg", false, 3},
		{"../../testdata/video-001.cmyk.jpeg", false, 1},
		{"../../testdata/bench/photo-960x1280-q85-420-prog.jpg", true, 10},
		{"../../testdata/video-005.gray.q50.progressive.jpeg", true, 6},
	} {
		data := readFile(t, tc.file)
		name := filepath.Base(tc.file)
		var want [xNumCounters]uint64
		if tc.progressive {
			want[xCntProgKern] = uint64(tc.scans)
			want[xCntReconCore] = 1
		} else {
			want[xCntSeqCore] = uint64(tc.scans)
		}

		x := NewXDecoder()
		var counts xCounts
		x.ext.counts = &counts
		for i := uint64(1); i <= 2; i++ {
			xCheckDecode(t, x, name, data)
			if x.d.progressive != tc.progressive || x.d.nScans != tc.scans {
				t.Fatalf("%s: progressive %v with %d scans, the case expects %v with %d",
					name, x.d.progressive, x.d.nScans, tc.progressive, tc.scans)
			}
			if got := counts.snapshot(); got != xScaled(want, i) {
				t.Errorf("%s: decode %d: counts %v, want %v", name, i, &counts, xScaled(want, i))
			}
		}
		x.ext.counts = nil
		xCheckDecode(t, x, name, data)
		if got := counts.snapshot(); got != xScaled(want, 2) {
			t.Errorf("%s: a detached set counted: %v", name, &counts)
		}
	}
}

// xScaled returns the counts c times n.
func xScaled(c [xNumCounters]uint64, n uint64) [xNumCounters]uint64 {
	for k := range c {
		c[k] *= n
	}
	return c
}

// TestXCountsForTest checks that XCounts has one field per counter, named
// as xCounterNames names it, in the counters' order, and that
// CountsForTest's function reads each into its field.
func TestXCountsForTest(t *testing.T) {
	typ := reflect.TypeFor[XCounts]()
	if typ.NumField() != int(xNumCounters) {
		t.Fatalf("XCounts has %d fields, want one per counter, %d", typ.NumField(), xNumCounters)
	}
	x := NewXDecoder()
	read := x.CountsForTest()
	for k := range xNumCounters {
		x.ext.counts[k].Add(uint64(k) + 1)
	}
	got := reflect.ValueOf(read())
	for k, name := range xCounterNames {
		f := typ.Field(k)
		if !strings.EqualFold(f.Name, name) {
			t.Errorf("field %d is %s, want %s", k, f.Name, name)
		}
		if v := got.Field(k).Uint(); v != uint64(k)+1 {
			t.Errorf("%s = %d, want %d", f.Name, v, k+1)
		}
	}
}
