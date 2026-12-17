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
	"image"
	"reflect"
	"slices"
	"strings"
	"testing"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegdec"
)

// FuzzDecoder checks the public API on any input against jpeg.Decode:
// GetFeatures fails exactly as jpeg.Decode does before the first scan, or
// reports DecodeConfig's size; Decode, Reset and Decode, and
// DecodeIntoNative into a dirty destination of the image's type give
// jpeg.Decode's result; DecodeInto and DecodeIntoRGBA into dirty memory
// give draw.Draw's pixels; every failed call leaves its destination's
// fields as they were; MaxPixels one below width*height gives a
// *LimitError; and the input is never written. extra sets the capacity of
// the destinations, from one byte short of the image to well over it.
// A Decoder without UseThreads makes every call, and one with UseThreads
// makes Decode, DecodeInto and DecodeIntoRGBA again, with the thresholds
// of the parallel stages at zero for the whole target (they gate only
// UseThreads), so that every stage that can run in parallel does, even
// on the fuzzer's tiny frames.
func FuzzDecoder(f *testing.F) {
	f.Cleanup(core.XZeroThresholdsForTest())
	for i, file := range corpusFiles(f) {
		if i%8 == 3 || !strings.Contains(file, "corpus") {
			if b := readFile(f, file); len(b) < 64<<10 {
				f.Add(b, uint16(i))
			}
		}
	}
	f.Fuzz(func(t *testing.T, b []byte, extra uint16) {
		// As FuzzCompatDecode: large frames make the fuzzer slow, not
		// thorough.
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(b)); err == nil && cfg.Width*cfg.Height > 4e6 {
			return
		}
		orig := slices.Clone(b)
		want := oracle(b)
		d, err := jpegdec.NewDecoderBytes(b, nil)
		if err != nil {
			t.Fatal(err)
		}

		feat, ferr := d.GetFeatures()
		if want.panic == nil {
			switch {
			case ferr != nil && !sameError(ferr, want.err):
				t.Fatalf("GetFeatures error %v, jpeg.Decode's %v", ferr, want.err)
			case ferr == nil:
				cfg, cerr := jpeg.DecodeConfig(bytes.NewReader(b))
				if cerr != nil || cfg.Width != feat.Width || cfg.Height != feat.Height {
					t.Fatalf("GetFeatures %dx%d, DecodeConfig's %dx%d, %v", feat.Width, feat.Height, cfg.Width, cfg.Height, cerr)
				}
			}
		}

		if msg := diff(call(d.Decode), want); msg != "" {
			t.Fatalf("Decode: %s", msg)
		}
		if err := d.Reset(bytes.NewReader(b)); err != nil {
			t.Fatalf("Reset: %v", err)
		}
		if msg := diff(call(d.Decode), want); msg != "" {
			t.Fatalf("Reset, Decode: %s", msg)
		}
		d.ResetBytes(b)

		// DecodeIntoNative into dirty planes of the image's type (or of
		// a gray image, when jpeg.Decode fails), and into another type.
		like := want.img
		if like == nil {
			like = image.NewGray(image.Rect(0, 0, 9, 7))
		}
		slack := int(extra%4099) - 1
		for _, dst := range []image.Image{dirtyLike(like, slack, byte(extra)), &image.CMYK{Pix: make([]byte, 16)}} {
			before := header(dst)
			got := call(func() (image.Image, error) { return d.DecodeIntoNative(dst) })
			if msg := diff(got, want); msg != "" {
				t.Fatalf("DecodeIntoNative(%s): %s", before, msg)
			}
			switch {
			case got.err != nil || got.panic != nil:
				if after := header(dst); after != before {
					t.Fatalf("DecodeIntoNative failed and changed dst to %s, was %s", after, before)
				}
			case ferr != nil:
				t.Fatalf("DecodeIntoNative succeeded, GetFeatures failed: %v", ferr)
			case reflect.TypeOf(dst) != predicted(feat):
				// Not the type of the first SOS marker: untouched.
				if after := header(dst); got.img == dst || after != before {
					t.Fatalf("DecodeIntoNative(%s) of a %v frame: returned %v, changed it to %s", before, feat.ColorSpace, got.img == dst, after)
				}
			case reflect.TypeOf(got.img) == predicted(feat) && got.img != dst:
				t.Fatalf("DecodeIntoNative(%s): dst not returned", before)
			}
		}

		// DecodeInto and DecodeIntoRGBA into dirty memory.
		n := 0
		if want.img != nil {
			n = 4 * want.img.Bounds().Dx() * want.img.Bounds().Dy()
		}
		c := max(0, n+slack)
		for _, rgba := range []bool{false, true} {
			var got result
			var before string
			if rgba {
				m := dirtyRGBA(c)
				before = header(m)
				got = call(func() (*image.RGBA, error) { return d.DecodeIntoRGBA(m) })
				if got.err != nil && header(m) != before {
					t.Fatalf("DecodeIntoRGBA(dirty(%d)) failed and changed dst to %s", c, header(m))
				}
			} else {
				m := dirtyNRGBA(c)
				before = header(m)
				got = call(func() (*image.NRGBA, error) { return d.DecodeInto(m) })
				if got.err != nil && header(m) != before {
					t.Fatalf("DecodeInto(dirty(%d)) failed and changed dst to %s", c, header(m))
				}
				if got.err == nil && got.panic == nil && got.img != image.Image(m) {
					t.Fatalf("DecodeInto(dirty(%d)): dst not returned", c)
				}
			}
			if msg := diffPacked(got, want, rgba); msg != "" {
				t.Fatalf("rgba %v: dirty(%d) (%s): %s", rgba, c, before, msg)
			}
		}

		// MaxPixels applies at the SOF segment, which GetFeatures has
		// found valid: whatever follows it, the decode fails there.
		if ferr == nil && want.panic == nil {
			if pixels := int64(feat.Width) * int64(feat.Height); pixels > 1 {
				lim, _ := jpegdec.NewDecoderBytes(b, &jpegdec.Options{Limits: jpegdec.Limits{MaxPixels: pixels - 1}})
				_, err := lim.Decode()
				var le *jpegdec.LimitError
				if !errors.As(err, &le) || *le != (jpegdec.LimitError{Limit: "MaxPixels", Value: pixels, Max: pixels - 1}) {
					t.Fatalf("MaxPixels %d: %v", pixels-1, err)
				}
			}
		}

		// The decodes with UseThreads.
		td, err := jpegdec.NewDecoderBytes(b, &jpegdec.Options{UseThreads: true})
		if err != nil {
			t.Fatal(err)
		}
		if msg := diff(call(td.Decode), want); msg != "" {
			t.Fatalf("UseThreads: Decode: %s", msg)
		}
		for _, rgba := range []bool{false, true} {
			td.ResetBytes(b)
			var got result
			if rgba {
				got = call(func() (*image.RGBA, error) { return td.DecodeIntoRGBA(dirtyRGBA(c)) })
			} else {
				got = call(func() (*image.NRGBA, error) { return td.DecodeInto(dirtyNRGBA(c)) })
			}
			if msg := diffPacked(got, want, rgba); msg != "" {
				t.Fatalf("UseThreads: rgba %v: dirty(%d): %s", rgba, c, msg)
			}
		}

		if !bytes.Equal(b, orig) {
			t.Fatal("the input was written")
		}
	})
}

// predicted returns the type of image that a frame of features f decodes
// to, as the decodes predict it at its first SOS marker.
func predicted(f jpegdec.Features) reflect.Type {
	switch f.ColorSpace {
	case jpegdec.ColorGray:
		return reflect.TypeFor[*image.Gray]()
	case jpegdec.ColorYCbCr:
		return reflect.TypeFor[*image.YCbCr]()
	case jpegdec.ColorRGB:
		return reflect.TypeFor[*image.RGBA]()
	}
	return reflect.TypeFor[*image.CMYK]()
}
