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

package jpegenc_test

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	std "image/jpeg"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

// ratios are the YCbCr subsample ratios of the malformed images.
var ratios = []image.YCbCrSubsampleRatio{
	image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
	image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410,
}

// malformed makes an image of rectangle r whose buffers are filled from
// pix and whose last plane is cut bytes short, so that reading its last
// pixels may panic: a sub-image of a YCbCr extra columns wider than r, an
// RGBA or an NRGBA. jpeg.Encode and image/jpeg panic on some of them, and
// the encodes of jpegenc must panic exactly where the oracles do.
func malformed(kind uint8, r image.Rectangle, extra, cut int, pix []byte) image.Image {
	fill := func(b []byte) {
		for i := range b {
			b[i] = pix[i%len(pix)] ^ byte(i*7)
		}
	}
	cutf := func(b []byte) []byte { return b[:max(0, len(b)-cut)] }
	switch kind % 8 {
	case 0, 1, 2, 3, 4, 5:
		big := r
		big.Max.X += extra
		m := image.NewYCbCr(big, ratios[kind%8])
		fill(m.Y)
		fill(m.Cb)
		fill(m.Cr)
		m.Cr = cutf(m.Cr)
		return m.SubImage(r)
	case 6:
		m := image.NewRGBA(r)
		fill(m.Pix)
		m.Pix = cutf(m.Pix)
		return m
	default:
		m := image.NewNRGBA(r)
		fill(m.Pix)
		m.Pix = cutf(m.Pix)
		return m
	}
}

// progRun runs the k-th of entries with a countWriter for those that
// write, recovering a panic, and returns the outcome and the number of
// Writes (1 for the Append entries).
func progRun(k int, m image.Image, o *jpegenc.Options) (res result, writes int) {
	if k >= len(writeEntries) {
		return entries[k].run(m, o), 1
	}
	var w countWriter
	defer func() {
		if p := recover(); p != nil {
			res, writes = result{out: w.Bytes(), panic: p}, w.calls
		}
	}()
	err := writeEntries[k].run(pollCtx, &w, m, o)
	return result{out: w.Bytes(), err: err}, w.calls
}

// FuzzEncoder is the spec's FuzzEncoder (docs/extended-api.md §13) for
// the options that this version has: any Options (valid or not, nil
// included), any entry point (selected by flags), every kind of source
// image up to 70x70 at any origin, well formed or malformed. Invalid
// options must fail with ErrOptions before anything is written. Options
// that resolve to jpeg.Encode's layout for the image must give
// jpeg.Encode's bytes, errors and panics, which must be image/jpeg's
// (C-E0); the other subsamplings the reference encoder's
// (internal/encref).
//
// If prog&1 is set, the same options with Progressive and a MaxMemory
// that (prog>>1)&3 selects (none, the store's size, a byte less, or a
// negative one) go through the entry point too, and must panic where the
// encode without Progressive panics and fail with its error; fail with
// ErrMemoryLimit, and its message, if the store is larger than MaxMemory;
// or give in exactly one Write the bytes of an empty image without
// Progressive, or a progressive file with the segments of the file
// without Progressive before SOF2 that image/jpeg and jpeg.Decode decode
// to its samples inside the bounds (C-E3). Errors and panics write
// nothing. (The codec's FuzzEncoder, in internal/jpeg, checks the
// coefficient store too.)
func FuzzEncoder(f *testing.F) {
	f.Add(uint8(0), int8(0), int8(0), uint8(17), uint8(9), 75, uint8(0), uint8(0), uint8(0), []byte("seed"))
	f.Add(uint8(5), int8(-3), int8(5), uint8(33), uint8(16), 100, uint8(1), uint8(3), uint8(1), []byte{0xff, 0, 0x80})
	f.Add(uint8(14), int8(1), int8(-1), uint8(9), uint8(23), 1, uint8(2), uint8(0x15), uint8(3), []byte{1, 2, 3})
	f.Add(uint8(19), int8(7), int8(7), uint8(1), uint8(70), 0, uint8(6), uint8(0x0a), uint8(5), []byte{9})
	f.Add(uint8(22), int8(-8), int8(2), uint8(70), uint8(70), 50, uint8(4), uint8(0x22), uint8(7), []byte("gradient"))
	f.Add(uint8(13), int8(0), int8(0), uint8(16), uint8(16), 90, uint8(6), uint8(4), uint8(1), []byte{7, 7})
	f.Add(uint8(0x82), int8(-1), int8(3), uint8(20), uint8(11), 30, uint8(0x1b), uint8(0x65), uint8(1), []byte("cut"))
	f.Add(uint8(0x87), int8(0), int8(0), uint8(9), uint8(9), 75, uint8(0x0d), uint8(0x01), uint8(1), []byte{0})
	f.Add(uint8(3), int8(0), int8(0), uint8(8), uint8(8), 101, uint8(0), uint8(0), uint8(1), []byte{1})
	f.Add(uint8(3), int8(0), int8(0), uint8(8), uint8(8), 0, uint8(0x85), uint8(2), uint8(0), []byte{1})
	f.Add(uint8(9), int8(-2), int8(0), uint8(0), uint8(5), 40, uint8(3), uint8(4), uint8(5), []byte{3})
	f.Add(uint8(24), int8(3), int8(1), uint8(31), uint8(70), 100, uint8(5), uint8(0x13), uint8(1), []byte("progressive"))
	f.Fuzz(func(t *testing.T, kind uint8, x0, y0 int8, w, h uint8, q int, sub, flags, prog uint8, pix []byte) {
		if len(pix) == 0 {
			pix = []byte{0}
		}
		r := image.Rect(int(x0), int(y0), int(x0)+int(w%71), int(y0)+int(h%71))
		var m image.Image
		if kind&0x80 != 0 {
			func() {
				defer func() { recover() }() // NewYCbCr may panic on some rectangles
				m = malformed(kind&0x7f, r, int(flags>>5), int(sub>>3)&3, pix)
			}()
			if m == nil {
				return
			}
		} else {
			fill := func(x, y int) color.NRGBA64 {
				// The sub-image makers fill pixels around r too.
				i := 4 * ((y-r.Min.Y)*r.Dx() + x - r.Min.X)
				c := func(k int) uint16 {
					j := (i + k) % len(pix)
					if j < 0 {
						j += len(pix)
					}
					v := pix[j]
					return uint16(v)<<8 | uint16(v^byte(x+y))
				}
				return color.NRGBA64{c(0), c(1), c(2), c(3)}
			}
			m = makers[int(kind)%len(makers)].make(r, fill)
		}

		s := jpegenc.Subsampling(sub & 7)
		if sub&0x80 != 0 {
			s = jpegenc.Subsampling(sub)
		}
		o := &jpegenc.Options{Quality: q, Subsampling: s, UseThreads: flags&0x10 != 0}
		if flags&0x08 != 0 {
			o, q, s = nil, 0, jpegenc.SubsamplingAuto
		}
		en := entries[int(flags&7)%len(entries)]
		name := fmt.Sprintf("%T %v %+v %s", m, r, o, en.name)
		got := en.run(m, o)

		if q < 0 || q > 100 || s > jpegenc.SubsamplingSource {
			if got.panic != nil || !errors.Is(got.err, jpegenc.ErrOptions) || len(got.out) > 0 {
				t.Fatalf("%s: %v, panic %v, %d bytes; want ErrOptions", name, got.err, got.panic, len(got.out))
			}
			return
		}
		var want result
		if l := refLayout(m, s); l == refLayout(m, jpegenc.SubsamplingAuto) {
			// jpeg.Encode's layout: its bytes at the same quality, which
			// image/jpeg's must be. Quality 0 is nil options there
			// (jpeg.Encode clips 0 to 1).
			var jo *jpeg.Options
			var so *std.Options
			if q != 0 {
				jo, so = &jpeg.Options{Quality: q}, &std.Options{Quality: q}
			}
			want = jpegRun(m, jo)
			if d := diff(stdRun(m, so), want); d != "" {
				t.Fatalf("%s: jpeg.Encode differs from image/jpeg: %s", name, d)
			}
		} else {
			rq := q
			if rq == 0 {
				rq = jpeg.DefaultQuality
			}
			want = refRun(m, rq, l)
		}
		if d := diff(got, want); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		if prog&1 != 0 {
			fuzzProgressive(t, m, o, int(flags&7)%len(entries), prog, pix[0], want)
		}
	})
}

// fuzzProgressive is FuzzEncoder's check of the k-th entry point with
// Progressive and the options o (nil: none), given the outcome want of the
// encode without Progressive.
func fuzzProgressive(t *testing.T, m image.Image, o *jpegenc.Options, k int, prog, b byte, want result) {
	var po jpegenc.Options
	if o != nil {
		po = *o
	}
	po.Progressive = true
	size := int64(0)
	if want.panic == nil && want.err == nil {
		size = storeSize(m, po.Subsampling)
	}
	switch (prog >> 1) & 3 {
	case 1:
		po.MaxMemory = size
	case 2:
		po.MaxMemory = size - 1
	case 3:
		po.MaxMemory = -1 - int64(b)
	}
	name := fmt.Sprintf("%T %v %+v %s", m, m.Bounds(), po, entries[k].name)
	got, writes := progRun(k, m, &po)
	switch {
	case po.MaxMemory < 0:
		if got.panic != nil || !errors.Is(got.err, jpegenc.ErrOptions) || len(got.out) > 0 || writes > 0 && k < len(writeEntries) {
			t.Fatalf("%s: %v, panic %v, %d bytes; want ErrOptions", name, got.err, got.panic, len(got.out))
		}
	case want.panic != nil:
		if got.panic == nil {
			t.Fatalf("%s: %v, %d bytes; want a panic as without Progressive: %v", name, got.err, len(got.out), want.panic)
		}
	case want.err != nil:
		if got.panic != nil || !sameError(got.err, want.err) || len(got.out) > 0 {
			t.Fatalf("%s: %v, panic %v, %d bytes; want %v", name, got.err, got.panic, len(got.out), want.err)
		}
	case po.MaxMemory > 0 && size > po.MaxMemory:
		msg := fmt.Sprintf("jpegenc: coefficient store exceeds MaxMemory (%d > %d)", size, po.MaxMemory)
		if got.panic != nil || !errors.Is(got.err, jpegenc.ErrMemoryLimit) || got.err.Error() != msg || len(got.out) > 0 {
			t.Fatalf("%s: %v, panic %v, %d bytes; want %q", name, got.err, got.panic, len(got.out), msg)
		}
	case got.err != nil || got.panic != nil || writes != 1:
		t.Fatalf("%s: %v, panic %v, %d Writes", name, got.err, got.panic, writes)
	case m.Bounds().Empty():
		if !bytes.Equal(got.out, want.out) {
			t.Fatalf("%s: an empty image, not the file without Progressive", name)
		}
	default:
		if _, err := checkProgressive(want.out, got.out); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if (got.err != nil || got.panic != nil) && k < len(writeEntries) && writes > 0 {
		t.Fatalf("%s: %d Writes on error or panic", name, writes)
	}
}
