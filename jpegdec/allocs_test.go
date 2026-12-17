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

package jpegdec_test

import (
	"bytes"
	"context"
	"image"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/jpegdec"
)

// allocFiles are inputs of every kind for the allocation counts.
var allocFiles = []string{
	"../testdata/video-001.q50.420.progressive.jpeg",
	"../testdata/video-001.q50.411.jpeg",
	"../testdata/video-001.cmyk.jpeg",
	"../testdata/video-005.gray.q50.2x2.progressive.jpeg",
	"../testdata/corpus/photo17x15_rgbprog.jpeg",
	"../testdata/video-001.q50.221122.jpeg",
	"../testdata/bench/photo-960x1280-q92-422-rst.jpg",
}

// TestAllocs checks the Decoder's documented claim: once warm, Reset (from
// a reader whose input fits in the memory kept) or ResetBytes, followed
// by DecodeIntoNative, DecodeInto or DecodeIntoRGBA into the result of the
// same call for the same input, allocates nothing without UseThreads, with
// no ctx or a cancellable one; and the package functions, warm, allocate
// at most a few objects per call.
func TestAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes the allocations")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, f := range allocFiles {
		data := readFile(t, f)
		name := filepath.Base(f)
		r := bytes.NewReader(data)
		d := new(jpegdec.Decoder)
		d.ResetBytes(data)
		native, err := d.DecodeIntoNative(nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		nrgba, err := d.DecodeInto(nil)
		if err != nil {
			t.Fatal(err)
		}
		rgba, err := d.DecodeIntoRGBA(nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name string
			f    func() error
		}{
			{"ResetBytes, DecodeIntoNative", func() error {
				d.ResetBytes(data)
				_, err := d.DecodeIntoNative(native)
				return err
			}},
			{"Reset, DecodeIntoNative", func() error {
				r.Reset(data)
				if err := d.Reset(r); err != nil {
					return err
				}
				_, err := d.DecodeIntoNative(native)
				return err
			}},
			{"Reset, DecodeIntoNativeContext", func() error {
				r.Reset(data)
				if err := d.Reset(r); err != nil {
					return err
				}
				_, err := d.DecodeIntoNativeContext(ctx, native)
				return err
			}},
			{"ResetBytes, DecodeInto", func() error {
				d.ResetBytes(data)
				_, err := d.DecodeInto(nrgba)
				return err
			}},
			{"ResetBytes, DecodeIntoContext", func() error {
				d.ResetBytes(data)
				_, err := d.DecodeIntoContext(ctx, nrgba)
				return err
			}},
			{"Reset, DecodeIntoRGBA", func() error {
				r.Reset(data)
				if err := d.Reset(r); err != nil {
					return err
				}
				_, err := d.DecodeIntoRGBA(rgba)
				return err
			}},
			{"ResetBytes, DecodeIntoRGBAContext", func() error {
				d.ResetBytes(data)
				_, err := d.DecodeIntoRGBAContext(ctx, rgba)
				return err
			}},
		} {
			var err error
			if n := testing.AllocsPerRun(10, func() { err = c.f() }); n != 0 || err != nil {
				t.Errorf("%s: %s: %v allocations, error %v", name, c.name, n, err)
			}
		}

		// The package functions: the Decoder comes from the pool, the
		// input is read into its memory, dst is reused.
		pkgNRGBA, err := jpegdec.DecodeInto(bytes.NewReader(data), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var pkgNative image.Image
		if pkgNative, err = jpegdec.DecodeIntoNative(bytes.NewReader(data), nil, nil); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name string
			f    func() error
		}{
			{"package DecodeInto", func() error {
				r.Reset(data)
				_, err := jpegdec.DecodeInto(r, pkgNRGBA, nil)
				return err
			}},
			{"package DecodeIntoNativeContext", func() error {
				r.Reset(data)
				_, err := jpegdec.DecodeIntoNativeContext(ctx, r, pkgNative, nil)
				return err
			}},
		} {
			var err error
			if n := testing.AllocsPerRun(10, func() { err = c.f() }); n > 2 || err != nil {
				t.Errorf("%s: %s: %v allocations, error %v", name, c.name, n, err)
			} else {
				t.Logf("%s: %s: %v allocations", name, c.name, n)
			}
		}
	}
}

// TestAllocsAlternate checks the claim for different inputs of the same
// layout, as the frames of a video are: a warm Decoder that alternates
// between two of them, each into the result of the same call for the
// other, allocates nothing.
func TestAllocsAlternate(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes the allocations")
	}
	for _, pair := range [][2]string{
		{"../testdata/video-001.q50.420.jpeg", "../testdata/video-001.restart2.jpeg"},
		{"../testdata/video-001.jpeg", "../testdata/video-001.q50.444.jpeg"},
		{"../testdata/video-001.q50.420.progressive.jpeg", "../testdata/video-001.separate.dc.progression.progressive.jpeg"},
		{"../testdata/video-001.progressive.jpeg", "../testdata/video-001.q50.444.progressive.jpeg"},
		{"../testdata/video-005.gray.jpeg", "../testdata/video-005.gray.q50.jpeg"},
	} {
		in := [2][]byte{readFile(t, pair[0]), readFile(t, pair[1])}
		name := filepath.Base(pair[0]) + "+" + filepath.Base(pair[1])
		// The same layout; the restart interval may differ.
		fa, fb := findFrame(in[0]), findFrame(in[1])
		if fa == nil || fb == nil || bytes.Equal(in[0], in[1]) {
			t.Fatalf("%s: no frame, or the same input", name)
		}
		fa.ri, fb.ri = 0, 0
		if *fa != *fb {
			t.Fatalf("%s: the frames differ: %+v, %+v", name, *fa, *fb)
		}
		d := new(jpegdec.Decoder)
		r := bytes.NewReader(nil)
		var (
			native image.Image
			nrgba  *image.NRGBA
			rgba   *image.RGBA
			err    error
		)
		for i := range 2 {
			d.ResetBytes(in[i])
			if native, err = d.DecodeIntoNative(native); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if nrgba, err = d.DecodeInto(nrgba); err != nil {
				t.Fatal(err)
			}
			if rgba, err = d.DecodeIntoRGBA(rgba); err != nil {
				t.Fatal(err)
			}
		}
		i := 0
		for _, c := range []struct {
			name string
			f    func() error
		}{
			{"ResetBytes, DecodeIntoNative", func() error {
				d.ResetBytes(in[i%2])
				_, err := d.DecodeIntoNative(native)
				return err
			}},
			{"Reset, DecodeInto", func() error {
				r.Reset(in[i%2])
				if err := d.Reset(r); err != nil {
					return err
				}
				_, err := d.DecodeInto(nrgba)
				return err
			}},
			{"ResetBytes, DecodeIntoRGBA", func() error {
				d.ResetBytes(in[i%2])
				_, err := d.DecodeIntoRGBA(rgba)
				return err
			}},
		} {
			var err error
			if n := testing.AllocsPerRun(10, func() { i++; err = c.f() }); n != 0 || err != nil {
				t.Errorf("%s: %s: %v allocations, error %v", name, c.name, n, err)
			}
		}
	}
}

// TestAllocsThreads bounds what UseThreads adds to a warm Decoder's
// DecodeInto and DecodeIntoRGBA, at the default thresholds, where these
// inputs take one parallel stage, the conversion in bands. On an M5 Pro
// that costs 3 allocations with no helper (GOMAXPROCS 1), 9 with one, 15
// with three and 26 to 27 with six (GOMAXPROCS 15: the bands of these
// frames leave work for six), so at most 4 per helper plus 8 per call.
// testing.AllocsPerRun runs with GOMAXPROCS at 1, which leaves no budget
// for helpers, so this counts the process's mallocs over the calls at the
// GOMAXPROCS of the test.
func TestAllocsThreads(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector changes the allocations")
	}
	for _, f := range []string{
		"../testdata/bench/photo-960x1280-q75-420.jpg",
		"../testdata/bench/photo-960x1280-q85-420-prog.jpg",
		"../testdata/bench/photo-960x1280-q92-422-rst.jpg",
		"../testdata/bench/photo-1920x2560-q85-gray.jpg",
	} {
		data := readFile(t, f)
		d, err := jpegdec.NewDecoderBytes(nil, &jpegdec.Options{UseThreads: true})
		if err != nil {
			t.Fatal(err)
		}
		read := jpegdec.CountsForTest(d)
		var (
			nrgba *image.NRGBA
			rgba  *image.RGBA
		)
		for _, c := range []struct {
			name string
			f    func() error
		}{
			{"DecodeInto", func() error {
				d.ResetBytes(data)
				nrgba, err = d.DecodeInto(nrgba)
				return err
			}},
			{"DecodeIntoRGBA", func() error {
				d.ResetBytes(data)
				rgba, err = d.DecodeIntoRGBA(rgba)
				return err
			}},
		} {
			for range 3 { // warm
				if err := c.f(); err != nil {
					t.Fatalf("%s: %s: %v", f, c.name, err)
				}
			}
			const runs = 20
			runtime.GC()
			before := read()
			var m0, m1 runtime.MemStats
			runtime.ReadMemStats(&m0)
			for range runs {
				if err := c.f(); err != nil {
					t.Fatalf("%s: %s: %v", f, c.name, err)
				}
			}
			runtime.ReadMemStats(&m1)
			allocs := float64(m1.Mallocs-m0.Mallocs) / runs
			helpers := float64(read().Helpers-before.Helpers) / runs
			t.Logf("%s: %s: %.2f allocations, %.2f helpers per call", filepath.Base(f), c.name, allocs, helpers)
			if allocs > 4*helpers+8 {
				t.Errorf("%s: %s: %.2f allocations per call with %.2f helpers, want at most 4 per helper plus 8",
					filepath.Base(f), c.name, allocs, helpers)
			}
		}
	}
}
