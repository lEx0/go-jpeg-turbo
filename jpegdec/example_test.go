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

package jpegdec_test

// Examples for the package documentation. Their outputs are exact: the
// images are jpeg.Decode's, which are the same at every SIMD level and
// with -tags purego.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"log"
	"os"
	"time"

	"github.com/lEx0/go-jpeg-turbo/jpegdec"
)

// The package functions decode with pooled Decoders. Limits bound what an
// untrusted input can make a decode allocate.
func ExampleDecode() {
	f, err := os.Open("../testdata/video-001.q50.420.progressive.jpeg")
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()

	img, err := jpegdec.Decode(f, &jpegdec.Options{
		Limits: jpegdec.Limits{MaxPixels: 1 << 28, MaxMemory: 2 << 30},
	})
	if err != nil {
		log.Fatal(err)
	}
	// The image is jpeg.Decode's (and image/jpeg's): the type depends on
	// the file.
	m := img.(*image.YCbCr)
	fmt.Println(m.Bounds(), m.SubsampleRatio)
	// Output:
	// (0,0)-(150,103) YCbCrSubsampleRatio420
}

// A Decoder keeps its memory between inputs: with Reset, or ResetBytes,
// and the image of the previous call as the destination, a stream of
// images of one size decodes without allocating.
func ExampleDecoder_Reset() {
	var d jpegdec.Decoder // the zero Decoder is ready to use
	var dst *image.NRGBA
	for _, name := range []string{
		"../testdata/video-001.jpeg",
		"../testdata/video-001.progressive.jpeg",
		"../testdata/video-001.q50.422.jpeg",
	} {
		f, err := os.Open(name)
		if err != nil {
			log.Fatal(err)
		}
		err = d.Reset(f) // reads f to EOF
		f.Close()
		if err != nil {
			log.Fatal(err)
		}
		prev := dst
		dst, err = d.DecodeInto(dst)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(dst.Bounds(), dst.Stride, dst == prev)
	}
	// Output:
	// (0,0)-(150,103) 600 false
	// (0,0)-(150,103) 600 true
	// (0,0)-(150,103) 600 true
}

// GetFeatures reads the headers up to the first scan, which is enough to
// decide how, or whether, to decode an image.
func ExampleDecoder_GetFeatures() {
	data, err := os.ReadFile("../testdata/video-001.q50.420.progressive.jpeg")
	if err != nil {
		log.Fatal(err)
	}
	d, err := jpegdec.NewDecoderBytes(data, nil)
	if err != nil {
		log.Fatal(err)
	}
	f, err := d.GetFeatures()
	if err != nil {
		log.Fatal(err)
	}
	ratio, ok := f.Ratio()
	fmt.Println(f.Width, f.Height, f.ColorSpace, f.Progressive, ratio, ok)
	// Output:
	// 150 103 YCbCr true YCbCrSubsampleRatio420 true
}

// DecodeIntoNative decodes into the planes of an earlier image of the same
// type, as a video decoder does from frame to frame.
func ExampleDecoder_DecodeIntoNative() {
	d := new(jpegdec.Decoder)
	var frame image.Image
	for _, name := range []string{
		"../testdata/video-001.q50.420.jpeg",
		"../testdata/video-001.q50.420.progressive.jpeg",
	} {
		data, err := os.ReadFile(name)
		if err != nil {
			log.Fatal(err)
		}
		d.ResetBytes(data)
		prev := frame
		frame, err = d.DecodeIntoNative(frame)
		if err != nil {
			log.Fatal(err)
		}
		m := frame.(*image.YCbCr)
		fmt.Println(m.Bounds(), m.SubsampleRatio, frame == prev)
	}
	// Output:
	// (0,0)-(150,103) YCbCrSubsampleRatio420 false
	// (0,0)-(150,103) YCbCrSubsampleRatio420 true
}

// A decode over a limit fails with a *LimitError, which matches ErrLimit,
// before it allocates what the limit bounds.
func ExampleLimitError() {
	data, err := os.ReadFile("../testdata/video-001.jpeg")
	if err != nil {
		log.Fatal(err)
	}
	_, err = jpegdec.Decode(bytes.NewReader(data), &jpegdec.Options{
		Limits: jpegdec.Limits{MaxPixels: 10_000},
	})
	fmt.Println(errors.Is(err, jpegdec.ErrLimit))
	var le *jpegdec.LimitError
	if errors.As(err, &le) {
		fmt.Println(le.Limit, le.Value, le.Max)
	}
	fmt.Println(err)
	// Output:
	// true
	// MaxPixels 15450 10000
	// jpegdec: MaxPixels limit exceeded (15450 > 10000)
}

// The *Context functions stop when ctx is done, between the reads of the
// input and during the decode, and return ctx.Err().
func ExampleDecodeContext() {
	data, err := os.ReadFile("../testdata/video-001.progressive.jpeg")
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	img, err := jpegdec.DecodeContext(ctx, bytes.NewReader(data), nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(img.Bounds())

	cancel()
	_, err = jpegdec.DecodeContext(ctx, bytes.NewReader(data), nil)
	fmt.Println(err == context.Canceled)
	// Output:
	// (0,0)-(150,103)
	// true
}
