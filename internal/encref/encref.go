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

// Package encref is the reference encoder of jpegenc's chroma subsamplings
// (contract C-E0, docs/extended-api.md §7.2): image/jpeg's writer
// generalised to the sampling factors of 4:4:4, 4:2:2, 4:2:0, 4:4:0 and
// gray, written apart from the strip pipelines that it checks. The white-box
// tests of internal/jpeg and the tests of package jpegenc compare against it.
//
// It shares no code with the encoder under test. Its header segments (DQT,
// DHT) are cut from image/jpeg's own output at the same quality, and its
// Huffman codes are derived from those DHT segments (Annex C); the
// transform and quantization are dct.FDCTQuantRef, the drop-in encoder's
// oracle (image/jpeg's fdct and writeBlock division); the bit writer and
// the block coder are image/jpeg's (writer.go, Go 1.27). On jpeg.Encode's
// layouts (gray for an *image.Gray, 4:2:0 otherwise) it writes
// image/jpeg's bytes, which its tests check, so that its other layouts are
// image/jpeg's writer with other factors and not a copy of the code under
// test.
//
// The package is meant for tests only: no package of the codec imports it.
package encref

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	std "image/jpeg"
	"math/bits"
	"sync"

	"github.com/lEx0/go-jpeg-turbo/internal/dct"
)

// Layout is the sampling of an encode: N components (1 or 3), the luma
// sampled H x V (1 or 2 each), the chroma 1x1.
type Layout struct{ N, H, V int }

// The layouts of jpegenc's subsamplings.
var (
	Gray = Layout{1, 1, 1}
	L444 = Layout{3, 1, 1}
	L422 = Layout{3, 2, 1}
	L420 = Layout{3, 2, 2}
	L440 = Layout{3, 1, 2}
)

func (l Layout) String() string {
	if l.N == 1 {
		return "gray"
	}
	return fmt.Sprintf("%dx%d", l.H, l.V)
}

// The subsamplings of package jpegenc, by number: jpegenc.Subsampling and
// internal/jpeg's XSubsampling have these values. The package has its own
// copy so that it imports neither.
const (
	SubAuto = iota
	Sub444
	Sub422
	Sub420
	Sub440
	SubGray
	SubSource
)

// LayoutOf returns the layout that subsampling sub (one of the Sub
// constants) asks for with m, as package jpegenc documents it: Auto is
// jpeg.Encode's choice (gray for an *image.Gray, 4:2:0 otherwise); Source
// keeps the 4:4:4, 4:2:2, 4:2:0 or 4:4:0 sampling of an *image.YCbCr and is
// Auto otherwise. ok is false for any other sub.
func LayoutOf(m image.Image, sub int) (l Layout, ok bool) {
	_, gray := m.(*image.Gray)
	auto := L420
	if gray {
		auto = Gray
	}
	switch sub {
	case SubAuto:
		return auto, true
	case Sub444:
		return L444, true
	case Sub422:
		return L422, true
	case Sub420:
		return L420, true
	case Sub440:
		return L440, true
	case SubGray:
		return Gray, true
	case SubSource:
		if y, ok := m.(*image.YCbCr); ok {
			switch y.SubsampleRatio {
			case image.YCbCrSubsampleRatio444:
				return L444, true
			case image.YCbCrSubsampleRatio422:
				return L422, true
			case image.YCbCrSubsampleRatio420:
				return L420, true
			case image.YCbCrSubsampleRatio440:
				return L440, true
			}
		}
		return auto, true
	}
	return Layout{}, false
}

// Markers.
const (
	sof0Marker = 0xc0
	dhtMarker  = 0xc4
	soiMarker  = 0xd8
	eoiMarker  = 0xd9
	sosMarker  = 0xda
	dqtMarker  = 0xdb
)

// huffCode is a Huffman code: its bits and their number.
type huffCode struct {
	bits uint32
	n    uint8
}

// tables are the header segments that image/jpeg writes at a quality, for
// 1 and 3 components, and what is derived from them.
type tables struct {
	dqt []byte
	dht [2][]byte // for 1 and 3 components
	qt  [2]dct.Quant
	// huff[class][id] maps a symbol to its code, from the DHT segment for
	// 3 components (which holds the tables of the one for 1 too).
	huff [2][2][256]huffCode
}

var tablesCache sync.Map // quality -> *tables

// tablesOf takes the header segments from image/jpeg's encodings of a 1x1
// gray and a 1x1 color image at quality q (in [1, 100]).
func tablesOf(q int) *tables {
	if t, ok := tablesCache.Load(q); ok {
		return t.(*tables)
	}
	t := &tables{}
	for i, m := range []image.Image{image.NewGray(image.Rect(0, 0, 1, 1)), image.NewRGBA(image.Rect(0, 0, 1, 1))} {
		var buf bytes.Buffer
		if err := std.Encode(&buf, m, &std.Options{Quality: q}); err != nil {
			panic(err)
		}
		for _, s := range segments(buf.Bytes()) {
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
		var q [dct.BlockSize]byte
		copy(q[:], t.dqt[4+65*i+1:])
		t.qt[i].Init(&q)
	}
	// The DHT segment: tables of a class/id byte, 16 counts and the
	// values, after the length. Codes are assigned in order of length
	// and, within a length, in the order of the values (Annex C).
	for p := t.dht[1][4:]; len(p) > 0; {
		class, id := p[0]>>4, p[0]&15
		counts := p[1:17]
		vals := p[17:]
		code, k := uint32(0), 0
		for n, c := range counts {
			for range c {
				t.huff[class][id][vals[k]] = huffCode{code, uint8(n + 1)}
				code++
				k++
			}
			code <<= 1
		}
		p = vals[k:]
	}
	tablesCache.Store(q, t)
	return t
}

// segments splits the header of a JPEG file into its marker segments,
// markers included, up to and including the first SOS segment.
func segments(b []byte) [][]byte {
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

// pixel reads pixel (x, y) of m and converts it to YCbCr as image/jpeg
// reads and converts it: an *image.Gray and an *image.YCbCr from their
// planes, an *image.RGBA from Pix, any other image with At and
// color.RGBToYCbCr of the high bytes. image/jpeg reads an *image.Gray of a
// color encode with At; its color is gray, whose conversion is v, 128, 128,
// as here.
func pixel(m image.Image, x, y int) (yy, cb, cr uint8) {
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

// Encode encodes m at quality q (in [1, 100]) in layout l as image/jpeg's
// writer would with those sampling factors: the header of jpeg.Encode
// with the factors in the SOF segment; MCUs of 8H x 8V pixels in raster
// order, each read at clamped coordinates (as image/jpeg's toYCbCr clamps
// them); the H·V luma blocks in raster order, then one Cb and one Cr block
// whose samples average the H x V pixels they cover with image/jpeg's
// rounding (the sum plus half the count, divided by the count: scale's
// (sum+2)>>2 for 4:2:0). It panics where image/jpeg would read outside a
// malformed image's buffers, and does not check the size limits of
// jpeg.Encode.
func Encode(m image.Image, q int, l Layout) []byte {
	b := m.Bounds()
	t := tablesOf(q)
	out := []byte{0xff, soiMarker}
	out = append(out, t.dqt...)
	sz := b.Size()
	out = append(out, 0xff, sof0Marker, 0, byte(8+3*l.N), 8, byte(sz.Y>>8), byte(sz.Y), byte(sz.X>>8), byte(sz.X), byte(l.N))
	for i := 0; i < l.N; i++ {
		if i == 0 {
			out = append(out, 1, byte(l.H<<4|l.V), 0)
		} else {
			out = append(out, byte(i+1), 0x11, 1)
		}
	}
	if l.N == 1 {
		out = append(out, t.dht[0]...)
		out = append(out, 0xff, sosMarker, 0, 8, 1, 1, 0x00, 0, 63, 0)
	} else {
		out = append(out, t.dht[1]...)
		out = append(out, 0xff, sosMarker, 0, 12, 3, 1, 0x00, 2, 0x11, 3, 0x11, 0, 63, 0)
	}

	c := coder{out: out, t: t}
	var prev [3]int32
	xmax, ymax := b.Max.X-1, b.Max.Y-1
	px := func(x, y int) (uint8, uint8, uint8) { return pixel(m, min(x, xmax), min(y, ymax)) }
	code := func(s *[dct.BlockSize]byte, comp int) {
		var coef [dct.BlockSize]int16
		tbl := min(comp, 1)
		dct.FDCTQuantRef(s[:], 8, &t.qt[tbl], &coef)
		prev[comp] = c.writeBlock(&coef, tbl, prev[comp])
	}
	mw, mh := 8*l.H, 8*l.V
	cnt := l.H * l.V
	for my := b.Min.Y; my < b.Max.Y; my += mh {
		for mx := b.Min.X; mx < b.Max.X; mx += mw {
			for by := 0; by < l.V; by++ {
				for bx := 0; bx < l.H; bx++ {
					var s [dct.BlockSize]byte
					for j := 0; j < 8; j++ {
						for i := 0; i < 8; i++ {
							s[8*j+i], _, _ = px(mx+8*bx+i, my+8*by+j)
						}
					}
					code(&s, 0)
				}
			}
			if l.N == 1 {
				continue
			}
			var cb, cr [dct.BlockSize]byte
			for j := 0; j < 8; j++ {
				for i := 0; i < 8; i++ {
					var sb, sr int
					for dy := 0; dy < l.V; dy++ {
						for dx := 0; dx < l.H; dx++ {
							_, u, v := px(mx+l.H*i+dx, my+l.V*j+dy)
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
	// Pad the last byte with 1 bits (image/jpeg's writeSOS).
	c.emit(0x7f, 7)
	return append(c.out, 0xff, eoiMarker)
}

// coder is image/jpeg's bit writer and block coder (writer.go), with the
// codes of tables.huff.
type coder struct {
	out         []byte
	t           *tables
	bits, nBits uint32
}

// emit emits the least significant nBits bits of bits to the bit stream,
// stuffing a 0x00 after every 0xff byte.
func (c *coder) emit(bits, nBits uint32) {
	nBits += c.nBits
	bits <<= 32 - nBits
	bits |= c.bits
	for nBits >= 8 {
		b := uint8(bits >> 24)
		c.out = append(c.out, b)
		if b == 0xff {
			c.out = append(c.out, 0x00)
		}
		bits <<= 8
		nBits -= 8
	}
	c.bits, c.nBits = bits, nBits
}

// emitHuff emits the code of value in table (class, id). A symbol without
// a code emits nothing, as image/jpeg's zero LUT entries do; 8-bit samples
// never produce one (their DC differences and AC values have at most 11
// and 10 bits).
func (c *coder) emitHuff(class, id int, value int32) {
	h := c.t.huff[class][id][value]
	c.emit(h.bits, uint32(h.n))
}

// emitHuffRLE emits a run of runLength zeros and value, in table (class,
// id).
func (c *coder) emitHuffRLE(class, id int, runLength, value int32) {
	a, b := value, value
	if a < 0 {
		a, b = -value, value-1
	}
	nBits := uint32(bits.Len32(uint32(a)))
	c.emitHuff(class, id, runLength<<4|int32(nBits))
	if nBits > 0 {
		c.emit(uint32(b)&(1<<nBits-1), nBits)
	}
}

// writeBlock codes the quantized block coef (zig-zag order) with the
// tables of id (0 luma, 1 chroma) and returns its DC value.
func (c *coder) writeBlock(coef *[dct.BlockSize]int16, id int, prevDC int32) int32 {
	dc := int32(coef[0])
	c.emitHuffRLE(0, id, 0, dc-prevDC)
	runLength := int32(0)
	for zig := 1; zig < dct.BlockSize; zig++ {
		ac := int32(coef[zig])
		if ac == 0 {
			runLength++
		} else {
			for runLength > 15 {
				c.emitHuff(1, id, 0xf0)
				runLength -= 16
			}
			c.emitHuffRLE(1, id, runLength, ac)
			runLength = 0
		}
	}
	if runLength > 0 {
		c.emitHuff(1, id, 0x00)
	}
	return dc
}
