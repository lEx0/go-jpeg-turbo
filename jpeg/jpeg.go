// Copyright 2009 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package jpeg implements a JPEG image decoder and encoder.
//
// JPEG is defined in ITU-T T.81: https://www.w3.org/Graphics/JPEG/itu-t81.pdf.
package jpeg

// The decoder and the encoder are in internal/jpeg, so that other packages
// of this module can use them without registering a second "jpeg" format
// with package image, and without making their own code reachable from
// programs that import only this package. This package re-exports that
// API and nothing else. The error types are aliases, so that Decode
// returns errors of the types declared here; their documentation spells
// out the methods, which go doc does not show for an alias. Options and
// Reader are declared here as image/jpeg declares them, so that go doc
// shows Options' field and Reader's methods and Options belongs to this
// package, as in image/jpeg; Encode converts *Options to internal/jpeg's,
// which has the same underlying type, so the conversion costs nothing. The
// functions are one-line wrappers, which cost at most one more function
// call.

import (
	"image"
	"io"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
)

// A FormatError reports that the input is not a valid JPEG.
//
// It is a string with an Error method, as in [image/jpeg]:
//
//	type FormatError string
//	func (e FormatError) Error() string
type FormatError = core.FormatError

// An UnsupportedError reports that the input uses a valid but unimplemented JPEG feature.
//
// It is a string with an Error method, as in [image/jpeg]:
//
//	type UnsupportedError string
//	func (e UnsupportedError) Error() string
type UnsupportedError = core.UnsupportedError

// Deprecated: Reader is not used by the [image/jpeg] package and should
// not be used by others. It is kept for compatibility.
type Reader interface {
	io.ByteReader
	io.Reader
}

// The value is written out rather than defined as core.DefaultQuality, so
// that the documentation shows it; TestDefaultQuality checks that the two
// agree.

// DefaultQuality is the default quality encoding parameter.
const DefaultQuality = 75

// Options are the encoding parameters.
// Quality ranges from 1 to 100 inclusive, higher is better.
type Options struct {
	Quality int
}

// Decode reads a JPEG image from r and returns it as an [image.Image].
func Decode(r io.Reader) (image.Image, error) {
	return core.Decode(r)
}

// DecodeConfig returns the color model and dimensions of a JPEG image without
// decoding the entire image.
func DecodeConfig(r io.Reader) (image.Config, error) {
	return core.DecodeConfig(r)
}

// Encode writes the Image m to w in JPEG 4:2:0 baseline format with the given
// options. Default parameters are used if a nil *[Options] is passed.
func Encode(w io.Writer, m image.Image, o *Options) error {
	return core.Encode(w, m, (*core.Options)(o))
}

func init() {
	image.RegisterFormat("jpeg", "\xff\xd8", core.Decode, core.DecodeConfig)
}
