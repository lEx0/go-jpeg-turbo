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

package jpeg

// The reference encoder of the subsamplings (C-E0, docs/extended-api.md
// §7.2): image/jpeg's writer generalised to sampling factors, written
// apart from the strip pipelines that it checks. It shares only the
// oracles of the drop-in encoder's tests: dct.FDCTQuantRef (image/jpeg's
// fdct and quantization, internal/dct/ref.go) and encRefCoder (image/jpeg's
// Huffman coder, encode_test.go). Its header segments come from
// image/jpeg itself.

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	std "image/jpeg"
	"sync"

	"github.com/lEx0/go-jpeg-turbo/internal/dct"
)

// xRefLayout is the layout of the reference encoder: n components, luma
// sampled h x v, chroma 1x1.
type xRefLayout struct{ n, h, v int }

// xRefLayoutOf returns the layout that sub asks for with m, resolved as
// package jpegenc documents it (independently of xEncRoute).
func xRefLayoutOf(m image.Image, sub XSubsampling) xRefLayout {
	_, gray := m.(*image.Gray)
	auto := xRefLayout{3, 2, 2}
	if gray {
		auto = xRefLayout{1, 1, 1}
	}
	switch sub {
	case XSubsampling444:
		return xRefLayout{3, 1, 1}
	case XSubsampling422:
		return xRefLayout{3, 2, 1}
	case XSubsampling420:
		return xRefLayout{3, 2, 2}
	case XSubsampling440:
		return xRefLayout{3, 1, 2}
	case XSubsamplingGray:
		return xRefLayout{1, 1, 1}
	case XSubsamplingSource:
		if y, ok := m.(*image.YCbCr); ok {
			switch y.SubsampleRatio {
			case image.YCbCrSubsampleRatio444:
				return xRefLayout{3, 1, 1}
			case image.YCbCrSubsampleRatio422:
				return xRefLayout{3, 2, 1}
			case image.YCbCrSubsampleRatio420:
				return xRefLayout{3, 2, 2}
			case image.YCbCrSubsampleRatio440:
				return xRefLayout{3, 1, 2}
			}
		}
	}
	return auto
}

// xRefTables are the DQT and DHT segments that image/jpeg writes at a
// quality, for 1 and 3 components, and the quantization tables.
type xRefTables struct {
	dqt []byte
	dht [2][]byte // for 1 and 3 components
	qt  [2]dct.Quant
}

var xRefTablesCache sync.Map // quality -> *xRefTables

// xRefTablesOf takes the header segments from image/jpeg's encodings of a
// 1x1 gray and a 1x1 color image at quality q (in [1, 100]).
func xRefTablesOf(q int) *xRefTables {
	if t, ok := xRefTablesCache.Load(q); ok {
		return t.(*xRefTables)
	}
	t := &xRefTables{}
	for i, m := range []image.Image{image.NewGray(image.Rect(0, 0, 1, 1)), image.NewRGBA(image.Rect(0, 0, 1, 1))} {
		var buf bytes.Buffer
		if err := std.Encode(&buf, m, &std.Options{Quality: q}); err != nil {
			panic(err)
		}
		for _, s := range xRefSegments(buf.Bytes()) {
			switch s[1] {
			case dqtMarker:
				t.dqt = s
			case dhtMarker:
				t.dht[i] = s
			}
		}
	}
	// The DQT segment: two tables of 1+64 bytes after the length.
	for i := range t.qt {
		var q [blockSize]byte
		copy(q[:], t.dqt[4+65*i+1:])
		t.qt[i].Init(&q)
	}
	xRefTablesCache.Store(q, t)
	return t
}

// xRefSegments splits the header of a JPEG file into its marker segments,
// markers included, up to and including the first SOS segment.
func xRefSegments(b []byte) [][]byte {
	var segs [][]byte
	i := 2 // SOI
	for i+4 <= len(b) && b[i] == 0xff {
		n := 2 + (int(b[i+2])<<8 | int(b[i+3]))
		segs = append(segs, b[i:i+n])
		if b[i+1] == sosMarker {
			break
		}
		i += n
	}
	return segs
}

// xRefPixel reads pixel (x, y) of m and converts it to YCbCr as image/jpeg
// reads and converts it: an *image.Gray (in a gray encode) and an
// *image.YCbCr from their planes, an *image.RGBA from Pix, any other image
// with At and color.RGBToYCbCr of the high bytes. The *image.Gray of a
// color encode goes through At in image/jpeg; its color is gray, whose
// conversion is v, 128, 128.
func xRefPixel(m image.Image, x, y int) (yy, cb, cr uint8) {
	switch m := m.(type) {
	case *image.Gray:
		return m.Pix[m.PixOffset(x, y)], 128, 128
	case *image.RGBA:
		pix := m.Pix[(y-m.Rect.Min.Y)*m.Stride+(x-m.Rect.Min.X)*4:]
		return color.RGBToYCbCr(pix[0], pix[1], pix[2])
	case *image.YCbCr:
		ci := m.COffset(x, y)
		return m.Y[m.YOffset(x, y)], m.Cb[ci], m.Cr[ci]
	}
	r, g, b, _ := m.At(x, y).RGBA()
	return color.RGBToYCbCr(uint8(r>>8), uint8(g>>8), uint8(b>>8))
}

// xRefEncode encodes m at quality q (in [1, 100]) in layout l as
// image/jpeg's writer would with those sampling factors: the header of
// jpeg.Encode with the factors in the SOF segment; MCUs of 8h x 8v pixels
// in raster order, each read at clamped coordinates (as image/jpeg's
// toYCbCr clamps them); the h·v luma blocks in raster order, then one Cb
// and one Cr block whose samples average the h x v pixels they cover with
// image/jpeg's rounding (the sum plus half the count, divided by the
// count: scale's (sum+2)>>2 for 4:2:0).
func xRefEncode(m image.Image, q int, l xRefLayout) []byte {
	b := m.Bounds()
	t := xRefTablesOf(q)
	out := []byte{0xff, soiMarker}
	out = append(out, t.dqt...)
	sz := b.Size()
	out = append(out, 0xff, sof0Marker, 0, byte(8+3*l.n), 8, byte(sz.Y>>8), byte(sz.Y), byte(sz.X>>8), byte(sz.X), byte(l.n))
	for i := 0; i < l.n; i++ {
		if i == 0 {
			out = append(out, 1, byte(l.h<<4|l.v), 0)
		} else {
			out = append(out, byte(i+1), 0x11, 1)
		}
	}
	if l.n == 1 {
		out = append(out, t.dht[0]...)
		out = append(out, 0xff, sosMarker, 0, 8, 1, 1, 0x00, 0, 63, 0)
	} else {
		out = append(out, t.dht[1]...)
		out = append(out, 0xff, sosMarker, 0, 12, 3, 1, 0x00, 2, 0x11, 3, 0x11, 0, 63, 0)
	}

	c := encNewRefCoder()
	var prev [3]int32
	xmax, ymax := b.Max.X-1, b.Max.Y-1
	px := func(x, y int) (uint8, uint8, uint8) { return xRefPixel(m, min(x, xmax), min(y, ymax)) }
	code := func(s *[blockSize]byte, comp int) {
		var coef [blockSize]int16
		tbl := min(comp, 1)
		dct.FDCTQuantRef(s[:], 8, &t.qt[tbl], &coef)
		prev[comp] = c.writeCoefs(&coef, quantIndex(tbl), prev[comp])
	}
	mw, mh := 8*l.h, 8*l.v
	cnt := l.h * l.v
	for my := b.Min.Y; my < b.Max.Y; my += mh {
		for mx := b.Min.X; mx < b.Max.X; mx += mw {
			for by := 0; by < l.v; by++ {
				for bx := 0; bx < l.h; bx++ {
					var s [blockSize]byte
					for j := 0; j < 8; j++ {
						for i := 0; i < 8; i++ {
							s[8*j+i], _, _ = px(mx+8*bx+i, my+8*by+j)
						}
					}
					code(&s, 0)
				}
			}
			if l.n == 1 {
				continue
			}
			var cb, cr [blockSize]byte
			for j := 0; j < 8; j++ {
				for i := 0; i < 8; i++ {
					var sb, sr int
					for dy := 0; dy < l.v; dy++ {
						for dx := 0; dx < l.h; dx++ {
							_, u, v := px(mx+l.h*i+dx, my+l.v*j+dy)
							sb += int(u)
							sr += int(v)
						}
					}
					cb[8*j+i] = uint8((sb + cnt/2) / cnt)
					cr[8*j+i] = uint8((sr + cnt/2) / cnt)
				}
			}
			code(&cb, 1)
			code(&cr, 2)
		}
	}
	c.emit(0x7f, 7)
	out = append(out, c.out...)
	return append(out, 0xff, eoiMarker)
}

// xRefRun runs xRefEncode, recovering a panic.
func xRefRun(m image.Image, q int, l xRefLayout) (res encodeResult) {
	defer func() {
		if p := recover(); p != nil {
			res.panic = p
		}
	}()
	res.out = xRefEncode(m, q, l)
	return res
}

func (l xRefLayout) String() string {
	if l.n == 1 {
		return "gray"
	}
	return fmt.Sprintf("%dx%d", l.h, l.v)
}
