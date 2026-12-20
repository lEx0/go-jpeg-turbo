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
	"fmt"
	"image"
	"io"
	"math"
	"path/filepath"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
	"github.com/lEx0/go-jpeg-turbo/jpegdec"
)

// ctxCall is a decode under a context, into its own destination.
type ctxCall struct {
	name   string
	packed int // 0: native, 1: NRGBA, 2: RGBA
	dst    func(want result) image.Image
	f      func(ctx context.Context, d *jpegdec.Decoder, dst image.Image) result
}

var ctxCalls = []ctxCall{
	{"DecodeContext", 0, func(result) image.Image { return nil },
		func(ctx context.Context, d *jpegdec.Decoder, _ image.Image) result {
			return call(func() (image.Image, error) { return d.DecodeContext(ctx) })
		}},
	{"DecodeIntoNativeContext", 0, func(want result) image.Image {
		if want.err != nil {
			return nil
		}
		return dirtyLike(want.img, 4096, 0xa5)
	}, func(ctx context.Context, d *jpegdec.Decoder, dst image.Image) result {
		return call(func() (image.Image, error) { return d.DecodeIntoNativeContext(ctx, dst) })
	}},
	{"DecodeIntoContext", 1, func(result) image.Image { return dirtyNRGBA(1 << 16) },
		func(ctx context.Context, d *jpegdec.Decoder, dst image.Image) result {
			return call(func() (*image.NRGBA, error) { return d.DecodeIntoContext(ctx, dst.(*image.NRGBA)) })
		}},
	{"DecodeIntoRGBAContext", 2, func(result) image.Image { return dirtyRGBA(1 << 16) },
		func(ctx context.Context, d *jpegdec.Decoder, dst image.Image) result {
			return call(func() (*image.RGBA, error) { return d.DecodeIntoRGBAContext(ctx, dst.(*image.RGBA)) })
		}},
}

// TestContext cancels every decode of a Decoder at each of its checks in
// turn (C-D5): the call returns ctx.Err() itself, no image, and dst's
// fields as they were; a ctx that stays live gives jpeg.Decode's result;
// the checks come at least once per 4 KB of input.
func TestContext(t *testing.T) {
	for _, f := range []string{
		"../testdata/bench/photo-960x1280-q85-420-prog.jpg",
		"../testdata/bench/photo-960x1280-q92-422-rst.jpg",
		"../testdata/video-001.cmyk.jpeg",
		"../testdata/corpus/photo17x15_rgbprog.jpeg",
		"../testdata/video-001.progressive.truncated.jpeg",
		"../testdata/video-005.gray.q50.2x2.progressive.jpeg",
	} {
		data := readFile(t, f)
		name := filepath.Base(f)
		want := oracle(data)
		for _, threads := range []bool{false, true} {
			d, err := jpegdec.NewDecoderBytes(data, &jpegdec.Options{UseThreads: threads})
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range ctxCalls {
				what := fmt.Sprintf("%s: threads %v: %s", name, threads, c.name)
				dst := c.dst(want)
				all := ctxiotest.NewCountdown(math.MaxInt64)
				c.f(all, d, dst)
				checks := all.Checks()
				if least := int64(1 + len(data)/4096); checks < least {
					t.Errorf("%s: %d checks for %d bytes", what, checks, len(data))
				}
				step := int64(1)
				if short() {
					step = max(1, checks/16)
				}
				before := header(dst)
				for k := int64(0); k <= checks; k += step {
					got := c.f(ctxiotest.NewCountdown(k), d, dst)
					if k == checks {
						break
					}
					if got.err != context.Canceled || got.img != nil || got.panic != nil {
						t.Errorf("%s: done at check %d of %d: %v", what, k+1, checks, got)
					}
					if after := header(dst); after != before {
						t.Errorf("%s: done at check %d changed dst: %s, was %s", what, k+1, after, before)
					}
				}
				got := c.f(ctxiotest.NewCountdown(checks), d, dst)
				var msg string
				if c.packed == 0 {
					msg = diff(got, want)
				} else {
					msg = diffPacked(got, want, c.packed == 2)
				}
				if msg != "" {
					t.Errorf("%s: live ctx: %s", what, msg)
				}
			}
		}
	}
}

// neverCtx is a context that cannot be done: its Err must not be called.
type neverCtx struct{ context.Context }

func (neverCtx) Done() <-chan struct{} { return nil }
func (neverCtx) Err() error            { panic("Err called on a context that cannot be done") }

// TestContextNever checks that a ctx whose Done method returns nil is
// never checked, by the decodes or by the package functions' reads.
func TestContextNever(t *testing.T) {
	data := readFile(t, "../testdata/video-001.progressive.jpeg")
	want := oracle(data)
	ctx := neverCtx{context.Background()}
	d, _ := jpegdec.NewDecoderBytes(data, nil)
	for _, c := range ctxCalls {
		if got := c.f(ctx, d, c.dst(want)); got.panic != nil || got.err != nil {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	for _, c := range pkgCalls {
		if got := c.f(ctx, ctxiotest.NewChunkReader(bytes.NewReader(data), 512, 1), nil); got.panic != nil || got.err != nil {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// pkgCall is a package function under a context.
type pkgCall struct {
	name   string
	packed int
	f      func(ctx context.Context, r io.Reader, o *jpegdec.Options) result
}

var pkgCalls = []pkgCall{
	{"DecodeContext", 0, func(ctx context.Context, r io.Reader, o *jpegdec.Options) result {
		return call(func() (image.Image, error) { return jpegdec.DecodeContext(ctx, r, o) })
	}},
	{"DecodeIntoNativeContext", 0, func(ctx context.Context, r io.Reader, o *jpegdec.Options) result {
		return call(func() (image.Image, error) { return jpegdec.DecodeIntoNativeContext(ctx, r, nil, o) })
	}},
	{"DecodeIntoContext", 1, func(ctx context.Context, r io.Reader, o *jpegdec.Options) result {
		return call(func() (*image.NRGBA, error) { return jpegdec.DecodeIntoContext(ctx, r, nil, o) })
	}},
}

// TestContextPackage cancels the package functions at each of their
// checks in turn, those of the reads included, with a reader that returns
// small pieces: the call returns ctx.Err(), and r is not read once a
// check has found ctx done; a ctx done on entry stops the call before r
// is read at all. The checks are those of the reads (one on entry and one
// before every Read) and those of the decode, as many as a Decoder's.
func TestContextPackage(t *testing.T) {
	data := readFile(t, "../testdata/video-001.q50.420.progressive.jpeg")
	want := oracle(data)
	d, _ := jpegdec.NewDecoderBytes(data, nil)
	all := ctxiotest.NewCountdown(math.MaxInt64)
	if _, err := d.DecodeContext(all); err != nil {
		t.Fatal(err)
	}
	decodeChecks := all.Checks()
	for _, c := range pkgCalls {
		all := ctxiotest.NewCountdown(math.MaxInt64)
		r := &ctxiotest.LateReader{R: ctxiotest.NewChunkReader(bytes.NewReader(data), 700, 7), Ctx: all.Context}
		c.f(all, r, nil)
		checks, reads := all.Checks(), r.Reads
		if checks < 1+int64(reads)+decodeChecks {
			t.Errorf("%s: %d checks for %d reads and a decode that checks %d times", c.name, checks, reads, decodeChecks)
		}
		for k := int64(0); k < checks; k++ {
			ctx := ctxiotest.NewCountdown(k)
			r := &ctxiotest.LateReader{R: ctxiotest.NewChunkReader(bytes.NewReader(data), 700, 7), Ctx: ctx.Context}
			got := c.f(ctx, r, nil)
			if got.err != context.Canceled || got.img != nil || got.panic != nil {
				t.Errorf("%s: done at check %d of %d: %v", c.name, k+1, checks, got)
			}
			if r.Late != 0 {
				t.Errorf("%s: done at check %d of %d: %d Reads after", c.name, k+1, checks, r.Late)
			}
			if k == 0 && r.Reads != 0 {
				t.Errorf("%s: done on entry, but r was read %d times", c.name, r.Reads)
			}
		}
		ctx := ctxiotest.NewCountdown(checks)
		got := c.f(ctx, ctxiotest.NewChunkReader(bytes.NewReader(data), 700, 7), nil)
		var msg string
		if c.packed == 0 {
			msg = diff(got, want)
		} else {
			msg = diffPacked(got, want, false)
		}
		if msg != "" {
			t.Errorf("%s: live ctx: %s", c.name, msg)
		}
	}

	// Option errors come first, even with ctx done.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := jpegdec.DecodeContext(ctx, failReader{t}, &jpegdec.Options{Upsampling: jpegdec.Fancy}); err == nil || err == context.Canceled {
		t.Errorf("done ctx and bad options: %v, want the options' error", err)
	}
	if _, err := jpegdec.DecodeContext(ctx, failReader{t}, nil); err != context.Canceled {
		t.Errorf("done ctx: %v, want context.Canceled", err)
	}
}

// TestNilContext checks that every *Context function and method panics
// on a nil ctx, before it reads or decodes anything, with a message that
// names the cause; the functions without a ctx take none.
func TestNilContext(t *testing.T) {
	data := readFile(t, "../testdata/video-001.q50.420.jpeg")
	d, _ := jpegdec.NewDecoderBytes(data, nil)
	var nilCtx context.Context
	for _, c := range []struct {
		name string
		f    func()
	}{
		{"DecodeContext", func() { jpegdec.DecodeContext(nilCtx, bytes.NewReader(data), nil) }},
		{"DecodeIntoContext", func() { jpegdec.DecodeIntoContext(nilCtx, bytes.NewReader(data), nil, nil) }},
		{"DecodeIntoNativeContext", func() { jpegdec.DecodeIntoNativeContext(nilCtx, bytes.NewReader(data), nil, nil) }},
		{"Decoder.DecodeContext", func() { d.DecodeContext(nilCtx) }},
		{"Decoder.DecodeIntoNativeContext", func() { d.DecodeIntoNativeContext(nilCtx, nil) }},
		{"Decoder.DecodeIntoContext", func() { d.DecodeIntoContext(nilCtx, nil) }},
		{"Decoder.DecodeIntoRGBAContext", func() { d.DecodeIntoRGBAContext(nilCtx, nil) }},
	} {
		func() {
			defer func() {
				if p := recover(); p != "jpegdec: nil Context" {
					t.Errorf("%s: panic %v, want %q", c.name, p, "jpegdec: nil Context")
				}
			}()
			c.f()
		}()
	}
	if _, err := jpegdec.Decode(bytes.NewReader(data), nil); err != nil {
		t.Errorf("Decode: %v", err)
	}
}
