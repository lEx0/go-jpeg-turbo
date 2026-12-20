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

package jpegdec

import (
	"context"
	"image"
	"io"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio"
	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
)

// A Decoder decodes one input, set by NewDecoder, NewDecoderBytes, Reset
// or ResetBytes, as many times as it is asked to, and keeps its memory
// between calls and inputs: the copy of the input that NewDecoder and
// Reset read, the coefficients of progressive frames, and the planes that
// DecodeInto and DecodeIntoRGBA, and the decodes of RGB and four-component
// frames, convert from. Once warm, Reset (from a reader whose input fits
// in the memory kept from earlier inputs) or ResetBytes, followed by
// DecodeIntoNative, DecodeInto or DecodeIntoRGBA into the result of the
// same call for an earlier input of the same layout, allocates nothing
// without UseThreads. The same layout is the same width, height, colour
// space, sampling factors and kind of frame (baseline or progressive), as
// the same input decoded again or the frames of a video have: an input of
// another layout may need planes or coefficients of other sizes, even
// for an image of the same type and size. Decode returns a new image on
// every call; UseThreads adds a few allocations per helper.
//
// The memory stays with the Decoder until it is dropped. For a 4:2:0
// image it is about 1.5 bytes per pixel of planes where they are not
// dst's (DecodeInto, DecodeIntoRGBA), 6.2 bytes per pixel of coefficients
// for a progressive one, and the copy of the input.
//
// The zero Decoder is ready to use, with zero Options and an empty input.
// A Decoder is not safe for concurrent use.
type Decoder struct {
	x *core.XDecoder

	// GetFeatures' result for the current input, once computed.
	feat    Features
	featErr error
	featOK  bool
}

// newDecoder returns a Decoder with the options o stands for, or the
// error of invalid options.
func newDecoder(o *Options) (*Decoder, error) {
	opts, err := o.check()
	if err != nil {
		return nil, err
	}
	d := &Decoder{x: core.NewXDecoder()}
	d.setOptions(opts)
	return d, nil
}

// setOptions makes o the options of d's decodes. Upsampling has one
// valid value so far (Nearest), the internal decoder's.
func (d *Decoder) setOptions(o Options) {
	d.x.SetLimits(core.XLimits{MaxPixels: o.Limits.MaxPixels, MaxMemory: o.Limits.MaxMemory})
	d.x.SetUseThreads(o.UseThreads)
}

// init gives the zero Decoder its internal decoder.
func (d *Decoder) init() {
	if d.x == nil {
		d.x = core.NewXDecoder()
	}
}

// NewDecoder returns a Decoder of the input that r holds. It reads r to
// EOF before it returns: jpeg.Decode stops reading at most 4 KB past the
// EOI marker, but NewDecoder consumes any bytes that follow, and fails if
// reading them fails. Its only errors are those of invalid options (which
// match ErrOptions; r is not read then) and those of r (any error but
// io.EOF, which ends the input): the headers are parsed when a method
// needs them.
//
// r is read into one buffer, allocated once when its size is known in
// advance and below 1 GiB (a reader with a Len method, such as
// *bytes.Reader, or a regular *os.File), and otherwise starting at 64 KiB
// and doubling as it fills. To decode a []byte without a copy, use
// NewDecoderBytes. options may be nil.
func NewDecoder(r io.Reader, options *Options) (*Decoder, error) {
	d, err := newDecoder(options)
	if err != nil {
		return nil, err
	}
	if err := d.Reset(r); err != nil {
		return nil, err
	}
	return d, nil
}

// NewDecoderBytes returns a Decoder of the input data, which it decodes in
// place: data is never written, not even through a destination that shares
// its memory (see DecodeIntoNative and DecodeInto), and may be shared by
// several Decoders and goroutines, but it must not change while a Decoder
// that reads it is in use: until its last call has returned and it has
// been given another input, or dropped. Its only errors are those of
// invalid options (which match ErrOptions). options may be nil.
func NewDecoderBytes(data []byte, options *Options) (*Decoder, error) {
	d, err := newDecoder(options)
	if err != nil {
		return nil, err
	}
	d.ResetBytes(data)
	return d, nil
}

// Reset makes the input that r holds the input of d, as NewDecoder does,
// keeping d's options and memory: the input is read into the memory of
// the earlier inputs that Reset read when it fits. It returns the error of
// r, and every decode of d returns that error until the next Reset or
// ResetBytes: a Decoder that holds its whole input cannot tell where
// jpeg.Decode would have stopped reading. If r panics, the panic goes on
// to the caller and d is left with an empty input, as the zero Decoder
// has.
func (d *Decoder) Reset(r io.Reader) error {
	d.init()
	d.featOK = false
	return d.x.Reset(func(buf []byte) ([]byte, error) {
		return ctxio.ReadAll(noContext, r, buf)
	})
}

// ResetBytes makes data the input of d, as NewDecoderBytes does, keeping
// d's options and memory.
func (d *Decoder) ResetBytes(data []byte) {
	d.init()
	d.featOK = false
	d.x.ResetBytes(data)
}

// GetFeatures parses the input up to its first SOS marker and returns the
// frame that it describes. It fails exactly when jpeg.Decode fails before
// that marker, or at it for want of a SOF segment ("missing SOF marker"),
// or, when the input has no SOS marker, with jpeg.Decode's error; the
// error is jpeg.Decode's (or Reset's). The header of the first scan is
// left to the decode, which may still fail there. Limits do not apply:
// GetFeatures allocates nothing. The result is kept until the next Reset
// or ResetBytes.
func (d *Decoder) GetFeatures() (Features, error) {
	d.init()
	if !d.featOK {
		f, err := d.x.Features()
		d.feat, d.featErr, d.featOK = features(f), convErr(err), true
	}
	return d.feat, d.featErr
}

// Decode returns what jpeg.Decode returns for the input: a new image,
// reflect.DeepEqual to jpeg.Decode's, or jpeg.Decode's error, unless a
// limit is exceeded (a *LimitError) or Reset failed (its error).
func (d *Decoder) Decode() (image.Image, error) {
	d.init()
	m, err := d.x.Decode(noContext)
	return m, convErr(err)
}

// DecodeContext is Decode under ctx, which must not be nil (it panics on
// a nil ctx). If ctx is done when DecodeContext is called, it returns
// ctx.Err() without decoding, before the error of a failed Reset;
// otherwise the decode checks ctx at least before every 4 KB of input that
// it reads, and once a check finds ctx done, DecodeContext returns
// ctx.Err() itself (not wrapped), once the helper goroutines of the call
// have exited. Otherwise its result is Decode's. A ctx whose Done method
// returns nil is never checked.
func (d *Decoder) DecodeContext(ctx context.Context) (image.Image, error) {
	needContext(ctx)
	d.init()
	m, err := d.x.Decode(ctx)
	return m, convErr(err)
}

// DecodeIntoNative is Decode into the memory of dst, which may be nil or
// the image of an earlier call.
//
// The type of the image is predicted at the first SOS marker: *image.Gray
// for one component, *image.YCbCr or *image.RGBA for three (ColorYCbCr or
// ColorRGB in GetFeatures), *image.CMYK for four. If dst has that type,
// the image is decoded into its memory: each plane of an *image.Gray or
// *image.YCbCr whose capacity reaches the length of jpeg.Decode's plane
// (padded to whole MCUs) is resliced to that length, and the Pix of an
// *image.RGBA or *image.CMYK is used if its capacity reaches
// 4*width*height. A plane that is too short is replaced with new memory,
// as is one whose bytes would overlap another plane of dst or the input
// of NewDecoderBytes or ResetBytes (of a plane that shares memory with
// the input, only the bytes before the input count). On success dst is
// given jpeg.Decode's fields (Rect, strides, subsample ratio, and planes
// of jpeg.Decode's lengths, keeping the capacity of reused memory; a frame
// of zero width or height has nil planes, as jpeg.Decode's) and returned,
// reflect.DeepEqual to jpeg.Decode's image.
//
// A nil dst (or a nil pointer), or a dst of another type, gives a new
// image, as does an APP0 or APP14 segment after the first SOS marker that
// changes the type (after the decode has used dst's memory). On error
// dst's fields are unchanged, but the bytes in their capacity may have
// been overwritten. Do not pass a SubImage: its planes start at the
// sub-image's origin, so the decode would overwrite the rest of its
// parent. dst must not be used by other goroutines during the call.
func (d *Decoder) DecodeIntoNative(dst image.Image) (image.Image, error) {
	d.init()
	m, err := d.x.DecodeIntoNative(noContext, dst)
	return m, convErr(err)
}

// DecodeIntoNativeContext is DecodeIntoNative under ctx, as DecodeContext
// is Decode under ctx.
func (d *Decoder) DecodeIntoNativeContext(ctx context.Context, dst image.Image) (image.Image, error) {
	needContext(ctx)
	d.init()
	m, err := d.x.DecodeIntoNative(ctx, dst)
	return m, convErr(err)
}

// DecodeInto decodes the input into dst as packed, opaque NRGBA pixels
// (A = 255): the bytes that draw.Draw(dst, b, m, b.Min, draw.Src) writes
// into an *image.NRGBA of bounds b, for jpeg.Decode's image m and its
// bounds b, with jpeg.Decode's errors.
//
// dst is raw memory, as in go-webp's DecodeInto: its Rect and Stride are
// ignored. For an image of w x h pixels, if cap(dst.Pix) reaches 4*w*h
// (counting only the bytes before the input of NewDecoderBytes or
// ResetBytes when they share memory, which is never written), the pixels
// are written to dst.Pix[:4*w*h] without being cleared first; otherwise a
// new Pix is allocated. On success dst.Pix (keeping the capacity of
// reused memory), dst.Rect = m.Bounds() and dst.Stride =
// 4*m.Bounds().Dx() are set, as image.NewNRGBA(m.Bounds()) sets them:
// (0, 0)-(w, h) and 4*w, or the zero rectangle and 0 when w or h is 0
// (jpeg.Decode's image of an empty frame has the zero rectangle). Then dst
// is returned; a nil dst gives a new image. On error dst's fields are
// unchanged, but the bytes in cap(dst.Pix) may have been overwritten. Do
// not pass a SubImage; dst must not be used by other goroutines during the
// call.
func (d *Decoder) DecodeInto(dst *image.NRGBA) (*image.NRGBA, error) {
	d.init()
	m, err := d.x.DecodeInto(noContext, dst)
	return m, convErr(err)
}

// DecodeIntoContext is DecodeInto under ctx, as DecodeContext is Decode
// under ctx.
func (d *Decoder) DecodeIntoContext(ctx context.Context, dst *image.NRGBA) (*image.NRGBA, error) {
	needContext(ctx)
	d.init()
	m, err := d.x.DecodeInto(ctx, dst)
	return m, convErr(err)
}

// DecodeIntoRGBA is DecodeInto into an *image.RGBA: it writes the same
// bytes, as the pixels are opaque, under the same contract.
func (d *Decoder) DecodeIntoRGBA(dst *image.RGBA) (*image.RGBA, error) {
	d.init()
	m, err := d.x.DecodeIntoRGBA(noContext, dst)
	return m, convErr(err)
}

// DecodeIntoRGBAContext is DecodeIntoRGBA under ctx, as DecodeContext is
// Decode under ctx.
func (d *Decoder) DecodeIntoRGBAContext(ctx context.Context, dst *image.RGBA) (*image.RGBA, error) {
	needContext(ctx)
	d.init()
	m, err := d.x.DecodeIntoRGBA(ctx, dst)
	return m, convErr(err)
}
