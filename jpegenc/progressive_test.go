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

// The progressive encodes (Options.Progressive) against their oracles
// (docs/extended-api.md §7.2), through every entry point: C-E2's golden
// manifest (internal/encoracle) and, when $JPEGTURBO_JPEGTRAN names
// libjpeg-turbo 3.2.x's jpegtran, jpegtran itself; the segments before
// SOF2 against the file without Progressive; C-E3's decodes by image/jpeg
// and jpeg.Decode. The API around them (one Write, none on error or
// cancellation, MaxMemory, Append, allocations) is tested in
// progressive_api_test.go. The codec's own tests (internal/jpeg) check the
// coefficient store (C-E1), the coders and the tables in depth.

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	std "image/jpeg"
	"io"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/encoracle"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

// progressive returns a copy of o (nil: the zero Options) with
// Progressive set.
func progressive(o *jpegenc.Options) *jpegenc.Options {
	var p jpegenc.Options
	if o != nil {
		p = *o
	}
	p.Progressive = true
	return &p
}

// progTail checks the progressive file prog against the file seq of the
// same image and options without Progressive: the same segments before
// the frame header, and a frame header that differs only in its marker
// (SOF2 for SOF0). It returns prog from its SOF2 marker to its end.
func progTail(seq, prog []byte) ([]byte, error) {
	sp, srest, ssof, err := encoracle.SplitSOF(seq)
	if err != nil {
		return nil, fmt.Errorf("the sequential file: %v", err)
	}
	pp, prest, psof, err := encoracle.SplitSOF(prog)
	if err != nil {
		return nil, fmt.Errorf("the progressive file: %v", err)
	}
	if ssof != 0xc0 || psof != 0xc2 {
		return nil, fmt.Errorf("SOF markers %#x and %#x, want 0xc0 and 0xc2", ssof, psof)
	}
	if !bytes.Equal(pp, sp) {
		return nil, errors.New("the segments before SOF2 differ from the sequential file's")
	}
	n := 4 + (int(srest[2])<<8 | int(srest[3]))
	if len(prest) < n || !bytes.Equal(prest[2:n], srest[2:n]) {
		return nil, errors.New("the SOF2 segment differs from the SOF0 segment beyond its marker")
	}
	return prest, nil
}

// samplesEqual compares two decoded images inside their bounds: the
// samples of a *image.Gray, or the Y, Cb and Cr samples that the pixels of
// a *image.YCbCr use.
func samplesEqual(a, b image.Image) error {
	if a.Bounds() != b.Bounds() {
		return fmt.Errorf("bounds %v and %v", a.Bounds(), b.Bounds())
	}
	r := a.Bounds()
	switch a := a.(type) {
	case *image.Gray:
		b, ok := b.(*image.Gray)
		if !ok {
			return fmt.Errorf("%T and %T", a, b)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if a.GrayAt(x, y) != b.GrayAt(x, y) {
					return fmt.Errorf("(%d, %d): gray %d and %d", x, y, a.GrayAt(x, y).Y, b.GrayAt(x, y).Y)
				}
			}
		}
	case *image.YCbCr:
		b, ok := b.(*image.YCbCr)
		if !ok || a.SubsampleRatio != b.SubsampleRatio {
			return fmt.Errorf("%T and %T, or other ratios", a, b)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if a.YCbCrAt(x, y) != b.YCbCrAt(x, y) {
					return fmt.Errorf("(%d, %d): %v and %v", x, y, a.YCbCrAt(x, y), b.YCbCrAt(x, y))
				}
			}
		}
	default:
		return fmt.Errorf("decoded %T", a)
	}
	return nil
}

// decoders are C-E3's: image/jpeg (the toolchain's) and jpeg.Decode.
var decoders = []struct {
	name   string
	decode func(io.Reader) (image.Image, error)
}{{"image/jpeg", std.Decode}, {"jpeg.Decode", jpeg.Decode}}

// checkProgressive checks a progressive file against the file seq of the
// same image and options without Progressive (not empty): progTail, and
// C-E3, that both decoders decode it and give inside the bounds the
// samples they give for seq. It returns prog's tail.
func checkProgressive(seq, prog []byte) ([]byte, error) {
	tail, err := progTail(seq, prog)
	if err != nil {
		return nil, err
	}
	for _, d := range decoders {
		ms, err := d.decode(bytes.NewReader(seq))
		if err != nil {
			return nil, fmt.Errorf("%s: the sequential file: %v", d.name, err)
		}
		mp, err := d.decode(bytes.NewReader(prog))
		if err != nil {
			return nil, fmt.Errorf("%s: %v", d.name, err)
		}
		if err := samplesEqual(mp, ms); err != nil {
			return nil, fmt.Errorf("%s: %v", d.name, err)
		}
	}
	return tail, nil
}

// parallel runs f(i) for i in [0, n) on GOMAXPROCS goroutines.
func parallel(n int, f func(i int)) {
	var (
		next atomic.Int64
		wg   sync.WaitGroup
	)
	for range max(1, min(n, runtime.GOMAXPROCS(0))) {
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				f(i)
			}
		})
	}
	wg.Wait()
}

// TestProgressive checks the progressive encodes of every source type,
// sizes 1 to 70 (a sample with -short), odd and negative origins, every
// subsampling and quality in turn, through every entry point in turn,
// against the encode without Progressive through Encode: a panic where it
// panics, its error where it fails, its bytes for an empty image, and
// otherwise checkProgressive (the segments before SOF2, and C-E3). With
// UseThreads, which does not change the bytes, in every other case.
func TestProgressive(t *testing.T) {
	pairs := sizePairs(testing.Short())
	for mi, mk := range makers {
		t.Run(mk.name, func(t *testing.T) {
			t.Parallel()
			cases, panics := 0, 0
			for i, sz := range pairs {
				o := origins[(i+mi)%len(origins)]
				m := mk.make(image.Rectangle{o, o.Add(sz)}, noise(int64(i*3+mi), i%3 == 0))
				if i%5 == 2 {
					m = mk.make(image.Rectangle{o, o.Add(sz)}, gradient)
				}
				sub := subsamplings[(i+mi)%len(subsamplings)]
				opt := &jpegenc.Options{Quality: qualities[(i+2*mi)%len(qualities)], Subsampling: sub, UseThreads: i%2 == 1}
				seq := entries[0].run(m, opt)
				en := entries[(i+mi)%len(entries)]
				got := en.run(m, progressive(opt))
				name := fmt.Sprintf("%v %s q%d %s", m.Bounds(), subName(sub), opt.Quality, en.name)
				cases++
				switch {
				case seq.panic != nil:
					if got.panic == nil {
						t.Fatalf("%s: no panic (%v, %d bytes), want one as without Progressive: %v", name, got.err, len(got.out), seq.panic)
					}
					panics++
				case seq.err != nil:
					if !sameError(got.err, seq.err) || got.panic != nil || len(got.out) > 0 {
						t.Fatalf("%s: %v, panic %v, %d bytes; want the error %v", name, got.err, got.panic, len(got.out), seq.err)
					}
				case got.err != nil || got.panic != nil:
					t.Fatalf("%s: %v, panic %v", name, got.err, got.panic)
				case m.Bounds().Empty():
					if !bytes.Equal(got.out, seq.out) {
						t.Fatalf("%s: an empty image, not the sequential file", name)
					}
				default:
					if _, err := checkProgressive(seq.out, got.out); err != nil {
						t.Fatalf("%s: %v", name, err)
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

// oracleSubs maps the subsamplings of internal/encoracle's cases to
// jpegenc's.
var oracleSubs = map[string]jpegenc.Subsampling{
	encoracle.SubsamplingAuto: jpegenc.SubsamplingAuto,
	encoracle.Subsampling444:  jpegenc.Subsampling444,
	encoracle.Subsampling422:  jpegenc.Subsampling422,
	encoracle.Subsampling440:  jpegenc.Subsampling440,
	encoracle.SubsamplingGray: jpegenc.SubsamplingGray,
	encoracle.Subsampling420:  jpegenc.Subsampling420,
}

// TestProgressiveGolden is C-E2 through the public API: for the cases of
// internal/encoracle (with -short, every seventh), the file that each
// entry point in turn writes with Progressive and the case's quality and
// subsampling has the segments before SOF2 of Encode's file without
// Progressive (jpeg.Encode's for SubsamplingAuto), and from SOF2 to EOI
// the length and SHA-256 that testdata/jpegenc/golden.txt records for
// libjpeg-turbo 3.2.0's jpegtran -copy none -progressive of that file.
func TestProgressiveGolden(t *testing.T) {
	f, err := os.Open("../testdata/jpegenc/golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	man, err := encoracle.ReadManifest(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	cases := encoracle.Cases()
	step := 1
	if testing.Short() {
		step = 7
	}
	var checked atomic.Int64
	parallel((len(cases)+step-1)/step, func(i int) {
		c := cases[i*step]
		id := c.ID()
		want, ok := man.Lookup(id)
		if !ok {
			t.Errorf("%s: not in the manifest", id)
			return
		}
		sub, ok := oracleSubs[c.Subsampling]
		if !ok {
			t.Errorf("%s: unknown subsampling", id)
			return
		}
		m := c.Image()
		o := &jpegenc.Options{Quality: c.Quality, Subsampling: sub}
		seq := entries[0].run(m, o)
		en := entries[i%len(entries)]
		got := en.run(m, progressive(o))
		if seq.err != nil || seq.panic != nil || got.err != nil || got.panic != nil {
			t.Errorf("%s %s: %v %v; %v %v", id, en.name, seq.err, seq.panic, got.err, got.panic)
			return
		}
		tail, err := progTail(seq.out, got.out)
		if err != nil {
			t.Errorf("%s %s: %v", id, en.name, err)
			return
		}
		if e := encoracle.NewEntry(id, tail); e != want {
			t.Errorf("%s %s: tail of %d bytes %x, want %d bytes %x", id, en.name, e.Len, e.Sum, want.Len, want.Sum)
			return
		}
		checked.Add(1)
	})
	t.Logf("%d cases equal to the manifest", checked.Load())
}

// TestProgressiveLive is C-E2 against libjpeg-turbo 3.2.x's jpegtran,
// named by $JPEGTURBO_JPEGTRAN (skipped without it or with another
// release): every source type with every subsampling, at sizes around the
// blocks and MCUs and two larger ones, a quality and an entry point in
// turn (with -short, every fourth case). The tail from SOF2 is jpegtran
// -copy none -progressive's of the file without Progressive.
func TestProgressiveLive(t *testing.T) {
	path := os.Getenv(encoracle.JpegtranEnv)
	if path == "" {
		t.Skipf("$%s is not set", encoracle.JpegtranEnv)
	}
	if _, err := encoracle.JpegtranVersion(path); errors.Is(err, encoracle.ErrJpegtranVersion) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
	type liveCase struct {
		mk  maker
		r   image.Rectangle
		o   *jpegenc.Options
		en  entry
		pix int64
	}
	var cs []liveCase
	sizes := []image.Point{{1, 1}, {7, 9}, {9, 17}, {16, 16}, {17, 15}, {33, 31}, {70, 41}, {150, 103}, {333, 211}}
	for mi, mk := range makers {
		for si, sub := range subsamplings {
			for zi, sz := range sizes {
				k := len(cs)
				org := origins[k%len(origins)]
				cs = append(cs, liveCase{mk, image.Rectangle{org, org.Add(sz)},
					&jpegenc.Options{Quality: 1 + (k*37+mi+si+zi)%100, Subsampling: sub}, entries[k%len(entries)], int64(k)})
			}
		}
	}
	step := 1
	if testing.Short() {
		step = 4
	}
	var checked, panics atomic.Int64
	parallel((len(cs)+step-1)/step, func(i int) {
		c := cs[i*step]
		m := c.mk.make(c.r, noise(c.pix, c.pix%3 == 0))
		name := fmt.Sprintf("%s %v %s q%d %s", c.mk.name, c.r, subName(c.o.Subsampling), c.o.Quality, c.en.name)
		seq := entries[0].run(m, c.o)
		if seq.panic != nil {
			panics.Add(1)
			return
		}
		got := c.en.run(m, progressive(c.o))
		if seq.err != nil || got.err != nil || got.panic != nil {
			t.Errorf("%s: %v; %v %v", name, seq.err, got.err, got.panic)
			return
		}
		tail, err := progTail(seq.out, got.out)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		jt, err := encoracle.Jpegtran(path, seq.out, encoracle.ProgressiveArgs...)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		want, err := encoracle.Tail(jt)
		if err != nil {
			t.Errorf("%s: jpegtran's file: %v", name, err)
			return
		}
		if !bytes.Equal(tail, want) {
			i := 0
			for i < len(tail) && i < len(want) && tail[i] == want[i] {
				i++
			}
			t.Errorf("%s: the tail differs from jpegtran's at byte %d (lengths %d and %d)", name, i, len(tail), len(want))
			return
		}
		checked.Add(1)
	})
	t.Logf("%d cases equal to jpegtran's files (%d left out: the encode panics)", checked.Load(), panics.Load())
}
