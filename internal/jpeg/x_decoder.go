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

// The decoder of package jpegdec (track 1A of docs/extended-api.md): the
// input, the calls, the limits and the header stop of XDecoder, and the
// placement of its image (hooks H2-H5). Its output (H8) is in x_output.go,
// the clearing of reused memory in x_padding.go.

import (
	"image"
	"io"
	"strconv"
	"time"
	"unsafe"
)

// XContext is the part of a context.Context that a decode or an encode
// uses; packages jpegdec and jpegenc pass their context.Context. Package
// jpeg does not import package context (nor internal/ctxio, which does):
// the import would link context's initialization into every program that
// uses package jpeg (G5), with nothing of the extended code reachable
// there.
type XContext interface {
	Done() <-chan struct{}
	Err() error
}

// XLimitError reports that a decode stopped at a limit of XLimits, before
// it allocated what the limit bounds. Package jpegdec returns its own
// *LimitError, with the same fields, in its place (and an errors.Is match
// for its ErrLimit): a sentinel error here would be a variable with
// initialization code in every program that imports package jpeg.
type XLimitError struct {
	Limit string // "MaxPixels" or "MaxMemory"
	Value int64  // the image's pixels, or the bytes that MaxMemory counts
	Max   int64  // the limit
}

// Error returns "jpegdec: <Limit> limit exceeded (<Value> > <Max>)".
func (e *XLimitError) Error() string {
	return "jpegdec: " + e.Limit + " limit exceeded (" + strconv.FormatInt(e.Value, 10) + " > " + strconv.FormatInt(e.Max, 10) + ")"
}

// XLimits bound what one decode of an XDecoder allocates; a zero field
// means no limit, a negative one is not valid (package jpegdec rejects it
// as an option error before it gets here). A value equal to a limit
// passes.
type XLimits struct {
	// MaxPixels is compared with width*height right after a valid SOF
	// segment (H2), so that a huge frame header allocates nothing.
	MaxPixels int64
	// MaxMemory is compared at the first SOS marker, once processSOS has
	// checked the scan header and before it allocates anything (H4), with
	// xMemory's count: the MCU-padded planes of the frame, plus 264 bytes
	// (coefficients and mask) per block of every component of a
	// progressive frame, plus 4*width*height for an output of four bytes
	// per pixel (DecodeInto and DecodeIntoRGBA, and the *image.RGBA and
	// *image.CMYK that an RGB or 4-component frame decodes to). Memory that
	// the decoder or dst already holds counts too: the count does not
	// depend on the call's history. A three-component frame that an APP0
	// or APP14 segment after the first SOS marker makes RGB needs the
	// *image.RGBA too: the limit is compared again at the end of the
	// decode, with that count plus 4*width*height, before the image is
	// allocated (lateRGBCheck).
	MaxMemory int64
}

// The colour spaces of XFeatures.ColorSpace. Package jpegdec's ColorSpace
// constants have the same values.
const (
	XColorGray  uint8 = iota + 1 // one component: *image.Gray
	XColorYCbCr                  // three: *image.YCbCr
	XColorRGB                    // three, RGB by the JFIF/Adobe/identifier rules: *image.RGBA
	XColorCMYK                   // four, Adobe transform 0 or no APP14 yet: *image.CMYK
	XColorYCCK                   // four, Adobe transform 1 or 2: *image.CMYK
)

// XFeatures is the frame as XDecoder.Features finds it at the first SOS
// marker. An APP0 or APP14 segment after that marker can still change the
// colour space, and with it the type of the image, as it can for
// DecodeConfig.
type XFeatures struct {
	Width, Height, Components int
	// Factors are the sampling factors (H, V) of each component as the
	// SOF segment declares them; a one-component frame is decoded as 1x1
	// whatever it declares.
	Factors [maxComponents][2]uint8
	// Flex reports non-standard sampling (Cb and Cr sampled differently,
	// or Y below the maximum factors): Decode returns 4:4:4 planes then.
	Flex bool
	// Ratio is the subsample ratio of a three- or four-component frame
	// without Flex; it means nothing otherwise.
	Ratio           image.YCbCrSubsampleRatio
	ColorSpace      uint8 // XColorGray ... XColorYCCK
	Progressive     bool
	RestartInterval int // the DRI in force at the first SOS marker; 0 if none
}

// xMode is what a call of an XDecoder makes of the frame.
type xMode uint8

const (
	// xModeNew returns a new image, as Decode does (XDecoder.Decode, and
	// DecodeIntoNative with a dst it cannot use).
	xModeNew xMode = iota
	// xModeNative returns Decode's image in the memory of dst where dst
	// has the right type (DecodeIntoNative).
	xModeNative
	// xModePacked returns the image's pixels as 4 bytes per pixel, R, G,
	// B and 255, in the memory of dst (DecodeInto, DecodeIntoRGBA).
	xModePacked
	// xModeFeatures stops at the first SOS marker (Features).
	xModeFeatures
)

// xPlanes says where the planes of the frame are.
type xPlanes uint8

const (
	// xPlanesCore: decoder.makeImg allocated them, as Decode does.
	xPlanesCore xPlanes = iota
	// xPlanesDst: in the memory of DecodeIntoNative's dst (new memory
	// for a plane that dst cannot hold), behind xDecState.gray or ycc.
	xPlanesDst
	// xPlanesScratch: in xDecState.pl, memory that the XDecoder keeps,
	// behind xDecState.gray or ycc.
	xPlanesScratch
)

// xDecState is the state of an XDecoder's decodes that the hooks keep:
// the call, the input, and the memory kept between calls. extState embeds
// it.
type xDecState struct {
	limits XLimits

	// The input: data is what the decodes read, own the memory of
	// Reset's copies (data, or spare), inErr Reset's read error, which
	// every decode returns until the next Reset.
	data  []byte
	own   []byte
	inErr error
	src   xSliceReader

	// The call. dst is DecodeIntoNative's or DecodeInto's destination
	// (nil if there is none); useDst reports that DecodeIntoNative's dst
	// has the type predicted at the first SOS marker, the only case in
	// which its memory is used; packedRGBA asks DecodeIntoRGBA's type for
	// a new packed image.
	mode       xMode
	dst        image.Image
	useDst     bool
	packedRGBA bool
	planes     xPlanes

	// The frame: the sampling factors as the SOF segment declares them
	// (H2), and the features at the first SOS marker (H3).
	factors  [maxComponents][2]uint8
	features XFeatures

	// The image type that placeImage predicted at the first SOS marker
	// (H4), and the count it compared with MaxMemory (0 without that
	// limit): the output checks the limit again when a later segment
	// makes the frame need more (lateRGBCheck).
	pred   uint8
	memory int64

	// The images that the decoder's img1 and img3 point to when the
	// planes are not the core's, and the results that point into dst's
	// memory until the call copies them into dst (deliver): so that dst
	// keeps its fields if the decode fails.
	gray   image.Gray
	ycc    image.YCbCr
	rgba   image.RGBA
	cmyk   image.CMYK
	packed image.NRGBA

	// The memory kept between decodes: the planes of the frame where
	// they are not dst's (pl[0] Y or gray, pl[1] Cb, pl[2] Cr, pl[3] the
	// fourth plane), and the coefficients and masks of a progressive
	// frame by component (H5).
	pl   [maxComponents][]byte
	coef [maxComponents][]block
	nz   [maxComponents][]uint64
}

// xSliceReader is the reader that the core decodes an XDecoder's input
// through: fill reads 4 KB at a time from data, and every Read checks ctx
// first (nil: never). err records the ctx.Err() that a Read returned:
// once the decode has seen the cancellation, its result is that error,
// whatever error the core made of it.
type xSliceReader struct {
	data []byte
	pos  int
	ctx  XContext
	err  error
}

// Read implements io.Reader as bytes.Reader does: n > 0 and no error, or
// 0 and io.EOF at the end; with a done ctx, 0 and ctx.Err().
func (r *xSliceReader) Read(p []byte) (int, error) {
	if r.ctx != nil {
		if err := r.ctx.Err(); err != nil {
			r.err = err
			return 0, err
		}
	}
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	return n, nil
}

// SetLimits sets the limits of the decodes that follow.
func (x *XDecoder) SetLimits(l XLimits) {
	x.ext.limits = l
}

// SetUseThreads sets Options.UseThreads for the decodes that follow: the
// stages that borrow helpers (extState.useThreads) run only with it.
func (x *XDecoder) SetUseThreads(on bool) {
	x.ext.useThreads = on
}

// Retained returns the bytes of memory that x holds between decodes: the
// XDecoder itself, the copy of the input that Reset made, the planes, the
// coefficients and the masks that it keeps, and the fast Huffman tables.
// Package jpegdec charges its pooled XDecoders with it against the budget
// of internal/bufpool. The input of ResetBytes is the caller's and does
// not count.
func (x *XDecoder) Retained() int64 {
	s := &x.ext
	n := int64(unsafe.Sizeof(*x)) + int64(cap(s.own))
	for i := range s.pl {
		n += int64(cap(s.pl[i]))
		n += int64(cap(s.coef[i]))*int64(unsafe.Sizeof(block{})) + int64(cap(s.nz[i]))*int64(unsafe.Sizeof(uint64(0)))
	}
	for tc := range x.d.huff {
		for th := range x.d.huff[tc] {
			if x.d.huff[tc][th].decLUT != nil {
				n += int64(unsafe.Sizeof(decLUT{}))
			}
		}
	}
	return n
}

// XZeroThresholdsForTest sets every threshold of x_knobs.go to 0, so that
// each stage of the extended decoder and encoder takes inputs of any size,
// and returns a function that restores them. It is for the tests of
// packages jpegdec and jpegenc, which cannot reach the variables (the
// tests of this package use xZeroThresholds): the thresholds are plain
// variables, so neither call may run while a decode or an encode does.
// TestXZeroThresholdsForTest checks that it covers the thresholds that
// xThresholds names, which TestXZeroThresholds checks against x_knobs.go.
func XZeroThresholdsForTest() (restore func()) {
	ints := [...]*int{
		&xRSTMinIntervals, &xPipeMinBlocks, &xConvMinRows,
		&xProgPipeMinScans, &xProgPipeMinBlocks,
		&xEncMinBands, &xEncMinBandRows,
	}
	durations := [...]*time.Duration{
		&xMinWork, &xMinWorkPerHelper, &xBandsMinRecon,
		&xEncMinBandWork, &xEncProgMinScanWork,
	}
	var oldInts [len(ints)]int
	var oldDurations [len(durations)]time.Duration
	for i, p := range ints {
		oldInts[i], *p = *p, 0
	}
	for i, p := range durations {
		oldDurations[i], *p = *p, 0
	}
	return func() {
		for i, p := range ints {
			*p = oldInts[i]
		}
		for i, p := range durations {
			*p = oldDurations[i]
		}
	}
}

// Reset makes the bytes that readAll returns the input of the decodes
// that follow. readAll is called once, with memory that x keeps (empty,
// with the capacity of earlier inputs), to read the whole input into, as
// ctxio.ReadAll(ctx, r, buf) does in package jpegdec's call; x keeps what
// it returns, so the memory is reused when the next input fits. An error
// is returned, and every decode returns it until the next Reset or
// ResetBytes: Decode might have stopped before it, but a decoder that
// holds its whole input in memory cannot know where. Reset keeps the
// limits and the memory of earlier decodes. If readAll panics, x is left
// with an empty input, as a zero XDecoder has.
func (x *XDecoder) Reset(readAll func(buf []byte) ([]byte, error)) error {
	s := &x.ext
	// The current input goes first: readAll writes into s.own, which may
	// hold it, and a panic would otherwise leave x decoding an input that
	// is partly the old one and partly the new.
	s.data, s.inErr = nil, nil
	b, err := readAll(s.own[:0])
	s.own = b
	if err != nil {
		s.data, s.inErr = nil, err
		return err
	}
	s.data, s.inErr = b, nil
	return nil
}

// ResetBytes makes data the input of the decodes that follow, without a
// copy. The decodes never write to data, not even through a dst that
// shares its memory (see xFit), and read it on every call: it must not
// change until the last call has returned.
func (x *XDecoder) ResetBytes(data []byte) {
	s := &x.ext
	s.data, s.inErr = data[:len(data):len(data)], nil
}

// Features parses the input up to the first SOS marker and returns the
// frame. Its error is Decode's where Decode fails before that marker, or
// at it for want of a SOF segment ("missing SOF marker"), or, without an
// SOS marker, Decode's error; the first scan header itself is not checked.
// The limits do not apply: it allocates nothing.
func (x *XDecoder) Features() (XFeatures, error) {
	s := &x.ext
	if s.inErr != nil {
		return XFeatures{}, s.inErr
	}
	x.reset()
	s.begin(xModeFeatures, nil)
	_, err := x.d.decode(&s.src, false)
	f := s.features
	x.end()
	if err != nil {
		return XFeatures{}, err
	}
	return f, nil
}

// Decode returns what Decode returns for the input, as a new image (the
// coefficients of a progressive frame are decoded in memory that x keeps).
// ctx is checked on entry, before Reset's error, and before every 4 KB of
// input that the decode reads (nil, or a ctx whose Done is nil: never);
// once a check sees it done, the result is ctx.Err() itself.
func (x *XDecoder) Decode(ctx XContext) (image.Image, error) {
	return x.run(ctx, xModeNew, nil)
}

// DecodeIntoNative is Decode in the memory of dst (docs/extended-api.md
// §5.1). The type of the image is predicted at the first SOS marker: Gray
// for one component, YCbCr or RGBA for three (as decoder.isRGB says then),
// CMYK for four. If dst has that type, the image is decoded into it: each
// plane of a *image.Gray or *image.YCbCr whose capacity reaches the
// MCU-padded length of Decode's is resliced to it (a plane that is
// shorter, or would overlap the input of ResetBytes or an earlier plane,
// is replaced with new memory), and the Pix of a *image.RGBA or
// *image.CMYK is used if its capacity reaches 4*width*height (its planes
// are then memory that x keeps). On success dst is given Decode's fields
// (Rect, strides, ratio, planes: reflect.DeepEqual to Decode's image,
// apart from capacity; a frame of zero width or height keeps nil planes,
// as Decode's) and returned. A nil dst, a nil pointer, or another type,
// gives a new image, as does a late APP0 or APP14 segment that changes the
// type (after using dst's memory). On error dst's fields are unchanged,
// but any bytes within their capacity may have been written. dst must
// not be a SubImage of another image, or be used by other goroutines
// during the call.
func (x *XDecoder) DecodeIntoNative(ctx XContext, dst image.Image) (image.Image, error) {
	switch m := dst.(type) {
	case *image.Gray:
		if m == nil {
			dst = nil
		}
	case *image.YCbCr:
		if m == nil {
			dst = nil
		}
	case *image.RGBA:
		if m == nil {
			dst = nil
		}
	case *image.CMYK:
		if m == nil {
			dst = nil
		}
	default:
		dst = nil
	}
	return x.run(ctx, xModeNative, dst)
}

// DecodeInto writes the image's pixels into dst as draw.Draw(dst,
// m.Bounds(), m, m.Bounds().Min, draw.Src) writes Decode's image m into an
// *image.NRGBA of its bounds (opaque: R, G, B, 255), under go-webp's
// contract: dst is raw memory, its Rect and Stride are ignored; if
// cap(dst.Pix) reaches 4*width*height (counting only the bytes before
// the input of ResetBytes where they share memory), dst.Pix[:4*width*height]
// is written without being cleared first, otherwise a new Pix is
// allocated. On success dst.Pix (keeping its capacity), dst.Stride =
// 4*width and dst.Rect = m.Bounds() ((0, 0)-(width, height), or the zero
// rectangle for a frame of zero width or height) are set and dst is
// returned; a nil dst gives a new image. On error dst's fields are
// unchanged, but bytes within cap(dst.Pix) may have been written.
func (x *XDecoder) DecodeInto(ctx XContext, dst *image.NRGBA) (*image.NRGBA, error) {
	var d image.Image
	if dst != nil {
		d = dst
	}
	m, err := x.runPacked(ctx, d, false)
	if err != nil {
		return nil, err
	}
	return m.(*image.NRGBA), nil
}

// DecodeIntoRGBA is DecodeInto into an *image.RGBA: the same bytes, as the
// image is opaque.
func (x *XDecoder) DecodeIntoRGBA(ctx XContext, dst *image.RGBA) (*image.RGBA, error) {
	var d image.Image
	if dst != nil {
		d = dst
	}
	m, err := x.runPacked(ctx, d, true)
	if err != nil {
		return nil, err
	}
	return m.(*image.RGBA), nil
}

// runPacked runs a packed call: dst is an *image.NRGBA or *image.RGBA, or
// nil, and rgba chooses the type of a new image.
func (x *XDecoder) runPacked(ctx XContext, dst image.Image, rgba bool) (image.Image, error) {
	x.ext.packedRGBA = rgba
	return x.run(ctx, xModePacked, dst)
}

// run decodes the input in mode into dst.
func (x *XDecoder) run(ctx XContext, mode xMode, dst image.Image) (image.Image, error) {
	s := &x.ext
	if ctx != nil && ctx.Done() == nil {
		ctx = nil
	}
	if ctx != nil {
		// Before Reset's error too: a call made with a done ctx returns
		// ctx.Err(), whatever the input.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if s.inErr != nil {
		return nil, s.inErr
	}
	x.reset()
	s.begin(mode, dst)
	s.src.ctx = ctx
	m, err := x.d.decode(&s.src, false)
	if s.src.err != nil {
		// A cancellation that the decode saw wins over the error it
		// made of it.
		m, err = nil, s.src.err
	}
	if err == nil {
		m = s.deliver(m)
	} else {
		m = nil
	}
	x.end()
	return m, err
}

// begin sets up the state of a call: the reader of the input, the mode,
// dst.
func (s *xDecState) begin(mode xMode, dst image.Image) {
	s.src = xSliceReader{data: s.data}
	s.mode, s.dst, s.useDst, s.planes = mode, dst, false, xPlanesCore
	s.factors, s.features = [maxComponents][2]uint8{}, XFeatures{}
	s.pred, s.memory = 0, 0
}

// end drops what the call referred to, so that x does not keep dst, ctx,
// or an image it returned, alive: the next call starts over anyway.
func (x *XDecoder) end() {
	s := &x.ext
	s.src.ctx = nil
	s.dst = nil
	s.gray, s.ycc, s.rgba, s.cmyk = image.Gray{}, image.YCbCr{}, image.RGBA{}, image.CMYK{}
	s.packed = image.NRGBA{}
	x.d.r, x.d.img1, x.d.img3, x.d.blackPix = nil, nil, nil, nil
}

// checkFrame is the sof hook (H2): it records the declared sampling
// factors and checks MaxPixels.
func (x *extState) checkFrame(d *decoder) error {
	// processSOF has just read the segment into d.tmp, and returned
	// without touching it since; it changed the factors of a
	// one-component frame to 1x1 in d.comp.
	for i := 0; i < d.nComp; i++ {
		hv := d.tmp[7+3*i]
		x.factors[i] = [2]uint8{hv >> 4, hv & 0x0f}
	}
	if max := x.limits.MaxPixels; max > 0 && x.mode != xModeFeatures {
		if n := int64(d.width) * int64(d.height); n > max {
			return &XLimitError{Limit: "MaxPixels", Value: n, Max: max}
		}
	}
	return nil
}

// headerStop is the sos hook (H3): in Features' mode it stops at the first
// SOS marker with the frame's features, or with processSOS's first error
// when there is no frame.
func (x *extState) headerStop(d *decoder) (stop bool, err error) {
	if x.mode != xModeFeatures {
		return false, nil
	}
	if d.nComp == 0 {
		return true, FormatError("missing SOF marker")
	}
	f := XFeatures{
		Width: d.width, Height: d.height, Components: d.nComp,
		Factors:         x.factors,
		Progressive:     d.progressive,
		RestartInterval: d.ri,
	}
	switch d.nComp {
	case 1:
		f.ColorSpace = XColorGray
	default:
		// The flex mode and the ratio do not depend on the MCU counts.
		l := d.layout(1, 1)
		f.Flex, f.Ratio = l.flex, l.ratio
		switch {
		case d.nComp == 4 && d.adobeTransformValid && d.adobeTransform != adobeTransformUnknown:
			f.ColorSpace = XColorYCCK
		case d.nComp == 4:
			f.ColorSpace = XColorCMYK
		case d.isRGB():
			f.ColorSpace = XColorRGB
		default:
			f.ColorSpace = XColorYCbCr
		}
	}
	x.features = f
	return true, nil
}

// xPredict returns the colour space of the image type that the frame
// decodes to, as known now: XColorGray, XColorYCbCr, XColorRGB or
// XColorCMYK (for both 4-component spaces).
func xPredict(d *decoder) uint8 {
	switch d.nComp {
	case 1:
		return XColorGray
	case 3:
		if d.isRGB() {
			return XColorRGB
		}
		return XColorYCbCr
	}
	return XColorCMYK
}

// xYCbCrSize returns the size of the chroma planes of image.NewYCbCr for
// a w by h image at (0, 0) of the given ratio.
func xYCbCrSize(w, h int, ratio image.YCbCrSubsampleRatio) (cw, ch int) {
	switch ratio {
	case image.YCbCrSubsampleRatio422:
		return (w + 1) / 2, h
	case image.YCbCrSubsampleRatio420:
		return (w + 1) / 2, (h + 1) / 2
	case image.YCbCrSubsampleRatio440:
		return w, (h + 1) / 2
	case image.YCbCrSubsampleRatio411:
		return (w + 3) / 4, h
	case image.YCbCrSubsampleRatio410:
		return (w + 3) / 4, (h + 1) / 2
	}
	return w, h
}

// xMemory returns what MaxMemory is compared with for a frame of mxx by
// myy MCUs of layout l whose image is predicted to be pred (see XLimits).
func xMemory(d *decoder, l imgLayout, mxx, myy int, pred uint8, packed bool) int64 {
	var n int64
	if d.nComp == 1 {
		n = int64(l.w) * int64(l.h)
	} else {
		cw, ch := xYCbCrSize(l.w, l.h, l.ratio)
		n = int64(l.w)*int64(l.h) + 2*int64(cw)*int64(ch)
		if d.nComp == 4 {
			n += int64(l.blackStride) * int64(l.blackRows)
		}
	}
	if d.progressive {
		var blocks int64
		for i := 0; i < d.nComp; i++ {
			blocks += int64(mxx) * int64(myy) * int64(d.comp[i].h*d.comp[i].v)
		}
		n += (blockSize*4 + 8) * blocks
	}
	if packed || pred == XColorRGB || pred == XColorCMYK {
		n += 4 * int64(d.width) * int64(d.height)
	}
	return n
}

// lateRGBCheck checks MaxMemory again for a frame that placeImage
// predicted YCbCr and that an APP0 or APP14 segment after the first SOS
// marker made RGB: Decode converts its planes into a new *image.RGBA,
// which placeImage did not count. The count is then xMemory's for an RGB
// prediction, placeImage's plus 4*width*height. result calls it before it
// allocates the image (and before convertToRGB's own error, as the limit
// at the first SOS marker comes before the errors of the scans), so that
// the limit still stops the decode before it allocates what it bounds.
func (x *extState) lateRGBCheck(d *decoder) error {
	max := x.limits.MaxMemory
	if max <= 0 || x.pred == XColorRGB || x.mode == xModePacked {
		// No limit; the RGBA was counted; or the output is packed, which
		// counts four bytes per pixel whatever the type.
		return nil
	}
	if n := x.memory + 4*int64(d.width)*int64(d.height); n > max {
		return &XLimitError{Limit: "MaxMemory", Value: n, Max: max}
	}
	return nil
}

// placeImage is the makeImg hook (H4): it checks MaxMemory and puts the
// planes where the call wants them. Decode's new image (and that of a dst
// of another type) comes from decoder.makeImg, so that it is exactly
// Decode's. DecodeIntoNative's dst lends its planes to a Gray or YCbCr
// image; the planes of a frame that decodes to RGBA or CMYK, and those of
// a packed call, are scratch, kept between decodes. Reused memory is
// cleared where the decode might not write (xFull).
func (x *extState) placeImage(d *decoder, mxx, myy int) error {
	l := d.layout(mxx, myy)
	pred := xPredict(d)
	x.pred, x.memory = pred, 0
	if max := x.limits.MaxMemory; max > 0 {
		n := xMemory(d, l, mxx, myy, pred, x.mode == xModePacked)
		if n > max {
			return &XLimitError{Limit: "MaxMemory", Value: n, Max: max}
		}
		x.memory = n
	}

	var dstGray *image.Gray
	var dstYCbCr *image.YCbCr
	if x.mode == xModeNative {
		switch m := x.dst.(type) {
		case *image.Gray:
			dstGray, x.useDst = m, pred == XColorGray
		case *image.YCbCr:
			dstYCbCr, x.useDst = m, pred == XColorYCbCr
		case *image.RGBA:
			x.useDst = pred == XColorRGB
		case *image.CMYK:
			x.useDst = pred == XColorCMYK
		}
	}
	switch {
	case x.mode != xModePacked && !x.useDst && (pred == XColorGray || pred == XColorYCbCr):
		d.makeImg(mxx, myy)
		x.planes = xPlanesCore
		return nil
	case x.useDst && (pred == XColorGray || pred == XColorYCbCr):
		x.planes = xPlanesDst
	default:
		x.planes = xPlanesScratch
	}
	full := xFull(d)
	empty := d.width == 0 || d.height == 0
	// The images are those of makeImg: the SubImage at (0, 0) of the
	// frame's size of an image of l's padded size, so planes of the
	// padded length, and nothing for an empty frame.
	rect := image.Rectangle{Max: image.Point{d.width, d.height}}

	if d.nComp == 1 {
		x.gray = image.Gray{}
		if !empty {
			n := l.w * l.h
			var pix []byte
			if x.planes == xPlanesDst {
				pix = x.reuse(dstGray.Pix, n, full)
			} else {
				pix = x.scratch(0, n, full)
			}
			x.gray = image.Gray{Pix: pix, Stride: l.w, Rect: rect}
		}
		d.img1 = &x.gray
		return nil
	}

	d.flex = l.flex
	x.ycc = image.YCbCr{SubsampleRatio: l.ratio}
	if !empty {
		cw, ch := xYCbCrSize(l.w, l.h, l.ratio)
		ny, nc := l.w*l.h, cw*ch
		var y, cb, cr []byte
		if x.planes == xPlanesDst {
			y = x.reuse(dstYCbCr.Y, ny, full)
			cb = x.reuse(dstYCbCr.Cb, nc, full, y)
			cr = x.reuse(dstYCbCr.Cr, nc, full, y, cb)
		} else {
			y, cb, cr = x.scratch(0, ny, full), x.scratch(1, nc, full), x.scratch(2, nc, full)
		}
		x.ycc = image.YCbCr{
			Y: y, Cb: cb, Cr: cr,
			SubsampleRatio: l.ratio,
			YStride:        l.w,
			CStride:        cw,
			Rect:           rect,
		}
	}
	d.img3 = &x.ycc
	if d.nComp == 4 {
		// Never nil, as makeImg's: decode tells a 4-component frame by a
		// non-nil fourth plane, empty or not.
		d.blackPix = x.scratch(3, l.blackStride*l.blackRows, full)
		d.blackStride = l.blackStride
	}
	return nil
}

// coeffBuffer is the coeffs hook (H5): the coefficients of component ci,
// n blocks, from memory that x keeps, cleared as a new allocation is, and
// the component's mask with them, cleared and valid: the state that
// decScanProg gives a mask it allocates at the component's first AC
// scan, and no scan reads the mask before that one.
func (x *extState) coeffBuffer(d *decoder, ci, n int) []block {
	c := x.coef[ci]
	if cap(c) >= n {
		c = c[:n]
		clear(c)
	} else {
		c = make([]block, n)
		x.coef[ci] = c
	}
	nz := x.nz[ci]
	if cap(nz) >= n {
		nz = nz[:n]
		clear(nz)
	} else {
		nz = make([]uint64, n)
		x.nz[ci] = nz
	}
	d.decNZ[ci], d.decNZValid[ci] = nz, true
	return c
}

// scratch returns n bytes of the kept plane i, cleared unless full,
// growing it if it is short (new memory needs no clearing). The result is
// never nil (see placeImage's fourth plane).
func (s *xDecState) scratch(i, n int, full bool) []byte {
	p := s.pl[i]
	if p != nil && cap(p) >= n {
		p = p[:n]
		if !full {
			clear(p)
		}
		return p
	}
	p = make([]byte, n)
	s.pl[i] = p
	return p
}

// reuse returns p[:n] for a plane of DecodeIntoNative's dst if xFit allows
// it, cleared unless full; otherwise new memory.
func (s *xDecState) reuse(p []byte, n int, full bool, taken ...[]byte) []byte {
	if q := xFit(p, n, s.data, taken...); q != nil {
		if !full {
			clear(q)
		}
		return q
	}
	return make([]byte, n)
}
