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

// The output of XDecoder (hook H8, docs/extended-api.md §5.1, §5.2): the
// image that Decode returns, in the memory of the call's dst where it can
// be, and the packed pixels of DecodeInto and DecodeIntoRGBA.

import (
	"image"
	"image/color"

	"github.com/lEx0/go-jpeg-turbo/internal/imageutil"
)

// result is the output hook (H8). It returns what the end of decode
// returns, in the call's memory: an image of xDecState (gray, ycc, rgba,
// cmyk, packed) that deliver copies into dst once the call has succeeded,
// or a new image.
func (x *extState) result(d *decoder) (image.Image, error) {
	if d.img1 == nil && d.img3 == nil {
		return nil, FormatError("missing SOS marker")
	}
	if x.mode == xModePacked {
		return x.resultPacked(d)
	}
	switch {
	case d.img1 != nil:
		switch x.planes {
		case xPlanesDst:
			return &x.gray, nil
		case xPlanesScratch:
			// Not placed so (a gray frame stays gray), but never hand out
			// the kept memory without giving it up.
			m := x.gray
			x.pl[0] = nil
			return &m, nil
		}
		return d.img1, nil
	case d.blackPix != nil:
		dst, ok := x.dst.(*image.CMYK)
		if !ok || !x.useDst {
			return d.applyBlack()
		}
		b := d.img3.Bounds()
		pix := x.outBuf(dst.Pix, 4*b.Dx()*b.Dy())
		if err := x.applyBlack(d, pix); err != nil {
			return nil, err
		}
		x.cmyk = image.CMYK{Pix: pix, Stride: 4 * b.Dx(), Rect: b}
		return &x.cmyk, nil
	case d.isRGB():
		// A dst of the type predicted, or none: an RGB frame predicted
		// YCbCr (a late APP0 or APP14 segment) gets a new image, which
		// MaxMemory did not count at the first SOS marker.
		if err := x.lateRGBCheck(d); err != nil {
			return nil, err
		}
		dst, ok := x.dst.(*image.RGBA)
		if !ok || !x.useDst {
			return d.convertToRGB()
		}
		b := d.img3.Bounds()
		pix := x.outBuf(dst.Pix, 4*b.Dx()*b.Dy())
		if err := xConvertToRGB(d, pix); err != nil {
			return nil, err
		}
		x.rgba = image.RGBA{Pix: pix, Stride: 4 * b.Dx(), Rect: b}
		return &x.rgba, nil
	}
	switch x.planes {
	case xPlanesDst:
		return &x.ycc, nil
	case xPlanesScratch:
		// Predicted RGB, but a later APP0 or APP14 segment made it YCbCr:
		// the kept planes become the image's, and x lets go of them.
		m := x.ycc
		x.pl[0], x.pl[1], x.pl[2] = nil, nil, nil
		return &m, nil
	}
	return d.img3, nil
}

// resultPacked writes the packed pixels of a DecodeInto or DecodeIntoRGBA
// call (§5.2): those that draw.Draw(dst, b, m, b.Min, draw.Src) writes
// into an *image.RGBA or *image.NRGBA of m's bounds b, where m is Decode's
// image, with Decode's errors. It returns x.packed.
func (x *extState) resultPacked(d *decoder) (image.Image, error) {
	var b image.Rectangle
	if d.img1 != nil {
		b = d.img1.Rect
	} else {
		b = d.img3.Rect
		// The errors of applyBlack and convertToRGB, which come before
		// they convert anything.
		var err error
		switch {
		case d.blackPix != nil:
			err = xBlackCheck(d)
		case d.isRGB():
			err = xRGBCheck(d)
		}
		if err != nil {
			return nil, err
		}
	}
	var cand []byte
	switch m := x.dst.(type) {
	case *image.NRGBA:
		cand = m.Pix
	case *image.RGBA:
		cand = m.Pix
	}
	pix := x.outBuf(cand, 4*b.Dx()*b.Dy())
	if err := x.packBands(d, pix, b); err != nil {
		return nil, err
	}
	x.packed = image.NRGBA{Pix: pix, Stride: 4 * b.Dx(), Rect: b}
	return &x.packed, nil
}

// xPackRows writes the packed pixels of the rows [y0, y1) of the frame,
// counted from the top of its bounds, into pix, 4 bytes per pixel of the
// bounds' width: every byte of those rows and nothing else. Each row is
// converted on its own, from its own source row and the chroma row that
// covers it, so rows split into bands (packBands, x_bands.go) give the
// bytes of one call for all of them. resultPacked's checks come first.
func xPackRows(d *decoder, pix []byte, y0, y1 int) {
	switch {
	case d.img1 != nil:
		xPackGray(pix, d.img1, y0, y1)
	case d.blackPix != nil:
		// draw.Draw converts each CMYK pixel with color.CMYKToRGB (its
		// drawCMYK, and the RGBA64 path's CMYK.RGBA()>>8 is the same).
		xBlackRows(d, pix, y0, y1)
		w := 4 * d.img3.Rect.Dx()
		for i := w * y0; i+4 <= w*y1; i += 4 {
			p := pix[i : i+4 : i+4]
			p[0], p[1], p[2] = color.CMYKToRGB(p[0], p[1], p[2], p[3])
			p[3] = 255
		}
	case d.isRGB():
		// convertToRGB's pixels are opaque RGBA, which draw.Draw copies.
		xRGBRows(d, pix, y0, y1)
	default:
		xPackYCbCr(pix, d.img3, y0, y1)
	}
}

// deliver gives the call's result to dst: a result in one of xDecState's
// images is copied into dst (or, for packed output without a dst, into a
// new image of the call's type), which is returned; any other result is
// returned as it is.
func (s *xDecState) deliver(m image.Image) image.Image {
	switch m {
	case image.Image(&s.gray):
		dst := s.dst.(*image.Gray)
		*dst = s.gray
		return dst
	case image.Image(&s.ycc):
		dst := s.dst.(*image.YCbCr)
		*dst = s.ycc
		return dst
	case image.Image(&s.rgba):
		dst := s.dst.(*image.RGBA)
		*dst = s.rgba
		return dst
	case image.Image(&s.cmyk):
		dst := s.dst.(*image.CMYK)
		*dst = s.cmyk
		return dst
	case image.Image(&s.packed):
		switch dst := s.dst.(type) {
		case *image.NRGBA:
			*dst = s.packed
			return dst
		case *image.RGBA:
			*dst = image.RGBA(s.packed)
			return dst
		}
		if s.packedRGBA {
			p := image.RGBA(s.packed)
			return &p
		}
		p := s.packed
		return &p
	}
	return m
}

// outBuf returns n bytes for an output of four bytes per pixel: cand[:n]
// if cand's memory can take them (xSpare), else new memory. It is never
// nil, as image.NewRGBA's Pix is not, even when n is 0.
func (s *xDecState) outBuf(cand []byte, n int) []byte {
	if cand != nil && xSpare(cand, s.data) >= n {
		return cand[:n]
	}
	return make([]byte, n)
}

// xConvertToRGB is decoder.convertToRGB writing into pix, 4 bytes per
// pixel of d.img3's bounds, instead of a new image: the same checks and
// errors (xRGBCheck), and every byte written (xRGBRows). TestXForkSums
// records convertToRGB's sum, so that a change to it fails until this copy
// follows.
func xConvertToRGB(d *decoder, pix []byte) error {
	if err := xRGBCheck(d); err != nil {
		return err
	}
	xRGBRows(d, pix, 0, d.img3.Rect.Dy())
	return nil
}

// xRGBCheck returns convertToRGB's error for the frame, if it has one.
func xRGBCheck(d *decoder) error {
	h0, h1, h2 := d.comp[0].h, d.comp[1].h, d.comp[2].h
	v0, v1, v2 := d.comp[0].v, d.comp[1].v, d.comp[2].v
	if (h1 != h2) || (h0%h1 != 0) || (v1 != v2) || (v0%v1 != 0) {
		return errUnsupportedSubsamplingRatio
	}
	return nil
}

// xRGBRows is convertToRGB's loop for the rows [y0, y1) of d.img3's bounds,
// counted from their top, writing 4 bytes per pixel into pix. The frame
// has passed xRGBCheck.
func xRGBRows(d *decoder, pix []byte, y0, y1 int) {
	cScale := d.comp[0].h / d.comp[1].h
	bounds := d.img3.Bounds()
	stride := 4 * bounds.Dx()
	for y := bounds.Min.Y + y0; y < bounds.Min.Y+y1; y++ {
		po := (y - bounds.Min.Y) * stride
		yo := d.img3.YOffset(bounds.Min.X, y)
		co := d.img3.COffset(bounds.Min.X, y)
		for i, iMax := 0, bounds.Max.X-bounds.Min.X; i < iMax; i++ {
			pix[po+4*i+0] = d.img3.Y[yo+i]
			pix[po+4*i+1] = d.img3.Cb[co+i/cScale]
			pix[po+4*i+2] = d.img3.Cr[co+i/cScale]
			pix[po+4*i+3] = 255
		}
	}
}

// applyBlack is decoder.applyBlack writing into pix, 4 bytes per pixel of
// d.img3's bounds, instead of a new image: the same checks and errors
// (xBlackCheck), and the same bytes, every one of them written
// (xBlackRows). TestXForkSums records applyBlack's sum.
func (x *extState) applyBlack(d *decoder, pix []byte) error {
	if err := xBlackCheck(d); err != nil {
		return err
	}
	xBlackRows(d, pix, 0, d.img3.Rect.Dy())
	return nil
}

// xBlackCheck returns applyBlack's error for the frame, if it has one.
func xBlackCheck(d *decoder) error {
	if !d.adobeTransformValid {
		return UnsupportedError("unknown color model: 4-component JPEG doesn't have Adobe APP14 metadata")
	}
	return nil
}

// xBlackRows is applyBlack's conversion of the rows [y0, y1) of d.img3's
// bounds, counted from their top, into pix, 4 bytes per pixel: every byte
// of those rows (new memory is zero where imageutil.DrawYCbCr declines a
// ratio; reused memory is cleared to match). The frame has passed
// xBlackCheck.
func xBlackRows(d *decoder, pix []byte, y0, y1 int) {
	bounds := d.img3.Bounds()
	stride := 4 * bounds.Dx()
	if d.adobeTransform != adobeTransformUnknown {
		// YCbCrK: the YCbCr part to RGB, inverted to CMY, and the
		// original K, as applyBlack.
		band := image.Rect(bounds.Min.X, bounds.Min.Y+y0, bounds.Max.X, bounds.Min.Y+y1)
		hdr := image.RGBA{Pix: pix, Stride: stride, Rect: bounds}
		if !imageutil.DrawYCbCr(&hdr, band, d.img3, band.Min) {
			clear(pix[y0*stride : y1*stride])
		}
		for iBase, y := y0*stride, band.Min.Y; y < band.Max.Y; iBase, y = iBase+stride, y+1 {
			for i, x := iBase+3, bounds.Min.X; x < bounds.Max.X; i, x = i+4, x+1 {
				pix[i] = 255 - d.blackPix[(y-bounds.Min.Y)*d.blackStride+(x-bounds.Min.X)]
			}
		}
		return
	}

	translations := [4]struct {
		src    []byte
		stride int
	}{
		{d.img3.Y, d.img3.YStride},
		{d.img3.Cb, d.img3.CStride},
		{d.img3.Cr, d.img3.CStride},
		{d.blackPix, d.blackStride},
	}
	for t, translation := range translations {
		subsample := d.comp[t].h != d.comp[0].h || d.comp[t].v != d.comp[0].v
		for iBase, y := y0*stride, bounds.Min.Y+y0; y < bounds.Min.Y+y1; iBase, y = iBase+stride, y+1 {
			sy := y - bounds.Min.Y
			if subsample {
				sy /= 2
			}
			for i, x := iBase+t, bounds.Min.X; x < bounds.Max.X; i, x = i+4, x+1 {
				sx := x - bounds.Min.X
				if subsample {
					sx /= 2
				}
				pix[i] = 255 - translation.src[sy*translation.stride+sx]
			}
		}
	}
}

// xPackGray writes the rows [y0, y1) of m's pixels, counted from the top
// of its bounds, as R = G = B = Y, A = 255 (draw.Draw's drawGray, and the
// RGBA64 path's Gray.RGBA()>>8).
func xPackGray(pix []byte, m *image.Gray, y0, y1 int) {
	w := m.Rect.Dx()
	for y := y0; y < y1; y++ {
		src := m.Pix[y*m.Stride : y*m.Stride+w]
		dst := pix[4*w*y : 4*w*(y+1)]
		for i, v := range src {
			p := dst[4*i : 4*i+4 : 4*i+4]
			p[0], p[1], p[2], p[3] = v, v, v, 255
		}
	}
}

// xPackYCbCr writes the rows [y0, y1) of m's pixels, counted from the top
// of its bounds, as draw.Draw does: imageutil.DrawYCbCr for the ratios it
// takes (4:4:4, flex mode's planes included, 4:2:2, 4:2:0, 4:4:0), which
// converts each row on its own, and for 4:1:1 and 4:1:0 draw.Draw's
// generic path, which reads each pixel's chroma at COffset and converts it
// with the arithmetic of color.YCbCrToRGB (YCbCr.RGBA()>>8 equals it).
func xPackYCbCr(pix []byte, m *image.YCbCr, y0, y1 int) {
	b := m.Rect
	band := image.Rect(b.Min.X, b.Min.Y+y0, b.Max.X, b.Min.Y+y1)
	hdr := image.RGBA{Pix: pix, Stride: 4 * b.Dx(), Rect: b}
	if imageutil.DrawYCbCr(&hdr, band, m, band.Min) {
		return
	}
	i := 4 * b.Dx() * y0
	for y := band.Min.Y; y < band.Max.Y; y++ {
		for x := band.Min.X; x < band.Max.X; x++ {
			yi, ci := m.YOffset(x, y), m.COffset(x, y)
			r, g, bb := color.YCbCrToRGB(m.Y[yi], m.Cb[ci], m.Cr[ci])
			p := pix[i : i+4 : i+4]
			p[0], p[1], p[2], p[3] = r, g, bb, 255
			i += 4
		}
	}
}
