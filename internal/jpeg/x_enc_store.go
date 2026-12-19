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

// The coefficient store of the progressive encoder (docs/extended-api.md
// §6.3, "Store" and "Front end"). A progressive file codes every
// coefficient of the image in several scans, so the encoder quantizes the
// whole image first and keeps the result: per component, 64 int16
// coefficients in zig-zag order and the uint64 bitmap of the non-zero ones
// for every block of the MCU grid, padding blocks included, 136 bytes per
// block.
//
// The store is filled by the store copies of the strip pipelines that
// _tools/genstrip generates (x_enc_strip_gen.go): of jpeg.Encode's
// (encode_strip.go, encode_std.go) for the layout jpeg.Encode writes, and
// of the extended encoder's (x_enc_strip.go) for the others. They differ
// from the pipelines of the sequential encodes only in their sink,
// xStoreSink, and in calling its quant where those call encQuant: the
// same dct.FDCTQuant on the same samples, with the block's place in the
// store as its output instead of the encoder's batch. So the stored blocks
// are the blocks that the sequential encode with the same options codes,
// in the same order, with the same reads of the image and the same panics
// (TestStoreReplay checks that byte for byte, C-E1). A sink that copied
// each block from the batch to the store instead took 7.5-11.4% longer
// to fill; with the direct writes a fill costs what the conversion and
// the FDCT cost without a store, to within 2.3% (BenchmarkStoreFill, M5
// Pro, RGBA, 4:2:0 YCbCr and gray at 960x1280).
//
// The buffers come from an XStoreAlloc, which package jpegenc backs with
// internal/bufpool: this package must not import that one, whose
// initialisation would then run in every program that encodes or decodes
// through package jpeg (G5).
//
// What the coders read: xEncStore's mcuX, mcuY, nComp and comp[:nComp],
// and per component xStoreComp's sampling (h, v), the store's grid (bw by
// bh blocks, padding included: block (bx, by) is coefs[by*bw+bx] with the
// bitmap nzs[by*bw+bx]) and the component's own grid (rw by rh, the blocks
// that a scan of that component alone codes).

import (
	"errors"
	"image"
	"math"
	"strconv"

	"github.com/lEx0/go-jpeg-turbo/internal/dct"
)

// xStoreBlockBytes is the size of the store per block: 64 coefficients of
// two bytes and the bitmap.
const xStoreBlockBytes = 2*blockSize + 8

// xStoreMaxMCU is the largest number of blocks of an MCU of the layouts
// (4:2:0: four of luma, one of each chroma component).
const xStoreMaxMCU = 6

// XStoreAlloc provides the buffers of the coefficient stores of
// progressive encodes. Package jpegenc pools them through internal/bufpool,
// so that they share its budget with the other pooled buffers of jpegdec
// and jpegenc; a nil XStoreAlloc allocates them with make and leaves them
// to the garbage collector.
type XStoreAlloc interface {
	// GetStore returns n blocks of coefficients and n bitmaps, with any
	// contents: the fill writes every block.
	GetStore(n int) ([][blockSize]int16, []uint64)
	// PutStore takes back two buffers that GetStore returned, once the
	// encode no longer uses them.
	PutStore(coefs [][blockSize]int16, nzs []uint64)
}

// XEncMemoryError reports that the coefficient store of a progressive
// encode would exceed the encode's MaxMemory, before anything was
// allocated or written, for package jpegenc to report as its
// ErrMemoryLimit. A typed error rather than a sentinel: a variable
// initialised with errors.New would be initialisation code in every
// program that imports package jpeg (see XLimitError).
type XEncMemoryError struct {
	Size int64 // the bytes of the store (xStoreSize)
	Max  int64 // the limit
}

// Error returns "jpegenc: coefficient store exceeds MaxMemory (<Size> >
// <Max>)".
func (e *XEncMemoryError) Error() string {
	return "jpegenc: coefficient store exceeds MaxMemory (" + strconv.FormatInt(e.Size, 10) + " > " + strconv.FormatInt(e.Max, 10) + ")"
}

// xStoreComp is the part of the store of one component.
type xStoreComp struct {
	// h and v are the component's sampling factors: the blocks of an MCU
	// across and down (2 or 1 for the luma, 1 for the chroma and for a
	// single component).
	h, v int
	// bw and bh are the blocks per row and the rows of blocks of the
	// store: the MCU grid's, mcuX*h by mcuY*v, padding blocks included.
	bw, bh int
	// rw and rh are the component's own grid, ceil(Xi/8) by ceil(Yi/8)
	// blocks with Xi = ceil(width*h/hmax) and Yi = ceil(height*v/vmax)
	// (ITU T.81 A.1.1): the blocks that a scan of this component alone
	// codes. rw <= bw and rh <= bh; the blocks past them are padding of
	// the MCU grid, which an interleaved scan codes and no decoder shows.
	rw, rh int
	// coefs holds bw*bh blocks, row by row: block (bx, by) is
	// coefs[by*bw+bx], its quantized coefficients in zig-zag order, as
	// dct.FDCTQuant writes them.
	coefs [][blockSize]int16
	// nzs[by*bw+bx] is the bitmap of the non-zero coefficients of that
	// block: bit 63-zig is set iff coefs[by*bw+bx][zig] != 0, as
	// dct.FDCTQuant returns it.
	nzs []uint64
}

// xEncStore is the coefficient store of a progressive encode. Its
// geometry is set by xStoreOpen, its blocks by xStoreFill; the coders
// read comp[:nComp]. An interleaved scan visits the MCUs row by row, mcuX
// per row and mcuY rows, and in MCU (mx, my) the blocks (mx*h+i, my*v+j)
// of each component in its order, j outer, i inner; a scan of one
// component visits its rw by rh grid row by row.
type xEncStore struct {
	// mcuX and mcuY are the MCUs per row and the rows of MCUs; 0 for an
	// empty image.
	mcuX, mcuY int
	// nComp is the number of components, 1 or 3 (Y, Cb, Cr).
	nComp int
	comp  [3]xStoreComp
	// blocks is the number of blocks of the store: those of comp[:nComp].
	blocks int
	// coefs and nzs are the buffers that the components' slices share, as
	// the allocator returned them; nil when the store is closed or empty.
	coefs [][blockSize]int16
	nzs   []uint64
	// sink is the fill's, here so that a store kept in a pooled object
	// fills without allocating.
	sink xStoreSink
}

// xStoreGeometry sets the geometry of st for an image with bounds b, not
// empty and with 0 < Dx, Dy < 1<<16, in layout l, without its buffers.
func xStoreGeometry(st *xEncStore, b image.Rectangle, l xEncLayout) {
	w, h := b.Dx(), b.Dy()
	hmax, vmax := int(l.h), int(l.v)
	st.nComp = int(l.nComp)
	st.mcuX = (w + 8*hmax - 1) / (8 * hmax)
	st.mcuY = (h + 8*vmax - 1) / (8 * vmax)
	st.blocks = 0
	for i := range st.comp[:st.nComp] {
		c := &st.comp[i]
		c.h, c.v = 1, 1
		if i == 0 {
			c.h, c.v = hmax, vmax
		}
		c.bw, c.bh = st.mcuX*c.h, st.mcuY*c.v
		// ceil(ceil(w*h/hmax)/8), without the products overflowing.
		xi, yi := (w*c.h+hmax-1)/hmax, (h*c.v+vmax-1)/vmax
		c.rw, c.rh = (xi+7)/8, (yi+7)/8
		st.blocks += c.bw * c.bh
	}
}

// xStoreSize returns the bytes of the store of an encode of an image with
// bounds b in layout l: xStoreBlockBytes per block of the MCU grid of
// every component, padding blocks included, and 0 for an empty image. It
// fails, with jpeg.Encode's error "image is too large to encode", where
// jpeg.Encode does (65536 pixels wide or high, or more) and where Dx or
// Dy overflows (jpeg.Encode runs image/jpeg's coordinate loops there,
// which do not end in practice; the store has no size). A size above the
// largest int (on 32-bit platforms) is returned: xStoreLimit rejects it
// after the comparison with MaxMemory. It allocates nothing but the error.
func xStoreSize(b image.Rectangle, l xEncLayout) (int64, error) {
	if b.Dx() >= 1<<16 || b.Dy() >= 1<<16 {
		return 0, errTooLargeToEncode()
	}
	if b.Empty() {
		return 0, nil
	}
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return 0, errTooLargeToEncode()
	}
	var st xEncStore
	xStoreGeometry(&st, b, l)
	// At most 3 * 8192 * 8192 blocks (4:4:4): about 27 GB, which fits in
	// an int64, and st.blocks fits in a 32-bit int.
	return int64(st.blocks) * xStoreBlockBytes, nil
}

// errTooLargeToEncode returns jpeg.Encode's error for an image it cannot
// encode.
func errTooLargeToEncode() error {
	return errors.New("jpeg: image is too large to encode")
}

// xStoreLimit returns the size of the store of an encode of an image with
// bounds b in layout l (xStoreSize, with its errors) and, if maxMemory > 0,
// compares it with maxMemory: a store larger than that is an
// *XEncMemoryError, and a size equal to it passes. A store that passes
// but is larger than the largest int, which only 32-bit platforms have
// (4:4:4 from about 18350x18350 pixels), cannot be allocated: it fails
// with jpeg.Encode's error "image is too large to encode". The comparison
// with maxMemory comes first, so that a caller who set a limit gets the
// limit's error on every platform. It allocates nothing but the error.
func xStoreLimit(b image.Rectangle, l xEncLayout, maxMemory int64) (int64, error) {
	size, err := xStoreSize(b, l)
	if err != nil {
		return 0, err
	}
	if maxMemory > 0 && size > maxMemory {
		return 0, &XEncMemoryError{Size: size, Max: maxMemory}
	}
	if size > math.MaxInt {
		return 0, errTooLargeToEncode()
	}
	return size, nil
}

// xStoreOpen sets the geometry of st for an encode of an image with bounds
// b in layout l and takes its buffers from alloc (nil: make). It checks
// the size first, against maxMemory (xStoreLimit). On error nothing is
// allocated and st is empty.
func xStoreOpen(st *xEncStore, b image.Rectangle, l xEncLayout, maxMemory int64, alloc XStoreAlloc) error {
	*st = xEncStore{}
	size, err := xStoreLimit(b, l, maxMemory)
	if err != nil {
		return err
	}
	if size == 0 {
		return nil
	}
	xStoreGeometry(st, b, l)
	n := st.blocks
	if alloc != nil {
		// The capacities stay: the allocator accounts for the buffers
		// by them when it takes them back.
		st.coefs, st.nzs = alloc.GetStore(n)
		st.coefs, st.nzs = st.coefs[:n], st.nzs[:n]
	} else {
		st.coefs, st.nzs = make([][blockSize]int16, n), make([]uint64, n)
	}
	k := 0
	for i := range st.comp[:st.nComp] {
		c := &st.comp[i]
		m := c.bw * c.bh
		c.coefs, c.nzs = st.coefs[k:k+m:k+m], st.nzs[k:k+m:k+m]
		k += m
	}
	return nil
}

// xStoreClose gives the buffers of st back to alloc (unless nil) and
// empties st, so that no reference to them stays where st is kept.
func xStoreClose(st *xEncStore, alloc XStoreAlloc) {
	if alloc != nil && st.coefs != nil {
		alloc.PutStore(st.coefs, st.nzs)
	}
	*st = xEncStore{}
}

// xStoreSink is the sink of a fill, for the store copies of the strip
// pipelines (x_enc_strip_gen.go): quant quantizes a block straight into
// its place in the store, with the call of dct.FDCTQuant that encQuant
// makes, and blocks copies there the blocks that a pipeline queued in e's
// batch instead (encStdQuant's, where jpeg.Encode runs image/jpeg's
// coordinate loops). The blocks arrive in whole MCUs in raster order, an
// MCU's luma blocks row by row and then its chroma blocks, so the place of
// block k of the current MCU is pos[k], which moves by col[k] from an MCU
// to the next one in its row and by row[k] from the last MCU of a row to
// the first of the next.
type xStoreSink struct {
	// ctx is polled, unless nil.
	ctx XContext
	// err is ctx.Err() once a poll has seen it done, or the error of a
	// block past the grid (overflow). poll reports true from then on.
	err error

	coefs [][blockSize]int16
	nzs   []uint64
	pos   [xStoreMaxMCU]int
	col   [xStoreMaxMCU]int
	row   [xStoreMaxMCU]int
	// nb is the number of blocks of an MCU, k those of the current MCU
	// already placed, mx its column, mcuX the MCUs per row and left the
	// MCUs that the store has yet to receive, the current one included.
	nb, k, mx, mcuX, left int
}

// start prepares s to fill st, polling ctx (nil: no checks).
func (s *xStoreSink) start(st *xEncStore, ctx XContext) {
	*s = xStoreSink{ctx: ctx, coefs: st.coefs, nzs: st.nzs, mcuX: st.mcuX, left: st.mcuX * st.mcuY}
	base := 0
	for i := range st.comp[:st.nComp] {
		c := &st.comp[i]
		for j := 0; j < c.v; j++ {
			for k := 0; k < c.h; k++ {
				s.pos[s.nb] = base + j*c.bw + k
				s.col[s.nb] = c.h
				// From MCU (mcuX-1, my) to (0, my+1): back by the
				// row of MCUs (mcuX*h = bw blocks), down by v rows
				// of blocks.
				s.row[s.nb] = c.h - c.bw + c.v*c.bw
				s.nb++
			}
		}
		base += c.bw * c.bh
	}
}

// next moves pos to the next MCU, once the current one is complete.
func (s *xStoreSink) next() {
	s.k = 0
	s.left--
	step := &s.col
	if s.mx++; s.mx == s.mcuX {
		s.mx = 0
		step = &s.row
	}
	for k := range s.pos[:s.nb] {
		s.pos[k] += step[k]
	}
}

// quant is encQuant for the store: it quantizes the 8x8 block of samples
// at src (of component comp) with dct.FDCTQuant, as encQuant does, into
// the block's place in the store, and moves past it.
func (s *xStoreSink) quant(e *encoder, src []byte, stride int, comp uint8) {
	if s.left == 0 {
		s.overflow()
		return
	}
	k := s.k
	j := s.pos[k]
	s.nzs[j] = dct.FDCTQuant(src, stride, &e.qt[min(comp, 1)], &s.coefs[j])
	if k++; k < s.nb {
		s.k = k
		return
	}
	s.next()
}

// blocks copies the e.nb blocks queued in e's batch to their places in
// the store, as quant would have quantized them, and empties the batch.
// Only xStoreScanStd queues blocks (with encStdQuant); the other copies
// quantize with quant and leave the batch empty.
func (s *xStoreSink) blocks(e *encoder) {
	nb := min(e.nb, encBatchMax)
	e.nb = 0
	for i := 0; i < nb; i++ {
		if s.left == 0 {
			s.overflow()
			return
		}
		k := s.k
		j := s.pos[k]
		s.coefs[j], s.nzs[j] = e.coefs[i], e.nzs[i]
		if k++; k < s.nb {
			s.k = k
		} else {
			s.next()
		}
	}
}

// overflow records that a block of an MCU past the grid arrived. That
// happens only in xStoreScanStd (image/jpeg's coordinate loops), on a
// rectangle within 15 of the int limits where those loops wrap around and
// would not end in practice: jpeg.Encode keeps reading pixels there, until
// it panics if they make it. The fill stops with jpeg.Encode's error for
// an image too large to encode instead, once the store has received all
// the MCUs it holds (and the pixels of one more MCU were read, with
// jpeg.Encode's reads and panics up to there).
func (s *xStoreSink) overflow() {
	if s.err == nil {
		s.err = errTooLargeToEncode()
	}
}

// poll reports whether the fill must stop: its context is done, or a block
// arrived past the grid.
func (s *xStoreSink) poll() bool {
	if s.err == nil && s.ctx != nil {
		s.err = s.ctx.Err()
	}
	return s.err != nil
}

// xStoreFill quantizes m at quality q (in [1, 100]) in layout l into st,
// which xStoreOpen has opened for m's bounds and l, with e's strip state
// and quantization tables: through the store copy of jpeg.Encode's strip
// pipeline (xStoreScan) if core (l is the layout jpeg.Encode writes for
// m), through that of xEncStrips (xStoreStrips) otherwise, as xEncode
// chooses between their sink copies. The pixels are read as the
// sequential encode reads them, in the same order, with the same panics. It polls ctx (nil: no checks) at the start of every strip,
// and of every MCU where jpeg.Encode runs image/jpeg's coordinate loops,
// and returns ctx.Err() once it is seen done; the store is then
// incomplete, as it is after a panic. An empty image leaves an empty
// store. Nothing is written: e's output state is not used.
func xStoreFill(e *encoder, st *xEncStore, ctx XContext, m image.Image, q int, l xEncLayout, core bool) error {
	// The pipelines stop reading a pure image once writing has failed,
	// and nothing is written here.
	e.err = nil
	xEncQuality(e, q)
	s := &st.sink
	s.start(st, ctx)
	b := m.Bounds()
	if core {
		xStoreScan(e, s, m, b)
	} else {
		xStoreStrips(e, s, m, b, l)
	}
	err := s.err
	if err == nil && s.left != 0 {
		// Every path above stores the whole grid or stops with an
		// error; a store left short would be coded as it is.
		panic("jpeg: the coefficient store was not filled")
	}
	s.ctx = nil
	return err
}
