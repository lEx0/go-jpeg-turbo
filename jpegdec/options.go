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
	"errors"
	"fmt"
)

// Options are the decoding parameters. The zero value, and a nil *Options,
// decode as jpeg.Decode does: on the calling goroutine, with no limits.
// NewDecoder, NewDecoderBytes and the package functions copy the options;
// changing them afterwards has no effect.
type Options struct {
	// UseThreads lets a decode borrow idle helper goroutines from a
	// process-wide budget of GOMAXPROCS-1 helpers (GOMAXPROCS as it is at
	// each call), which jpegdec shares with jpegenc and not with other
	// libraries. A decode never waits for a helper: when none is free, it
	// does the work itself. Images and errors are those of the decode
	// without UseThreads, for any budget, GOMAXPROCS and schedule; only a
	// cancelled context can end a call differently (see
	// Decoder.DecodeContext). Which stages use helpers, and from what
	// image size, is not specified and may change; small images decode on
	// the calling goroutine.
	UseThreads bool

	// Upsampling selects how DecodeInto and DecodeIntoRGBA fill in the
	// chroma of subsampled images; it does not apply to Decode and
	// DecodeIntoNative, which return the planes as they are.
	Upsampling Upsampling

	// Limits bound what one decode allocates; the zero value means no
	// limits.
	Limits Limits
}

// Upsampling is a way of filling in subsampled chroma (Options.Upsampling).
type Upsampling uint8

const (
	// Nearest gives each pixel the chroma sample that covers it: the
	// bytes that draw.Draw(dst, b, m, b.Min, draw.Src) writes into an
	// *image.NRGBA or *image.RGBA of bounds b, for jpeg.Decode's image m
	// and its bounds b.
	Nearest Upsampling = iota
	// Fancy is libjpeg-turbo's triangle filter for 4:2:2, 4:2:0 and 4:4:0
	// chroma. It is not implemented yet: NewDecoder, NewDecoderBytes and
	// the package functions reject it with an error that matches
	// ErrOptions.
	Fancy
)

// Limits bound what one decode allocates, for untrusted input. A zero
// field means no limit; a negative one is invalid (an error that matches
// ErrOptions). A value equal to a limit passes. A decode that exceeds a
// limit returns a *LimitError before it allocates what the limit bounds;
// an input that jpeg.Decode rejects before the point where a limit is
// checked returns jpeg.Decode's error, as without limits.
//
// The input itself is not bounded: NewDecoder, Reset and the package
// functions read it whole into memory before decoding it. Bound it at its
// source (io.LimitReader, http.MaxBytesReader).
//
// There is no limit on the number of scans: every decode rejects a 101st
// scan with jpeg.Decode's UnsupportedError("too many scans"), and the
// successive approximation bits of a scan (Ah and Al at most 13) bound
// the refinements of each coefficient.
//
// For untrusted input, Limits{MaxPixels: 1 << 28, MaxMemory: 2 << 30} is
// a reasonable start.
type Limits struct {
	// MaxPixels is compared with width*height as soon as the SOF segment
	// has been read and found valid, before anything of the frame is
	// allocated.
	MaxPixels int64
	// MaxMemory is compared at the first SOS marker, once the scan header
	// has passed jpeg.Decode's checks and before any plane or coefficient
	// memory is allocated, with the sum of:
	//   - the planes of the frame, padded to whole MCUs as jpeg.Decode
	//     pads them: one for gray, Y and the two chroma planes at their
	//     subsampled size for three or four components, and the fourth
	//     plane of a four-component frame;
	//   - 264 bytes (coefficients and a mask) per block of every component
	//     of a progressive frame, an upper bound: only the components that
	//     a scan names get coefficients;
	//   - 4*width*height for an output of four bytes per pixel: that of
	//     DecodeInto and DecodeIntoRGBA, and the *image.RGBA or
	//     *image.CMYK that an RGB or four-component frame decodes to.
	// The count depends on the frame and the call only: memory that the
	// Decoder or dst already holds counts as if it were new. A
	// three-component frame that an APP0 or APP14 segment after the first
	// SOS marker makes RGB (GetFeatures says ColorYCbCr, jpeg.Decode
	// returns an *image.RGBA) needs that *image.RGBA as well: Decode and
	// DecodeIntoNative compare the limit again at the end of the decode,
	// with the count above plus 4*width*height, before they allocate it.
	MaxMemory int64
}

// ErrOptions is matched, with errors.Is, by the errors of invalid
// Options; their message names the field.
var ErrOptions = errors.New("jpegdec: invalid options")

// check returns the options that o stands for (a nil o is the zero
// Options), or an error that wraps ErrOptions.
func (o *Options) check() (Options, error) {
	if o == nil {
		return Options{}, nil
	}
	switch {
	case o.Limits.MaxPixels < 0:
		return Options{}, fmt.Errorf("%w: Limits.MaxPixels is negative (%d)", ErrOptions, o.Limits.MaxPixels)
	case o.Limits.MaxMemory < 0:
		return Options{}, fmt.Errorf("%w: Limits.MaxMemory is negative (%d)", ErrOptions, o.Limits.MaxMemory)
	}
	switch o.Upsampling {
	case Nearest:
	case Fancy:
		return Options{}, fmt.Errorf("%w: Upsampling Fancy is not implemented yet", ErrOptions)
	default:
		return Options{}, fmt.Errorf("%w: Upsampling(%d) is not a valid value", ErrOptions, o.Upsampling)
	}
	return *o, nil
}
