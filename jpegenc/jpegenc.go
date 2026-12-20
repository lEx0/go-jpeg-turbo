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
// Without Progressive, with Subsampling at SubsamplingAuto (or a
// subsampling that resolves to jpeg.Encode's choice for the image) the
// bytes, the errors and the panics are those of jpeg.Encode at the same
// quality, which are image/jpeg's
// (but where the module's README says otherwise: when the writer and the
// image would both panic, the image's panic may come first), except that
// a nil image is an error and not a panic.
// Any other subsampling writes the file that image/jpeg's encoder would
// write with those sampling factors: the same header segments (no JFIF
// APP0 segment, one DQT segment with jpeg.Encode's tables, the Huffman
// tables of Annex K.3), the factors in the SOF and SOS segments, and the
// chroma of each MCU averaged with image/jpeg's rounding.
//
// Options.Progressive writes a progressive file instead (SOF2, with
// libjpeg's default scan script and a Huffman table optimised for each
// scan) of the same quantized coefficients: from its SOF2 marker to its
// end, the file is byte for byte what libjpeg-turbo 3.2.0's
// jpegtran -copy none -progressive makes of the file that the same
// options without Progressive write, wherever jpegtran makes a file (see
// Options.Progressive), and the segments before the SOF2 marker are that
// file's. A decoder gives the same samples for both files inside the
// image's bounds.
//
// The progressive code of this package (its scan coders, Huffman table
// generator and scan markers) follows libjpeg-turbo's and is distributed
// under the IJG License: every program that imports this package links
// it, whether or not it sets Progressive, and the documentation of such
// a program distributed as executable code only must state that "this
// software is based in part on the work of the Independent JPEG Group".
// The module's NOTICE file has the details. A program that imports only
// package jpeg or package jpegdec links none of it.
//
// jpeg.Encode here is that of this module's package jpeg
// (github.com/lEx0/go-jpeg-turbo/jpeg), whose encoder, with its SIMD
// kernels, this package uses; a program that imports only package jpeg
// links none of this package's code. The scratch memory of the encodes is
// pooled: once it is warm, an encode allocates nothing but the error it
// may return and, in Append, the growth of a dst too short for the file.
// A progressive encode takes its coefficient store and the buffer in
// which it builds the file from pools that share a budget of retained
// memory with package jpegdec's (256 MiB by default, 64 MiB on 32-bit
// platforms, or an eighth of the Go memory limit when that is lower): the
// next encode allocates again what the budget could not keep.
// NewEncoder allocates the Encoder.
//
// The package is experimental until v0.3.0 of this module: its API may
// change in a minor release before then. Optimised Huffman tables for
// sequential files, restart intervals and metadata are planned and not
// here yet.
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
	// encode, progressive or not, runs on the calling goroutine and
	// UseThreads has no effect.
	UseThreads bool

	// Progressive writes a progressive JPEG (SOF2) with libjpeg's default
	// scan script (jpeg_simple_progression: 10 scans for three components,
	// 6 for one) and a Huffman table optimised for every scan (the
	// standard tables cannot code progressive EOB runs). The quantized
	// coefficients are those of the encode without Progressive, so a
	// decoder gives the same samples everywhere inside the bounds (MCU
	// padding outside them may differ). The segments before the SOF2
	// marker are that encode's, and from the SOF2 marker to EOI the bytes
	// equal what libjpeg-turbo 3.2.0's jpegtran -copy none -progressive
	// writes for that encode wherever jpegtran writes a file. jpegtran
	// refuses images wider or higher than 65500 pixels (libjpeg's
	// JPEG_MAX_DIMENSION), which this encoder codes by the same rules, and
	// stops on some adversarial images whose scans count tens of millions
	// of symbols for one Huffman table, where this encoder still writes a
	// valid table. The whole image's coefficients are held while encoding
	// (about 2.1 bytes per pixel for gray, 3.2 for 4:2:0, 4.3 for 4:2:2
	// and 4:4:0, 6.4 for 4:4:4; pooled; see MaxMemory), and the file is
	// written with one Write once complete. An image with empty bounds is
	// written as without Progressive (a progressive stream would need
	// empty Huffman tables, which decoders reject). Progressive files are
	// larger than optimised sequential ones at very low quality and for
	// very small images.
	//
	// The image is read as without Progressive, in the same order, with
	// the same panics, and the errors that do not come from w or ctx are
	// the same, but for three cases.
	// A store larger than MaxMemory fails (ErrMemoryLimit). On 32-bit
	// platforms a store larger than the largest int cannot be held: unless
	// MaxMemory fails it first, the encode fails with jpeg.Encode's error
	// "image is too large to encode" before the image is read (4:4:4 from
	// about 18,350 pixels square, 4:2:0 from about 26,000), which
	// NewEncoder does not check. And where the encode without Progressive
	// runs image/jpeg's loops over the image's coordinates past the
	// largest int (possible only for bounds whose width or height
	// overflows an int or that end within 16 of the largest int; such an
	// encode does not end in practice unless the image panics), the
	// progressive encode fails with that error: before reading the image
	// if the width or height overflows, else where those loops first leave
	// the grid of the image's blocks.
	Progressive bool

	// MaxMemory bounds the coefficient store of a progressive encode, in
	// bytes; 0 means no limit, and a negative value fails NewEncoder,
	// Encode and EncodeContext. The store takes 136 bytes per 8x8 block of
	// every component, over whole MCUs (16x16 pixels for 4:2:0, 16x8 for
	// 4:2:2, 8x16 for 4:4:0, 8x8 for gray and 4:4:4). A store larger
	// than MaxMemory fails the encode with an error that matches
	// ErrMemoryLimit (errors.Is) and gives the store's size, before the
	// store is allocated, the image read or anything written; a size equal
	// to MaxMemory passes, as does any size when MaxMemory is 0 (on 32-bit
	// platforms, any size up to the largest int; see Progressive). Encodes
	// without Progressive hold a strip of rows of the image at a time, not
	// their coefficients, and ignore MaxMemory.
	MaxMemory int64
}

var (
	// ErrOptions is wrapped by the errors of NewEncoder, Encode and
	// EncodeContext that report invalid Options; their message names the
	// field (test with errors.Is).
	ErrOptions = errors.New("jpegenc: invalid options")
	// ErrReleased is returned by the methods of an Encoder called once
	// its Release has begun, and by those of a zero Encoder.
	ErrReleased = errors.New("jpegenc: Encode called after Release")
	// ErrMemoryLimit is wrapped by the error of a progressive encode
	// whose coefficient store would exceed Options.MaxMemory; its message
	// adds the store's size and the limit (test with errors.Is).
	ErrMemoryLimit = errors.New("jpegenc: coefficient store exceeds MaxMemory")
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

// config is what the encodes need of valid Options: the codec's options
// and, with progressive, those of its progressive encoder.
type config struct {
	xo          core.XEncOptions
	progressive bool
	// po holds MaxMemory and the pooled allocator of the stores.
	po core.XProgOptions
}

// options validates o and returns the configuration of its encodes.
func options(o *Options) (config, error) {
	if o == nil {
		return config{}, nil
	}
	if o.Quality < 0 || o.Quality > 100 {
		return config{}, fmt.Errorf("%w: Quality %d is not 0 (the default) or in [1, 100]", ErrOptions, o.Quality)
	}
	if o.Subsampling > SubsamplingSource {
		return config{}, fmt.Errorf("%w: Subsampling %d is not one of the Subsampling constants", ErrOptions, o.Subsampling)
	}
	if o.MaxMemory < 0 {
		return config{}, fmt.Errorf("%w: MaxMemory %d is negative", ErrOptions, o.MaxMemory)
	}
	// The constants have the values of internal/jpeg's
	// (TestSubsamplingValues).
	c := config{xo: core.XEncOptions{Quality: o.Quality, Subsampling: core.XSubsampling(o.Subsampling)}}
	if o.Progressive {
		c.progressive = true
		c.po = core.XProgOptions{MaxMemory: o.MaxMemory, Store: storeAlloc{}}
	}
	return c, nil
}

// check validates src and options as NewEncoder does.
func check(src image.Image, o *Options) (config, error) {
	c, err := options(o)
	if err != nil {
		return c, err
	}
	if src == nil {
		return c, errors.New("jpegenc: nil image")
	}
	if b := src.Bounds(); b.Dx() >= 1<<16 || b.Dy() >= 1<<16 {
		return c, errTooLarge
	}
	return c, nil
}

// encode writes src to w with c, as Encoder.EncodeContext documents. A
// progressive encode builds the file in a pooled buffer, which
// XEncodeProgressive writes with one Write.
func encode(ctx context.Context, w io.Writer, src image.Image, c *config) error {
	if !c.progressive {
		return core.XEncode(ctx, w, src, &c.xo)
	}
	buf, err := core.XEncodeProgressive(ctx, w, getFileBuf(), src, &c.xo, &c.po)
	putFileBuf(buf)
	return progError(err)
}

// appendTo appends the file of src with c to dst, as Encoder.AppendContext
// documents. A progressive encode builds the file in a pooled buffer and
// copies it to dst, rather than building it in dst's spare capacity: its
// coders keep a reserve of free bytes while they write, so a file that
// fits in cap(dst) could still have needed a larger array; and dst's
// spare capacity is not written on error.
func appendTo(ctx context.Context, dst []byte, src image.Image, c *config) ([]byte, error) {
	if !c.progressive {
		return core.XAppend(ctx, dst, src, &c.xo)
	}
	buf := getFileBuf()
	file, err := core.XAppendProgressive(ctx, buf[:0], src, &c.xo, &c.po)
	if err != nil {
		putFileBuf(buf)
		return dst, progError(err)
	}
	dst = append(dst, file...)
	putFileBuf(file)
	return dst, nil
}

// progError returns err as the progressive encodes return it: the codec's
// *XEncMemoryError as an error that wraps ErrMemoryLimit, with the same
// message, any other error unchanged.
func progError(err error) error {
	if e, ok := err.(*core.XEncMemoryError); ok {
		return fmt.Errorf("%w (%d > %d)", ErrMemoryLimit, e.Size, e.Max)
	}
	return err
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
	c        config
}

// NewEncoder returns an Encoder of src with options (nil for the zero
// Options), which it copies. It fails, with an error that wraps ErrOptions,
// if options are invalid; if src is nil; and, with jpeg.Encode's error,
// if src is 65536 pixels wide or high or more.
func NewEncoder(src image.Image, options *Options) (*Encoder, error) {
	c, err := check(src, options)
	if err != nil {
		return nil, err
	}
	e := &Encoder{src: src, c: c}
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

// Encode writes the image to w as a JPEG file. Without Progressive the
// number and the sizes of the Writes are unspecified, and on error w may
// hold a prefix of the file. With Progressive the file is built in memory
// and w receives exactly one Write, issued only after the whole file is
// built, so an error before that point writes nothing (that Write may
// itself fail after a partial write; one that writes less than the file
// without an error makes Encode return io.ErrShortWrite). A w that has
// Flush and WriteByte methods, as a *bufio.Writer has, is flushed at the
// end, as jpeg.Encode flushes it.
func (e *Encoder) Encode(w io.Writer) error {
	return e.EncodeContext(context.Background(), w)
}

// EncodeContext is Encode, but gives up when ctx is done: after the check
// for ErrReleased, it checks ctx before it writes anything and then at
// least once per strip of 8 or 16 rows of pixels (with Progressive, also
// at the start of each scan and every 64 rows of blocks or MCUs of each
// pass over a scan), and once it observes the cancellation it returns
// ctx.Err(), unwrapped, without writing more: without Progressive w may
// hold a prefix of the file, and a buffered w is not flushed; with
// Progressive nothing has been written. A ctx whose Done method returns
// nil (context.Background, for example) is never checked. ctx must be
// non-nil: EncodeContext panics on a nil ctx.
func (e *Encoder) EncodeContext(ctx context.Context, w io.Writer) error {
	needContext(ctx)
	src := e.begin()
	if src == nil {
		return ErrReleased
	}
	defer e.end()
	return encode(ctx, w, src, &e.c)
}

// Append appends the bytes that Encode writes to dst and returns the
// extended slice. Apart from the pooled scratch memory of an encode, it
// allocates only if cap(dst) is too short for the file, and then grows
// the slice as append does. On error it returns dst itself, but without
// Progressive the bytes of dst's spare capacity, past len(dst), may have
// been overwritten. With Progressive the file is built in a pooled buffer
// and copied to dst once complete, so an error leaves them unchanged.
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
	return appendTo(ctx, dst, src, &e.c)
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
	c, err := check(src, options)
	if err != nil {
		return err
	}
	return encode(ctx, w, src, &c)
}
