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

package jpegenc_test

// Examples for the package documentation. Their outputs are exact: the
// encoder writes the same bytes at every SIMD level and with -tags
// purego, so the examples check that too.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"log"
	"os"

	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

// exampleImage is a 256x128 gradient.
func exampleImage() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 256, 128))
	for y := range 128 {
		for x := range 256 {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(2 * y), B: 128, A: 255})
		}
	}
	return img
}

// Subsampling444 keeps the chroma at full resolution, which jpeg.Encode
// cannot do: it always writes 4:2:0 for a color image.
func ExampleEncode() {
	img := exampleImage()

	var buf bytes.Buffer
	o := &jpegenc.Options{Quality: 90, Subsampling: jpegenc.Subsampling444}
	if err := jpegenc.Encode(&buf, img, o); err != nil {
		log.Fatal(err)
	}
	fmt.Println(buf.Len(), "bytes")

	out, err := jpeg.Decode(&buf)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(out.Bounds(), out.(*image.YCbCr).SubsampleRatio)
	// Output:
	// 4953 bytes
	// (0,0)-(256,128) YCbCrSubsampleRatio444
}

// With nil or zero Options, or a Quality alone, jpegenc writes the bytes
// of jpeg.Encode, which are image/jpeg's.
func Example_compatibility() {
	img := exampleImage()

	var got, want bytes.Buffer
	if err := jpegenc.Encode(&got, img, &jpegenc.Options{Quality: 85}); err != nil {
		log.Fatal(err)
	}
	if err := jpeg.Encode(&want, img, &jpeg.Options{Quality: 85}); err != nil {
		log.Fatal(err)
	}
	fmt.Println("same bytes:", bytes.Equal(got.Bytes(), want.Bytes()))
	// Output:
	// same bytes: true
}

// SubsamplingSource re-encodes a decoded image with the chroma
// subsampling of its file.
func ExampleSubsampling() {
	data, err := os.ReadFile("../testdata/video-001.q50.422.jpeg")
	if err != nil {
		log.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		log.Fatal(err)
	}

	var buf bytes.Buffer
	o := &jpegenc.Options{Quality: 80, Subsampling: jpegenc.SubsamplingSource}
	if err := jpegenc.Encode(&buf, img, o); err != nil {
		log.Fatal(err)
	}
	out, err := jpeg.Decode(&buf)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(img.(*image.YCbCr).SubsampleRatio, "->", out.(*image.YCbCr).SubsampleRatio)
	// Output:
	// YCbCrSubsampleRatio422 -> YCbCrSubsampleRatio422
}

// Progressive writes a progressive file (SOF2) of the coefficients of
// the sequential encode, so a decoder gives the same pixels; its Huffman
// tables are optimised for each scan, which makes this file smaller.
// MaxMemory bounds the coefficients held while encoding: here 104448
// bytes, 136 per block of 128 MCUs of 6 blocks each.
func ExampleOptions_progressive() {
	img := exampleImage()

	var seq, prog bytes.Buffer
	if err := jpegenc.Encode(&seq, img, &jpegenc.Options{Quality: 90}); err != nil {
		log.Fatal(err)
	}
	if err := jpegenc.Encode(&prog, img, &jpegenc.Options{Quality: 90, Progressive: true}); err != nil {
		log.Fatal(err)
	}
	fmt.Println(seq.Len(), "bytes sequential,", prog.Len(), "bytes progressive")

	a, err := jpeg.Decode(&seq)
	if err != nil {
		log.Fatal(err)
	}
	b, err := jpeg.Decode(&prog)
	if err != nil {
		log.Fatal(err)
	}
	same := true
	for y := range 128 {
		for x := range 256 {
			same = same && a.At(x, y) == b.At(x, y)
		}
	}
	fmt.Println("same pixels:", same)

	err = jpegenc.Encode(&prog, img, &jpegenc.Options{Quality: 90, Progressive: true, MaxMemory: 100 << 10})
	fmt.Println(errors.Is(err, jpegenc.ErrMemoryLimit))
	fmt.Println(err)
	// Output:
	// 3374 bytes sequential, 2490 bytes progressive
	// same pixels: true
	// true
	// jpegenc: coefficient store exceeds MaxMemory (104448 > 102400)
}

// An Encoder keeps its image and options for repeated encodes. It reads
// the image in place, so an encode after a change to the image writes the
// new pixels. Append reuses the buffer it is given when the file fits in
// its capacity.
func ExampleEncoder_Append() {
	img := exampleImage()
	enc, err := jpegenc.NewEncoder(img, &jpegenc.Options{Quality: 75})
	if err != nil {
		log.Fatal(err)
	}
	defer enc.Release()

	buf := make([]byte, 0, 64<<10)
	for frame := range 3 {
		// Each frame adds a white square to the image.
		for y := 40; y < 72; y++ {
			for x := 32 * frame; x < 32*frame+32; x++ {
				img.SetRGBA(x, y, color.RGBA{255, 255, 255, 255})
			}
		}
		out, err := enc.Append(buf[:0])
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(frame, len(out), "bytes, in buf:", &out[0] == &buf[:1][0])
		buf = out
	}
	// Output:
	// 0 2333 bytes, in buf: true
	// 1 2333 bytes, in buf: true
	// 2 2319 bytes, in buf: true
}

// EncodeContext stops when its context is done and returns the context's
// error itself, not wrapped. A context that is already done stops the
// encode before anything is written.
func ExampleEncodeContext() {
	img := exampleImage()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var buf bytes.Buffer
	err := jpegenc.EncodeContext(ctx, &buf, img, nil)
	fmt.Println(err == context.Canceled, buf.Len())
	// Output:
	// true 0
}

// Invalid options fail NewEncoder (and Encode) with an error that wraps
// ErrOptions and names the field.
func ExampleNewEncoder() {
	img := exampleImage()

	_, err := jpegenc.NewEncoder(img, &jpegenc.Options{Quality: 101})
	fmt.Println(errors.Is(err, jpegenc.ErrOptions))
	fmt.Println(err)
	// Output:
	// true
	// jpegenc: invalid options: Quality 101 is not 0 (the default) or in [1, 100]
}

// After Release, which waits for the calls in progress, an Encoder's
// methods return ErrReleased.
func ExampleEncoder_Release() {
	enc, err := jpegenc.NewEncoder(exampleImage(), nil)
	if err != nil {
		log.Fatal(err)
	}
	enc.Release()

	var buf bytes.Buffer
	fmt.Println(enc.Encode(&buf) == jpegenc.ErrReleased, buf.Len())
	// Output:
	// true 0
}
