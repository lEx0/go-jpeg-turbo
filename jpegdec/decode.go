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

	"github.com/lEx0/go-jpeg-turbo/internal/bufpool"
	"github.com/lEx0/go-jpeg-turbo/internal/ctxio"
	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
)

// The package functions decode with Decoders from pool, so that their
// memory (the copy of the input, coefficients and planes; see Decoder) is
// reused from call to call. internal/bufpool charges each pooled Decoder
// with the bytes it holds against the process-wide budget of
// internal/bufpool (256 MiB by default, an eighth of the Go memory limit
// when that is lower), drops the Decoders that do not fit, and those that stay unused
// for 15 s at the next garbage collection.
var pool bufpool.List[*Decoder]

// noContext is the context of the calls that take none: nil, which
// internal/ctxio and the internal decoder never check. The *Context
// functions and methods require a non-nil ctx (needContext).
var noContext context.Context

// needContext panics if ctx is nil. The *Context functions and methods
// require a context, as the standard library's do, and jpegenc's panic on
// a nil one; without the check a nil ctx would pass here as no context
// at all, which would hide the caller's bug until it calls jpegenc.
func needContext(ctx context.Context) {
	if ctx == nil {
		panic("jpegdec: nil Context")
	}
}

// borrow returns a Decoder from pool, or a new one, with the options that
// o stands for and the input that r holds, read under ctx (nil: never
// checked).
func borrow(ctx context.Context, r io.Reader, o *Options) (*Decoder, error) {
	opts, err := o.check()
	if err != nil {
		return nil, err
	}
	d, ok := pool.Get(nil)
	if !ok {
		d = &Decoder{x: core.NewXDecoder()}
	}
	d.setOptions(opts)
	err = d.x.Reset(func(buf []byte) ([]byte, error) {
		return ctxio.ReadAll(ctx, r, buf)
	})
	if err != nil {
		giveBack(d)
		return nil, err
	}
	return d, nil
}

// giveBack returns d to pool, without the input (which stays in its
// memory) or an error of r.
func giveBack(d *Decoder) {
	d.x.ResetBytes(nil)
	pool.Put(d, d.x.Retained())
}

// Decode reads r to EOF and returns what jpeg.Decode returns for its bytes,
// as Decoder.Decode does: it is NewDecoder(r, options) followed by Decode,
// with a pooled Decoder. It is safe for concurrent use. options may be
// nil.
func Decode(r io.Reader, options *Options) (image.Image, error) {
	return decode(noContext, r, options)
}

// DecodeContext is Decode under ctx, which must not be nil (it panics on
// a nil ctx). Invalid options are reported first; then, if ctx is done
// when it is called, it returns ctx.Err() before reading r; otherwise it
// checks ctx before every Read of r, and the decode checks it as
// Decoder.DecodeContext does. Once a check finds ctx done, it returns
// ctx.Err() itself (not wrapped), without reading r any further. A Read
// that is blocked in r is not interrupted: bound it at its source too
// (http.NewRequestWithContext for a response body, or
// http.ResponseController.SetReadDeadline for a request body).
func DecodeContext(ctx context.Context, r io.Reader, options *Options) (image.Image, error) {
	needContext(ctx)
	return decode(ctx, r, options)
}

// decode is DecodeContext, with a nil ctx for no context.
func decode(ctx context.Context, r io.Reader, options *Options) (image.Image, error) {
	d, err := borrow(ctx, r, options)
	if err != nil {
		return nil, err
	}
	m, err := d.x.Decode(ctx)
	giveBack(d)
	return m, convErr(err)
}

// DecodeInto reads r to EOF and decodes its bytes into dst as
// Decoder.DecodeInto does, with a pooled Decoder. It is safe for
// concurrent use (with different dsts). options may be nil.
func DecodeInto(r io.Reader, dst *image.NRGBA, options *Options) (*image.NRGBA, error) {
	return decodeInto(noContext, r, dst, options)
}

// DecodeIntoContext is DecodeInto under ctx, as DecodeContext is Decode
// under ctx.
func DecodeIntoContext(ctx context.Context, r io.Reader, dst *image.NRGBA, options *Options) (*image.NRGBA, error) {
	needContext(ctx)
	return decodeInto(ctx, r, dst, options)
}

// decodeInto is DecodeIntoContext, with a nil ctx for no context.
func decodeInto(ctx context.Context, r io.Reader, dst *image.NRGBA, options *Options) (*image.NRGBA, error) {
	d, err := borrow(ctx, r, options)
	if err != nil {
		return nil, err
	}
	m, err := d.x.DecodeInto(ctx, dst)
	giveBack(d)
	return m, convErr(err)
}

// DecodeIntoNative reads r to EOF and decodes its bytes into dst as
// Decoder.DecodeIntoNative does, with a pooled Decoder. It is safe for
// concurrent use (with different dsts). options may be nil.
func DecodeIntoNative(r io.Reader, dst image.Image, options *Options) (image.Image, error) {
	return decodeIntoNative(noContext, r, dst, options)
}

// DecodeIntoNativeContext is DecodeIntoNative under ctx, as DecodeContext
// is Decode under ctx.
func DecodeIntoNativeContext(ctx context.Context, r io.Reader, dst image.Image, options *Options) (image.Image, error) {
	needContext(ctx)
	return decodeIntoNative(ctx, r, dst, options)
}

// decodeIntoNative is DecodeIntoNativeContext, with a nil ctx for no
// context.
func decodeIntoNative(ctx context.Context, r io.Reader, dst image.Image, options *Options) (image.Image, error) {
	d, err := borrow(ctx, r, options)
	if err != nil {
		return nil, err
	}
	m, err := d.x.DecodeIntoNative(ctx, dst)
	giveBack(d)
	return m, convErr(err)
}
