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

// The extended encoder behind package jpegenc (docs/extended-api.md §4.2,
// §6): the drop-in encoder with a choice of chroma subsampling, a context
// and Append. It adds nothing to the drop-in encoder, so a program that
// does not import jpegenc links none of it (G5):
//
//   - Encode's front end is copied here (XEncode, xEncode) with a pool of
//     its own, so that the quality cache of encPool (writer.go) only ever
//     holds what Encode put there;
//   - the strip pipeline of encode_strip.go and encode_std.go reaches the
//     extended encoder as generated functions that pass the quantized
//     blocks to an xEncSink (x_enc_strip_gen.go, _tools/genstrip), and the
//     other subsamplings have hand-written strips (x_enc_strip.go) with the
//     same sink;
//   - the entropy coder, dct.FDCTQuant, the ycc kernels, the quality
//     formula and the output handling (encStart, drain, write, flush) are
//     the drop-in's, called and not copied.
//
// Nothing here is a method of *encoder: encPool converts the encoders to
// any, so every method of *encoder would be linked into every program that
// encodes. Nor does it import package context (see XContext).

import (
	"errors"
	"image"
	"io"
	"sync"
)

// XSubsampling is jpegenc.Subsampling: how the chroma of an encode is
// sampled. Its values are those of jpegenc's constants, in the same order.
type XSubsampling uint8

const (
	// XSubsamplingAuto is jpeg.Encode's choice: 1 component (gray) for an
	// *image.Gray, 4:2:0 otherwise.
	XSubsamplingAuto XSubsampling = iota
	XSubsampling444
	XSubsampling422
	// XSubsampling420 writes 3 components even for an *image.Gray.
	XSubsampling420
	XSubsampling440
	// XSubsamplingGray writes 1 component, the luma, from any source.
	XSubsamplingGray
	// XSubsamplingSource keeps the 4:4:4, 4:2:2, 4:2:0 or 4:4:0 sampling
	// of an *image.YCbCr, and is XSubsamplingAuto for any other image.
	XSubsamplingSource
)

// XEncOptions are the options of XEncode and XAppend that phase 1 has. A
// nil *XEncOptions is the zero value.
type XEncOptions struct {
	// Quality is 0 for DefaultQuality, or the quality of jpeg.Encode;
	// values outside [1, 100] are clipped as jpeg.Encode clips them
	// (jpegenc rejects them before).
	Quality int
	// Subsampling must be one of the constants above.
	Subsampling XSubsampling
}

// xEncLayout is the sampling of an encode: nComp components, the luma
// sampled h x v (1 or 2 each) and the chroma 1x1, so that an MCU is 8h x
// 8v pixels, its h·v luma blocks followed by one block of Cb and one of
// Cr.
type xEncLayout struct {
	nComp uint8
	h, v  uint8
}

var (
	xLayoutGray = xEncLayout{1, 1, 1}
	xLayout444  = xEncLayout{3, 1, 1}
	xLayout422  = xEncLayout{3, 2, 1}
	xLayout420  = xEncLayout{3, 2, 2}
	xLayout440  = xEncLayout{3, 1, 2}
)

// factors returns the sampling factors (h<<4 | v) of the components, as
// the SOF segment holds them: factors()[:l.nComp].
func (l xEncLayout) factors() [3]uint8 {
	return [3]uint8{l.h<<4 | l.v, 0x11, 0x11}
}

// blocks is the number of blocks of an MCU.
func (l xEncLayout) blocks() int {
	if l.nComp == 1 {
		return 1
	}
	return int(l.h*l.v) + 2
}

// xEncRoute resolves sub for m: the layout of the encode, and whether it
// is the layout jpeg.Encode writes for m (core), so that the encode can
// be jpeg.Encode's. ok is false for an invalid sub.
func xEncRoute(m image.Image, sub XSubsampling) (l xEncLayout, core, ok bool) {
	_, gray := m.(*image.Gray)
	auto := xLayout420
	if gray {
		auto = xLayoutGray
	}
	switch sub {
	case XSubsamplingAuto:
		l = auto
	case XSubsampling444:
		l = xLayout444
	case XSubsampling422:
		l = xLayout422
	case XSubsampling420:
		l = xLayout420
	case XSubsampling440:
		l = xLayout440
	case XSubsamplingGray:
		l = xLayoutGray
	case XSubsamplingSource:
		l = auto
		if y, ok := m.(*image.YCbCr); ok {
			switch y.SubsampleRatio {
			case image.YCbCrSubsampleRatio444:
				l = xLayout444
			case image.YCbCrSubsampleRatio422:
				l = xLayout422
			case image.YCbCrSubsampleRatio420:
				l = xLayout420
			case image.YCbCrSubsampleRatio440:
				l = xLayout440
			}
		}
	default:
		return xEncLayout{}, false, false
	}
	return l, l == auto, true
}

// An xEncSink takes the quantized blocks of a scan from the strip
// pipelines (x_enc_strip_gen.go, x_enc_strip.go): the sequential coder
// now (xEncSeqSink), the coefficient store of the progressive encoder
// later. The pipelines quantize into e's batch with encQuant and then call
// blocks; they call poll at the start of every strip.
type xEncSink interface {
	// blocks takes the e.nb (1 to encBatchMax) blocks queued in e.coefs,
	// e.nzs and e.comps: whole MCUs, in the order of the scan, following
	// those of the previous call. It leaves e.nb at 0; it may use e.out
	// and e.dc (the sequential coder does).
	blocks(e *encoder)
	// poll reports whether the encode must stop: its context is done.
	// Once it has returned true, it keeps returning true.
	poll() bool
}

// xEncSeqSink codes the blocks into e.out, as jpeg.Encode does: the drain
// check that the strip pipeline makes before every encCode, then encCode.
// It polls ctx, unless ctx is nil (a context whose Done is nil: no
// checks).
type xEncSeqSink struct {
	ctx XContext
	// err is ctx.Err() once a poll has seen it done.
	err error
}

func (s *xEncSeqSink) blocks(e *encoder) {
	if cap(e.out)-len(e.out) < encOutReserve {
		e.drain(false)
	}
	e.encCode()
}

func (s *xEncSeqSink) poll() bool {
	if s.err == nil && s.ctx != nil {
		s.err = s.ctx.Err()
	}
	return s.err != nil
}

// xEncoder is the state of an extended encode, pooled by xEncPool.
type xEncoder struct {
	e   encoder
	seq xEncSeqSink
	app xAppendWriter
}

// xEncPool holds xEncoders. Its zero value needs no initialisation code,
// which would be linked into every program (G5).
var xEncPool sync.Pool

func xGetEncoder() *xEncoder {
	if x, ok := xEncPool.Get().(*xEncoder); ok {
		return x
	}
	return new(xEncoder)
}

// xPutEncoder drops the references x holds to the caller's objects and
// puts x back in the pool.
func xPutEncoder(x *xEncoder) {
	x.e.encEnd()
	x.seq = xEncSeqSink{}
	x.app = xAppendWriter{}
	xEncPool.Put(x)
}

// xEncOpts returns the quality (in [1, 100]) and the subsampling of o.
func xEncOpts(o *XEncOptions) (int, XSubsampling) {
	if o == nil {
		return DefaultQuality, XSubsamplingAuto
	}
	q := o.Quality
	switch {
	case q == 0:
		q = DefaultQuality
	case q < 1:
		q = 1
	case q > 100:
		q = 100
	}
	return q, o.Subsampling
}

// xEncPrepare resolves the options o of an encode of m (see xEncOpts
// and xEncRoute) and checks ctx before anything is written: it returns its
// error if it is done, and ctx itself to poll, or nil for a context whose
// Done is nil, which is never checked (not even here).
func xEncPrepare(ctx XContext, m image.Image, o *XEncOptions) (q int, l xEncLayout, core bool, poll XContext, err error) {
	q, sub := xEncOpts(o)
	l, core, ok := xEncRoute(m, sub)
	if !ok {
		return 0, l, false, nil, errors.New("jpeg: invalid subsampling")
	}
	if ctx.Done() == nil {
		return q, l, core, nil, nil
	}
	return q, l, core, ctx, ctx.Err()
}

// XEncode writes m to w as jpeg.Encode does, with the options o (nil for
// the defaults). With XSubsamplingAuto (or a subsampling that resolves to
// jpeg.Encode's choice for m, see xEncRoute) the bytes, the errors and the
// panics are jpeg.Encode's with the same quality; without a context to
// check (ctx.Done() == nil) it calls jpeg.Encode. Any other subsampling
// writes the same header segments with that sampling in the SOF and SOS
// segments, and the scan of the strips of x_enc_strip.go.
//
// ctx must be non-nil. It is checked before anything is written and at the
// start of every strip (16 rows, or 8 for gray, 4:4:4 and 4:2:2), and of
// every MCU where jpeg.Encode runs image/jpeg's coordinate loops (a
// rectangle within 15 of the int limits); once it is seen done, XEncode
// returns ctx.Err() without writing more (w may hold a prefix of the file,
// and a bufio.Writer is not flushed).
func XEncode(ctx XContext, w io.Writer, m image.Image, o *XEncOptions) error {
	q, l, core, ctx, err := xEncPrepare(ctx, m, o)
	if err != nil {
		return err
	}
	if core && ctx == nil {
		return Encode(w, m, &Options{Quality: q})
	}
	x := xGetEncoder()
	err = xEncode(x, ctx, w, m, q, l, core)
	xPutEncoder(x)
	return err
}

// xEncode encodes m to w in layout l at quality q, polling ctx (nil: no
// checks). With core, l must be the layout jpeg.Encode writes for m, and
// the bytes are jpeg.Encode's: the scan is that of encScan, generated as
// xEncScan. A panic (from m, from w, or from a malformed image) leaves x
// unusable: the caller must not put it back in the pool then, which it
// does not when the panic passes through it.
func xEncode(x *xEncoder, ctx XContext, w io.Writer, m image.Image, q int, l xEncLayout, core bool) error {
	b := m.Bounds()
	if b.Dx() >= 1<<16 || b.Dy() >= 1<<16 {
		return errors.New("jpeg: image is too large to encode")
	}
	if !core && !b.Empty() && (b.Dx() <= 0 || b.Dy() <= 0) {
		// Dx or Dy overflows. jpeg.Encode runs image/jpeg's coordinate
		// loops then, which only end for a few rectangles (encScanStd);
		// the other samplings have no such loops to keep.
		return errors.New("jpeg: image is too large to encode")
	}
	e := &x.e
	x.seq = xEncSeqSink{ctx: ctx}
	e.encStart(w)
	xEncQuality(e, q)

	// The header of jpeg.Encode, with the sampling of l.
	e.buf[0] = 0xff
	e.buf[1] = soiMarker
	e.write(e.buf[:2])
	e.writeDQT()
	f := l.factors()
	xWriteSOF(e, sof0Marker, b.Size(), f[:l.nComp])
	e.writeDHT(int(l.nComp))
	xWriteSOS(e, &xEncSOS{comps: xSOSComps[:l.nComp], se: 63})

	if core {
		xEncScan(e, &x.seq, m, b)
	} else {
		xEncStrips(e, &x.seq, m, b, l)
	}
	if x.seq.err != nil {
		return x.seq.err
	}
	e.encFinish()
	e.buf[0] = 0xff
	e.buf[1] = eoiMarker
	e.write(e.buf[:2])
	e.flush()
	return e.err
}

// xSOSComps are the component indices of a sequential scan, in order.
var xSOSComps = [3]uint8{0, 1, 2}

// xEncQuality sets the quantization tables of e for quality q (in [1,
// 100]), as Encode does; e keeps them while e.quality is q.
func xEncQuality(e *encoder, quality int) {
	if quality == e.quality {
		return
	}
	// Convert from a quality rating to a scaling factor.
	var scale int
	if quality < 50 {
		scale = 5000 / quality
	} else {
		scale = 200 - quality*2
	}
	// Initialize the quantization tables.
	for i := range e.quant {
		for j := range e.quant[i] {
			x := int(unscaledQuant[i][j])
			x = (x*scale + 50) / 100
			if x < 1 {
				x = 1
			} else if x > 255 {
				x = 255
			}
			e.quant[i][j] = uint8(x)
		}
		e.qt[i].Init(&e.quant[i])
	}
	e.quality = quality
}

// xWriteSOF writes a start-of-frame segment with the given marker (SOF0
// for baseline, SOF2 for progressive): 8-bit samples, size, and one
// component per entry of factors (at most 3), whose sampling factors
// (h<<4 | v) it holds. The components are numbered 1, 2, 3, as jpeg.Encode
// numbers them, and use quantization table 0 (the first) or 1 (the
// others). writeSOF0 is xWriteSOF(e, sof0Marker, size, {0x11}) for 1
// component and {0x22, 0x11, 0x11} for 3, byte for byte and call for call
// (TestXWriteHeaders).
func xWriteSOF(e *encoder, marker uint8, size image.Point, factors []uint8) {
	n := len(factors)
	e.writeMarkerHeader(marker, 8+3*n)
	e.buf[0] = 8 // 8-bit color.
	e.buf[1] = uint8(size.Y >> 8)
	e.buf[2] = uint8(size.Y & 0xff)
	e.buf[3] = uint8(size.X >> 8)
	e.buf[4] = uint8(size.X & 0xff)
	e.buf[5] = uint8(n)
	for i, f := range factors {
		e.buf[3*i+6] = uint8(i + 1)
		e.buf[3*i+7] = f
		e.buf[3*i+8] = uint8(min(i, 1))
	}
	e.write(e.buf[:6+3*n])
}

// xWriteDHT writes a DHT segment holding the one table spec, of class 0
// (DC) or 1 (AC) and destination id. writeDHT writes all the tables of an
// encode in one segment instead; this is for the tables of a scan.
func xWriteDHT(e *encoder, class, id uint8, spec *huffmanSpec) {
	e.writeMarkerHeader(dhtMarker, 2+1+16+len(spec.value))
	e.writeByte(class<<4 | id)
	e.write(spec.count[:])
	e.write(spec.value)
}

// xEncSOS is the header of a scan.
type xEncSOS struct {
	// comps are the indices of the components of the scan (0 for Y, 1
	// for Cb, 2 for Cr), in their order in the scan; at most 4.
	comps []uint8
	// ss and se delimit the spectral band, ah and al are the successive
	// approximation bit positions: 0, 63, 0, 0 for a sequential scan.
	ss, se, ah, al uint8
}

// xWriteSOS writes the SOS segment of sc with one Write. Component i is
// numbered i+1 and uses the Huffman tables 0 (Y) or 1 (chroma), as
// libjpeg's emit_sos chooses: a DC table only for the first scan of a DC
// coefficient (ss = 0, ah = 0) and an AC table only for a scan with AC
// coefficients (se > 0); the other selector is 0. For a sequential scan,
// that is sosHeaderY and sosHeaderYCbCr (TestXWriteHeaders).
func xWriteSOS(e *encoder, sc *xEncSOS) {
	n := len(sc.comps)
	b := e.buf[:0]
	b = append(b, 0xff, sosMarker, 0, uint8(6+2*n), uint8(n))
	for _, c := range sc.comps {
		t := min(c, 1)
		var td, ta uint8
		if sc.ss == 0 && sc.ah == 0 {
			td = t
		}
		if sc.se != 0 {
			ta = t
		}
		b = append(b, c+1, td<<4|ta)
	}
	b = append(b, sc.ss, sc.se, sc.ah<<4|sc.al)
	e.write(b)
}
