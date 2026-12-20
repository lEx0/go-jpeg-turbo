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

// Package jpegdec decodes JPEG images as jpeg.Decode does
// ([github.com/lEx0/go-jpeg-turbo/jpeg.Decode], which returns what
// image/jpeg's Decode returns), with reusable memory, limits for untrusted
// input, cancellation and opt-in helper goroutines.
//
// Every image that it returns is reflect.DeepEqual to the image that
// jpeg.Decode returns for the same bytes, and every error has the type and
// the text of jpeg.Decode's error, except for the errors that come from
// the call itself: an invalid option (ErrOptions), a limit (*LimitError),
// a cancelled context (its error), and an error of the reader, which is
// returned even where jpeg.Decode would have stopped reading before it.
// The options change only how a decode gets to the result: whether helper
// goroutines take part, and which memory it uses. DecodeInto and
// DecodeIntoRGBA return jpeg.Decode's image converted as draw.Draw
// converts it.
//
// A Decoder reads its whole input into memory (or uses a byte slice in
// place, with NewDecoderBytes), then decodes it on each call. Reset and
// ResetBytes give it the next input and keep its memory, so that a warm
// Decoder decodes an input of the same layout as the last (the frames of
// a video) into the previous result without allocating. The package
// functions borrow Decoders from a process-wide pool.
//
// The API follows the decoder of go-webp v2.1.0
// (github.com/kolesa-team/go-webp/v2/decoder): NewDecoder, NewDecoderBytes,
// Options.UseThreads, DecodeInto's contract and the *Context variants are
// shaped like it. It differs where JPEG or reuse call for it. A Decoder
// takes one input after another and keeps its memory, where go-webp's
// decodes only the input it was made for. NewDecoder parses no header and
// reads r to EOF even when its first bytes are not a JPEG; GetFeatures
// parses the headers, and fails with jpeg.Decode's error. Options.Limits
// bound what a decode allocates. Errors are jpeg.Decode's, not wrapped,
// and a call that its context stops returns ctx.Err() itself. The helpers
// of UseThreads come from a budget that jpegdec shares with jpegenc, not
// with go-webp.
//
// Importing jpegdec changes nothing in package jpeg, and registers no
// format with package image. The package is experimental until v0.3.0
// of this module: its API may change in a minor release before then.
package jpegdec

import (
	"errors"
	"image"
	"strconv"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
)

// A FormatError reports that the input is not a valid JPEG. It is
// jpeg.FormatError, the type of jpeg.Decode's errors, as in image/jpeg: a
// string with an Error method.
//
//	type FormatError string
//	func (e FormatError) Error() string
type FormatError = core.FormatError

// An UnsupportedError reports that the input uses a valid but
// unimplemented JPEG feature. It is jpeg.UnsupportedError, the type of
// jpeg.Decode's errors, as in image/jpeg: a string with an Error method.
//
//	type UnsupportedError string
//	func (e UnsupportedError) Error() string
type UnsupportedError = core.UnsupportedError

// ErrLimit is matched, with errors.Is, by every *LimitError.
var ErrLimit = errors.New("jpegdec: limit exceeded")

// A LimitError reports that a decode stopped at one of Options.Limits,
// before it allocated what the limit bounds.
type LimitError struct {
	Limit string // "MaxPixels" or "MaxMemory"
	Value int64  // width*height, or the bytes that MaxMemory counts
	Max   int64  // the limit
}

// Error returns "jpegdec: <Limit> limit exceeded (<Value> > <Max>)".
func (e *LimitError) Error() string {
	return "jpegdec: " + e.Limit + " limit exceeded (" + strconv.FormatInt(e.Value, 10) + " > " + strconv.FormatInt(e.Max, 10) + ")"
}

// Is reports whether target is ErrLimit.
func (e *LimitError) Is(target error) bool {
	return target == ErrLimit
}

// convErr returns err as package jpegdec returns it: the internal decoder's
// limit error as a *LimitError, any other error unchanged.
func convErr(err error) error {
	if e, ok := err.(*core.XLimitError); ok {
		return &LimitError{Limit: e.Limit, Value: e.Value, Max: e.Max}
	}
	return err
}

// ColorSpace is the colour space of a frame, which decides the type of the
// image that Decode returns.
type ColorSpace uint8

// The values of ColorSpace. They follow image/jpeg's rules: a
// three-component frame without a JFIF APP0 segment is RGB when an Adobe
// APP14 segment has transform 0, or when its components are named 'R',
// 'G' and 'B'; a four-component frame is YCCK when an Adobe APP14 segment
// has a transform other than 0. jpeg.Decode fails on a four-component
// frame without an APP14 segment.
const (
	ColorGray  ColorSpace = iota + 1 // one component: *image.Gray
	ColorYCbCr                       // three: *image.YCbCr
	ColorRGB                         // three, RGB: *image.RGBA
	ColorCMYK                        // four: *image.CMYK
	ColorYCCK                        // four, YCCK: *image.CMYK
)

// String returns the name of c without its prefix ("Gray", "YCbCr", "RGB",
// "CMYK", "YCCK"), or "ColorSpace(n)" for another value.
func (c ColorSpace) String() string {
	switch c {
	case ColorGray:
		return "Gray"
	case ColorYCbCr:
		return "YCbCr"
	case ColorRGB:
		return "RGB"
	case ColorCMYK:
		return "CMYK"
	case ColorYCCK:
		return "YCCK"
	}
	return "ColorSpace(" + strconv.Itoa(int(c)) + ")"
}

// Features describes the frame as it is known at the first SOS marker
// (Decoder.GetFeatures). An APP0 or APP14 segment after that marker can
// still change the colour space, and with it the type of Decode's image,
// as it can for jpeg.DecodeConfig.
type Features struct {
	// Width and Height are the dimensions of the frame, those of Decode's
	// image; either may be 0.
	Width, Height int
	// Components is the number of components: 1, 3 or 4.
	Components int
	// Factors are the sampling factors (horizontal, vertical) of each
	// component in the order of the SOF segment, as it declares them (a
	// one-component frame is decoded as 1x1 whatever it declares), and 0
	// past Components.
	Factors [4][2]uint8
	// Flex reports non-standard sampling of a three- or four-component
	// frame: Cb and Cr sampled differently, Y below the largest factors,
	// or ratios that image.YCbCrSubsampleRatio has no value for. Decode
	// returns 4:4:4 planes then, with the chroma replicated.
	Flex bool
	// ColorSpace is the colour space, as known at the first SOS marker.
	ColorSpace ColorSpace
	// Progressive reports a progressive frame (SOF2).
	Progressive bool
	// RestartInterval is the restart interval, in MCUs, in force at the
	// first SOS marker; 0 if there is none.
	RestartInterval int
}

// Ratio returns the subsample ratio of the *image.YCbCr that Decode
// returns, which it computes from Factors. For the Features of
// GetFeatures, ok is true exactly when ColorSpace is ColorYCbCr and Flex
// is false; otherwise, and for factors that no such frame has, Ratio
// returns (0, false).
func (f Features) Ratio() (r image.YCbCrSubsampleRatio, ok bool) {
	if f.ColorSpace != ColorYCbCr || f.Flex || f.Components != 3 {
		return 0, false
	}
	// The rule of the decoder's layout: the largest factors over the
	// sampling of Cb (which Flex says equals that of Cr, and that Y has
	// the largest factors).
	var maxH, maxV uint8
	for _, hv := range f.Factors[:3] {
		maxH, maxV = max(maxH, hv[0]), max(maxV, hv[1])
	}
	h, v := f.Factors[1][0], f.Factors[1][1]
	if h == 0 || v == 0 {
		return 0, false
	}
	switch (maxH/h)<<4 | maxV/v {
	case 0x11:
		return image.YCbCrSubsampleRatio444, true
	case 0x12:
		return image.YCbCrSubsampleRatio440, true
	case 0x21:
		return image.YCbCrSubsampleRatio422, true
	case 0x22:
		return image.YCbCrSubsampleRatio420, true
	case 0x41:
		return image.YCbCrSubsampleRatio411, true
	case 0x42:
		return image.YCbCrSubsampleRatio410, true
	}
	return 0, false
}

// features returns f as package jpegdec describes a frame. The colour
// spaces of the internal decoder have the values of ColorSpace
// (TestColorSpaceValues).
func features(f core.XFeatures) Features {
	return Features{
		Width: f.Width, Height: f.Height, Components: f.Components,
		Factors:         f.Factors,
		Flex:            f.Flex,
		ColorSpace:      ColorSpace(f.ColorSpace),
		Progressive:     f.Progressive,
		RestartInterval: f.RestartInterval,
	}
}
