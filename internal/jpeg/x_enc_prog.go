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

// The scan script and the entropy coders below write what libjpeg-turbo
// 3.2.0 writes for jpegtran -progressive: the script is jcparam.c's
// jpeg_simple_progression, the four coders and their statistics passes
// follow jcphuff.c (encode_mcu_DC_first, encode_mcu_DC_refine,
// encode_mcu_AC_first, encode_mcu_AC_refine, emit_eobrun and the
// finish_pass functions), and the dummy blocks of the interleaved scans
// follow jctrans.c's compress_output. Changes from the C code: the coders
// read the quantized coefficients in zig-zag order from the coefficient
// store (x_enc_store.go) and visit only the coefficients that its bitmaps
// mark non-zero; the statistics and the emit passes are separate
// functions, not one routine with a flag; the correction bits are packed
// into words; the bit writer stores 64 bits at a time (as encode_huff.go
// does); and the output goes into one growing buffer, never to a
// destination manager. libjpeg-turbo is based in part on the work of the
// Independent JPEG Group; README.ijg is in the root of this repository,
// and NOTICE reproduces the IJG license. The files carry:
//
//	jcphuff.c
//	This file was part of the Independent JPEG Group's software:
//	Copyright (C) 1995-1997, Thomas G. Lane.
//	Lossless JPEG Modifications:
//	Copyright (C) 1999, Ken Murchison.
//	libjpeg-turbo Modifications:
//	Copyright (C) 2011, 2015, 2018, 2021-2022, 2024-2025, D. R. Commander.
//	Copyright (C) 2016, 2018, 2022, Matthieu Darbois.
//	Copyright (C) 2020, Arm Limited.
//	Copyright (C) 2021, Alex Richardson.
//	For conditions of distribution and use, see the accompanying README.ijg
//	file.
//
//	jctrans.c
//	This file was part of the Independent JPEG Group's software:
//	Copyright (C) 1995-1998, Thomas G. Lane.
//	Modified 2000-2009 by Guido Vollbeding.
//	libjpeg-turbo Modifications:
//	Copyright (C) 2020, 2022, D. R. Commander.
//	For conditions of distribution and use, see the accompanying README.ijg
//	file.
//
//	jcparam.c
//	This file was part of the Independent JPEG Group's software:
//	Copyright (C) 1991-1998, Thomas G. Lane.
//	Modified 2003-2008 by Guido Vollbeding.
//	Lossless JPEG Modifications:
//	Copyright (C) 1999, Ken Murchison.
//	libjpeg-turbo Modifications:
//	Copyright (C) 2009-2011, 2018, 2023-2024, D. R. Commander.
//	For conditions of distribution and use, see the accompanying README.ijg
//	file.

package jpeg

import (
	"encoding/binary"
	"image"
	"io"
	progbits "math/bits"
	"sync"
)

// The progressive encoder (docs/extended-api.md §6.3, PE1). It quantizes
// the whole image into the coefficient store first (xStoreFill, through
// the same strip pipelines and dct.FDCTQuant calls as the sequential
// encode with the same options), then codes the store in the scans of
// libjpeg's default script, each with Huffman tables optimized for its
// own symbols. From the SOF2 marker on, the file is byte for byte what
// libjpeg-turbo 3.2.0 writes for
//
//	jpegtran -copy none -progressive
//
// of the sequential encode, and the segments before it are the sequential
// encode's (contract C-E2: TestJpegtranGolden, TestJpegtranLive). jpegtran
// keeps the coefficients, the quantization tables and the frame header's
// fields; it writes its own segments before the frame header (a JFIF APP0
// and one DQT per table used), which are not compared.
//
// Every scan is coded twice: a statistics pass counts the symbols, the
// tables are built from the counts (x_enc_huffgen.go), and the emit pass
// codes the scan with them. The two passes of a coder follow the same
// rules, so they code the same symbols: the emit pass never meets a symbol
// without a code.
//
// The whole file is built in memory and written with one Write (or
// appended to the caller's slice), so that a cancelled or failed encode
// writes nothing.

// xProgScan is a scan of a progressive script: the components it codes
// (several only in a DC scan, which is then interleaved), its spectral band
// ss..se in zig-zag order, and its successive approximation bit positions
// ah (0 for the first scan of a band) and al.
type xProgScan struct {
	nc     uint8
	comps  [3]uint8
	ss, se uint8
	ah, al uint8
}

// xProgScript3 and xProgScript1 are libjpeg's jpeg_simple_progression
// (jcparam.c) for YCbCr and for one component.
var (
	xProgScript3 = [...]xProgScan{
		{3, [3]uint8{0, 1, 2}, 0, 0, 0, 1},
		{1, [3]uint8{0}, 1, 5, 0, 2},
		{1, [3]uint8{2}, 1, 63, 0, 1},
		{1, [3]uint8{1}, 1, 63, 0, 1},
		{1, [3]uint8{0}, 6, 63, 0, 2},
		{1, [3]uint8{0}, 1, 63, 2, 1},
		{3, [3]uint8{0, 1, 2}, 0, 0, 1, 0},
		{1, [3]uint8{2}, 1, 63, 1, 0},
		{1, [3]uint8{1}, 1, 63, 1, 0},
		{1, [3]uint8{0}, 1, 63, 1, 0},
	}
	xProgScript1 = [...]xProgScan{
		{1, [3]uint8{0}, 0, 0, 0, 1},
		{1, [3]uint8{0}, 1, 5, 0, 2},
		{1, [3]uint8{0}, 6, 63, 0, 2},
		{1, [3]uint8{0}, 1, 63, 2, 1},
		{1, [3]uint8{0}, 0, 0, 1, 0},
		{1, [3]uint8{0}, 1, 63, 1, 0},
	}
)

// xProgScript returns the script of an encode of nComp (1 or 3)
// components. A gray source with a three-component subsampling has three
// components, and the 10-scan script, as jpegtran gives it.
func xProgScript(nComp int) []xProgScan {
	if nComp == 1 {
		return xProgScript1[:]
	}
	return xProgScript3[:]
}

// XProgOptions are the options of a progressive encode beyond XEncOptions.
// A nil *XProgOptions is the zero value.
type XProgOptions struct {
	// MaxMemory, if positive, bounds the bytes of the coefficient store
	// (xStoreSize): an encode whose store would be larger fails with an
	// *XEncMemoryError before anything is allocated or written. 0 is no
	// limit.
	MaxMemory int64
	// Store provides the store's buffers; nil allocates them with make.
	Store XStoreAlloc
}

// XAppendProgressive appends to dst the progressive JPEG file of m with
// the options o (nil for the defaults) and p, and returns the extended
// slice. From the SOF2 marker on, the bytes are those of libjpeg-turbo
// 3.2.0's jpegtran -copy none -progressive applied to XAppend's sequential
// file with the same o, and the segments before it are that file's
// (C-E2); an image with empty bounds, which leaves a scan no block to
// code, gets XAppend's sequential file. The pixels are read as XAppend
// reads them, in the same order, with the same panics.
//
// ctx must be non-nil. It is checked before anything is allocated, during
// the fill of the store at the start of every strip (as XEncode checks
// it), at the start of every scan and every 64 rows of blocks or MCUs in
// each of the two passes of a scan. Once it is seen done,
// XAppendProgressive returns ctx.Err().
//
// Once its pooled state is warm, it allocates only for the store (through
// p.Store) and when dst lacks room for the file and xProgReserve bytes
// more, which the coders keep free while they write. On error it returns
// dst and the error: the bytes of dst past len(dst) may have been
// written. A panic (from m or from a malformed image) passes through, and
// the encoder state and the store are then not reused.
func XAppendProgressive(ctx XContext, dst []byte, m image.Image, o *XEncOptions, p *XProgOptions) ([]byte, error) {
	q, l, core, ctx, err := xEncPrepare(ctx, m, o)
	if err != nil {
		return dst, err
	}
	var maxMemory int64
	var alloc XStoreAlloc
	if p != nil {
		maxMemory, alloc = p.MaxMemory, p.Store
	}
	// The store's size is checked before the pooled state is taken, so
	// that an encode that fails it allocates nothing but its error (and
	// xStoreOpen checks it again).
	if _, err := xStoreLimit(m.Bounds(), l, maxMemory); err != nil {
		return dst, err
	}
	x := xGetProg()
	out, err := xProgEncode(x, ctx, dst, m, q, l, core, maxMemory, alloc)
	xPutProg(x)
	if err != nil {
		return dst, err
	}
	return out, nil
}

// XEncodeProgressive writes to w the file that XAppendProgressive appends
// to buf[:0], with one Write once the whole file is built, then calls
// Flush if w has the methods of a bufio.Writer (Flush and WriteByte), as
// jpeg.Encode flushes such a writer. Nothing is written when the encode
// fails, a done ctx seen at one of its checks included. A short write
// without an error is io.ErrShortWrite. It returns buf[:0], or the larger
// buffer that the file took, for the caller to reuse.
func XEncodeProgressive(ctx XContext, w io.Writer, buf []byte, m image.Image, o *XEncOptions, p *XProgOptions) ([]byte, error) {
	out, err := XAppendProgressive(ctx, buf[:0], m, o, p)
	if err != nil {
		return buf[:0], err
	}
	n, err := w.Write(out)
	if err == nil && n < len(out) {
		err = io.ErrShortWrite
	}
	if err == nil {
		if ww, ok := w.(writer); ok {
			err = ww.Flush()
		}
	}
	return out[:0], err
}

// xProgEncoder is the state of a progressive encode, pooled by xProgPool.
type xProgEncoder struct {
	// e holds the quantization tables and the strip state of the fill,
	// and writes the marker segments into app.
	e   encoder
	app xAppendWriter
	st  xEncStore
	c   xProgCoder
	// sos and spec are the arguments of xWriteSOS and xWriteDHT, here so
	// that passing them does not allocate.
	sos  xEncSOS
	spec huffmanSpec
}

// xProgPool holds xProgEncoders. Its zero value needs no initialisation
// code, which would be linked into every program (G5).
var xProgPool sync.Pool

func xGetProg() *xProgEncoder {
	if x, ok := xProgPool.Get().(*xProgEncoder); ok {
		return x
	}
	return new(xProgEncoder)
}

// xPutProg drops the references x holds to the caller's objects and to
// the output, and puts x back in the pool.
func xPutProg(x *xProgEncoder) {
	x.e.encEnd()
	x.app = xAppendWriter{}
	x.c.buf = nil
	x.c.ctx, x.c.err = nil, nil
	x.c.st = nil
	x.sos.comps = nil
	x.spec = huffmanSpec{}
	xProgPool.Put(x)
}

// xProgEncode appends to dst the progressive file of m (see
// XAppendProgressive) at quality q in layout l (core as for xEncode),
// polling ctx (nil: no checks), with the store bounded by maxMemory (0: no
// limit) and taken from alloc. On error it returns dst.
func xProgEncode(x *xProgEncoder, ctx XContext, dst []byte, m image.Image, q int, l xEncLayout, core bool, maxMemory int64, alloc XStoreAlloc) ([]byte, error) {
	b := m.Bounds()
	st := &x.st
	if err := xStoreOpen(st, b, l, maxMemory, alloc); err != nil {
		return dst, err
	}
	if st.mcuX == 0 {
		// Empty bounds: the sequential file.
		return xProgSequential(ctx, dst, m, q, l, core)
	}
	if err := xStoreFill(&x.e, st, ctx, m, q, l, core); err != nil {
		xStoreClose(st, alloc)
		return dst, err
	}
	out, err := xProgCode(x, ctx, dst, b.Size(), l, xProgScript(st.nComp))
	xStoreClose(st, alloc)
	return out, err
}

// xProgCode appends to dst the progressive file of the filled store x.st,
// of an image of the given size in layout l, with the scans of script
// (xProgScript's, or any valid script for the tests), polling ctx (nil: no
// checks). On error it returns dst.
func xProgCode(x *xProgEncoder, ctx XContext, dst []byte, size image.Point, l xEncLayout, script []xProgScan) ([]byte, error) {
	c := &x.c
	c.st, c.ctx, c.err = &x.st, ctx, nil
	x.app.buf = dst
	xProgHeader(x, size, l)
	for i := range script {
		if !xProgCodeScan(x, &script[i]) {
			return dst, c.err
		}
	}
	return xProgTrailer(x), nil
}

// xProgCodeScan codes scan s of the store into x's file: the statistics
// pass, the tables and the DHT segments, the SOS segment, and the emit
// pass. It returns false, with c.err set, once the context is done.
func xProgCodeScan(x *xProgEncoder, s *xProgScan) bool {
	c := &x.c
	if c.stop() {
		return false
	}
	refineDC := s.ss == 0 && s.ah != 0
	if !refineDC {
		// A DC refinement scan sends raw bits only: it has no table, and
		// no statistics pass (jcmaster.c's prepare_for_pass skips it too).
		c.startScan()
		if !c.statPass(s) {
			return false
		}
		xProgTables(x, s)
	}
	xProgSOS(x, s)
	c.startScan()
	c.startEmit(x.app.buf)
	ok := c.emitPass(s)
	x.app.buf = c.finishEmit()
	return ok
}

// xProgReserve is the free space that the emit passes keep at the end of
// the buffer before they code a block (an MCU in a DC scan) or finish a
// scan. The worst case is a block of an AC refinement scan: 64 bits
// pending in the bit writer, an EOB run of up to 0x7fff blocks (a code of
// up to 16 bits and 14 bits of run length) with up to 937 correction bits
// buffered with it, and 63 coefficients of up to 17 bits each (a code and
// a sign bit, or one correction bit; at most 3 ZRL codes fit among them
// without exceeding that, as each takes 16 zeros). A block that codes no
// coefficient may instead force out the run with 1000 buffered bits, which
// is less. Byte stuffing doubles the bytes, and encPutWordFF needs 16 at
// the position it writes to: 542 bytes. The end of a scan (an EOB run
// with 1000 bits, the padding) and a DC MCU (at most 10 blocks of 27
// bits) take less.
const xProgReserve = 2*((64+16+14+xProgMaxBE+63*17+7)/8) + 16

// xProgMaxBE is the most correction bits that wait with an EOB run once a
// block has been coded (MAX_CORR_BITS - DCTSIZE2 + 1 in jcphuff.c): one
// more forces the run out, so that the next block's 63 bits at most never
// overflow libjpeg's buffer of 1000.
const xProgMaxBE = 1000 - blockSize + 1

// xProgCoder codes the scans of a store. Its bit writer works as encCode's
// (encode_huff.go): the low n bits of acc are pending, and they are stored
// 64 at a time, big-endian, at buf[pos:], with a 0x00 stuffed after every
// 0xff byte.
type xProgCoder struct {
	st *xEncStore
	// ctx is polled (nil: never); err is ctx.Err() once it is seen done.
	ctx XContext
	err error

	// dcFreq[t][s] and acFreq[s] count the symbols s of DC table t and
	// of the AC table in the statistics pass of a scan.
	dcFreq [2][16]int64
	acFreq [256]int64
	// dc and ac are the codes of the scan's tables in encHuff's layout
	// (xHuffTable.encEntries); tbl builds them.
	dc  [2][16]uint64
	ac  [256]uint64
	tbl xHuffTable

	// last holds the DC predictors of the components (DC first scans).
	last [3]int32
	// eobrun is the length of the pending EOB run, and be the number of
	// correction bits of AC refinement waiting with it, beBits holding
	// them first bit first from the high bit of beBits[0].
	eobrun int
	be     int
	beBits [16]uint64

	// The bit writer of the emit pass: buf is the file at full capacity,
	// its first pos bytes written.
	buf []byte
	pos int
	acc uint64
	n   uint
}

// stop polls the context and reports whether the encode must stop.
func (c *xProgCoder) stop() bool {
	if c.err == nil && c.ctx != nil {
		c.err = c.ctx.Err()
	}
	return c.err != nil
}

// poll is stop at every 64th row of a pass, after the first.
func (c *xProgCoder) poll(row int) bool {
	return row&63 == 0 && row != 0 && c.ctx != nil && c.stop()
}

// startScan resets what every scan starts without: the counts, the DC
// predictors and the EOB run (jcphuff.c start_pass_phuff).
func (c *xProgCoder) startScan() {
	c.dcFreq = [2][16]int64{}
	c.acFreq = [256]int64{}
	c.last = [3]int32{}
	c.eobrun, c.be = 0, 0
}

// startEmit sets the bit writer to append to file.
func (c *xProgCoder) startEmit(file []byte) {
	c.pos = len(file)
	c.buf = file[:cap(file)]
	c.acc, c.n = 0, 0
	if len(c.buf)-c.pos < xProgReserve {
		c.grow(c.pos)
	}
}

// grow replaces c.buf with a buffer of at least twice its size, holding
// its first pos bytes.
func (c *xProgCoder) grow(pos int) {
	nb := make([]byte, max(2*len(c.buf), pos+4*xProgReserve))
	copy(nb, c.buf[:pos])
	c.buf = nb
}

// finishEmit codes the pending EOB run, pads the last byte with 1 bits
// (jcphuff.c finish_pass_phuff and flush_bits) and returns the file.
func (c *xProgCoder) finishEmit() []byte {
	if c.pos > len(c.buf)-xProgReserve {
		c.grow(c.pos)
	}
	buf, acc, n, pos := c.buf, c.acc, c.n, c.pos
	if c.eobrun > 0 {
		acc, n, pos = c.eob(buf, acc, n, pos)
	}
	for n >= 8 {
		n -= 8
		pos = xProgByte(buf, pos, byte(acc>>n))
	}
	if n > 0 {
		pos = xProgByte(buf, pos, byte(acc<<(8-n))|byte(0xff>>n))
	}
	c.acc, c.n, c.pos = 0, 0, pos
	return buf[:pos]
}

// xProgByte stores b at buf[pos], stuffing a 0x00 after 0xff, and returns
// the new position.
func xProgByte(buf []byte, pos int, b byte) int {
	buf[pos] = b
	pos++
	if b == 0xff {
		buf[pos] = 0
		pos++
	}
	return pos
}

// xProgPut appends the l (1 to 63) low bits of v, which has no bits
// above them, to the bit writer acc, n over buf at pos, and returns its
// new state. It does not inline (a call costs most of the inliner's
// budget), so the loops of the coders write out its first branch where it
// matters, as encCode does, to keep the state in registers.
func xProgPut(buf []byte, acc uint64, n uint, pos int, v uint64, l uint) (uint64, uint, int) {
	if n += l; n <= 64 {
		return acc<<(l&63) | v, n, pos
	}
	return xProgPutWord(buf, acc, n, pos, v, l)
}

// xProgPutWord is the rest of xProgPut, for n (with l already added)
// above 64: it stores the 64 oldest bits at buf[pos:], big-endian and
// stuffed, and keeps the n-64 newest.
func xProgPutWord(buf []byte, acc uint64, n uint, pos int, v uint64, l uint) (uint64, uint, int) {
	n -= 64
	w := acc<<((l-n)&63) | v>>(n&63)
	if (^w-0x0101010101010101)&w&0x8080808080808080 == 0 {
		binary.BigEndian.PutUint64(buf[pos:], w)
		return v, n, pos + 8
	}
	return v, n, encPutWordFF(buf, pos, w)
}

// eob codes the pending EOB run (c.eobrun, 1 to 0x7fff blocks) and the
// correction bits buffered with it, and empties them (jcphuff.c
// emit_eobrun): the symbol n<<4 for a run of 2^n to 2^(n+1)-1 blocks, n
// low bits of the run, then the bits.
func (c *xProgCoder) eob(buf []byte, acc uint64, n uint, pos int) (uint64, uint, int) {
	run := uint64(c.eobrun)
	nb := uint(progbits.Len64(run)) - 1
	e := c.ac[(nb<<4)&0xff]
	acc, n, pos = xProgPut(buf, acc, n, pos, (e&0xffffffff)<<(nb&63)|run&(1<<(nb&63)-1), uint(e>>32)+nb)
	be := c.be
	for i := range c.beBits[:be>>6] {
		w := c.beBits[i]
		acc, n, pos = xProgPut(buf, acc, n, pos, w>>32, 32)
		acc, n, pos = xProgPut(buf, acc, n, pos, w&0xffffffff, 32)
	}
	if r := uint(be & 63); r > 0 {
		acc, n, pos = xProgPut(buf, acc, n, pos, c.beBits[(be>>6)&15]>>(64-r), r)
	}
	c.eobrun, c.be = 0, 0
	return acc, n, pos
}

// eobCount counts the symbol of the pending EOB run and empties it, as
// eob codes it.
func (c *xProgCoder) eobCount() {
	c.acFreq[((progbits.Len(uint(c.eobrun))-1)<<4)&0xff]++
	c.eobrun, c.be = 0, 0
}

// beAppend appends the l (1 to 63) low bits of v to the correction bits
// of the EOB run. There are at most xProgMaxBE before.
func (c *xProgCoder) beAppend(v uint64, l uint) {
	x := v << (64 - l)
	i, off := uint(c.be>>6)&15, uint(c.be&63)
	if off == 0 {
		c.beBits[i] = x
	} else {
		c.beBits[i] |= x >> off
		c.beBits[(i+1)&15] = x << (64 - off)
	}
	c.be += int(l)
}

// statPass runs the statistics pass of scan s (not a DC refinement
// scan), including the EOB run that ends the scan. It returns false once
// the context is done.
func (c *xProgCoder) statPass(s *xProgScan) bool {
	var ok bool
	switch {
	case s.ss == 0:
		ok = c.dcPass(s, true)
	case s.ah == 0:
		ok = c.acFirstStat(&c.st.comp[s.comps[0]], uint(s.ss), uint(s.se), uint(s.al))
	default:
		ok = c.acRefineStat(&c.st.comp[s.comps[0]], uint(s.ss), uint(s.se), uint(s.al))
	}
	if ok && c.eobrun > 0 {
		c.eobCount()
	}
	return ok
}

// emitPass runs the emit pass of scan s, up to the EOB run that ends the
// scan (finishEmit codes it). It returns false once the context is done.
func (c *xProgCoder) emitPass(s *xProgScan) bool {
	switch {
	case s.ss == 0:
		return c.dcPass(s, false)
	case s.ah == 0:
		return c.acFirstEmit(&c.st.comp[s.comps[0]], uint(s.ss), uint(s.se), uint(s.al))
	default:
		return c.acRefineEmit(&c.st.comp[s.comps[0]], uint(s.ss), uint(s.se), uint(s.al))
	}
}

// dcPass runs a pass of DC scan s: the statistics pass of a DC first scan
// if stat, else the emit pass of a DC first or DC refinement scan. A scan
// of one component codes the blocks of its own grid, row by row; an
// interleaved scan codes the MCUs, and in each the h x v blocks of every
// component of the scan, those outside the component's grid as libjpeg's
// dummy blocks (jctrans.c compress_output): AC 0 and the DC coefficient of
// the previous block of the component in the MCU. A component's first
// block in an MCU is always in its grid.
func (c *xProgCoder) dcPass(s *xProgScan, stat bool) bool {
	st := c.st
	al := uint(s.al)
	refine := s.ah != 0
	nc := int(s.nc)
	mcuX, mcuY := st.mcuX, st.mcuY
	var hs, vs [3]int
	for i := range nc {
		comp := &st.comp[s.comps[i]]
		hs[i], vs[i] = comp.h, comp.v
		if nc == 1 {
			mcuX, mcuY = comp.rw, comp.rh
			hs[i], vs[i] = 1, 1
		}
	}
	buf, acc, n, pos := c.buf, c.acc, c.n, c.pos
	for my := range mcuY {
		if c.poll(my) {
			return false
		}
		for mx := range mcuX {
			if !stat && pos > len(buf)-xProgReserve {
				c.grow(pos)
				buf = c.buf
			}
			for i := range nc {
				ci := s.comps[i] % 3
				comp := &st.comp[ci]
				t := min(ci, 1)
				var dc int32
				for y := range vs[i] {
					by := my*vs[i] + y
					for x := range hs[i] {
						bx := mx*hs[i] + x
						if bx < comp.rw && by < comp.rh {
							dc = int32(comp.coefs[by*comp.bw+bx][0])
						}
						if refine {
							acc, n, pos = xProgPut(buf, acc, n, pos, uint64(dc>>al)&1, 1)
							continue
						}
						v := dc >> al
						d := v - c.last[ci]
						c.last[ci] = v
						sg := d >> 31
						nb := uint(progbits.Len32(uint32((d ^ sg) - sg)))
						if stat {
							c.dcFreq[t][nb&15]++
							continue
						}
						e := c.dc[t][nb&15]
						acc, n, pos = xProgPut(buf, acc, n, pos, e&0xffffffff|uint64(uint32(d+sg))&(1<<(nb&63)-1), uint(e>>32))
					}
				}
			}
		}
	}
	c.acc, c.n, c.pos = acc, n, pos
	return true
}

// xProgBand returns the bitmap of the coefficients ss..se in the layout of
// the store's bitmaps: bit 63-k for coefficient k.
func xProgBand(ss, se uint) uint64 {
	return ^uint64(0) >> (ss & 63) &^ (^uint64(0) >> (se & 63) >> 1)
}

// acFirstStat runs the statistics pass of an AC first scan of the band
// ss..se with the point transform al, over the grid of comp
// (encode_mcu_AC_first in gather mode).
func (c *xProgCoder) acFirstStat(comp *xStoreComp, ss, se, al uint) bool {
	band := xProgBand(ss, se)
	freq := &c.acFreq
	eobrun := c.eobrun
	for by := range comp.rh {
		if c.poll(by) {
			return false
		}
		o := by * comp.bw
		coefs := comp.coefs[o : o+comp.rw]
		nzs := comp.nzs[o : o+len(coefs)]
		for i := range coefs {
			blk := &coefs[i]
			next := ss
			for m := nzs[i] & band; m != 0; {
				k := uint(progbits.LeadingZeros64(m))
				m ^= 1 << 63 >> k
				v := int32(blk[k&63])
				sg := v >> 31
				a := uint32((v^sg)-sg) >> al
				if a == 0 {
					continue
				}
				if eobrun > 0 {
					freq[((progbits.Len(uint(eobrun))-1)<<4)&0xff]++
					eobrun = 0
				}
				r := k - next
				freq[0xf0] += int64(r >> 4)
				freq[((r&15)<<4|uint(progbits.Len32(a)))&0xff]++
				next = k + 1
			}
			if next <= se {
				if eobrun++; eobrun == 0x7fff {
					freq[0xe0]++
					eobrun = 0
				}
			}
		}
	}
	c.eobrun = eobrun
	return true
}

// acFirstEmit runs the emit pass of an AC first scan (acFirstStat's):
// before the first coefficient of a block that is not 0 after the point
// transform, the pending EOB run; then for each such coefficient a ZRL
// code per 16 zeros before it, the code of the zeros left and the size of
// the value, and the value's low bits (of the value, or of its complement
// if negative); a block that ends with zeros adds to the EOB run, which is
// forced out at 0x7fff blocks.
func (c *xProgCoder) acFirstEmit(comp *xStoreComp, ss, se, al uint) bool {
	band := xProgBand(ss, se)
	ac := &c.ac
	zrl := ac[0xf0]
	buf, acc, n, pos := c.buf, c.acc, c.n, c.pos
	for by := range comp.rh {
		if c.poll(by) {
			return false
		}
		o := by * comp.bw
		coefs := comp.coefs[o : o+comp.rw]
		nzs := comp.nzs[o : o+len(coefs)]
		for i := range coefs {
			if pos > len(buf)-xProgReserve {
				c.grow(pos)
				buf = c.buf
			}
			blk := &coefs[i]
			next := ss
			for m := nzs[i] & band; m != 0; {
				k := uint(progbits.LeadingZeros64(m))
				m ^= 1 << 63 >> k
				v := int32(blk[k&63])
				sg := v >> 31
				a := uint32((v^sg)-sg) >> al
				if a == 0 {
					continue
				}
				if c.eobrun > 0 {
					acc, n, pos = c.eob(buf, acc, n, pos)
				}
				r := k - next
				for ; r > 15; r -= 16 {
					acc, n, pos = xProgPut(buf, acc, n, pos, zrl&0xffffffff, uint(zrl>>32))
				}
				nb := uint(progbits.Len32(a))
				e := ac[(r<<4|nb)&0xff]
				l := uint(e >> 32)
				cv := e&0xffffffff | uint64(a^uint32(sg))&(1<<(nb&63)-1)
				if n += l; n <= 64 {
					acc = acc<<(l&63) | cv
				} else {
					acc, n, pos = xProgPutWord(buf, acc, n, pos, cv, l)
				}
				next = k + 1
			}
			if next <= se {
				if c.eobrun++; c.eobrun == 0x7fff {
					acc, n, pos = c.eob(buf, acc, n, pos)
				}
			}
		}
	}
	c.acc, c.n, c.pos = acc, n, pos
	return true
}

// xProgRefineMasks classifies the coefficients of the band of blk (those
// set in m) after the point transform al: newM has the bits of those that
// become non-zero in this scan (|v|>>al == 1), oldM those of the ones that
// were non-zero before (|v|>>al > 1), posM the positive ones of newM, and
// corrM the ones of oldM whose correction bit ((|v|>>al)&1) is 1.
func xProgRefineMasks(blk *[blockSize]int16, m uint64, al uint) (newM, oldM, posM, corrM uint64) {
	for m != 0 {
		k := uint(progbits.LeadingZeros64(m))
		bit := uint64(1) << 63 >> k
		m ^= bit
		v := int32(blk[k&63])
		sg := v >> 31
		a := uint32((v^sg)-sg) >> al
		switch {
		case a == 1:
			newM |= bit
			if v > 0 {
				posM |= bit
			}
		case a > 1:
			oldM |= bit
			if a&1 != 0 {
				corrM |= bit
			}
		}
	}
	return newM, oldM, posM, corrM
}

// xProgEOBMask returns the bits of the coefficients at or before libjpeg's
// EOB in a refinement block with the new coefficients newM: the last new
// one and those before it. Without a new coefficient there are none.
func xProgEOBMask(newM uint64) uint64 {
	if newM == 0 {
		return 0
	}
	return -(newM & -newM)
}

// acRefineStat runs the statistics pass of an AC refinement scan
// (encode_mcu_AC_refine in gather mode); see acRefineEmit.
func (c *xProgCoder) acRefineStat(comp *xStoreComp, ss, se, al uint) bool {
	band := xProgBand(ss, se)
	freq := &c.acFreq
	for by := range comp.rh {
		if c.poll(by) {
			return false
		}
		o := by * comp.bw
		coefs := comp.coefs[o : o+comp.rw]
		nzs := comp.nzs[o : o+len(coefs)]
		for i := range coefs {
			newM, oldM, _, _ := xProgRefineMasks(&coefs[i], nzs[i]&band, al)
			eobM := xProgEOBMask(newM)
			r, next, br := uint(0), ss, 0
			for t := newM | oldM; t != 0; {
				k := uint(progbits.LeadingZeros64(t))
				bit := uint64(1) << 63 >> k
				t ^= bit
				r += k - next
				next = k + 1
				if r > 15 && bit&eobM != 0 {
					if c.eobrun > 0 {
						c.eobCount()
					}
					freq[0xf0] += int64(r >> 4)
					r &= 15
					br = 0
				}
				if oldM&bit != 0 {
					br++
					continue
				}
				if c.eobrun > 0 {
					c.eobCount()
				}
				freq[(r<<4|1)&0xff]++
				r, br = 0, 0
			}
			if r += se + 1 - next; r > 0 || br > 0 {
				c.eobrun++
				c.be += br
				if c.eobrun == 0x7fff || c.be > xProgMaxBE {
					c.eobCount()
				}
			}
		}
	}
	return true
}

// acRefineEmit runs the emit pass of an AC refinement scan. A coefficient
// that was non-zero before sends its correction bit, buffered (BR) until
// the next code of the block; one that becomes non-zero sends the pending
// EOB run with its buffered bits, the code of the zeros before it and size
// 1, its sign bit (1 for positive) and the buffered bits. ZRL codes go
// out only before the block's last new coefficient (EOB): after it, the
// zeros and the correction bits join the EOB run, whose correction bits
// (BE) force it out when they exceed xProgMaxBE, as at 0x7fff blocks.
func (c *xProgCoder) acRefineEmit(comp *xStoreComp, ss, se, al uint) bool {
	band := xProgBand(ss, se)
	ac := &c.ac
	zrl := ac[0xf0]
	buf, acc, n, pos := c.buf, c.acc, c.n, c.pos
	for by := range comp.rh {
		if c.poll(by) {
			return false
		}
		o := by * comp.bw
		coefs := comp.coefs[o : o+comp.rw]
		nzs := comp.nzs[o : o+len(coefs)]
		for i := range coefs {
			if pos > len(buf)-xProgReserve {
				c.grow(pos)
				buf = c.buf
			}
			newM, oldM, posM, corrM := xProgRefineMasks(&coefs[i], nzs[i]&band, al)
			eobM := xProgEOBMask(newM)
			r, next := uint(0), ss
			// The correction bits since the last code of the block, in
			// order from the high bit: at most 63.
			brw, br := uint64(0), uint(0)
			for t := newM | oldM; t != 0; {
				k := uint(progbits.LeadingZeros64(t))
				bit := uint64(1) << 63 >> k
				t ^= bit
				r += k - next
				next = k + 1
				for r > 15 && bit&eobM != 0 {
					if c.eobrun > 0 {
						acc, n, pos = c.eob(buf, acc, n, pos)
					}
					acc, n, pos = xProgPut(buf, acc, n, pos, zrl&0xffffffff, uint(zrl>>32))
					r -= 16
					if br > 0 {
						acc, n, pos = xProgPut(buf, acc, n, pos, brw, br)
						brw, br = 0, 0
					}
				}
				if oldM&bit != 0 {
					brw = brw<<1 | (corrM>>(63-k))&1
					br++
					continue
				}
				if c.eobrun > 0 {
					acc, n, pos = c.eob(buf, acc, n, pos)
				}
				e := ac[(r<<4|1)&0xff]
				l := uint(e >> 32)
				cv := e&0xffffffff | (posM>>(63-k))&1
				if n += l; n <= 64 {
					acc = acc<<(l&63) | cv
				} else {
					acc, n, pos = xProgPutWord(buf, acc, n, pos, cv, l)
				}
				if br > 0 {
					if n += br; n <= 64 {
						acc = acc<<(br&63) | brw
					} else {
						acc, n, pos = xProgPutWord(buf, acc, n, pos, brw, br)
					}
					brw, br = 0, 0
				}
				r = 0
			}
			if r += se + 1 - next; r > 0 || br > 0 {
				c.eobrun++
				if br > 0 {
					c.beAppend(brw, br)
				}
				if c.eobrun == 0x7fff || c.be > xProgMaxBE {
					acc, n, pos = c.eob(buf, acc, n, pos)
				}
			}
		}
	}
	c.acc, c.n, c.pos = acc, n, pos
	return true
}
