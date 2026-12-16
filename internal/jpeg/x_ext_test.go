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

// Tests of the hooks of the extended decoder (x_ext.go) with the stubs:
// they must give Decode's results, so that each track that replaces a stub
// starts from a decoder that is already exact.

import (
	"bytes"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// xNeutralFiles are files of every kind (baseline, restart intervals,
// several sequential scans, progressive with and without restart
// intervals, gray, CMYK, flex, 4:1:0) that the tests also truncate and
// mutate.
var xNeutralFiles = []string{
	"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
	"../../testdata/bench/photo-960x1280-q92-422-rst.jpg",
	"../../testdata/video-001.cmyk.jpeg",
	"../../testdata/video-001.q50.221122.jpeg",
	"../../testdata/video-001.q50.410.progressive.jpeg",
	"../../testdata/video-001.separate.dc.progression.progressive.jpeg",
	"../../testdata/video-005.gray.q50.progressive.jpeg",
	"../../testdata/corpus/photo33x31_420_seqscans0.jpeg",
	"../../testdata/corpus/video150x103_444_progrst.jpeg",
	"../../testdata/corpus/video001cmyk_scans21.jpeg",
}

// xDecode decodes data with x, catching a panic as decodeOurs does.
func xDecode(x *XDecoder, data []byte) (res decodeResult) {
	defer catchPanic(&res)
	res.img, res.err = x.decode(bytes.NewReader(data))
	return
}

// xCheckDecode reports any difference between x's decode of data and
// Decode's: the image (reflect.DeepEqual) and the error.
func xCheckDecode(t *testing.T, x *XDecoder, name string, data []byte) {
	t.Helper()
	if d := diffDecode(xDecode(x, data), decodeOurs(bytes.NewReader(data))); d != "" {
		t.Errorf("%s: %s", name, d)
	}
}

// TestXStubsNeutral decodes the corpus, and truncations and mutations of
// xNeutralFiles, with one XDecoder, so that each decode also starts from
// the state the previous one (often failed) left; every result must be
// Decode's.
func TestXStubsNeutral(t *testing.T) {
	x := NewXDecoder()
	var counts xCounts
	x.ext.counts = &counts
	for _, f := range corpusFiles(t) {
		xCheckDecode(t, x, filepath.Base(f), readFile(t, f))
	}

	points, mutations := 64, 24
	if testing.Short() {
		points, mutations = 16, 6
	}
	rng := rand.New(rand.NewSource(1))
	for _, f := range xNeutralFiles {
		data := readFile(t, f)
		name := filepath.Base(f)
		seen := map[int]bool{}
		try := func(n int) {
			if n >= 0 && n <= len(data) && !seen[n] {
				seen[n] = true
				xCheckDecode(t, x, fmt.Sprintf("%s[:%d]", name, n), data[:n])
			}
		}
		for i := 0; i <= points; i++ {
			try(i * len(data) / points)
		}
		for i := 1; i <= 8; i++ {
			try(len(data) - i)
		}
		es := entropyStart(data)
		for i := -4; i <= 4; i++ {
			try(es + i)
		}
		for i := range mutations {
			xCheckDecode(t, x, fmt.Sprintf("%s/mut%d", name, i), mutate(rng, data))
		}
		// After all those errors, the file itself.
		xCheckDecode(t, x, name, data)
	}

	// Inputs that end before or without an image: no SOI, no frame, no
	// scan ("missing SOS marker" comes from the output hook), and a scan
	// before the frame ("missing SOF marker", which the sos hook (H3)
	// must give before it reads the frame: decoder.layout would divide by
	// zero), alone and after a Huffman table.
	sos := []byte{0xff, 0xda, 0x00, 0x08, 0x01, 0x01, 0x00, 0x00, 0x3f, 0x00}
	dht := append([]byte{0xff, 0xc4, 0x00, 0x14, 0x00, 0x01}, make([]byte, 16)...)
	soi, eoi := []byte{0xff, 0xd8}, []byte{0xff, 0xd9}
	for _, in := range []struct {
		name string
		data []byte
		err  error // Decode's error, where the input is there for it
	}{
		{"empty", nil, nil},
		{"SOI", soi, nil},
		{"SOI EOI", slices.Concat(soi, eoi), nil},
		{"no SOI", eoi, nil},
		{"SOS before SOF", slices.Concat(soi, sos, eoi), FormatError("missing SOF marker")},
		{"DHT SOS before SOF", slices.Concat(soi, dht, sos, eoi), FormatError("missing SOF marker")},
	} {
		if in.err != nil {
			if _, err := Decode(bytes.NewReader(in.data)); err != in.err {
				t.Errorf("%s: Decode error %v, want %v", in.name, err, in.err)
			}
		}
		xCheckDecode(t, x, in.name, in.data)
	}

	// The scan and reconstruct hooks ran: the core loops through the
	// stubs, and the serial kernels of the progressive scans.
	for _, k := range []xCounter{xCntSeqCore, xCntProgKern, xCntReconCore} {
		if counts[k].Load() == 0 {
			t.Errorf("counter %s is 0: the hooks did not run (%v)", xCounterNames[k], &counts)
		}
	}
	t.Logf("counts: %v", &counts)
}

// TestXReset checks the reset list (docs/extended-api.md §5.1): after a
// decode that left state everywhere, reset leaves a zero decoder, apart
// from the hooks and the fast Huffman tables, which must be marked stale.
func TestXReset(t *testing.T) {
	x := NewXDecoder()
	data := readFile(t, "../../testdata/video-001.progressive.jpeg")
	if _, err := x.decode(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	var luts [maxTc + 1][maxTh + 1]*decLUT
	built := 0
	for tc := range luts {
		for th := range luts[tc] {
			if luts[tc][th] = x.d.huff[tc][th].decLUT; luts[tc][th] != nil {
				built++
			}
		}
	}
	if built == 0 || x.d.progCoeffs[0] == nil || x.d.decNZ[0] == nil || x.d.nScans == 0 {
		t.Fatalf("the decode left too little state for the test: %d tables built, progCoeffs[0] %v, decNZ[0] %v, %d scans",
			built, x.d.progCoeffs[0] != nil, x.d.decNZ[0] != nil, x.d.nScans)
	}

	x.reset()
	want := decoder{ext: &x.ext}
	for tc := range luts {
		for th := range luts[tc] {
			want.huff[tc][th].decLUT = luts[tc][th]
		}
	}
	if !reflect.DeepEqual(&x.d, &want) {
		got, w := reflect.ValueOf(x.d), reflect.ValueOf(want)
		for i := range got.NumField() {
			if !reflect.DeepEqual(got.Field(i).Interface(), w.Field(i).Interface()) {
				t.Errorf("after reset, decoder.%s is not what a new decoder has", got.Type().Field(i).Name)
			}
		}
	}
	if x.d.ext != xHooks(&x.ext) {
		t.Error("reset did not keep the hooks")
	}

	// The next decode rebuilds the tables in the same memory.
	xCheckDecode(t, x, "after reset", data)
	for tc := range luts {
		for th := range luts[tc] {
			if luts[tc][th] != nil && x.d.huff[tc][th].decLUT != luts[tc][th] {
				t.Errorf("table %d/%d: a new decLUT was allocated", tc, th)
			}
		}
	}
}

// TestXAllocs checks that the hooks allocate nothing of their own. Once
// its fast Huffman tables exist, an XDecoder's decode allocates the image,
// as Decode's (an image.YCbCr is three objects: the struct, its planes and
// the subimage), and nothing else: the coefficients and masks of a
// progressive frame are kept between decodes (H5); nothing per scan, and
// no decoder.
func TestXAllocs(t *testing.T) {
	if encRaceEnabled {
		t.Skip("the race detector changes the allocations")
	}
	x := NewXDecoder()
	for _, tc := range []struct {
		file string
		want float64
	}{
		{"../../testdata/bench/photo-960x1280-q75-420.jpg", 3},
		{"../../testdata/photo-960x1280.jpg", 3},
		{"../../testdata/bench/photo-960x1280-q92-422-rst.jpg", 3},
		{"../../testdata/corpus/photo33x31_420_seqscans0.jpeg", 3},
		{"../../testdata/bench/photo-960x1280-q85-420-prog.jpg", 3},
	} {
		data := readFile(t, tc.file)
		r := bytes.NewReader(data)
		decode := func() {
			r.Reset(data)
			if _, err := x.decode(r); err != nil {
				t.Fatal(err)
			}
		}
		decode()
		if got := testing.AllocsPerRun(10, decode); got != tc.want {
			t.Errorf("%s: %v allocations per decode, want %v", filepath.Base(tc.file), got, tc.want)
		}
	}
}

// TestXDecoderSize is the G4 gate (docs/extended-api.md §11): Decode
// allocates a decoder per call, and 16384 bytes is the size class it is
// in (15 192 bytes before the hooks, 15 208 with H1's interface field on
// 64-bit). Above it, every Decode would allocate 18432 bytes for it.
func TestXDecoderSize(t *testing.T) {
	const limit = 16384
	size := unsafe.Sizeof(decoder{})
	if size > limit {
		t.Fatalf("unsafe.Sizeof(decoder{}) = %d, more than %d", size, limit)
	}
	t.Logf("unsafe.Sizeof(decoder{}) = %d", size)
}

// TestXKnobs decodes xNeutralFiles with each stage turned off, and every
// threshold at 0: the results stay Decode's, and the scans reach the
// stages that the knobs leave on.
func TestXKnobs(t *testing.T) {
	xZeroThresholds(t)
	saved := xKnobs
	t.Cleanup(func() { xKnobs = saved })
	for _, k := range []struct {
		name string
		set  func()
	}{
		{"none", func() {}},
		{"noRST", func() { xKnobs.noRST = true }},
		{"noPipe", func() { xKnobs.noPipe = true }},
		{"noProgPipe", func() { xKnobs.noProgPipe = true }},
		{"noProgKern", func() { xKnobs.noProgKern = true }},
		{"noBands", func() { xKnobs.noBands = true }},
		{"all", func() {
			xKnobs.noRST, xKnobs.noPipe, xKnobs.noProgPipe, xKnobs.noProgKern, xKnobs.noBands = true, true, true, true, true
		}},
	} {
		xKnobs = saved
		k.set()
		x := NewXDecoder()
		var counts xCounts
		x.ext.counts = &counts
		var want [xNumCounters]uint64
		for _, f := range xNeutralFiles {
			data := readFile(t, f)
			xCheckDecode(t, x, k.name+"/"+filepath.Base(f), data)
			if x.d.progressive {
				if xKnobs.noProgKern {
					want[xCntProgCore] += uint64(x.d.nScans)
				} else {
					want[xCntProgKern] += uint64(x.d.nScans)
				}
				want[xCntReconCore]++
			} else {
				want[xCntSeqCore] += uint64(x.d.nScans)
			}
		}
		if got := counts.snapshot(); got != want {
			t.Errorf("%s: counts %v, want %v", k.name, got, want)
		}
	}
}

// TestXParallel checks the contract of extState.parallel: every item runs
// once, and all have returned when it returns.
func TestXParallel(t *testing.T) {
	var x extState
	for _, n := range []int{0, 1, 2, 7, 64} {
		runs := make([]atomic.Int32, n)
		x.parallel(n, xMinWork*time.Duration(n), func(i int) { runs[i].Add(1) })
		for i := range runs {
			if r := runs[i].Load(); r != 1 {
				t.Errorf("n=%d: item %d ran %d times", n, i, r)
			}
		}
	}
}
