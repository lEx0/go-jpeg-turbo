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
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	std "image/jpeg"
	"io"
	"math/rand"
	"testing"
)

// FuzzEncoder is the encoder part of the spec's FuzzEncoder
// (docs/extended-api.md §13) that this version has: XEncode with any
// quality option and subsampling, with and without a context to poll, of
// every kind of image (well formed, or with odd strides and short buffers)
// up to 70x70 at any origin, against the reference encoder (C-E0), and
// XAppend against XEncode; then the progressive encode of the same image
// and options (xFuzzProgressive): its coefficient store (C-E1, with
// garbage in the store's buffers when pix[0] is odd), and the file.
func FuzzEncoder(f *testing.F) {
	f.Add(uint8(0), int8(0), int8(0), uint8(17), uint8(9), 75, uint8(2), false, []byte("seed"))
	f.Add(uint8(12), int8(-3), int8(5), uint8(33), uint8(16), 100, uint8(4), true, []byte{0xff, 0, 0x80})
	f.Add(uint8(0x85), int8(1), int8(-1), uint8(9), uint8(23), 1, uint8(0x31), false, []byte{1, 2, 3})
	f.Add(uint8(5), int8(7), int8(7), uint8(1), uint8(70), 0, uint8(6), true, []byte{9})
	// A sub-image maker, which fills pixels left of and above r.
	f.Add(uint8(39), int8(1), int8(-1), uint8(9), uint8(23), 1, uint8(0x31), false, []byte("00"))
	f.Fuzz(func(t *testing.T, kind uint8, x0, y0 int8, w, h uint8, q int, sub uint8, poll bool, pix []byte) {
		if len(pix) == 0 {
			pix = []byte{0}
		}
		r := image.Rect(int(x0), int(y0), int(x0)+int(w%71), int(y0)+int(h%71))
		var m image.Image
		if kind&0x80 != 0 {
			func() {
				defer func() { recover() }() // NewYCbCr may panic on some rectangles
				m = encLayoutImage(kind&0x7f, r, int(sub>>3)%9, int(sub>>6), pix)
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
			m = xMakers[int(kind)%len(xMakers)].make(r, fill)
		}
		s := XSubsampling(sub % 7)
		o := &XEncOptions{Quality: q, Subsampling: s}
		var ctx context.Context = context.Background()
		if poll {
			ctx = xPoll
		}
		rq := q
		if rq == 0 {
			rq = DefaultQuality
		}
		rq = max(1, min(100, rq))
		name := fmt.Sprintf("%T %v %v q%d poll=%v", m, r, s, q, poll)
		want := xRefRun(m, rq, xRefLayoutOf(m, s))
		got := xEnc(ctx, m, o)
		if d := xDiff(got, want); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		if got.panic == nil {
			out, err := XAppend(ctx, []byte("prefix"), m, o)
			if !sameError(err, got.err) || string(out[:6]) != "prefix" || err == nil && string(out[6:]) != string(got.out) {
				t.Fatalf("%s: XAppend: %v, %d bytes; want %v, 6+%d", name, err, len(out), got.err, len(got.out))
			}
		}
		var rng *rand.Rand
		if pix[0]&1 != 0 {
			rng = rand.New(rand.NewSource(int64(len(pix))))
		}
		xStoreCheck(t, m, o, ctx, rng)
		xFuzzProgressive(t, name, ctx, m, o, got, pix)
	})
}

// xFuzzStoreSize is the size of the coefficient store of m with
// subsampling s, from the reference layout: 136 bytes per block of each
// component over whole MCUs.
func xFuzzStoreSize(m image.Image, s XSubsampling) int64 {
	l := xRefLayoutOf(m, s)
	w, h := int64(m.Bounds().Dx()), int64(m.Bounds().Dy())
	if w <= 0 || h <= 0 {
		return 0
	}
	mcuX, mcuY := (w+int64(8*l.H)-1)/int64(8*l.H), (h+int64(8*l.V)-1)/int64(8*l.V)
	blocks := int64(l.H * l.V)
	if l.N == 3 {
		blocks += 2
	}
	return mcuX * mcuY * blocks * xStoreBlockBytes
}

// xFuzzProgressive is FuzzEncoder's check of XAppendProgressive (and, when
// pix[0]&2 is set, XEncodeProgressive) of m with the options o and a
// MaxMemory that len(pix)%4 selects: none, the store's size, a byte less,
// or 1. Given seq, the outcome of the sequential encode: a store larger
// than MaxMemory fails with an *XEncMemoryError and its sizes, before the
// image is read; otherwise the progressive encode panics where seq
// panics, fails with seq's error, or gives seq's bytes for an empty image
// and else a file with seq's segments before SOF2 that image/jpeg and
// Decode decode to seq's samples inside the bounds and whose scans carry
// the coefficients of the store (C-E3). On error XAppendProgressive
// returns dst and XEncodeProgressive writes nothing; on success the latter
// writes the same file with one Write.
func xFuzzProgressive(t *testing.T, name string, ctx context.Context, m image.Image, o *XEncOptions, seq encodeResult, pix []byte) {
	size := xFuzzStoreSize(m, o.Subsampling)
	var maxMemory int64
	switch len(pix) % 4 {
	case 1:
		maxMemory = size
	case 2:
		maxMemory = size - 1
	case 3:
		maxMemory = 1
	}
	if maxMemory < 0 {
		maxMemory = 0
	}
	name = fmt.Sprintf("%s progressive MaxMemory %d", name, maxMemory)
	p := &XProgOptions{MaxMemory: maxMemory}
	var (
		out []byte
		err error
		pv  any
	)
	dst := []byte("prefix")
	func() {
		defer func() { pv = recover() }()
		out, err = XAppendProgressive(ctx, dst, m, o, p)
	}()
	var w xFuzzWriter
	var errW error
	var pW any
	if pix[0]&2 != 0 {
		func() {
			defer func() { pW = recover() }()
			_, errW = XEncodeProgressive(ctx, &w, nil, m, o, p)
		}()
	}
	switch {
	case maxMemory > 0 && size > maxMemory:
		var me *XEncMemoryError
		if pv != nil || !errors.As(err, &me) || me.Size != size || me.Max != maxMemory {
			t.Fatalf("%s: %v, panic %v; want a store of %d bytes over the limit", name, err, pv, size)
		}
	case seq.panic != nil:
		if pv == nil {
			t.Fatalf("%s: %v, %d bytes; want a panic as the sequential encode's: %v", name, err, len(out), seq.panic)
		}
		if pix[0]&2 != 0 && pW == nil {
			t.Fatalf("%s: XEncodeProgressive: %v; want a panic", name, errW)
		}
		return
	case seq.err != nil:
		if pv != nil || !sameError(err, seq.err) {
			t.Fatalf("%s: %v, panic %v; want %v", name, err, pv, seq.err)
		}
	case err != nil || pv != nil:
		t.Fatalf("%s: %v, panic %v", name, err, pv)
	}
	if err != nil {
		if len(out) != len(dst) || cap(out) != cap(dst) || &out[0] != &dst[0] {
			t.Fatalf("%s: error %v with a slice that is not dst", name, err)
		}
		if pix[0]&2 != 0 && (!sameError(errW, err) || pW != nil || w.calls != 0) {
			t.Fatalf("%s: XEncodeProgressive: %v, panic %v, %d Writes; want %v and none", name, errW, pW, w.calls, err)
		}
		return
	}
	if string(out[:6]) != "prefix" {
		t.Fatalf("%s: the prefix changed", name)
	}
	prog := out[6:]
	if pix[0]&2 != 0 && (errW != nil || pW != nil || w.calls != 1 || !bytes.Equal(w.Bytes(), prog)) {
		t.Fatalf("%s: XEncodeProgressive: %v, panic %v, %d Writes, %d bytes; want 1 of %d", name, errW, pW, w.calls, w.Len(), len(prog))
	}
	if m.Bounds().Empty() {
		if !bytes.Equal(prog, seq.out) {
			t.Fatalf("%s: an empty image, not the sequential file", name)
		}
		return
	}
	if xProgPrefix(t, name, seq.out, prog) == nil {
		t.FailNow()
	}
	for _, dec := range []struct {
		name   string
		decode func(io.Reader) (image.Image, error)
	}{{"image/jpeg", std.Decode}, {"Decode", Decode}} {
		ms, err := dec.decode(bytes.NewReader(seq.out))
		if err != nil {
			t.Fatalf("%s: %s: the sequential file: %v", name, dec.name, err)
		}
		mp, err := dec.decode(bytes.NewReader(prog))
		if err != nil {
			t.Fatalf("%s: %s: %v", name, dec.name, err)
		}
		if err := xSamplesEqual(mp, ms); err != nil {
			t.Fatalf("%s: %s: %v", name, dec.name, err)
		}
	}
	st, err, pv := xStoreRun(ctx, m, o, 0, nil)
	defer xStoreClose(st, nil)
	if err != nil || pv != nil {
		t.Fatalf("%s: store: %v %v", name, err, pv)
	}
	if err := xProgCheckCoefs(prog, st); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// xFuzzWriter counts its Writes.
type xFuzzWriter struct {
	calls int
	bytes.Buffer
}

func (w *xFuzzWriter) Write(p []byte) (int, error) {
	w.calls++
	return w.Buffer.Write(p)
}
