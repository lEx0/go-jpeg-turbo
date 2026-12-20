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
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/jpegdec"
)

// documented returns what Limits says a decode counts for a frame of
// features f: width*height for MaxPixels, and for MaxMemory the planes
// padded to whole MCUs, 264 bytes per block of every component of a
// progressive frame, and 4*width*height for an output of four bytes per
// pixel: packed, or an RGB or four-component frame, or the *image.RGBA
// that jpeg.Decode returns (m) for a YCbCr frame that an APP0 or APP14
// segment after its first SOS marker made RGB.
func documented(f jpegdec.Features, packed bool, m image.Image) (pixels, memory int64) {
	w, h, n := int64(f.Width), int64(f.Height), f.Components
	hs, vs := make([]int64, n), make([]int64, n)
	var maxH, maxV int64 = 1, 1
	for i := range n {
		hs[i], vs[i] = int64(f.Factors[i][0]), int64(f.Factors[i][1])
		if n == 1 {
			// jpeg.Decode treats one component as 1x1, whatever its
			// factors.
			hs[i], vs[i] = 1, 1
		}
		maxH, maxV = max(maxH, hs[i]), max(maxV, vs[i])
	}
	mxx, myy := (w+8*maxH-1)/(8*maxH), (h+8*maxV-1)/(8*maxV)
	switch {
	case w == 0 || h == 0:
		// No planes.
	case n == 1:
		memory = 64 * mxx * myy
	default:
		yw, yh := 8*maxH*mxx, 8*maxV*myy
		cw, ch := yw, yh // flex factors: 4:4:4 planes
		hr, vr := maxH/hs[1], maxV/vs[1]
		standard := hs[1] == hs[2] && vs[1] == vs[2] && hs[0] == maxH && vs[0] == maxV &&
			slices.Contains([]int64{0x11, 0x12, 0x21, 0x22, 0x41, 0x42}, hr<<4|vr)
		if standard {
			cw, ch = (yw+hr-1)/hr, (yh+vr-1)/vr
		}
		memory = yw*yh + 2*cw*ch
	}
	if n == 4 {
		memory += 64 * hs[3] * mxx * vs[3] * myy
	}
	if f.Progressive {
		for i := range n {
			memory += 264 * mxx * myy * hs[i] * vs[i]
		}
	}
	_, late := m.(*image.RGBA)
	if packed || late || f.ColorSpace != jpegdec.ColorGray && f.ColorSpace != jpegdec.ColorYCbCr {
		memory += 4 * w * h
	}
	return w * h, memory
}

// limitFiles are frames of every kind for the limits.
var limitFiles = []string{
	"../testdata/video-001.q50.420.progressive.jpeg",
	"../testdata/video-001.q50.444.jpeg",
	"../testdata/video-001.q50.411.progressive.jpeg",
	"../testdata/video-001.q50.410.jpeg",
	"../testdata/video-001.q50.440.progressive.jpeg",
	"../testdata/video-001.q50.221122.jpeg",
	"../testdata/video-001.cmyk.jpeg",
	"../testdata/corpus/video001cmyk_scans21.jpeg",
	"../testdata/video-005.gray.q50.2x2.progressive.jpeg",
	"../testdata/video-005.gray.jpeg",
	"../testdata/corpus/photo17x15_rgbprog.jpeg",
	"../testdata/corpus/photo17x15_rgb420.jpeg",
	"../testdata/corpus/video150x103_412111_prog.jpeg",
	"../testdata/corpus/photo1x1_420_prog.jpeg",
	"../testdata/bench/photo-960x1280-q92-422-rst.jpg",
}

// lateRGB returns data with an APP0 segment that is not JFIF and an
// Adobe APP14 segment of transform 0 inserted at the offset at: after
// the first SOS marker, they make a YCbCr frame RGB, and jpeg.Decode
// returns an *image.RGBA.
func lateRGB(data []byte, at int) []byte {
	return slices.Concat(data[:at],
		[]byte("\xff\xe0\x00\x07JFXX\x00"),
		[]byte("\xff\xee\x00\x0eAdobe\x00\x64\x00\x00\x00\x00\x00"), data[at:])
}

// TestLimits is C-D4 through the public API: one below a limit gives a
// *LimitError with the count of the documentation (Limits); at the limit
// and above it, jpeg.Decode's result; for every call, the package
// functions included, over limitFiles (the corpus without -short) and
// frames that segments after the first SOS marker make RGB.
func TestLimits(t *testing.T) {
	files := limitFiles
	if !short() {
		files = corpusFiles(t)
	}
	var ins []input
	for _, f := range files {
		ins = append(ins, input{filepath.Base(f), readFile(t, f)})
	}
	// The segments before EOI of a sequential frame, and between the
	// first two scans of a progressive one.
	seq := readFile(t, "../testdata/video-001.q50.422.jpeg")
	prog := readFile(t, "../testdata/video-001.q50.420.progressive.jpeg")
	sos := bytes.Index(prog, []byte{0xff, 0xda})
	sos2 := sos + 2 + bytes.Index(prog[sos+2:], []byte{0xff, 0xda})
	late := []input{
		{"late APP14/sequential", lateRGB(seq, len(seq)-2)},
		{"late APP14/progressive", lateRGB(prog, sos2)},
	}
	ins = append(ins, late...)
	checked := 0
	for _, in := range ins {
		data, name := in.data, in.name
		want := oracle(data)
		if want.err != nil || want.panic != nil {
			if short() {
				t.Errorf("%s: %v", name, want)
			}
			continue
		}
		d, _ := jpegdec.NewDecoderBytes(data, nil)
		feat, err := d.GetFeatures()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		checked++
		for _, c := range []struct {
			name   string
			packed int
			f      func(o *jpegdec.Options) result
		}{
			{"Decode", 0, func(o *jpegdec.Options) result {
				d, _ := jpegdec.NewDecoderBytes(data, o)
				return call(d.Decode)
			}},
			{"DecodeIntoNative", 0, func(o *jpegdec.Options) result {
				d, _ := jpegdec.NewDecoderBytes(data, o)
				return call(func() (image.Image, error) { return d.DecodeIntoNative(dirtyLike(want.img, 4096, 0xa5)) })
			}},
			{"DecodeInto", 1, func(o *jpegdec.Options) result {
				d, _ := jpegdec.NewDecoderBytes(data, o)
				return call(func() (*image.NRGBA, error) { return d.DecodeInto(dirtyNRGBA(1 << 22)) })
			}},
			{"DecodeIntoRGBA", 2, func(o *jpegdec.Options) result {
				d, _ := jpegdec.NewDecoderBytes(data, o)
				return call(func() (*image.RGBA, error) { return d.DecodeIntoRGBA(nil) })
			}},
			{"package Decode", 0, func(o *jpegdec.Options) result {
				return call(func() (image.Image, error) { return jpegdec.Decode(bytes.NewReader(data), o) })
			}},
			{"package DecodeInto", 1, func(o *jpegdec.Options) result {
				return call(func() (*image.NRGBA, error) { return jpegdec.DecodeInto(bytes.NewReader(data), nil, o) })
			}},
		} {
			pixels, memory := documented(feat, c.packed != 0, want.img)
			what := fmt.Sprintf("%s: %s", name, c.name)
			check := func(l jpegdec.Limits, wantErr *jpegdec.LimitError) {
				t.Helper()
				got := c.f(&jpegdec.Options{Limits: l})
				if wantErr == nil {
					var msg string
					if c.packed == 0 {
						msg = diff(got, want)
					} else {
						msg = diffPacked(got, want, c.packed == 2)
					}
					if msg != "" {
						t.Errorf("%s with %+v: %s", what, l, msg)
					}
					return
				}
				var le *jpegdec.LimitError
				if !errors.As(got.err, &le) || !reflect.DeepEqual(le, wantErr) || got.img != nil || !errors.Is(got.err, jpegdec.ErrLimit) {
					t.Errorf("%s with %+v: %v; want %v", what, l, got, wantErr)
				}
			}
			if memory > 1 {
				check(jpegdec.Limits{MaxMemory: memory - 1}, &jpegdec.LimitError{Limit: "MaxMemory", Value: memory, Max: memory - 1})
			}
			check(jpegdec.Limits{MaxMemory: memory}, nil)
			if pixels > 1 {
				check(jpegdec.Limits{MaxPixels: pixels - 1}, &jpegdec.LimitError{Limit: "MaxPixels", Value: pixels, Max: pixels - 1})
				check(jpegdec.Limits{MaxPixels: pixels - 1, MaxMemory: 1}, &jpegdec.LimitError{Limit: "MaxPixels", Value: pixels, Max: pixels - 1})
			}
			check(jpegdec.Limits{MaxPixels: pixels, MaxMemory: memory}, nil)
			check(jpegdec.Limits{MaxPixels: pixels + 1, MaxMemory: memory + 1}, nil)
		}
	}
	if checked < len(limitFiles)+len(late) {
		t.Errorf("only %d files checked", checked)
	}
	// The late inputs test what they should: a frame that is YCbCr at
	// its first SOS marker, and an *image.RGBA in the end.
	for _, in := range late {
		d, _ := jpegdec.NewDecoderBytes(in.data, nil)
		f, err := d.GetFeatures()
		m := oracle(in.data).img
		if _, ok := m.(*image.RGBA); err != nil || f.ColorSpace != jpegdec.ColorYCbCr || !ok {
			t.Errorf("%s: GetFeatures %v, %v; jpeg.Decode returns %T; want YCbCr and an *image.RGBA", in.name, f.ColorSpace, err, m)
		}
	}
}

// TestLimitsUntrusted checks that the limits stop a frame of 65535x65535
// declared in a few bytes, at its SOF segment (MaxPixels) or at its first
// SOS marker (MaxMemory), as a *LimitError, and that such a decode
// allocates less than 1 KB (docs/extended-api.md §9, §13).
func TestLimitsUntrusted(t *testing.T) {
	for _, sof := range []byte{0xc0, 0xc2} {
		b := []byte{0xff, 0xd8, 0xff, sof, 0x00, 0x11, 0x08, 0xff, 0xff, 0xff, 0xff, 0x03,
			0x01, 0x22, 0x00, 0x02, 0x11, 0x00, 0x03, 0x11, 0x00}
		se := byte(0x3f)
		if sof == 0xc2 {
			se = 0
		}
		b = append(b, 0xff, 0xda, 0x00, 0x0c, 0x03, 0x01, 0x00, 0x02, 0x11, 0x03, 0x11, 0x00, se, 0x00)
		for _, l := range []jpegdec.Limits{{MaxPixels: 1 << 28}, {MaxMemory: 2 << 30}} {
			_, err := jpegdec.Decode(bytes.NewReader(b), &jpegdec.Options{Limits: l})
			var le *jpegdec.LimitError
			if !errors.As(err, &le) || le.Value <= le.Max || (le.Limit == "MaxPixels") != (l.MaxPixels != 0) {
				t.Errorf("SOF %#x, %+v: %v", sof, l, err)
			}
			if raceEnabled {
				continue
			}
			d, _ := jpegdec.NewDecoderBytes(b, &jpegdec.Options{Limits: l})
			d.Decode() // The Decoder's own memory is not the decode's.
			const runs = 100
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for range runs {
				if _, err := d.Decode(); !errors.Is(err, jpegdec.ErrLimit) {
					t.Fatalf("SOF %#x, %+v: %v", sof, l, err)
				}
			}
			runtime.ReadMemStats(&after)
			if n := (after.TotalAlloc - before.TotalAlloc) / runs; n >= 1024 {
				t.Errorf("SOF %#x, %+v: a decode allocates %d bytes", sof, l, n)
			}
		}
	}
}
