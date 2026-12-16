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
	"context"
	"fmt"
	"image"
	"image/color"
	"testing"
)

// FuzzEncoder is the encoder part of the spec's FuzzEncoder
// (docs/extended-api.md §13) that phase 1 has: XEncode with any quality
// option and subsampling, with and without a context to poll, of every
// kind of image (well formed, or with odd strides and short buffers) up to
// 70x70 at any origin, against the reference encoder (C-E0), and XAppend
// against XEncode.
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
		if got.panic != nil {
			return
		}
		out, err := XAppend(ctx, []byte("prefix"), m, o)
		if !sameError(err, got.err) || string(out[:6]) != "prefix" || err == nil && string(out[6:]) != string(got.out) {
			t.Fatalf("%s: XAppend: %v, %d bytes; want %v, 6+%d", name, err, len(out), got.err, len(got.out))
		}
	})
}
