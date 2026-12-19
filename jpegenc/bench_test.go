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

import (
	"bytes"
	"image"
	"image/draw"
	std "image/jpeg"
	"io"
	"os"
	"sync"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

// benchDecode decodes a file of testdata with image/jpeg.
func benchDecode(name string) image.Image {
	f, err := os.ReadFile("../testdata/" + name)
	if err != nil {
		panic(err)
	}
	m, err := std.Decode(bytes.NewReader(f))
	if err != nil {
		panic(err)
	}
	return m
}

// benchImages are the inputs of BenchmarkProgressive: the 960x1280 photo
// of testdata as *image.RGBA and *image.Gray, its 4:2:0 file decoded
// (*image.YCbCr), and the 4000x3000 photo of the benchmarks module
// (benchmarks/suite: testdata/bench/photo-1920x2560-q85-420.jpg mirrored
// to 12 MP) as *image.RGBA.
var benchImages = sync.OnceValue(func() map[string]image.Image {
	src := benchDecode("photo-960x1280.jpg")
	b := src.Bounds()
	rgba, gray := image.NewRGBA(b), image.NewGray(b)
	draw.Draw(rgba, b, src, b.Min, draw.Src)
	draw.Draw(gray, b, src, b.Min, draw.Src)

	tileSrc := benchDecode("bench/photo-1920x2560-q85-420.jpg")
	tb := tileSrc.Bounds()
	tile := image.NewRGBA(image.Rect(0, 0, tb.Dx(), tb.Dy()))
	draw.Draw(tile, tile.Rect, tileSrc, tb.Min, draw.Src)
	mirror := func(i, n int) int {
		i %= 2 * n
		if i >= n {
			i = 2*n - 1 - i
		}
		return i
	}
	const w, h = 4000, 3000
	big := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		srow := tile.Pix[mirror(y, tile.Rect.Dy())*tile.Stride:]
		drow := big.Pix[y*big.Stride:]
		for x := range w {
			sx := 4 * mirror(x, tile.Rect.Dx())
			copy(drow[4*x:4*x+4], srow[sx:sx+4])
		}
	}
	return map[string]image.Image{
		"RGBA": rgba, "Gray": gray, "YCbCr420": benchDecode("bench/photo-960x1280-q75-420.jpg"), "RGBA12MP": big,
	}
})

// BenchmarkProgressive measures a warm Encoder with Progressive, writing
// to io.Discard (impl=prog), against jpeg.Encode of the same image at the
// same quality (impl=jpeg). The rate is in pixels.
func BenchmarkProgressive(b *testing.B) {
	ims := benchImages()
	for _, c := range []struct {
		img string
		q   int
	}{{"RGBA", 75}, {"YCbCr420", 75}, {"Gray", 75}, {"RGBA", 90}, {"RGBA12MP", 75}} {
		m := ims[c.img]
		px := int64(m.Bounds().Dx() * m.Bounds().Dy())
		name := "img=" + c.img + "/q=" + map[int]string{75: "75", 90: "90"}[c.q]
		b.Run(name+"/impl=jpeg", func(b *testing.B) {
			b.SetBytes(px)
			b.ReportAllocs()
			o := &jpeg.Options{Quality: c.q}
			for b.Loop() {
				if err := jpeg.Encode(io.Discard, m, o); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/impl=prog", func(b *testing.B) {
			b.SetBytes(px)
			b.ReportAllocs()
			e, err := jpegenc.NewEncoder(m, &jpegenc.Options{Quality: c.q, Progressive: true})
			if err != nil {
				b.Fatal(err)
			}
			defer e.Release()
			for b.Loop() {
				if err := e.Encode(io.Discard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
