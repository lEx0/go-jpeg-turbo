// The MIT License (MIT)
//
// Copyright (c) 2019 Amangeldy Kadyl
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

package ctxio

import (
	"context"
	"io"
	"os"
)

const (
	// initialReadSize is the first allocation for a reader of unknown size.
	initialReadSize = 64 << 10
	// maxHint is the size from which Len and Stat are not trusted for the
	// first allocation: such a reader is read like one of unknown size.
	maxHint = 1 << 30
)

// ReadAll reads r to EOF and returns the bytes read. When the size is known
// in advance (a reader with a Len method, such as bytes.Reader,
// bytes.Buffer and strings.Reader, or a regular file) and below 1 GiB, the
// buffer is allocated once, with one spare byte so that the Read that
// returns io.EOF needs no growth. Otherwise (the bufio.Reader of
// image.Decode, network bodies) the first buffer holds 64 KiB, and a buffer
// that fills up doubles.
//
// The bytes go to buf's memory (from buf[:0]) when its capacity is enough:
// at least the known size plus one byte, or any capacity for a reader of
// unknown size, which then grows from it. So a caller that passes its
// previous result as buf reads inputs no larger than the earlier ones
// without allocating. buf's memory is not written when a new buffer is
// allocated instead.
//
// ctx, which may be nil, is checked before each Read and after each
// allocation: once it is done, ReadAll returns ctx.Err() itself (not
// wrapped) without reading or allocating anything more; a ctx done on
// entry stops it before r is used at all. A ctx whose Done method returns
// nil is never checked, since it cannot be done. When a Read fails with ctx
// done by then, ReadAll returns ctx.Err() instead of the error of the
// Read, which the cancellation may have caused (a request body closed
// with its context). A Read that returns io.EOF ends the input even if ctx
// is done by then. Without a ctx, a *Reader is unwrapped (see Reader).
//
// Every other error of r, io.ErrUnexpectedEOF included, is returned as is.
// On an error, the bytes read before it are returned with it, in buf's
// memory or a new buffer as above.
//
// ReadAll is the readAll of go-webp v2.1.0 (decoder/decoder.go:182) without
// what is specific to WebP: the size hint of the RIFF header (a JPEG
// declares no size: go-webp's first buffer for a reader of unknown size
// is the declared size up to 64 KiB, here always 64 KiB, and readGrowth,
// which bounds each growth towards the declared size, goes), the stop as
// soon as the bytes read show that the input is not valid
// (container.GetFeaturesPrefix, which also made it read the first 12
// bytes of a regular file before allocating; a JPEG prefix rarely proves
// that before its first SOS), and the end of the input at an
// io.ErrUnexpectedEOF in the 12-byte RIFF header (go-webp's compatibility
// with its io.ReadFull of that header). It returns ctx.Err() where
// go-webp returns its abortError, and takes buf, which go-webp does not.
func ReadAll(ctx context.Context, r io.Reader, buf []byte) ([]byte, error) {
	if cr, ok := r.(*Reader); ok && ctx == nil {
		ctx, r = cr.Ctx, cr.R
	}
	if ctx != nil && ctx.Done() == nil {
		ctx = nil
	}
	b := buf[:0]
	if err := ctxErr(ctx); err != nil {
		return b, err
	}
	n, known := 0, false
	switch v := r.(type) {
	case interface{ Len() int }:
		n, known = v.Len(), true
	case *os.File:
		if fi, err := v.Stat(); err == nil && fi.Mode().IsRegular() && fi.Size() < maxHint {
			n, known = int(fi.Size()), true
		}
	}
	switch {
	case known && n >= 0 && n < maxHint:
		if cap(b) <= n {
			b = make([]byte, 0, n+1)
		}
	case cap(b) == 0:
		b = make([]byte, 0, initialReadSize+1)
	}
	return readFull(ctx, r, b)
}

// readFull appends the rest of r to b, doubling b when it is full. See
// ReadAll for ctx.
func readFull(ctx context.Context, r io.Reader, b []byte) ([]byte, error) {
	for {
		if err := ctxErr(ctx); err != nil {
			return b, err
		}
		if len(b) == cap(b) {
			nb := make([]byte, len(b), max(2*cap(b), len(b)+512))
			copy(nb, b)
			b = nb
			// The allocation may have taken a while.
			if err := ctxErr(ctx); err != nil {
				return b, err
			}
		}
		m, err := r.Read(b[len(b):cap(b)])
		b = b[:len(b)+m]
		if err == io.EOF {
			return b, nil
		}
		if err != nil {
			if cerr := ctxErr(ctx); cerr != nil {
				return b, cerr
			}
			return b, err
		}
	}
}

// ctxErr returns ctx.Err(), or nil for a nil ctx.
func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}
