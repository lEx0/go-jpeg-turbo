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
	"io"
	"math"
	mathbits "math/bits"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/cpuinfo"
	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
	"github.com/lEx0/go-jpeg-turbo/internal/dct"
)

// xStoreTestAlloc is an XStoreAlloc that counts its calls and, with a
// random source, fills the buffers it returns with garbage, so that a block
// that a fill does not write shows in the replay (TestStoreReplay).
type xStoreTestAlloc struct {
	rng        *rand.Rand
	gets, puts int
	blocks     int // asked for by the last GetStore
}

func (a *xStoreTestAlloc) GetStore(n int) ([][blockSize]int16, []uint64) {
	a.gets++
	a.blocks = n
	coefs, nzs := make([][blockSize]int16, n), make([]uint64, n)
	if a.rng != nil {
		for i := range coefs {
			for j := range coefs[i] {
				coefs[i][j] = int16(a.rng.Uint32())
			}
			nzs[i] = a.rng.Uint64()
		}
	}
	return coefs, nzs
}

func (a *xStoreTestAlloc) PutStore([][blockSize]int16, []uint64) { a.puts++ }

// xStoreRun opens a store for m with the options o and fills it, as a
// progressive encode would: with xEncPrepare's quality, layout and
// context to poll. It returns the store (open unless the error is from
// xStoreOpen, and to be closed by the caller), the error and the value of
// a panic of the fill.
func xStoreRun(ctx context.Context, m image.Image, o *XEncOptions, maxMemory int64, alloc XStoreAlloc) (st *xEncStore, err error, p any) {
	st = new(xEncStore)
	q, l, core, poll, err := xEncPrepare(ctx, m, o)
	if err != nil {
		return st, err, nil
	}
	if err := xStoreOpen(st, m.Bounds(), l, maxMemory, alloc); err != nil {
		return st, err, nil
	}
	x := xGetEncoder()
	defer func() {
		if p = recover(); p == nil {
			xPutEncoder(x)
		}
	}()
	return st, xStoreFill(&x.e, st, poll, m, q, l, core), nil
}

// seqFromStore is C-E1's replay: it codes the blocks of st in the order of
// a sequential interleaved scan (MCU by MCU, in each MCU the blocks of each
// component row by row) with the drop-in encCode and the tables of Annex
// K.3, as the sequential encode codes the blocks it quantizes, and returns
// the entropy-coded data with encFinish's padding.
func seqFromStore(st *xEncStore) []byte {
	var buf bytes.Buffer
	e := new(encoder)
	e.encStart(&buf)
	for my := 0; my < st.mcuY; my++ {
		for mx := 0; mx < st.mcuX; mx++ {
			e.nb = 0
			for ci := range st.comp[:st.nComp] {
				c := &st.comp[ci]
				for j := 0; j < c.v; j++ {
					for i := 0; i < c.h; i++ {
						k := (my*c.v+j)*c.bw + mx*c.h + i
						e.coefs[e.nb], e.nzs[e.nb], e.comps[e.nb] = c.coefs[k], c.nzs[k], uint8(ci)
						e.nb++
					}
				}
			}
			if cap(e.out)-len(e.out) < encOutReserve {
				e.drain(false)
			}
			e.encCode()
		}
	}
	e.encFinish()
	e.flush()
	if e.err != nil {
		panic(e.err)
	}
	return buf.Bytes()
}

// xEntropyData returns the entropy-coded data of a file of the sequential
// encoder: the bytes between the end of its SOS segment and its EOI
// marker, or nil if the file does not have that form.
func xEntropyData(b []byte) []byte {
	if len(b) < 4 || b[0] != 0xff || b[1] != 0xd8 || b[len(b)-2] != 0xff || b[len(b)-1] != 0xd9 {
		return nil
	}
	for i := 2; i+4 <= len(b); {
		if b[i] != 0xff {
			return nil
		}
		marker, n := b[i+1], int(b[i+2])<<8|int(b[i+3])
		i += 2 + n
		if marker == 0xda {
			if i > len(b)-2 {
				return nil
			}
			return b[i : len(b)-2]
		}
	}
	return nil
}

// xStoreCheckNZ checks that every bitmap of st, padding blocks included,
// is the bitmap of the stored coefficients of its block.
func xStoreCheckNZ(st *xEncStore) error {
	for ci := range st.comp[:st.nComp] {
		c := &st.comp[ci]
		if len(c.coefs) != c.bw*c.bh || len(c.nzs) != c.bw*c.bh {
			return fmt.Errorf("component %d: %d blocks and %d bitmaps, want %d", ci, len(c.coefs), len(c.nzs), c.bw*c.bh)
		}
		for k := range c.coefs {
			if got, want := c.nzs[k], encNZ(&c.coefs[k]); got != want {
				return fmt.Errorf("component %d, block (%d, %d): bitmap %#x, want %#x", ci, k%c.bw, k/c.bw, got, want)
			}
		}
	}
	return nil
}

// xStoreCheck fills a store for m with the options o and compares it with
// the sequential encode with the same options (through ctx, which chooses
// jpeg.Encode or the generated pipeline for jpeg.Encode's layouts): the
// same panic value, or the same error, or the entropy-coded data of
// seqFromStore equal to the sequential file's, and every bitmap equal to
// the bitmap of its block. With rng, the store's buffers start with
// garbage. It reports whether the encode panicked.
func xStoreCheck(t *testing.T, m image.Image, o *XEncOptions, ctx context.Context, rng *rand.Rand) (panicked bool) {
	t.Helper()
	want := xEnc(ctx, m, o)
	alloc := &xStoreTestAlloc{rng: rng}
	st, err, p := xStoreRun(ctx, m, o, 0, alloc)
	defer xStoreClose(st, alloc)
	if (p == nil) != (want.panic == nil) || p != nil && fmt.Sprint(p) != fmt.Sprint(want.panic) {
		t.Fatalf("%v %v q%d: panic %v, want %v", m.Bounds(), o.Subsampling, o.Quality, p, want.panic)
	}
	if p != nil {
		return true
	}
	if !sameError(err, want.err) {
		t.Fatalf("%v %v q%d: error %v, want %v", m.Bounds(), o.Subsampling, o.Quality, err, want.err)
	}
	if err != nil {
		return false
	}
	ent := xEntropyData(want.out)
	if ent == nil {
		t.Fatalf("%v %v q%d: the sequential file has no scan", m.Bounds(), o.Subsampling, o.Quality)
	}
	if got := seqFromStore(st); !bytes.Equal(got, ent) {
		i := 0
		for i < len(got) && i < len(ent) && got[i] == ent[i] {
			i++
		}
		t.Fatalf("%v %v q%d: the replay of the store differs from the sequential scan at byte %d (len %d, want %d)", m.Bounds(), o.Subsampling, o.Quality, i, len(got), len(ent))
	}
	if err := xStoreCheckNZ(st); err != nil {
		t.Fatalf("%v %v q%d: %v", m.Bounds(), o.Subsampling, o.Quality, err)
	}
	if b := m.Bounds(); !b.Empty() && alloc.gets != 1 {
		t.Fatalf("%v: %d GetStore calls", b, alloc.gets)
	}
	return false
}

// TestStoreReplay is C-E1: the store that a fill leaves, replayed through
// the sequential coder (seqFromStore), gives the entropy-coded data of the
// sequential encode with the same options, and every stored bitmap is
// that of its block. Every kind of image (sub-images included), sizes 1
// to 70 in both dimensions, odd and negative origins, every subsampling
// and every quality of xQualities (with -short, a sample of the sizes and
// one quality per case, in turn), at every kernel level of the machine
// (and of the purego build, with -tags purego). Panics must be the
// sequential encode's, with the same value.
func TestStoreReplay(t *testing.T) {
	short := testing.Short()
	pairs := xSizePairs(short)
	nq := len(xQualities)
	if short {
		nq = 1
	}
	lsKeepLevels(t)
	for _, lv := range cpuinfo.Levels() {
		t.Run(lv.String(), func(t *testing.T) {
			lsSet(t, lv, lv)
			for mi, mk := range xMakers {
				t.Run(mk.name, func(t *testing.T) {
					t.Parallel()
					rng := rand.New(rand.NewSource(int64(mi)))
					cases, panics := 0, 0
					for i, sz := range pairs {
						o := xOrigins[(i+mi)%len(xOrigins)]
						m := mk.make(image.Rectangle{o, o.Add(sz)}, encNoise(int64(i*5+mi), i%3 == 0))
						for si, sub := range xSubsamplings {
							for k := 0; k < nq; k++ {
								q := xQualities[(i+si+k+mi)%len(xQualities)]
								var ctx context.Context = context.Background()
								if (i+si+k)%2 == 1 {
									ctx = xPoll
								}
								var r *rand.Rand
								if (i+k)%2 == 0 {
									r = rng
								}
								if xStoreCheck(t, m, &XEncOptions{Quality: q, Subsampling: sub}, ctx, r) {
									panics++
								}
								cases++
							}
						}
					}
					if panics == cases && mk.name != "PalettedShort" {
						t.Errorf("all %d cases panic", cases)
					}
				})
			}
		})
	}
}

// FuzzStoreReplay is C-E1 under the fuzzer: the store of any kind of
// image (well formed, or with odd strides and short buffers) up to 70x70
// at any origin, with any quality option and subsampling, with and
// without a context to poll and with a store that starts with garbage,
// replayed against the sequential encode (xStoreCheck). Its inputs are
// FuzzEncoder's.
func FuzzStoreReplay(f *testing.F) {
	f.Add(uint8(0), int8(0), int8(0), uint8(17), uint8(9), 75, uint8(2), false, []byte("seed"))
	f.Add(uint8(12), int8(-3), int8(5), uint8(33), uint8(16), 100, uint8(4), true, []byte{0xff, 0, 0x80})
	f.Add(uint8(0x85), int8(1), int8(-1), uint8(9), uint8(23), 1, uint8(0x31), false, []byte{1, 2, 3})
	f.Add(uint8(5), int8(7), int8(7), uint8(1), uint8(70), 0, uint8(6), true, []byte{9})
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
		var ctx context.Context = context.Background()
		if poll {
			ctx = xPoll
		}
		xStoreCheck(t, m, &XEncOptions{Quality: q, Subsampling: XSubsampling(sub % 7)}, ctx, rand.New(rand.NewSource(int64(len(pix)))))
	})
}

// TestStoreReplayEdges replays the stores of the images at the edges of
// the pipelines: empty ones (a store without blocks), the rectangles near
// the int limits where jpeg.Encode runs image/jpeg's coordinate loops and
// they end (with the store's grid), and images with every pixel at 0 or
// 255.
func TestStoreReplayEdges(t *testing.T) {
	const maxI, minI = math.MaxInt, math.MinInt
	var ims []image.Image
	for _, r := range []image.Rectangle{
		image.Rect(0, 0, 0, 0), image.Rect(5, 5, 5, 9), image.Rect(3, 4, 9, 4),
		image.Rect(maxI-30, 0, maxI-14, 3), image.Rect(maxI-40, maxI-20, maxI-15, maxI-15),
		image.Rect(minI, minI, minI+19, minI+21), image.Rect(maxI-50, 0, maxI-10, 40),
		image.Rect(maxI-17, 2, maxI-1, 19), image.Rect(4, maxI-33, 21, maxI-1),
	} {
		for _, mi := range []int{0, 2, 5, 12} {
			ims = append(ims, imageMakers[mi].make(r, fills(4)[0].f))
		}
		ims = append(ims, &encCountLimit{Image: &encBadAt{r: r}, limit: 1 << 16})
	}
	for _, v := range []uint8{0, 255} {
		g := image.NewGray(image.Rect(0, 0, 37, 29))
		for i := range g.Pix {
			g.Pix[i] = v
		}
		ims = append(ims, g)
		c := image.NewRGBA(image.Rect(0, 0, 37, 29))
		for i := range c.Pix {
			c.Pix[i] = v
		}
		ims = append(ims, c)
	}
	rng := rand.New(rand.NewSource(7))
	for _, m := range ims {
		for _, sub := range xSubsamplings {
			for _, q := range xQualities {
				for _, ctx := range []context.Context{context.Background(), xPoll} {
					xStoreCheck(t, m, &XEncOptions{Quality: q, Subsampling: sub}, ctx, rng)
				}
			}
		}
	}
}

// TestStoreOverflow fills stores for the rectangles near the int limits,
// where the sequential encode of jpeg.Encode's layouts runs image/jpeg's
// coordinate loops, some of which do not end in practice (the cases end
// with a panic of the image), and for those where Dx or Dy overflows. A
// fill gives the sequential encode's result where that ends without a
// panic (TestStoreReplayEdges replays some), and its panic where it
// panics, but for the loops that pass the end of the store's grid: the
// fill reads what the sequential encode reads, with its panics, up to
// the first block past the grid, and then fails with jpeg.Encode's error
// for an image too large to encode. Where Dx or Dy overflows, the store
// cannot be sized: xStoreOpen fails with that error before anything is
// read.
func TestStoreOverflow(t *testing.T) {
	const tooLarge = "jpeg: image is too large to encode"
	// The number of cases of each outcome: a panic, the whole store, the
	// error past the grid, the error before reading.
	var outcomes [4]int
	for name, mk := range encOverflowCases() {
		for _, sub := range xSubsamplings {
			o := &XEncOptions{Quality: 75, Subsampling: sub}
			want := xEnc(context.Background(), mk(), o)
			m := mk()
			st, err, p := xStoreRun(context.Background(), m, o, 0, nil)
			xStoreClose(st, nil)
			b := m.Bounds()
			switch {
			case p != nil:
				outcomes[0]++
				if fmt.Sprint(p) != fmt.Sprint(want.panic) {
					t.Errorf("%s/%v: panic %v, want %v", name, sub, p, want.panic)
				}
			case err == nil:
				outcomes[1]++
				if want.panic != nil || want.err != nil {
					t.Errorf("%s/%v: no error, want panic %v, error %v", name, sub, want.panic, want.err)
					continue
				}
				xStoreCheck(t, mk(), o, context.Background(), nil)
			case err.Error() != tooLarge:
				t.Errorf("%s/%v: error %v", name, sub, err)
			case want.panic == nil && (want.err == nil || want.err.Error() != tooLarge):
				t.Errorf("%s/%v: error %v, want error %v", name, sub, err, want.err)
			case b.Dx() <= 0 || b.Dy() <= 0:
				outcomes[3]++
				if c, ok := m.(*encBadAt); ok && c.n != 0 {
					t.Errorf("%s/%v: %d pixels read before the error", name, sub, c.n)
				}
			default:
				outcomes[2]++
			}
		}
	}
	if outcomes[0] == 0 || outcomes[1] == 0 || outcomes[2] == 0 || outcomes[3] == 0 {
		t.Errorf("outcomes (panic, whole store, error past the grid, error before reading): %v", outcomes)
	}
	t.Logf("outcomes (panic, whole store, error past the grid, error before reading): %v", outcomes)
}

// TestStoreGeometry checks the geometry of the stores of every layout
// against T.81 A.1.1 and A.2, computed apart: per component, the MCU grid
// of blocks (whole MCUs that cover the image), the component's own grid
// of blocks (that cover its samples), and the size.
func TestStoreGeometry(t *testing.T) {
	for _, l := range []xEncLayout{xLayoutGray, xLayout444, xLayout422, xLayout420, xLayout440} {
		hmax, vmax := int(l.h), int(l.v)
		for w := 1; w <= 70; w++ {
			for h := 1; h <= 70; h++ {
				b := image.Rect(-3, 5, w-3, h+5)
				var st xEncStore
				if err := xStoreOpen(&st, b, l, 0, nil); err != nil {
					t.Fatal(err)
				}
				mcuX := int(math.Ceil(float64(w) / float64(8*hmax)))
				mcuY := int(math.Ceil(float64(h) / float64(8*vmax)))
				if st.mcuX != mcuX || st.mcuY != mcuY || st.nComp != int(l.nComp) {
					t.Fatalf("%v %dx%d: %dx%d MCUs of %d components", l, w, h, st.mcuX, st.mcuY, st.nComp)
				}
				blocks := 0
				for ci := range st.comp[:st.nComp] {
					c := &st.comp[ci]
					hi, vi := 1, 1
					if ci == 0 {
						hi, vi = hmax, vmax
					}
					xi := int(math.Ceil(float64(w) * float64(hi) / float64(hmax)))
					yi := int(math.Ceil(float64(h) * float64(vi) / float64(vmax)))
					rw, rh := int(math.Ceil(float64(xi)/8)), int(math.Ceil(float64(yi)/8))
					if c.h != hi || c.v != vi || c.bw != mcuX*hi || c.bh != mcuY*vi || c.rw != rw || c.rh != rh {
						t.Fatalf("%v %dx%d component %d: %+v", l, w, h, ci, *c)
					}
					if c.bw-c.rw >= hi || c.bh-c.rh >= vi {
						t.Fatalf("%v %dx%d component %d: padding of an MCU or more", l, w, h, ci)
					}
					if len(c.coefs) != c.bw*c.bh || len(c.nzs) != c.bw*c.bh {
						t.Fatalf("%v %dx%d component %d: %d blocks", l, w, h, ci, len(c.coefs))
					}
					blocks += c.bw * c.bh
				}
				size, err := xStoreSize(b, l)
				if err != nil || st.blocks != blocks || size != int64(blocks)*136 || len(st.coefs) != blocks {
					t.Fatalf("%v %dx%d: size %d (%v), %d blocks, want %d", l, w, h, size, err, st.blocks, blocks)
				}
				// The components' blocks follow each other in the
				// shared buffers, without overlapping.
				for ci, off := 0, 0; ci < st.nComp; ci++ {
					c := &st.comp[ci]
					if &c.coefs[0] != &st.coefs[off] || &c.nzs[0] != &st.nzs[off] || cap(c.coefs) != len(c.coefs) || cap(c.nzs) != len(c.nzs) {
						t.Fatalf("%v %dx%d component %d: not at block %d of the buffers", l, w, h, ci, off)
					}
					off += len(c.coefs)
				}
			}
		}
	}
	// The largest images: 65535 pixels wide and high, 4:4:4. The size is
	// computed on every platform. Above the largest int (32-bit
	// platforms) xStoreLimit fails it with jpeg.Encode's error, but only
	// after the comparison with MaxMemory, so that a limit gives the
	// limit's error everywhere.
	b := image.Rect(0, 0, 65535, 65535)
	want := int64(3*8192*8192) * 136
	if size, err := xStoreSize(b, xLayout444); err != nil || size != want {
		t.Errorf("65535x65535 4:4:4: size %d, error %v; want %d", size, err, want)
	}
	size, err := xStoreLimit(b, xLayout444, 0)
	if want > math.MaxInt {
		if err == nil || err.Error() != "jpeg: image is too large to encode" {
			t.Errorf("65535x65535 4:4:4 without a limit: size %d, error %v; want jpeg: image is too large to encode", size, err)
		}
	} else if err != nil || size != want {
		t.Errorf("65535x65535 4:4:4 without a limit: size %d, error %v; want %d", size, err, want)
	}
	for _, limit := range []int64{1 << 30, want - 1} {
		var me *XEncMemoryError
		if _, err := xStoreLimit(b, xLayout444, limit); !errors.As(err, &me) || me.Size != want || me.Max != limit {
			t.Errorf("65535x65535 4:4:4, limit %d: %v", limit, err)
		}
	}
	if size, err := xStoreLimit(b, xLayout444, want); want <= math.MaxInt && (err != nil || size != want) {
		t.Errorf("65535x65535 4:4:4, limit %d: size %d, error %v", want, size, err)
	}
	// A store just above the largest 32-bit int: 4:4:4 at 18360x18360
	// (2295 x 2295 blocks per component). On 32-bit platforms it fails
	// without a limit and with a limit at its size or above, and gives
	// the limit's error below; elsewhere it passes.
	b32 := image.Rect(0, 0, 18360, 18360)
	want32 := int64(3*2295*2295) * 136
	if want32 <= math.MaxInt32 {
		t.Fatalf("18360x18360 4:4:4: %d bytes, not above the largest 32-bit int", want32)
	}
	for _, limit := range []int64{0, want32, math.MaxInt64} {
		size, err := xStoreLimit(b32, xLayout444, limit)
		if want32 > math.MaxInt {
			if err == nil || err.Error() != "jpeg: image is too large to encode" {
				t.Errorf("18360x18360 4:4:4, limit %d: size %d, error %v; want jpeg: image is too large to encode", limit, size, err)
			}
		} else if err != nil || size != want32 {
			t.Errorf("18360x18360 4:4:4, limit %d: size %d, error %v; want %d", limit, size, err, want32)
		}
	}
	var me *XEncMemoryError
	if _, err := xStoreLimit(b32, xLayout444, want32-1); !errors.As(err, &me) || me.Size != want32 || me.Max != want32-1 {
		t.Errorf("18360x18360 4:4:4, limit %d: %v", want32-1, err)
	}
	for _, b := range []image.Rectangle{image.Rect(0, 0, 1<<16, 1), image.Rect(0, 0, 1, 1<<16), image.Rect(-5, 0, 65531, 1)} {
		if _, err := xStoreSize(b, xLayout420); err == nil || err.Error() != "jpeg: image is too large to encode" {
			t.Errorf("%v: error %v", b, err)
		}
	}
}

// xStoreCountImage counts the calls of At.
type xStoreCountImage struct {
	image.Image
	n int
}

func (m *xStoreCountImage) At(x, y int) color.Color { m.n++; return m.Image.At(x, y) }

// TestMaxMemory checks the limit of a store: a limit equal to the size
// passes, one byte less fails with *XEncMemoryError before the store is
// allocated and before any pixel is read, and 0 is no limit. An empty
// image needs no store.
func TestMaxMemory(t *testing.T) {
	for _, sz := range []image.Point{{1, 1}, {17, 9}, {960, 1280}, {4000, 3000}} {
		for _, sub := range xSubsamplings {
			src := &xStoreCountImage{Image: image.NewRGBA(image.Rectangle{Max: sz})}
			o := &XEncOptions{Quality: 50, Subsampling: sub}
			_, l, _, _, err := xEncPrepare(context.Background(), src, o)
			if err != nil {
				t.Fatal(err)
			}
			size, err := xStoreSize(src.Bounds(), l)
			if err != nil || size <= 0 {
				t.Fatalf("%v %v: size %d, %v", sz, sub, size, err)
			}
			var a xStoreTestAlloc
			st, err, p := xStoreRun(context.Background(), src, o, size-1, &a)
			var me *XEncMemoryError
			if p != nil || !errors.As(err, &me) || me.Size != size || me.Max != size-1 || a.gets != 0 || src.n != 0 || st.coefs != nil {
				t.Fatalf("%v %v: limit size-1: panic %v, error %v, %d GetStore calls, %d pixels read", sz, sub, p, err, a.gets, src.n)
			}
			if want := fmt.Sprintf("jpegenc: coefficient store exceeds MaxMemory (%d > %d)", size, size-1); err.Error() != want {
				t.Errorf("error %q, want %q", err, want)
			}
			if sz.X*sz.Y > 1<<20 {
				// Not worth the time.
				continue
			}
			for _, limit := range []int64{size, 0, size + 1, math.MaxInt64} {
				st, err, p = xStoreRun(context.Background(), src, o, limit, &a)
				if p != nil || err != nil || a.gets != 1 || a.blocks*136 != int(size) {
					t.Fatalf("%v %v: limit %d: panic %v, error %v, %d GetStore calls of %d blocks", sz, sub, limit, p, err, a.gets, a.blocks)
				}
				xStoreClose(st, &a)
				if a.puts != 1 || st.coefs != nil || st.comp[0].coefs != nil {
					t.Fatalf("%v %v: xStoreClose: %d PutStore calls", sz, sub, a.puts)
				}
				a = xStoreTestAlloc{}
			}
		}
	}
	// Failing allocates nothing but the error; passing, the two buffers.
	b, l := image.Rect(0, 0, 3000, 2000), xLayout420
	size, _ := xStoreSize(b, l)
	var st xEncStore
	if n := testing.AllocsPerRun(10, func() { xStoreOpen(&st, b, l, size-1, nil) }); n != 1 {
		t.Errorf("failing xStoreOpen: %v allocations, want 1 (the error)", n)
	}
	if n := testing.AllocsPerRun(10, func() { xStoreOpen(&st, b, l, size, nil) }); n != 2 {
		t.Errorf("xStoreOpen: %v allocations, want 2", n)
	}
	// An empty image: no store, whatever the limit.
	var a xStoreTestAlloc
	for _, r := range []image.Rectangle{{}, image.Rect(4, 4, 4, 100)} {
		if err := xStoreOpen(&st, r, l, 1, &a); err != nil || a.gets != 0 || st.blocks != 0 {
			t.Errorf("%v: %v, %d GetStore calls", r, err, a.gets)
		}
	}
}

// TestStoreContext cancels the fill at each of its polls in turn: one per
// strip (and, near the int limits, one per MCU), as the sequential
// encode. The fill returns ctx.Err(); a fill that passes every poll
// stores the whole grid.
func TestStoreContext(t *testing.T) {
	ims := map[string]image.Image{
		"rgba":     imageMakers[0].make(image.Rect(0, 0, 100, 75), fills(3)[0].f),
		"gray":     imageMakers[5].make(image.Rect(0, 0, 61, 50), fills(4)[0].f),
		"nrgba-at": wrapped{imageMakers[2].make(image.Rect(0, 0, 40, 33), fills(4)[0].f)},
		"ycc422":   imageMakers[11].make(image.Rect(0, 0, 70, 40), fills(4)[0].f),
		"std-rgba": imageMakers[0].make(image.Rect(math.MaxInt-50, 0, math.MaxInt-10, 40), fills(4)[0].f),
		"std-gray": imageMakers[5].make(image.Rect(math.MaxInt-50, 0, math.MaxInt-10, 20), fills(4)[0].f),
	}
	for name, m := range ims {
		for _, sub := range xSubsamplings {
			o := &XEncOptions{Quality: 80, Subsampling: sub}
			all := ctxiotest.NewCountdown(math.MaxInt64)
			// Both count the check of xEncPrepare.
			seq := ctxiotest.NewCountdown(math.MaxInt64)
			if r := xEnc(seq, m, o); r.err != nil || r.panic != nil {
				t.Fatalf("%s/%v: %v %v", name, sub, r.err, r.panic)
			}
			st, err, p := xStoreRun(all, m, o, 0, nil)
			if err != nil || p != nil {
				t.Fatalf("%s/%v: %v %v", name, sub, err, p)
			}
			xStoreClose(st, nil)
			checks := all.Checks()
			if checks != seq.Checks() || checks < 2 {
				t.Fatalf("%s/%v: %d checks, the sequential encode %d", name, sub, checks, seq.Checks())
			}
			for k := int64(1); k < checks; k++ {
				st, err, p := xStoreRun(ctxiotest.NewCountdown(k), m, o, 0, nil)
				xStoreClose(st, nil)
				if err != context.Canceled || p != nil {
					t.Fatalf("%s/%v: cancelled at check %d of %d: %v, %v", name, sub, k, checks, err, p)
				}
			}
		}
	}
}

// TestStoreReadOrder checks that a fill reads the pixels of an image
// without a pixel buffer as the sequential encode does: the same calls of
// At, in the same order, for every subsampling, against jpeg.Encode
// itself for its layouts (an encode without a context to poll) and
// against the generated pipeline (with one).
func TestStoreReadOrder(t *testing.T) {
	for _, r := range []image.Rectangle{image.Rect(0, 0, 37, 21), image.Rect(-5, 3, 12, 40), image.Rect(math.MaxInt-50, 0, math.MaxInt-10, 20)} {
		for _, sub := range xSubsamplings {
			for _, ctx := range []context.Context{context.Background(), xPoll} {
				o := &XEncOptions{Quality: 75, Subsampling: sub}
				want := &encBadAt{r: r, log: true}
				if res := xEnc(ctx, want, o); res.err != nil || res.panic != nil {
					t.Fatal(res.err, res.panic)
				}
				got := &encBadAt{r: r, log: true}
				st, err, p := xStoreRun(ctx, got, o, 0, nil)
				xStoreClose(st, nil)
				if err != nil || p != nil {
					t.Fatal(err, p)
				}
				if len(got.calls) != len(want.calls) || len(got.calls) == 0 {
					t.Fatalf("%v %v: %d calls of At, want %d", r, sub, len(got.calls), len(want.calls))
				}
				for i := range got.calls {
					if got.calls[i] != want.calls[i] {
						t.Fatalf("%v %v: call %d of At at %v, want %v", r, sub, i, got.calls[i], want.calls[i])
					}
				}
			}
		}
	}
}

// xStoreReuse is an XStoreAlloc that keeps one pair of buffers.
type xStoreReuse struct {
	coefs [][blockSize]int16
	nzs   []uint64
}

func (a *xStoreReuse) GetStore(n int) ([][blockSize]int16, []uint64) {
	if cap(a.coefs) < n {
		a.coefs, a.nzs = make([][blockSize]int16, n), make([]uint64, n)
	}
	return a.coefs[:n], a.nzs[:n]
}

func (a *xStoreReuse) PutStore(coefs [][blockSize]int16, nzs []uint64) {
	a.coefs, a.nzs = coefs, nzs
}

// TestStoreAllocs checks that a fill allocates nothing once its encoder
// and its allocator are warm: open, fill and close, with and without a
// context to poll, for every subsampling.
func TestStoreAllocs(t *testing.T) {
	if encRaceEnabled {
		t.Skip("sync.Pool drops items under the race detector")
	}
	ims := []image.Image{
		imageMakers[0].make(image.Rect(0, 0, 200, 100), fills(1)[0].f),
		imageMakers[5].make(image.Rect(0, 0, 200, 100), fills(1)[0].f),
		imageMakers[11].make(image.Rect(0, 0, 200, 100), fills(1)[0].f),
		imageMakers[8].make(image.Rect(0, 0, 200, 100), fills(1)[0].f),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var alloc xStoreReuse
	st := new(xEncStore)
	for i, m := range ims {
		for _, sub := range xSubsamplings {
			o := &XEncOptions{Subsampling: sub}
			for _, c := range []context.Context{context.Background(), ctx} {
				q, l, core, poll, err := xEncPrepare(c, m, o)
				if err != nil {
					t.Fatal(err)
				}
				if n := testing.AllocsPerRun(10, func() {
					if err := xStoreOpen(st, m.Bounds(), l, 0, &alloc); err != nil {
						t.Fatal(err)
					}
					x := xGetEncoder()
					if err := xStoreFill(&x.e, st, poll, m, q, l, core); err != nil {
						t.Fatal(err)
					}
					xPutEncoder(x)
					xStoreClose(st, &alloc)
				}); n > 0 {
					t.Errorf("%d/%v: %v allocations per fill", i, sub, n)
				}
			}
		}
	}
}

// xStoreBasis is the sign of the DCT basis function (u, v) at (x, y).
func xStoreBasis(u, v, x, y int) float64 {
	return math.Cos(float64((2*x+1)*u)*math.Pi/16) * math.Cos(float64((2*y+1)*v)*math.Pi/16)
}

// TestCoefRange quantizes, at quality 100 (every quantizer 1), blocks
// chosen to maximise each coefficient: per frequency and sign, 255 where
// the basis function has that sign and 0 elsewhere; flat blocks of 0 and
// 255; random blocks. Every AC coefficient must be within ±1020 and
// every DC coefficient within [-1024, 1016], the bounds of the
// transform of samples in [0, 255] (|AC| reaches 1020 at the frequencies
// (4, 4), (4, 0) and (0, 4)), so that the store's int16 holds them, an AC
// coefficient has a category of at most 10 and a DC difference one of at
// most 11, as the coders' tables require. The luma blocks come from an
// *image.Gray, the chroma ones from the planes of an *image.YCbCr at
// 4:4:4, at every kernel level.
func TestCoefRange(t *testing.T) {
	var blocks [][blockSize]uint8
	for v := 0; v < 8; v++ {
		for u := 0; u < 8; u++ {
			for _, sign := range []float64{1, -1} {
				var b [blockSize]uint8
				for y := 0; y < 8; y++ {
					for x := 0; x < 8; x++ {
						if sign*xStoreBasis(u, v, x, y) > 1e-9 {
							b[8*y+x] = 255
						}
					}
				}
				blocks = append(blocks, b)
				// The same with 255 where the basis is 0 (some
				// samples of the frequencies 4).
				for y := 0; y < 8; y++ {
					for x := 0; x < 8; x++ {
						if math.Abs(xStoreBasis(u, v, x, y)) <= 1e-9 {
							b[8*y+x] = 255
						}
					}
				}
				blocks = append(blocks, b)
			}
		}
	}
	var flat0, flat255 [blockSize]uint8
	for i := range flat255 {
		flat255[i] = 255
	}
	blocks = append(blocks, flat0, flat255)
	rng := rand.New(rand.NewSource(1))
	for range 2000 {
		var b [blockSize]uint8
		for i := range b {
			if rng.Intn(2) == 0 {
				b[i] = 255
			} else if rng.Intn(4) == 0 {
				b[i] = uint8(rng.Intn(256))
			}
		}
		blocks = append(blocks, b)
	}
	n := len(blocks)
	r := image.Rect(0, 0, 8*n, 8)
	gray := image.NewGray(r)
	ycc := image.NewYCbCr(r, image.YCbCrSubsampleRatio444)
	for k, b := range blocks {
		for y := 0; y < 8; y++ {
			for x := 0; x < 8; x++ {
				gray.Pix[y*gray.Stride+8*k+x] = b[8*y+x]
				ycc.Cb[y*ycc.CStride+8*k+x] = b[8*y+x]
				ycc.Cr[y*ycc.CStride+8*k+x] = 255 - b[8*y+x]
				ycc.Y[y*ycc.YStride+8*k+x] = b[8*y+x]
			}
		}
	}
	lsKeepLevels(t)
	for _, lv := range cpuinfo.Levels() {
		lsSet(t, lv, lv)
		for _, c := range []struct {
			m   image.Image
			sub XSubsampling
		}{{gray, XSubsamplingAuto}, {ycc, XSubsampling444}} {
			var maxAC, minDC, maxDC int
			minDC = math.MaxInt
			maxCat := 0
			for _, q := range []int{100, 99, 90, 50, 1} {
				st, err, p := xStoreRun(context.Background(), c.m, &XEncOptions{Quality: q, Subsampling: c.sub}, 0, nil)
				if err != nil || p != nil {
					t.Fatal(err, p)
				}
				for ci := range st.comp[:st.nComp] {
					for k := range st.comp[ci].coefs[:n] {
						blk := &st.comp[ci].coefs[k]
						dc := int(blk[0])
						if q == 100 {
							minDC, maxDC = min(minDC, dc), max(maxDC, dc)
						}
						if dc < -1024 || dc > 1016 {
							t.Fatalf("%v q%d component %d block %d: DC %d", lv, q, ci, k, dc)
						}
						for _, a := range blk[1:] {
							a := int(a)
							if a < 0 {
								a = -a
							}
							if a > 1020 {
								t.Fatalf("%v q%d component %d block %d: AC %d", lv, q, ci, k, a)
							}
							if q == 100 {
								maxAC = max(maxAC, a)
							}
							maxCat = max(maxCat, mathbits.Len(uint(a)))
						}
					}
				}
				xStoreClose(st, nil)
			}
			// The bounds are reached: the blocks test what they claim.
			if maxAC != 1020 || minDC != -1024 || maxDC != 1016 || maxCat != 10 {
				t.Errorf("%v %T: q100: largest |AC| %d, DC in [%d, %d], largest AC category %d", lv, c.m, maxAC, minDC, maxDC, maxCat)
			}
			// The largest DC difference, 2040, has category 11.
			if mathbits.Len(uint(maxDC-minDC)) > 11 {
				t.Errorf("DC difference %d", maxDC-minDC)
			}
		}
	}
}

// xStoreDiscard is an xEncSink that drops the blocks: with it, the
// pipeline of a fill costs its colour conversion and FDCT alone.
type xStoreDiscard struct{}

func (xStoreDiscard) blocks(e *encoder) { e.nb = 0 }
func (xStoreDiscard) poll() bool        { return false }

// xStoreCopySink is the fill that BenchmarkStoreFill compares with
// xStoreSink's: an xEncSink for the sink copies of the pipelines
// (xEncScan), which copies each block from e's batch to its place in the
// store, with xStoreSink's bookkeeping, instead of quantizing it there.
type xStoreCopySink struct{ s xStoreSink }

func (c *xStoreCopySink) blocks(e *encoder) { c.s.blocks(e) }
func (c *xStoreCopySink) poll() bool        { return c.s.poll() }

// xStoreHand is the fill with the place of each block computed from the
// loop variables, the lower bound of a fill that quantizes into the store:
// xEncColor's and xEncGray's loops for the pure images of jpeg.Encode's
// layouts that do not reach image/jpeg's coordinate loops, with
// dct.FDCTQuant writing into the store's blocks in place of the batch.
func xStoreHand(e *encoder, st *xEncStore, m image.Image, q int) {
	xEncQuality(e, q)
	b := m.Bounds()
	e.dc = [3]int32{}
	e.nb = 0
	w := b.Dx()
	e.m, e.rect, e.width, e.height = m, b, w, b.Dy()
	if g, ok := m.(*image.Gray); ok {
		bx := (w + 7) >> 3
		pw := bx << 3
		e.pw = pw
		e.yp = encGrow(e.yp, 8*pw)
		yp := e.yp
		if !encRowsOK(len(g.Pix), g.Stride, w, e.height) {
			panic("xStoreHand: not a pure image")
		}
		c := &st.comp[0]
		minY, maxY := g.Rect.Min.Y, e.rect.Max.Y-1
		k := 0
		for y := e.rect.Min.Y; y <= maxY; y += 8 {
			for j := 0; j < 8; j++ {
				row := yp[j*pw : (j+1)*pw]
				r := min(y+j, maxY)
				if j > 0 && y+j-1 >= maxY {
					copy(row, yp[(j-1)*pw:j*pw])
					continue
				}
				o := (r - minY) * g.Stride
				copy(row[:w], g.Pix[o:o+w])
				encFill(row[w:], row[w-1])
			}
			for x := 0; x < pw; x += 8 {
				c.nzs[k] = dct.FDCTQuant(yp[x:], pw, &e.qt[0], &c.coefs[k])
				k++
			}
		}
		return
	}
	e.encSetup(m)
	if !e.pure {
		panic("xStoreHand: not a pure image")
	}
	mcuX := (w + 15) >> 4
	pw := mcuX << 4
	cw := pw >> 1
	e.pw = pw
	e.yp = encGrow(e.yp, 16*pw)
	e.cbp = encGrow(e.cbp, 8*cw)
	e.crp = encGrow(e.crp, 8*cw)
	switch e.kind {
	case encSrcRows:
		e.row[0] = encGrow(e.row[0], 4*w)
		e.row[1] = encGrow(e.row[1], 4*w)
	case encSrcYCbCr:
		for i := range e.full {
			e.full[i] = encGrow(e.full[i], pw)
		}
	}
	yp, cbp, crp := e.yp, e.cbp, e.crp
	cy, cb, cr := &st.comp[0], &st.comp[1], &st.comp[2]
	yk, ck := 0, 0
	for y := e.rect.Min.Y; y <= e.rect.Max.Y-1; y += 16 {
		e.useStrip = false
		e.encPairs(y)
		for mx := 0; mx < mcuX; mx++ {
			x, k := mx<<4, yk+2*mx
			cy.nzs[k] = dct.FDCTQuant(yp[x:], pw, &e.qt[0], &cy.coefs[k])
			cy.nzs[k+1] = dct.FDCTQuant(yp[x+8:], pw, &e.qt[0], &cy.coefs[k+1])
			k += cy.bw
			cy.nzs[k] = dct.FDCTQuant(yp[8*pw+x:], pw, &e.qt[0], &cy.coefs[k])
			cy.nzs[k+1] = dct.FDCTQuant(yp[8*pw+x+8:], pw, &e.qt[0], &cy.coefs[k+1])
			cb.nzs[ck+mx] = dct.FDCTQuant(cbp[mx<<3:], cw, &e.qt[1], &cb.coefs[ck+mx])
			cr.nzs[ck+mx] = dct.FDCTQuant(crp[mx<<3:], cw, &e.qt[1], &cr.coefs[ck+mx])
		}
		yk += 2 * cy.bw
		ck += cb.bw
	}
}

// BenchmarkStoreFill measures the fill of a store at quality 75 from the
// 960x1280 photo as RGBA, 4:2:0 YCbCr and Gray (impl=fill: xStoreFill,
// which quantizes into the store), against the same pipeline copying the
// blocks from the batch (impl=copy, xStoreCopySink), the hand-written fill
// that quantizes into the store without bookkeeping (impl=hand,
// xStoreHand), the pipeline with the blocks dropped (impl=convert: the
// colour conversion and FDCT that any encode pays, the baseline of
// docs/extended-api.md §6.3's MEAS) and jpeg.Encode (impl=encode). The
// store is open (and warm) before the loop, as a pooled one is. Each
// implementation that fills the store must fill the one that xStoreFill
// does.
func BenchmarkStoreFill(b *testing.B) {
	for _, in := range xStoreBenchInputs(b) {
		var want xEncStore
		_, l, core, _, _ := xEncPrepare(context.Background(), in.m, nil)
		xStoreOpen(&want, in.m.Bounds(), l, 0, nil)
		var e encoder
		if err := xStoreFill(&e, &want, nil, in.m, 75, l, core); err != nil {
			b.Fatal(err)
		}
		for _, impl := range []string{"fill", "copy", "hand", "convert", "encode"} {
			b.Run("img="+in.name+"/impl="+impl, func(b *testing.B) {
				m := in.m
				bounds := m.Bounds()
				b.SetBytes(int64(bounds.Dx() * bounds.Dy()))
				b.ReportAllocs()
				q, l, core, _, err := xEncPrepare(context.Background(), m, nil)
				if err != nil {
					b.Fatal(err)
				}
				q = 75
				var st xEncStore
				if err := xStoreOpen(&st, bounds, l, 0, nil); err != nil {
					b.Fatal(err)
				}
				x := xGetEncoder()
				defer xPutEncoder(x)
				var cs xStoreCopySink
				for b.Loop() {
					switch impl {
					case "fill":
						if err := xStoreFill(&x.e, &st, nil, m, q, l, core); err != nil {
							b.Fatal(err)
						}
					case "copy":
						xEncQuality(&x.e, q)
						cs.s.start(&st, nil)
						xEncScan(&x.e, &cs, m, bounds)
					case "hand":
						xStoreHand(&x.e, &st, m, q)
					case "convert":
						xEncQuality(&x.e, q)
						xEncScan(&x.e, xStoreDiscard{}, m, bounds)
					case "encode":
						if err := Encode(io.Discard, m, &Options{Quality: q}); err != nil {
							b.Fatal(err)
						}
					}
				}
				switch impl {
				case "fill", "copy", "hand":
					if !slices.Equal(st.coefs, want.coefs) || !slices.Equal(st.nzs, want.nzs) {
						b.Fatalf("%s: the store differs from xStoreFill's", impl)
					}
				}
				b.ReportMetric(float64(st.blocks), "blocks")
			})
		}
	}
}

// xStoreBenchInputs returns the images of BenchmarkStoreFill.
func xStoreBenchInputs(tb testing.TB) []struct {
	name string
	m    image.Image
} {
	src, err := Decode(bytes.NewReader(readFile(tb, "../../testdata/photo-960x1280.jpg")))
	if err != nil {
		tb.Fatal(err)
	}
	bounds := src.Bounds()
	rgba := image.NewRGBA(bounds)
	gray := image.NewGray(bounds)
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := src.At(x, y)
			rgba.Set(x, y, c)
			gray.Set(x, y, c)
		}
	}
	ycc420, err := Decode(bytes.NewReader(readFile(tb, "../../testdata/bench/photo-960x1280-q75-420.jpg")))
	if err != nil {
		tb.Fatal(err)
	}
	return []struct {
		name string
		m    image.Image
	}{{"RGBA", rgba}, {"YCbCr420", ycc420}, {"Gray", gray}}
}

// TestGenStripStore checks that genstrip refuses to make the store copy
// of a function of x_enc_strip.go that would put blocks around the store:
// one that codes them with e.encCode, or through a copied method of
// *encoder (whose sink copy would take the store's sink as an xEncSink and
// code its blocks), or that uses a function that takes a sink other than
// by a call (a function value would keep the sink copy, not the store
// copy).
func TestGenStripStore(t *testing.T) {
	strip, err := os.ReadFile("x_enc_strip.go")
	if err != nil {
		t.Fatal(err)
	}
	const call = "\t\t\t\ts.blocks(e)\n"
	if !bytes.Contains(strip, []byte(call)) {
		t.Fatalf("x_enc_strip.go has no line %q to extend", call)
	}
	for _, c := range []struct {
		name, add, want string
	}{
		{"encCode", "e.encCode()", "e.encCode codes blocks around the store"},
		{"copied", "e.encGray()", "e.encGray codes blocks around the store"},
		{"value", "_ = xEncStrips", "xEncStrips is used other than by a call"},
	} {
		dir := t.TempDir()
		for _, f := range genStripInputs(t, ".") {
			if filepath.Dir(f) != "." {
				continue // genstrip's own sources
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if f == "x_enc_strip.go" {
				b = bytes.Replace(b, []byte(call), []byte(call+"\t\t\t\t"+c.add+"\n"), 1)
			}
			if err := os.WriteFile(filepath.Join(dir, f), b, 0o666); err != nil {
				t.Fatal(err)
			}
		}
		_, msg, err := runGenStrip(t, dir)
		if err == nil || !bytes.Contains(msg, []byte(c.want)) {
			t.Errorf("%s: genstrip: %v\n%s\nwant it to fail with %q", c.name, err, msg, c.want)
		}
	}
}
