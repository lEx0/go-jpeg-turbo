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

// The encodes of jpegenc against their oracles (C-E0, docs/extended-api.md
// §7.2): jpeg.Encode and image/jpeg for nil and zero Options, a Quality
// alone, and the subsamplings that resolve to jpeg.Encode's choice; the
// reference encoder of internal/encref for every subsampling. Every entry
// point is in the matrices: the package functions, an Encoder's methods,
// with a context that is never checked and with one that is.

import (
	"image"
	std "image/jpeg"
	"io"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/encref"
	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

// entry is a way to encode an image with options: its name, and the
// encode, which recovers a panic and returns what it wrote or appended.
type entry struct {
	name string
	run  func(m image.Image, o *jpegenc.Options) result
}

// withEncoder runs f on a new Encoder of m and o, or returns the error of
// NewEncoder.
func withEncoder(m image.Image, o *jpegenc.Options, f func(e *jpegenc.Encoder) result) result {
	e, err := jpegenc.NewEncoder(m, o)
	if err != nil {
		return result{err: err}
	}
	defer e.Release()
	return f(e)
}

var appendPrefix = []byte("prefix")

var entries = []entry{
	{"Encode", func(m image.Image, o *jpegenc.Options) result {
		return run(func(w io.Writer) error { return jpegenc.Encode(w, m, o) })
	}},
	{"EncodeContext", func(m image.Image, o *jpegenc.Options) result {
		return run(func(w io.Writer) error { return jpegenc.EncodeContext(pollCtx, w, m, o) })
	}},
	{"Encoder.Encode", func(m image.Image, o *jpegenc.Options) result {
		return withEncoder(m, o, func(e *jpegenc.Encoder) result { return run(e.Encode) })
	}},
	{"Encoder.EncodeContext", func(m image.Image, o *jpegenc.Options) result {
		return withEncoder(m, o, func(e *jpegenc.Encoder) result {
			return run(func(w io.Writer) error { return e.EncodeContext(pollCtx, w) })
		})
	}},
	{"Encoder.Append", func(m image.Image, o *jpegenc.Options) result {
		return withEncoder(m, o, func(e *jpegenc.Encoder) result { return runAppend(appendPrefix, e.Append) })
	}},
	{"Encoder.AppendContext", func(m image.Image, o *jpegenc.Options) result {
		return withEncoder(m, o, func(e *jpegenc.Encoder) result {
			return runAppend(appendPrefix, func(dst []byte) ([]byte, error) { return e.AppendContext(pollCtx, dst) })
		})
	}},
}

// TestSubsamplingValues checks that the Subsampling constants have the
// values of internal/jpeg's XSubsampling, to which the options convert,
// and of the reference encoder's.
func TestSubsamplingValues(t *testing.T) {
	for _, c := range []struct {
		s jpegenc.Subsampling
		x core.XSubsampling
		r int
	}{
		{jpegenc.SubsamplingAuto, core.XSubsamplingAuto, encref.SubAuto},
		{jpegenc.Subsampling444, core.XSubsampling444, encref.Sub444},
		{jpegenc.Subsampling422, core.XSubsampling422, encref.Sub422},
		{jpegenc.Subsampling420, core.XSubsampling420, encref.Sub420},
		{jpegenc.Subsampling440, core.XSubsampling440, encref.Sub440},
		{jpegenc.SubsamplingGray, core.XSubsamplingGray, encref.SubGray},
		{jpegenc.SubsamplingSource, core.XSubsamplingSource, encref.SubSource},
	} {
		if int(c.s) != int(c.x) || int(c.s) != c.r {
			t.Errorf("%s is %d; internal/jpeg's %d, encref's %d", subName(c.s), c.s, c.x, c.r)
		}
	}
	if len(subsamplings) != int(jpegenc.SubsamplingSource)+1 {
		t.Errorf("the tests know %d subsamplings", len(subsamplings))
	}
}

// TestZeroOptions is C-E0's first half: nil and zero Options, and Options
// with a Quality alone, give jpeg.Encode's bytes, errors and panics
// (jpeg.Encode's own being image/jpeg's) through every entry point, on
// every source type, sizes 1 to 70 and odd and negative origins; so do
// the subsamplings that resolve to jpeg.Encode's choice for the image.
func TestZeroOptions(t *testing.T) {
	pairs := sizePairs(testing.Short())
	for mi, mk := range makers {
		t.Run(mk.name, func(t *testing.T) {
			t.Parallel()
			cases := 0
			for i, sz := range pairs {
				o := origins[(i+mi)%len(origins)]
				fill := noise(int64(i*7+mi), i%3 == 0)
				if i%4 == 1 {
					fill = gradient
				}
				m := mk.make(image.Rectangle{o, o.Add(sz)}, fill)
				q := qualities[(i+mi)%len(qualities)]
				auto := refLayout(m, jpegenc.SubsamplingAuto)
				for k, c := range []struct {
					jo *jpeg.Options
					so *std.Options
					o  *jpegenc.Options
				}{
					{nil, nil, nil},
					{nil, nil, &jpegenc.Options{}},
					{&jpeg.Options{Quality: q}, &std.Options{Quality: q}, &jpegenc.Options{Quality: q}},
				} {
					want := jpegRun(m, c.jo)
					if d := diff(stdRun(m, c.so), want); d != "" {
						t.Fatalf("%v options %d: jpeg.Encode differs from image/jpeg: %s", m.Bounds(), k, d)
					}
					for si, sub := range subsamplings {
						if refLayout(m, sub) != auto || c.o == nil && sub != jpegenc.SubsamplingAuto {
							continue
						}
						opt := c.o
						if opt != nil {
							opt = &jpegenc.Options{Quality: c.o.Quality, Subsampling: sub, UseThreads: (i+si)%2 == 1}
						}
						for _, en := range entries {
							if d := diff(en.run(m, opt), want); d != "" {
								t.Fatalf("%v options %d %s %s: %s", m.Bounds(), k, subName(sub), en.name, d)
							}
							cases++
						}
					}
				}
			}
			t.Logf("%d cases", cases)
		})
	}
}

// TestSubsamplingRef is C-E0's second half: every subsampling, through
// every entry point in turn, gives the reference encoder's bytes, on every
// source type, sizes 1 to 70, odd and negative origins, and qualities
// from 1 to 100 (and 0); an encode panics where the reference encoder
// does (image/jpeg's reads of the malformed chroma planes that NewYCbCr
// makes for some negative origins).
func TestSubsamplingRef(t *testing.T) {
	pairs := sizePairs(testing.Short())
	for mi, mk := range makers {
		t.Run(mk.name, func(t *testing.T) {
			t.Parallel()
			cases, panics := 0, 0
			for i, sz := range pairs {
				o := origins[(i+mi)%len(origins)]
				m := mk.make(image.Rectangle{o, o.Add(sz)}, noise(int64(i*5+mi), i%3 == 0))
				for si, sub := range subsamplings {
					q := qualities[(i+si+mi)%len(qualities)]
					opt := &jpegenc.Options{Quality: q, Subsampling: sub}
					if (i+si)%7 == 0 {
						opt.Quality, q = 0, jpeg.DefaultQuality
					}
					l := refLayout(m, sub)
					want := refRun(m, q, l)
					en := entries[(i+si+mi)%len(entries)]
					if d := diff(en.run(m, opt), want); d != "" {
						t.Fatalf("%v %s (%v) q%d %s: %s", m.Bounds(), subName(sub), l, opt.Quality, en.name, d)
					}
					cases++
					if want.panic != nil {
						panics++
					}
				}
			}
			if panics*2 > cases {
				t.Errorf("%d of %d cases panic", panics, cases)
			}
			t.Logf("%d cases, %d panic", cases, panics)
		})
	}
}

// TestSubsamplingLayouts checks the layouts in the files' SOF segments:
// the number of components and the luma's sampling factors.
func TestSubsamplingLayouts(t *testing.T) {
	for _, name := range []string{"RGBA", "Gray", "YCbCr444", "YCbCr422", "YCbCr420", "YCbCr440", "YCbCr411", "NYCbCrA420"} {
		m := makerNamed(name).make(image.Rect(0, 0, 9, 9), gradient)
		for _, sub := range subsamplings {
			res := entries[0].run(m, &jpegenc.Options{Subsampling: sub})
			if res.err != nil || res.panic != nil {
				t.Fatalf("%s %s: %v %v", name, subName(sub), res.err, res.panic)
			}
			l := refLayout(m, sub)
			n, f := sofLayout(res.out)
			if n != l.N || f != byte(l.H<<4|l.V) {
				t.Errorf("%s %s: SOF has %d components, factors %#x; want %v", name, subName(sub), n, f, l)
			}
		}
	}
}

// sofLayout returns the number of components of a JPEG file's SOF0
// segment and the sampling factors of its first component.
func sofLayout(b []byte) (int, byte) {
	for i := 2; i+11 < len(b) && b[i] == 0xff; i += 2 + (int(b[i+2])<<8 | int(b[i+3])) {
		if b[i+1] == 0xc0 {
			return int(b[i+9]), b[i+11]
		}
	}
	return 0, 0
}
