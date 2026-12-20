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

// The API of the progressive encodes: one Write once the file is built,
// none on error or cancellation, Append, MaxMemory and ErrMemoryLimit, and
// allocations. The bytes are checked in progressive_test.go.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

// writeEntries are the entries that write to an io.Writer, each with its
// context, which is never done unless the test gives one.
var writeEntries = []struct {
	name string
	run  func(ctx context.Context, w io.Writer, m image.Image, o *jpegenc.Options) error
}{
	{"Encode", func(_ context.Context, w io.Writer, m image.Image, o *jpegenc.Options) error {
		return jpegenc.Encode(w, m, o)
	}},
	{"EncodeContext", func(ctx context.Context, w io.Writer, m image.Image, o *jpegenc.Options) error {
		return jpegenc.EncodeContext(ctx, w, m, o)
	}},
	{"Encoder.Encode", func(_ context.Context, w io.Writer, m image.Image, o *jpegenc.Options) error {
		e, err := jpegenc.NewEncoder(m, o)
		if err != nil {
			return err
		}
		defer e.Release()
		return e.Encode(w)
	}},
	{"Encoder.EncodeContext", func(ctx context.Context, w io.Writer, m image.Image, o *jpegenc.Options) error {
		e, err := jpegenc.NewEncoder(m, o)
		if err != nil {
			return err
		}
		defer e.Release()
		return e.EncodeContext(ctx, w)
	}},
}

// shortWriter writes all but the last byte of each Write without an
// error, as no io.Writer should.
type shortWriter struct{ bytes.Buffer }

func (w *shortWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return w.Buffer.Write(p[:len(p)-1])
}

// errWriter writes n bytes of each Write, then fails with err.
type errWriter struct {
	n   int
	err error
	bytes.Buffer
}

func (w *errWriter) Write(p []byte) (int, error) {
	k, _ := w.Buffer.Write(p[:min(len(p), w.n)])
	return k, w.err
}

// TestProgressiveWrites checks the Writes of a progressive encode through
// every entry point: exactly one, of the whole file (Append's), for every
// layout and for an empty image; a Write that falls short without an
// error gives io.ErrShortWrite, and one that fails gives its error; a
// *bufio.Writer is flushed.
func TestProgressiveWrites(t *testing.T) {
	ims := []image.Image{
		makerNamed("RGBA").make(image.Rect(0, 0, 70, 45), noise(21, false)),
		makerNamed("Gray").make(image.Rect(-3, 2, 30, 40), noise(22, false)),
		makerNamed("YCbCr422").make(image.Rect(0, 0, 33, 17), noise(23, false)),
		image.NewRGBA(image.Rect(4, 4, 4, 9)),
	}
	for i, m := range ims {
		for _, sub := range subsamplings {
			o := &jpegenc.Options{Quality: 70, Subsampling: sub, Progressive: true}
			e, err := jpegenc.NewEncoder(m, o)
			if err != nil {
				t.Fatal(err)
			}
			want, err := e.Append(nil)
			e.Release()
			if err != nil {
				t.Fatal(err)
			}
			if m.Bounds().Empty() {
				if seq := entries[0].run(m, &jpegenc.Options{Quality: 70, Subsampling: sub}); !bytes.Equal(want, seq.out) {
					t.Errorf("%d/%s: an empty image is not written as without Progressive", i, subName(sub))
				}
			}
			name := fmt.Sprintf("%d/%s", i, subName(sub))
			for _, en := range writeEntries {
				var w countWriter
				if err := en.run(pollCtx, &w, m, o); err != nil || w.calls != 1 || !bytes.Equal(w.Bytes(), want) {
					t.Errorf("%s %s: %v, %d Writes, %d bytes, want 1 of %d", name, en.name, err, w.calls, w.Len(), len(want))
				}
				var sw shortWriter
				if err := en.run(pollCtx, &sw, m, o); err != io.ErrShortWrite || !bytes.Equal(sw.Bytes(), want[:len(want)-1]) {
					t.Errorf("%s %s: short Write: %v, %d bytes", name, en.name, err, sw.Len())
				}
				boom := errors.New("boom")
				ew := &errWriter{n: 10, err: boom}
				if err := en.run(pollCtx, ew, m, o); err != boom || !bytes.Equal(ew.Bytes(), want[:10]) {
					t.Errorf("%s %s: failing Write: %v, %d bytes", name, en.name, err, ew.Len())
				}
				var cw countWriter
				bw := bufio.NewWriterSize(&cw, 16)
				if err := en.run(pollCtx, bw, m, o); err != nil || bw.Buffered() != 0 || !bytes.Equal(cw.Bytes(), want) {
					t.Errorf("%s %s: *bufio.Writer: %v, %d bytes buffered, %d written, want %d", name, en.name, err, bw.Buffered(), cw.Len(), len(want))
				}
			}
		}
	}
}

// TestEncodeContextNoWrite cancels progressive encodes at each of their
// context checks in turn, through every entry point that takes a context:
// the encode returns ctx.Err() unwrapped and has written nothing (Append
// returns dst); once all checks have passed, the whole file in one Write.
// The checks are at least one per scan, and with a done context nothing
// is written either.
func TestEncodeContextNoWrite(t *testing.T) {
	ims := map[string]image.Image{
		"rgba":     makerNamed("RGBA").make(image.Rect(0, 0, 100, 75), noise(3, false)),
		"gray":     makerNamed("Gray").make(image.Rect(0, 0, 61, 50), noise(4, false)),
		"wrapped":  makerNamed("Wrapped").make(image.Rect(0, 0, 40, 33), noise(4, true)),
		"ycc422":   makerNamed("YCbCr422").make(image.Rect(0, 0, 70, 40), noise(4, false)),
		"tall":     makerNamed("RGBA").make(image.Rect(0, 0, 9, 1100), gradient),
		"empty":    image.NewRGBA(image.Rect(0, 0, 0, 0)),
		"near-max": makerNamed("RGBA").make(image.Rect(math.MaxInt-50, 0, math.MaxInt-10, 20), gradient),
	}
	subs := subsamplings
	if testing.Short() {
		subs = []jpegenc.Subsampling{jpegenc.SubsamplingAuto, jpegenc.Subsampling444, jpegenc.SubsamplingGray}
	}
	for name, m := range ims {
		for _, sub := range subs {
			o := &jpegenc.Options{Quality: 80, Subsampling: sub, Progressive: true}
			full := entries[0].run(m, o)
			if full.err != nil || full.panic != nil {
				t.Fatalf("%s/%s: %v %v", name, subName(sub), full.err, full.panic)
			}
			scans := int64(10)
			if sub == jpegenc.SubsamplingGray || name == "gray" && (sub == jpegenc.SubsamplingAuto || sub == jpegenc.SubsamplingSource) {
				scans = 6
			}
			e, err := jpegenc.NewEncoder(m, o)
			if err != nil {
				t.Fatal(err)
			}
			calls := []struct {
				name string
				run  func(ctx context.Context) (result, int)
			}{
				{"EncodeContext", func(ctx context.Context) (result, int) {
					var w countWriter
					err := jpegenc.EncodeContext(ctx, &w, m, o)
					return result{out: w.Bytes(), err: err}, w.calls
				}},
				{"Encoder.EncodeContext", func(ctx context.Context) (result, int) {
					var w countWriter
					err := e.EncodeContext(ctx, &w)
					return result{out: w.Bytes(), err: err}, w.calls
				}},
				{"Encoder.AppendContext", func(ctx context.Context) (result, int) {
					return runAppend(appendPrefix, func(dst []byte) ([]byte, error) { return e.AppendContext(ctx, dst) }), 1
				}},
			}
			for _, c := range calls {
				all := ctxiotest.NewCountdown(math.MaxInt64)
				if got, writes := c.run(all); diff(got, full) != "" || writes != 1 {
					t.Fatalf("%s/%s %s: with a context: %s, %d Writes", name, subName(sub), c.name, diff(got, full), writes)
				}
				checks := all.Checks()
				if !m.Bounds().Empty() && checks < scans+1 {
					t.Errorf("%s/%s %s: %d checks for %d scans", name, subName(sub), c.name, checks, scans)
				}
				for k := int64(0); k < checks; k++ {
					got, writes := c.run(ctxiotest.NewCountdown(k))
					if got.err != context.Canceled || len(got.out) > 0 || c.name != "Encoder.AppendContext" && writes != 0 {
						t.Fatalf("%s/%s %s: cancelled at check %d of %d: err %v, %d bytes, %d Writes", name, subName(sub), c.name, k, checks, got.err, len(got.out), writes)
					}
				}
			}
			e.Release()
		}
	}

	m := ims["rgba"]
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	for _, en := range writeEntries[1:] {
		if en.name == "Encoder.Encode" {
			continue
		}
		var w countWriter
		if err := en.run(ctx, &w, m, &jpegenc.Options{Progressive: true}); err != context.DeadlineExceeded || w.calls != 0 {
			t.Errorf("%s with a done context: %v, %d Writes", en.name, err, w.calls)
		}
	}
}

// storeSize is the size of the coefficient store of a progressive encode
// of m with sub, as Options.MaxMemory documents it: 136 bytes per block
// of every component, over whole MCUs.
func storeSize(m image.Image, sub jpegenc.Subsampling) int64 {
	l := refLayout(m, sub)
	w, h := int64(m.Bounds().Dx()), int64(m.Bounds().Dy())
	if w == 0 || h == 0 {
		return 0
	}
	mcuX, mcuY := (w+int64(8*l.H)-1)/int64(8*l.H), (h+int64(8*l.V)-1)/int64(8*l.V)
	blocks := int64(l.H * l.V)
	if l.N == 3 {
		blocks += 2
	}
	return mcuX * mcuY * blocks * 136
}

// panicImage has bounds but no pixels: reading one panics.
type panicImage struct{ r image.Rectangle }

func (m panicImage) ColorModel() color.Model { return color.RGBAModel }
func (m panicImage) Bounds() image.Rectangle { return m.r }
func (m panicImage) At(x, y int) color.Color { panic("panicImage: At") }

// TestMaxMemory checks Options.MaxMemory: a store of exactly MaxMemory
// bytes passes, with the bytes of the encode without a limit; one byte
// less fails every entry point with an error that wraps ErrMemoryLimit
// and gives the sizes, writing nothing (Append returns dst); encodes
// without Progressive, and progressive encodes of an empty image, ignore
// it; a negative MaxMemory is invalid. The limit is checked before the
// image is read or the store allocated, and the documented bytes per pixel
// are the store's.
func TestMaxMemory(t *testing.T) {
	ims := []image.Image{
		makerNamed("RGBA").make(image.Rect(0, 0, 37, 21), noise(31, false)),
		makerNamed("Gray").make(image.Rect(-1, -9, 16, 8), noise(32, false)),
		makerNamed("YCbCr440").make(image.Rect(3, 3, 20, 41), noise(33, false)),
		makerNamed("YCbCr420Sub").make(image.Rect(0, 0, 9, 9), noise(34, false)),
	}
	for i, m := range ims {
		for _, sub := range subsamplings {
			size := storeSize(m, sub)
			name := fmt.Sprintf("%d %v/%s", i, m.Bounds(), subName(sub))
			want := entries[0].run(m, &jpegenc.Options{Subsampling: sub, Progressive: true})
			if want.err != nil || want.panic != nil {
				t.Fatalf("%s: %v %v", name, want.err, want.panic)
			}
			for _, en := range entries {
				if d := diff(en.run(m, &jpegenc.Options{Subsampling: sub, Progressive: true, MaxMemory: size}), want); d != "" {
					t.Errorf("%s %s: MaxMemory %d, the store's size: %s", name, en.name, size, d)
				}
				for _, limit := range []int64{size - 1, 1} {
					o := &jpegenc.Options{Subsampling: sub, Progressive: true, MaxMemory: limit}
					got := en.run(m, o)
					msg := fmt.Sprintf("jpegenc: coefficient store exceeds MaxMemory (%d > %d)", size, limit)
					if !errors.Is(got.err, jpegenc.ErrMemoryLimit) || got.err.Error() != msg || got.panic != nil || len(got.out) > 0 {
						t.Errorf("%s %s: MaxMemory %d: %v, panic %v, %d bytes; want %q", name, en.name, limit, got.err, got.panic, len(got.out), msg)
					}
				}
				seq := en.run(m, &jpegenc.Options{Subsampling: sub})
				if d := diff(en.run(m, &jpegenc.Options{Subsampling: sub, MaxMemory: 1}), seq); d != "" {
					t.Errorf("%s %s: MaxMemory without Progressive: %s", name, en.name, d)
				}
			}
		}
	}
	empty := image.NewGray(image.Rect(5, 5, 5, 50))
	if d := diff(entries[0].run(empty, &jpegenc.Options{Progressive: true, MaxMemory: 1}), entries[0].run(empty, nil)); d != "" {
		t.Errorf("an empty image with MaxMemory 1: %s", d)
	}
	if jpegenc.ErrMemoryLimit.Error() != "jpegenc: coefficient store exceeds MaxMemory" || errors.Is(jpegenc.ErrMemoryLimit, jpegenc.ErrOptions) {
		t.Errorf("ErrMemoryLimit: %q", jpegenc.ErrMemoryLimit)
	}

	// The bytes per pixel of the documentation, on an image whose size is
	// a multiple of every MCU's.
	sq := image.NewRGBA(image.Rect(0, 0, 1024, 1024))
	for sub, bpp := range map[jpegenc.Subsampling]float64{
		jpegenc.SubsamplingGray: 2.125, jpegenc.Subsampling420: 3.1875, jpegenc.Subsampling422: 4.25,
		jpegenc.Subsampling440: 4.25, jpegenc.Subsampling444: 6.375,
	} {
		size := storeSize(sq, sub)
		if float64(size) != bpp*1024*1024 {
			t.Errorf("%s: %d bytes for 1024x1024, want %v per pixel", subName(sub), size, bpp)
		}
		o := &jpegenc.Options{Subsampling: sub, Progressive: true, MaxMemory: size - 1}
		if err := jpegenc.Encode(io.Discard, sq, o); !errors.Is(err, jpegenc.ErrMemoryLimit) || err.Error() != fmt.Sprintf("jpegenc: coefficient store exceeds MaxMemory (%d > %d)", size, size-1) {
			t.Errorf("%s: %v", subName(sub), err)
		}
	}

	// A store of 21.8 GB for an image of 60000x60000 pixels that are never
	// read: the error, without a panic, a Write or more than a few small
	// allocations.
	huge := panicImage{image.Rect(0, 0, 60000, 60000)}
	e, err := jpegenc.NewEncoder(huge, &jpegenc.Options{Subsampling: jpegenc.Subsampling444, Progressive: true, MaxMemory: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Release()
	var w countWriter
	if err := e.Encode(&w); !errors.Is(err, jpegenc.ErrMemoryLimit) || w.calls != 0 {
		t.Errorf("60000x60000: %v, %d Writes", err, w.calls)
	}
	dst := []byte("abc")
	if out, err := e.Append(dst); !errors.Is(err, jpegenc.ErrMemoryLimit) || len(out) != 3 || &out[0] != &dst[0] {
		t.Errorf("60000x60000: Append: %v, %q", err, out)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range 10 {
		e.Encode(io.Discard)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 10*1024 {
		t.Errorf("60000x60000: %d bytes allocated by 10 encodes that fail MaxMemory", n)
	}
	// On 32-bit platforms the store is larger than the largest int: with
	// no limit, or one at its size or above, the encode fails with
	// jpeg.Encode's error before the image is read (MaxMemory's error
	// comes first, above). NewEncoder accepts the image.
	if strconv.IntSize == 32 {
		size := storeSize(huge, jpegenc.Subsampling444)
		for _, limit := range []int64{0, size, math.MaxInt64} {
			o := &jpegenc.Options{Subsampling: jpegenc.Subsampling444, Progressive: true, MaxMemory: limit}
			if _, err := jpegenc.NewEncoder(huge, o); err != nil {
				t.Errorf("60000x60000 on 32 bits, MaxMemory %d: NewEncoder: %v", limit, err)
			}
			w.calls = 0
			if err := jpegenc.Encode(&w, huge, o); err == nil || err.Error() != "jpeg: image is too large to encode" || w.calls != 0 {
				t.Errorf("60000x60000 on 32 bits, MaxMemory %d: %v, %d Writes", limit, err, w.calls)
			}
		}
	}

	for _, n := range []int64{-1, math.MinInt64} {
		o := &jpegenc.Options{Progressive: true, MaxMemory: n}
		msg := fmt.Sprintf("jpegenc: invalid options: MaxMemory %d is negative", n)
		if _, err := jpegenc.NewEncoder(ims[0], o); !errors.Is(err, jpegenc.ErrOptions) || err.Error() != msg {
			t.Errorf("MaxMemory %d: NewEncoder: %v", n, err)
		}
		if err := jpegenc.Encode(io.Discard, ims[0], &jpegenc.Options{MaxMemory: n}); !errors.Is(err, jpegenc.ErrOptions) {
			t.Errorf("MaxMemory %d without Progressive: Encode: %v", n, err)
		}
	}
}

// countImage is an image of one colour that only has At, which counts its
// calls and panics after limit of them.
type countImage struct {
	r        image.Rectangle
	n, limit int
}

func (m *countImage) ColorModel() color.Model { return color.RGBAModel }
func (m *countImage) Bounds() image.Rectangle { return m.r }
func (m *countImage) At(x, y int) color.Color {
	if m.n++; m.n > m.limit {
		panic("countImage: too many reads")
	}
	return color.RGBA{90, 160, 30, 255}
}

// TestProgressiveIntLimits checks the encodes with Progressive whose
// encode without Progressive runs image/jpeg's loops past the largest int,
// which do not end in practice (here they end with the image's panic):
// they fail with jpeg.Encode's error "image is too large to encode",
// without a Write and with Append returning dst; before reading a pixel
// where the width or height overflows an int. The other layouts give
// that error with or without Progressive where the width or height
// overflows.
// internal/jpeg's TestStoreOverflow covers every layout and image type
// against the encode without Progressive.
func TestProgressiveIntLimits(t *testing.T) {
	const tooLarge = "jpeg: image is too large to encode"
	for _, c := range []struct {
		name  string
		r     image.Rectangle
		subs  []jpegenc.Subsampling
		reads bool
	}{
		// image/jpeg's x += 16 and y += 16 pass the largest int; it runs
		// these loops for jpeg.Encode's 4:2:0 only.
		{"x near the largest int", image.Rect(math.MaxInt-3, 0, math.MaxInt, 2), []jpegenc.Subsampling{jpegenc.SubsamplingAuto, jpegenc.Subsampling420, jpegenc.SubsamplingSource}, true},
		{"y near the largest int", image.Rect(0, math.MaxInt-10, 8, math.MaxInt), []jpegenc.Subsampling{jpegenc.SubsamplingAuto, jpegenc.Subsampling420}, true},
		// Dx and Dy overflow: never read, in every layout.
		{"Dx overflows", image.Rect(math.MinInt, 0, 100, 1), subsamplings, false},
		{"Dx and Dy overflow", image.Rect(math.MinInt, math.MinInt, math.MaxInt, math.MaxInt), subsamplings, false},
	} {
		for _, sub := range c.subs {
			o := &jpegenc.Options{Subsampling: sub, Progressive: true}
			m := &countImage{r: c.r, limit: 1 << 16}
			var w countWriter
			err := jpegenc.Encode(&w, m, o)
			if err == nil || err.Error() != tooLarge || w.calls != 0 || (m.n > 0) != c.reads {
				t.Errorf("%s %s: %v, %d Writes, %d reads; want %s", c.name, subName(sub), err, w.calls, m.n, tooLarge)
			}
			e, err := jpegenc.NewEncoder(m, o)
			if err != nil {
				t.Fatalf("%s %s: NewEncoder: %v", c.name, subName(sub), err)
			}
			dst := []byte("abc")
			if out, err := e.Append(dst); err == nil || err.Error() != tooLarge || len(out) != 3 || &out[0] != &dst[0] {
				t.Errorf("%s %s: Append: %v, %q", c.name, subName(sub), err, out)
			}
			// Without Progressive jpeg.Encode's 4:2:0 reads on, until the
			// image panics; the other layouts, which do not run
			// image/jpeg's loops, fail as Progressive does.
			seq := entries[0].run(&countImage{r: c.r, limit: 1 << 16}, &jpegenc.Options{Subsampling: sub})
			switch sub {
			case jpegenc.SubsamplingAuto, jpegenc.Subsampling420, jpegenc.SubsamplingSource:
				if seq.panic != "countImage: too many reads" {
					t.Errorf("%s %s without Progressive: %v, panic %v; want the image's panic", c.name, subName(sub), seq.err, seq.panic)
				}
			default:
				if seq.err == nil || seq.err.Error() != tooLarge || seq.panic != nil {
					t.Errorf("%s %s without Progressive: %v, panic %v; want %s", c.name, subName(sub), seq.err, seq.panic, tooLarge)
				}
			}
		}
	}
}

// TestProgressiveAppend checks that Append with Progressive appends
// Encode's file: to nil, in place when dst has room for the file, to a new
// array when dst is one byte short (dst unchanged), and returns dst on
// error, its spare capacity unwritten.
func TestProgressiveAppend(t *testing.T) {
	m := makerNamed("RGBA").make(image.Rect(0, 0, 50, 37), noise(6, false))
	for _, sub := range subsamplings {
		o := &jpegenc.Options{Quality: 60, Subsampling: sub, Progressive: true}
		full := entries[0].run(m, o).out
		e, err := jpegenc.NewEncoder(m, o)
		if err != nil {
			t.Fatal(err)
		}
		for _, ctx := range []context.Context{context.Background(), pollCtx} {
			out, err := e.AppendContext(ctx, nil)
			if err != nil || !bytes.Equal(out, full) {
				t.Fatalf("%s: Append(nil): %v, %d bytes, want %d", subName(sub), err, len(out), len(full))
			}
			dst := make([]byte, 5, 5+len(full))
			copy(dst, "head:")
			out, err = e.AppendContext(ctx, dst)
			if err != nil || string(out[:5]) != "head:" || !bytes.Equal(out[5:], full) || &out[0] != &dst[0] {
				t.Fatalf("%s: Append(dst with room): %v, %d bytes, in place %v", subName(sub), err, len(out), &out[0] == &dst[0])
			}
			dst = make([]byte, 5, 5+len(full)-1)
			copy(dst, "head:")
			out, err = e.AppendContext(ctx, dst)
			if err != nil || string(out[:5]) != "head:" || !bytes.Equal(out[5:], full) || &out[0] == &dst[0] || string(dst) != "head:" {
				t.Fatalf("%s: Append(short dst): %v, %d bytes, in place %v", subName(sub), err, len(out), &out[0] == &dst[0])
			}
		}
		for k := range int64(3) {
			dst := make([]byte, 3, 3+len(full))
			copy(dst, "abc")
			out, err := e.AppendContext(ctxiotest.NewCountdown(k), dst)
			if err != context.Canceled || len(out) != 3 || cap(out) != cap(dst) || &out[0] != &dst[0] || bytes.ContainsFunc(dst[3:cap(dst)], func(r rune) bool { return r != 0 }) {
				t.Errorf("%s: cancelled at check %d: %q (cap %d), %v", subName(sub), k, out, cap(out), err)
			}
		}
		e.Release()
	}
}

// TestProgressiveAllocs checks the bound measured for warm progressive
// encodes: no allocation, through every entry point and in every layout,
// with contexts that are never checked and with one that is, to writers
// with and without a buffer, and Append into a buffer with room. The
// store, the file buffer and the coders' state come from pools.
func TestProgressiveAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool drops items under the race detector")
	}
	ims := []image.Image{
		makerNamed("RGBA").make(image.Rect(0, 0, 200, 100), noise(1, false)),
		makerNamed("Gray").make(image.Rect(0, 0, 200, 100), noise(1, false)),
		makerNamed("YCbCr422").make(image.Rect(0, 0, 200, 100), noise(1, false)),
		makerNamed("CMYK").make(image.Rect(0, 0, 200, 100), noise(1, false)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dst := make([]byte, 0, 1<<20)
	bw := bufio.NewWriter(io.Discard)
	for i, m := range ims {
		for _, sub := range subsamplings {
			o := &jpegenc.Options{Subsampling: sub, Progressive: true}
			e, err := jpegenc.NewEncoder(m, o)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range []context.Context{context.Background(), ctx} {
				for _, w := range []io.Writer{io.Discard, bw} {
					if n := testing.AllocsPerRun(10, func() {
						if err := jpegenc.EncodeContext(c, w, m, o); err != nil {
							t.Fatal(err)
						}
					}); n > 0 {
						t.Errorf("%d/%s/%T: %v allocations per EncodeContext", i, subName(sub), w, n)
					}
					if n := testing.AllocsPerRun(10, func() {
						if err := e.EncodeContext(c, w); err != nil {
							t.Fatal(err)
						}
					}); n > 0 {
						t.Errorf("%d/%s/%T: %v allocations per Encoder.EncodeContext", i, subName(sub), w, n)
					}
				}
				if n := testing.AllocsPerRun(10, func() {
					if _, err := e.AppendContext(c, dst); err != nil {
						t.Fatal(err)
					}
				}); n > 0 {
					t.Errorf("%d/%s: %v allocations per AppendContext", i, subName(sub), n)
				}
			}
			e.Release()
		}
	}
}
