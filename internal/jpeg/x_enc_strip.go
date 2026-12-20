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

import (
	"image"
	"image/color"

	"github.com/lEx0/go-jpeg-turbo/internal/ycc"
)

// The strips of the layouts that jpeg.Encode does not write: 4:4:4, 4:2:2,
// 4:4:0, gray from any image, and 4:2:0 from an *image.Gray. Their
// samples are defined as image/jpeg's writer would compute them with the
// sampling factors of the layout (the reference encoder of the tests,
// C-E0): an MCU of 8h x 8v pixels, every position of which is read with
// its coordinates clamped to the last column and row of the image; a
// pixel converted as image/jpeg converts it (color.RGBToYCbCr of the 8-bit
// RGBA, or the samples of an *image.YCbCr or *image.Gray, whose chroma is
// 128); a luma block of 8x8 positions; and a chroma sample that averages
// the full-resolution chroma of h x v positions with image/jpeg's
// rounding: (a+b+1)>>1 for two, (a+b+c+d+2)>>2 for four, as its scale
// function does.
//
// As in encode_strip.go, a strip of 8v rows is converted at a time into
// padded planes, from which dct.FDCTQuant reads the blocks:
//
//	yp:       the luma of 8v rows, pw (a multiple of 8h) samples per row;
//	cbp, crp: the chroma, 8 rows of pw/h.
//
// Each image row is converted to luma and full-resolution chroma (xEncRow:
// the ycc kernels and the row readers of encode_strip.go), and the chroma
// rows are combined per layout: 4:4:4 keeps them; 4:2:2 is
// ycc.Downsample2x2(row, row), whose (2a+2b+2)>>2 is (a+b+1)>>1; 4:4:0 is
// encAvg of two rows; 4:2:0 is ycc.Downsample2x2 of two rows; gray drops
// them. An *image.YCbCr sampled as the layout (XSubsamplingSource) with
// its Rect.Min aligned to the sampling has the averages of copies of one
// sample, so its chroma rows are copied from its planes (xEncPlaneRow).
//
// Images whose pixel reads can panic (malformed, or read with At) are read
// row by row, not in image/jpeg's MCU order, so a panic may come from
// another pixel than in the reference: these layouts have no image/jpeg
// output to match.

// xEncSrcGray8 is the kind of an *image.Gray: encSetup does not handle it
// (encScan gives it to encGray).
const xEncSrcGray8 = encSrcYCbCr + 1

// xEncStrips writes the scan of m, whose bounds are b, in the layout l:
// the quantized blocks of its MCUs, in raster order, go to s. b is empty,
// or has 0 < Dx, Dy < 1<<16.
func xEncStrips(e *encoder, s xEncSink, m image.Image, b image.Rectangle, l xEncLayout) {
	e.dc = [3]int32{}
	e.nb = 0
	if b.Empty() {
		return
	}
	w, h := b.Dx(), b.Dy()
	e.m, e.rect, e.width, e.height = m, b, w, h
	if g, ok := m.(*image.Gray); ok {
		e.kind, e.rowKind, e.pure = xEncSrcGray8, encRowAt, encRowsOK(len(g.Pix), g.Stride, w, h)
	} else {
		e.encSetup(m)
	}
	mw, mh := 8*int(l.h), 8*int(l.v)
	mcuX := (w + mw - 1) / mw
	pw := mcuX * mw
	cw := pw / int(l.h)
	e.pw = pw
	e.yp = encGrow(e.yp, mh*pw)
	for i := range e.full {
		e.full[i] = encGrow(e.full[i], pw)
	}
	if l.nComp == 3 {
		e.cbp = encGrow(e.cbp, 8*cw)
		e.crp = encGrow(e.crp, 8*cw)
	}
	if e.kind == encSrcRows {
		e.row[0] = encGrow(e.row[0], 4*w)
	}
	planes := xEncPlanes(e, l)
	nb := l.blocks()
	yp, cbp, crp := e.yp, e.cbp, e.crp
	for i0 := 0; i0 < h; i0 += mh {
		if s.poll() {
			break
		}
		if e.err != nil && e.pure {
			// Writing has failed, and reading the rest cannot panic.
			break
		}
		xEncFillStrip(e, l, i0, planes)
		if e.err != nil {
			continue
		}
		for mx := 0; mx < mcuX; mx++ {
			x := mx * mw
			for by := 0; by < mh; by += 8 {
				for bx := 0; bx < mw; bx += 8 {
					e.encQuant(yp[by*pw+x+bx:], pw, 0)
				}
			}
			if l.nComp == 3 {
				e.encQuant(cbp[mx<<3:], cw, 1)
				e.encQuant(crp[mx<<3:], cw, 2)
			}
			if e.nb+nb > encBatchMax || mx == mcuX-1 {
				s.blocks(e)
			}
		}
	}
}

// xEncPlanes reports whether the chroma rows of the strips can be copied
// from the planes of the image (xEncPlaneRow): a pure *image.YCbCr sampled
// as l, whose Rect.Min is even (and not negative, where COffset's
// truncating division pairs other pixels) in the subsampled directions, so
// that the pixels of every h x v group share their chroma sample.
func xEncPlanes(e *encoder, l xEncLayout) bool {
	m, ok := e.m.(*image.YCbCr)
	if !ok || !e.pure || l.nComp != 3 {
		return false
	}
	alignedX := m.Rect.Min.X >= 0 && m.Rect.Min.X%2 == 0
	alignedY := m.Rect.Min.Y >= 0 && m.Rect.Min.Y%2 == 0
	switch m.SubsampleRatio {
	case image.YCbCrSubsampleRatio444:
		return l == xLayout444
	case image.YCbCrSubsampleRatio422:
		return l == xLayout422 && alignedX
	case image.YCbCrSubsampleRatio420:
		return l == xLayout420 && alignedX && alignedY
	case image.YCbCrSubsampleRatio440:
		return l == xLayout440 && alignedY
	}
	return false
}

// xEncFillStrip converts the strip of image rows i0 to i0+8v-1 (counted
// from Rect.Min.Y; those past the image repeat its last row) into e.yp,
// e.cbp and e.crp.
func xEncFillStrip(e *encoder, l xEncLayout, i0 int, planes bool) {
	pw := e.pw
	cw := pw / int(l.h)
	last := e.height - 1
	minY := e.rect.Min.Y
	yp, cbp, crp := e.yp, e.cbp, e.crp
	f := &e.full
	if l.v == 1 {
		for k := 0; k < 8; k++ {
			i := i0 + k
			y := yp[k*pw : (k+1)*pw]
			var cb, cr []byte
			if l.nComp == 3 {
				cb, cr = cbp[k*cw:(k+1)*cw], crp[k*cw:(k+1)*cw]
			}
			if k > 0 && i > last {
				// Past the image: the row above is its last row.
				copy(y, yp[(k-1)*pw:k*pw])
				if l.nComp == 3 {
					copy(cb, cbp[(k-1)*cw:k*cw])
					copy(cr, crp[(k-1)*cw:k*cw])
				}
				continue
			}
			r := minY + i // i <= last: i0 <= last
			switch {
			case l.nComp == 1:
				xEncRow(e, r, y, nil, nil)
			case planes:
				xEncRow(e, r, y, nil, nil)
				xEncPlaneRow(e, r, cb, cr)
			case l.h == 1:
				xEncRow(e, r, y, cb, cr)
			default:
				xEncRow(e, r, y, f[0], f[2])
				ycc.Downsample2x2(f[0], f[0], cb, cw)
				ycc.Downsample2x2(f[2], f[2], cr, cw)
			}
		}
		return
	}
	// v = 2: the rows two by two, one chroma row per pair.
	for k := 0; k < 8; k++ {
		i := i0 + 2*k
		y0 := yp[2*k*pw : (2*k+1)*pw]
		y1 := yp[(2*k+1)*pw : (2*k+2)*pw]
		cb, cr := cbp[k*cw:(k+1)*cw], crp[k*cw:(k+1)*cw]
		if k > 0 && i-2 >= last {
			// This pair and the one above are both the last row twice.
			copy(y0, yp[(2*k-1)*pw:2*k*pw])
			copy(y1, y0)
			copy(cb, cbp[(k-1)*cw:k*cw])
			copy(cr, crp[(k-1)*cw:k*cw])
			continue
		}
		r0, r1 := minY+min(i, last), minY+min(i+1, last)
		if planes {
			// r0 and r1 share a chroma row: r0 is even (i0 and Min.Y
			// are), and r1 is r0+1 or r0.
			xEncRow(e, r0, y0, nil, nil)
			if r1 != r0 {
				xEncRow(e, r1, y1, nil, nil)
			} else {
				copy(y1, y0)
			}
			xEncPlaneRow(e, r0, cb, cr)
			continue
		}
		xEncRow(e, r0, y0, f[0], f[2])
		b1, r1c := f[0], f[2]
		if r1 != r0 {
			xEncRow(e, r1, y1, f[1], f[3])
			b1, r1c = f[1], f[3]
		} else {
			copy(y1, y0)
		}
		if l.h == 2 {
			ycc.Downsample2x2(f[0], b1, cb, cw)
			ycc.Downsample2x2(f[2], r1c, cr, cw)
		} else {
			encAvg(cb, f[0], b1)
			encAvg(cr, f[2], r1c)
		}
	}
}

// xEncPlaneRow copies the chroma samples of image row r of an *image.YCbCr
// for which xEncPlanes holds to cb and cr, padded to their length.
func xEncPlaneRow(e *encoder, r int, cb, cr []byte) {
	m := e.m.(*image.YCbCr)
	ratio := m.SubsampleRatio
	o := (encCY(ratio, r) - encCY(ratio, m.Rect.Min.Y)) * m.CStride
	// The samples of columns Min.X to Max.X-1: e.ccol is encCX of each
	// column from that of Min.X (encChromaSetup).
	n := e.ccol[e.width-1] + 1
	copy(cb[:n], m.Cb[o:o+n])
	copy(cr[:n], m.Cr[o:o+n])
	encFill(cb[n:], cb[n-1])
	encFill(cr[n:], cr[n-1])
}

// xEncRow converts the pixels of image row r of e.m to the luma row y and
// the full-resolution chroma rows cb and cr, each padded to e.pw with its
// last sample. With cb and cr nil only the luma is wanted: the images that
// hold it apart skip the chroma, the others convert it into e.full[0] and
// e.full[2].
func xEncRow(e *encoder, r int, y, cb, cr []byte) {
	w, pw := e.width, e.pw
	minX := e.rect.Min.X
	y = y[:pw]
	chroma := cb != nil
	switch e.kind {
	case xEncSrcGray8:
		m := e.m.(*image.Gray)
		if e.pure {
			o := (r - m.Rect.Min.Y) * m.Stride
			copy(y[:w], m.Pix[o:o+w])
		} else {
			// Rows past Pix: image/jpeg's grayToY indexing.
			for x := range y[:w] {
				y[x] = m.Pix[m.PixOffset(minX+x, r)]
			}
		}
		encFill(y[w:], y[w-1])
		if chroma {
			encFill(cb[:pw], 128)
			encFill(cr[:pw], 128)
		}
		return
	case encSrcGray:
		// *image.Gray16, *image.Alpha, *image.Alpha16 (encSetup).
		e.encGrayRow(r, y)
		if chroma {
			encFill(cb[:pw], 128)
			encFill(cr[:pw], 128)
		}
		return
	case encSrcYCbCr444, encSrcYCbCr420, encSrcYCbCr422, encSrcYCbCr:
		m := e.m.(*image.YCbCr)
		if e.pure {
			e.encYRow(m, r, y)
			if chroma {
				e.encCRow(m, m.Cb, r, cb)
				e.encCRow(m, m.Cr, r, cr)
			}
			return
		}
		// Planes too short: image/jpeg's yCbCrToYCbCr indexing, which
		// reads the chroma (and panics on it) for the luma only too.
		if !chroma {
			cb, cr = e.full[0], e.full[2]
		}
		for x := range y[:w] {
			px := minX + x
			ci := m.COffset(px, r)
			y[x], cb[x], cr[x] = m.Y[m.YOffset(px, r)], m.Cb[ci], m.Cr[ci]
		}
		if !chroma {
			cb, cr = nil, nil
		}
		xEncPad(w, y, cb, cr)
		return
	}
	if !chroma {
		cb, cr = e.full[0], e.full[2]
	}
	switch e.kind {
	case encSrcRGBA:
		m := e.m.(*image.RGBA)
		o := (r - m.Rect.Min.Y) * m.Stride
		ycc.RGBAToYCbCr(m.Pix[o:o+4*w:o+4*w], y, cb, cr, w)
	case encSrcNRGBA:
		m := e.m.(*image.NRGBA)
		o := (r - m.Rect.Min.Y) * m.Stride
		ycc.NRGBAToYCbCr(m.Pix[o:o+4*w:o+4*w], y, cb, cr, w)
	default:
		// encSrcRows.
		switch {
		case e.pure:
			ycc.RGBAToYCbCr(e.encRow(0, r), y, cb, cr, w)
		case e.rowKind == encRowRGBA:
			// Rows past Pix: image/jpeg's rgbaToYCbCr indexing.
			m := e.m.(*image.RGBA)
			offset := (r-m.Rect.Min.Y)*m.Stride - m.Rect.Min.X*4
			for x := range y[:w] {
				pix := m.Pix[offset+(minX+x)*4:]
				y[x], cb[x], cr[x] = color.RGBToYCbCr(pix[0], pix[1], pix[2])
			}
		case e.rowKind == encRowPaletted:
			// A palette of fewer than 256 colors: a pixel past it makes
			// At panic, which reading the row with At does.
			e.palBad = false
			p := e.encRow(0, r)
			if e.palBad {
				encAtRun(e.m, p, minX, r)
			}
			ycc.RGBAToYCbCr(p, y, cb, cr, w)
		default:
			p := e.row[0][:4*w]
			encAtRun(e.m, p, minX, r)
			ycc.RGBAToYCbCr(p, y, cb, cr, w)
		}
	}
	if !chroma {
		cb, cr = nil, nil
	}
	xEncPad(w, y, cb, cr)
}

// xEncPad repeats the sample w-1 of each of y, cb and cr (unless nil) to
// the end of y's length.
func xEncPad(w int, y, cb, cr []byte) {
	n := len(y)
	encFill(y[w:n], y[w-1])
	if cb != nil {
		encFill(cb[w:n], cb[w-1])
		encFill(cr[w:n], cr[w-1])
	}
}
