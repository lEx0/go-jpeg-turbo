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

// Package jpegenc encodes like jpeg.Encode; nil or zero Options write
// jpeg.Encode(w, m, nil)'s bytes. Its options choose what jpeg.Encode does
// not let its callers choose (the chroma subsampling), and it adds what
// package jpeg cannot add without changing image/jpeg's API: encodes that
// stop when a context is done, appending to a byte slice, and an Encoder
// value that keeps an image and its options for repeated encodes.
//
// With Subsampling at SubsamplingAuto (or a subsampling that resolves to
// jpeg.Encode's choice for the image) the bytes, the errors and the panics
// are those of jpeg.Encode at the same quality, which are image/jpeg's
// (but where the module's README says otherwise: when the writer and the
// image would both panic, the image's panic may come first), except that
// a nil image is an error and not a panic.
// Any other subsampling writes the file that image/jpeg's encoder would
// write with those sampling factors: the same header segments (no JFIF
// APP0 segment, one DQT segment with jpeg.Encode's tables, the Huffman
// tables of Annex K.3), the factors in the SOF and SOS segments, and the
// chroma of each MCU averaged with image/jpeg's rounding.
//
// jpeg.Encode here is that of this module's package jpeg
// (github.com/lEx0/go-jpeg-turbo/jpeg), whose encoder, with its SIMD
// kernels, this package uses; a program that imports only package jpeg
// links none of this package's code. The scratch memory of the encodes is
// pooled: once it is warm, an encode allocates nothing but the error it
// may return and, in Append, the growth of a dst too short for the file.
// NewEncoder allocates the Encoder.
//
// The package is experimental until v0.3.0 of this module: its API may
// change in a minor release before then. Progressive encoding, optimised
// Huffman tables, restart intervals and metadata are planned and not here
// yet.
package jpegenc

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"sync"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
)

// Subsampling is the sampling of the chroma components of an encode. It
// is its own type, and not an image.YCbCrSubsampleRatio, because that
// type's zero value is 4:4:4 and this one's is jpeg.Encode's choice.
type Subsampling uint8

const (
	// SubsamplingAuto is jpeg.Encode's choice: 1 component (gray) for an
	// *image.Gray, 4:2:0 for any other image.
	SubsamplingAuto Subsampling = iota
	// Subsampling444 samples the chroma at full resolution.
	Subsampling444
	// Subsampling422 halves the horizontal resolution of the chroma.
	Subsampling422
	// Subsampling420 halves both resolutions of the chroma, as
	// jpeg.Encode does, but writes 3 components even for an *image.Gray.
	Subsampling420
	// Subsampling440 halves the vertical resolution of the chroma.
	Subsampling440
	// SubsamplingGray writes 1 component, the luma, from any image.
	SubsamplingGray
	// SubsamplingSource keeps the sampling of an *image.YCbCr whose
	// SubsampleRatio is 4:4:4, 4:2:2, 4:2:0 or 4:4:0, and is
	// SubsamplingAuto for any other image (including the other ratios and
	// *image.NYCbCrA).
	SubsamplingSource
)

// Options are the parameters of an encode. The zero value, like a nil
// *Options, gives jpeg.Encode(w, m, nil)'s bytes.
type Options struct {
	// Quality is 0 for jpeg.DefaultQuality (75), or from 1 to 100
	// inclusive, higher is better, as the Quality of jpeg.Options. Any
	// other value fails NewEncoder, Encode and EncodeContext (jpeg.Encode
	// clips it instead).
	Quality int
	// Subsampling chooses the sampling of the chroma; it must be one of
	// the constants above.
	Subsampling Subsampling
	// UseThreads lets an encode borrow helper goroutines from a budget
	// that this package shares with package jpegdec, without changing the
	// bytes it writes. This version has no threaded encoder yet: every
	// encode runs on the calling goroutine and UseThreads has no effect.
	UseThreads bool
}

var (
	// ErrOptions is wrapped by the errors of NewEncoder, Encode and
	// EncodeContext that report invalid Options; their message names the
	// field (test with errors.Is).
	ErrOptions = errors.New("jpegenc: invalid options")
	// ErrReleased is returned by the methods of an Encoder called once
	// its Release has begun, and by those of a zero Encoder.
	ErrReleased = errors.New("jpegenc: Encode called after Release")
)

// needContext panics if ctx is nil, with a message that says so, rather
// than deep in the encode where it would first use ctx. The *Context
// functions and methods require a context, as the standard library's do,
// and as jpegdec's do.
func needContext(ctx context.Context) {
	if ctx == nil {
		panic("jpegenc: nil Context")
	}
}

// errTooLarge is jpeg.Encode's error for an image whose width or height is
// 65536 or more.
var errTooLarge = errors.New("jpeg: image is too large to encode")

// options validates o and returns the codec's options.
func options(o *Options) (core.XEncOptions, error) {
	if o == nil {
		return core.XEncOptions{}, nil
	}
	if o.Quality < 0 || o.Quality > 100 {
		return core.XEncOptions{}, fmt.Errorf("%w: Quality %d is not 0 (the default) or in [1, 100]", ErrOptions, o.Quality)
	}
	if o.Subsampling > SubsamplingSource {
		return core.XEncOptions{}, fmt.Errorf("%w: Subsampling %d is not one of the Subsampling constants", ErrOptions, o.Subsampling)
	}
	// The constants have the values of internal/jpeg's
	// (TestSubsamplingValues).
	return core.XEncOptions{Quality: o.Quality, Subsampling: core.XSubsampling(o.Subsampling)}, nil
}

// check validates src and options as NewEncoder does.
func check(src image.Image, o *Options) (core.XEncOptions, error) {
	xo, err := options(o)
	if err != nil {
		return xo, err
	}
	if src == nil {
		return xo, errors.New("jpegenc: nil image")
	}
	if b := src.Bounds(); b.Dx() >= 1<<16 || b.Dy() >= 1<<16 {
		return xo, errTooLarge
	}
	return xo, nil
}

// Encoder encodes an image with a set of options, as many times as
// needed. It reads src in place when it encodes (unlike go-webp's
// encoder, which snapshots its source): src must not change while a call
// runs, and changing it between calls changes the output. An Encoder is
// safe for concurrent use; the scratch memory of an encode is per call and
// pooled. Make one with NewEncoder; the methods of a zero Encoder return
// ErrReleased.
type Encoder struct {
	// mu guards calls, released and src.
	mu sync.Mutex
	// idle, on mu, is signalled when the last call in progress returns
	// once released is set, for Release to stop waiting.
	idle sync.Cond
	// calls is the number of calls in progress.
	calls int
	// released is set when Release begins; src is nil once it returns
	// (and in a zero Encoder).
	released bool
	src      image.Image
	o        core.XEncOptions
}

// NewEncoder returns an Encoder of src with options (nil for the zero
// Options), which it copies. It fails, with an error that wraps ErrOptions,
// if options are invalid; if src is nil; and, with jpeg.Encode's error,
// if src is 65536 pixels wide or high or more.
func NewEncoder(src image.Image, options *Options) (*Encoder, error) {
	o, err := check(src, options)
	if err != nil {
		return nil, err
	}
	e := &Encoder{src: src, o: o}
	e.idle.L = &e.mu
	return e, nil
}

// begin counts a call in progress and returns the image to encode, or
// returns nil, counting nothing, once Release has begun. A call that got
// the image must call end when it returns.
//
// A count and a condition, and not a sync.RWMutex held for reading by
// every call: the image's methods and w's run inside a call, and one of
// them may call the Encoder again; a read lock taken there while Release
// waits for the write lock would wait for Release, which waits for the
// outer call. Here that inner call returns ErrReleased.
func (e *Encoder) begin() image.Image {
	e.mu.Lock()
	src := e.src
	if e.released {
		src = nil
	}
	if src != nil {
		e.calls++
	}
	e.mu.Unlock()
	return src
}

// end ends a call that begin counted.
func (e *Encoder) end() {
	e.mu.Lock()
	e.calls--
	if e.calls == 0 && e.released {
		e.idle.Broadcast()
	}
	e.mu.Unlock()
}

// Encode writes the image to w as a JPEG file. The number and the sizes of
// the Writes are unspecified, and on error w may hold a prefix of the
// file. A w that has Flush and WriteByte methods, as a *bufio.Writer has,
// is flushed at the end, as jpeg.Encode flushes it.
func (e *Encoder) Encode(w io.Writer) error {
	return e.EncodeContext(context.Background(), w)
}

// EncodeContext is Encode, but gives up when ctx is done: after the check
// for ErrReleased, it checks ctx before it writes anything and then at
// least once per strip of 8 or 16 rows of pixels, and once it observes
// the cancellation it returns ctx.Err(), unwrapped, without writing more
// (w may hold a prefix of the file, and a buffered w is not flushed). A
// ctx whose Done method returns nil (context.Background, for example) is
// never checked. ctx must be non-nil: EncodeContext panics on a nil ctx.
func (e *Encoder) EncodeContext(ctx context.Context, w io.Writer) error {
	needContext(ctx)
	src := e.begin()
	if src == nil {
		return ErrReleased
	}
	defer e.end()
	return core.XEncode(ctx, w, src, &e.o)
}

// Append appends the bytes that Encode writes to dst and returns the
// extended slice. Apart from the pooled scratch memory of an encode, it
// allocates only if cap(dst) is too short for the file, and then grows
// the slice as append does. On error it returns dst itself, but the bytes
// of dst's spare capacity, past len(dst), may have been overwritten.
func (e *Encoder) Append(dst []byte) ([]byte, error) {
	return e.AppendContext(context.Background(), dst)
}

// AppendContext is Append, but gives up when ctx is done, as
// EncodeContext does; it then returns dst and ctx.Err(), unwrapped.
func (e *Encoder) AppendContext(ctx context.Context, dst []byte) ([]byte, error) {
	needContext(ctx)
	src := e.begin()
	if src == nil {
		return dst, ErrReleased
	}
	defer e.end()
	return core.XAppend(ctx, dst, src, &e.o)
}

// Release waits for the calls in progress on other goroutines to return,
// then drops the Encoder's reference to its image; calls that begin after
// Release has begun return ErrReleased. Calling it is optional (an Encoder
// holds no other resources), and it may be called more than once,
// concurrently, and on a nil *Encoder. It must not be called from inside a
// call of the same Encoder (by the image's methods or w's), which it would
// wait for forever.
func (e *Encoder) Release() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.released = true
	for e.calls > 0 {
		e.idle.Wait()
	}
	e.src = nil
	e.mu.Unlock()
}

// Encode writes src to w as a JPEG file with options (nil for the zero
// Options), as NewEncoder(src, options) and its Encode would, without
// allocating the Encoder.
func Encode(w io.Writer, src image.Image, options *Options) error {
	return EncodeContext(context.Background(), w, src, options)
}

// EncodeContext is Encode, but gives up when ctx is done, as
// Encoder.EncodeContext does. Invalid options, a nil image and one too
// large to encode are reported first, as Encode reports them, whatever
// ctx. ctx must be non-nil: EncodeContext panics on a nil ctx.
func EncodeContext(ctx context.Context, w io.Writer, src image.Image, options *Options) error {
	needContext(ctx)
	o, err := check(src, options)
	if err != nil {
		return err
	}
	return core.XEncode(ctx, w, src, &o)
}
