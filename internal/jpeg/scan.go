// Copyright 2012 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package jpeg

import (
	"image"

	"github.com/lEx0/go-jpeg-turbo/internal/dct"
)

// makeImg allocates and initializes the destination image.
func (d *decoder) makeImg(mxx, myy int) {
	l := d.layout(mxx, myy)
	if d.nComp == 1 {
		m := image.NewGray(image.Rect(0, 0, l.w, l.h))
		d.img1 = m.SubImage(image.Rect(0, 0, d.width, d.height)).(*image.Gray)
		return
	}

	d.flex = l.flex
	m := image.NewYCbCr(image.Rect(0, 0, l.w, l.h), l.ratio)
	d.img3 = m.SubImage(image.Rect(0, 0, d.width, d.height)).(*image.YCbCr)

	if d.nComp == 4 {
		d.blackPix = make([]byte, l.blackStride*l.blackRows)
		d.blackStride = l.blackStride
	}
}

// imgLayout is the shape of the image that makeImg allocates for a frame
// of mxx by myy MCUs.
type imgLayout struct {
	// w and h are the size in pixels of the full image, padded to whole
	// MCUs; makeImg returns its subimage of the frame's size.
	w, h int
	// ratio is the subsample ratio of the image.YCbCr (three and four
	// components); flex mode uses 4:4:4.
	ratio image.YCbCrSubsampleRatio
	// flex reports non-standard subsampling (see decoder.flex).
	flex bool
	// blackStride and blackRows are the size of the fourth plane (four
	// components only).
	blackStride, blackRows int
}

// layout returns the shape of the image that makeImg allocates, without
// changing d. It is makeImg's computation on its own, for the code that
// needs the shape before makeImg runs, or in place of it: the extended
// decoder reports flex mode and the ratio at the first SOS marker (d.flex
// is set only by makeImg, after that) and places its planes in memory
// that it keeps between decodes. d must hold a frame that processSOF
// accepted (d.nComp != 0): before one, the sampling factors are zero and
// layout divides by them.
func (d *decoder) layout(mxx, myy int) imgLayout {
	if d.nComp == 1 {
		return imgLayout{w: 8 * mxx, h: 8 * myy}
	}
	l := imgLayout{w: 8 * d.maxH * mxx, h: 8 * d.maxV * myy}

	// Determine if we need flex mode for non-standard subsampling.
	// Flex mode is needed when:
	// - Cb and Cr have different sampling factors, or
	// - The Y component doesn't have the maximum sampling factors, or
	// - The ratio doesn't match any standard YCbCrSubsampleRatio.
	l.ratio = image.YCbCrSubsampleRatio444
	if d.comp[1].h != d.comp[2].h || d.comp[1].v != d.comp[2].v ||
		d.maxH != d.comp[0].h || d.maxV != d.comp[0].v {
		l.flex = true
	} else {
		hRatio := d.maxH / d.comp[1].h
		vRatio := d.maxV / d.comp[1].v
		switch hRatio<<4 | vRatio {
		case 0x11:
			l.ratio = image.YCbCrSubsampleRatio444
		case 0x12:
			l.ratio = image.YCbCrSubsampleRatio440
		case 0x21:
			l.ratio = image.YCbCrSubsampleRatio422
		case 0x22:
			l.ratio = image.YCbCrSubsampleRatio420
		case 0x41:
			l.ratio = image.YCbCrSubsampleRatio411
		case 0x42:
			l.ratio = image.YCbCrSubsampleRatio410
		default:
			l.flex = true
		}
	}

	if d.nComp == 4 {
		l.blackStride = 8 * d.comp[3].h * mxx
		l.blackRows = 8 * d.comp[3].v * myy
	}
	return l
}

// Specified in section B.2.3.
func (d *decoder) processSOS(n int) error {
	if d.nComp == 0 {
		return FormatError("missing SOF marker")
	}
	d.nScans++
	if d.nScans > maxScans {
		return UnsupportedError("too many scans")
	}
	if n < 6 || 4+2*d.nComp < n || n%2 != 0 {
		return FormatError("SOS has wrong length")
	}
	if err := d.readFull(d.tmp[:n]); err != nil {
		return err
	}
	nComp := int(d.tmp[0])
	if n != 4+2*nComp {
		return FormatError("SOS length inconsistent with number of components")
	}
	var scan [maxComponents]decScanComp
	totalHV := 0
	for i := 0; i < nComp; i++ {
		cs := d.tmp[1+2*i] // Component selector.
		compIndex := -1
		for j, comp := range d.comp[:d.nComp] {
			if cs == comp.c {
				compIndex = j
			}
		}
		if compIndex < 0 {
			return FormatError("unknown component selector")
		}
		scan[i].compIndex = uint8(compIndex)
		// Section B.2.3 states that "the value of Cs_j shall be different from
		// the values of Cs_1 through Cs_(j-1)". Since we have previously
		// verified that a frame's component identifiers (C_i values in section
		// B.2.2) are unique, it suffices to check that the implicit indexes
		// into d.comp are unique.
		for j := 0; j < i; j++ {
			if scan[i].compIndex == scan[j].compIndex {
				return FormatError("repeated component selector")
			}
		}
		totalHV += d.comp[compIndex].h * d.comp[compIndex].v

		// The baseline t <= 1 restriction is specified in table B.3.
		scan[i].td = d.tmp[2+2*i] >> 4
		if t := scan[i].td; t > maxTh || (d.baseline && t > 1) {
			return FormatError("bad Td value")
		}
		scan[i].ta = d.tmp[2+2*i] & 0x0f
		if t := scan[i].ta; t > maxTh || (d.baseline && t > 1) {
			return FormatError("bad Ta value")
		}
	}
	// Section B.2.3 states that if there is more than one component then the
	// total H*V values in a scan must be <= 10.
	if d.nComp > 1 && totalHV > 10 {
		return FormatError("total sampling factors too large")
	}

	// zigStart and zigEnd are the spectral selection bounds.
	// ah and al are the successive approximation high and low values.
	// The spec calls these values Ss, Se, Ah and Al.
	//
	// For progressive JPEGs, these are the two more-or-less independent
	// aspects of progression. Spectral selection progression is when not
	// all of a block's 64 DCT coefficients are transmitted in one pass.
	// For example, three passes could transmit coefficient 0 (the DC
	// component), coefficients 1-5, and coefficients 6-63, in zig-zag
	// order. Successive approximation is when not all of the bits of a
	// band of coefficients are transmitted in one pass. For example,
	// three passes could transmit the 6 most significant bits, followed
	// by the second-least significant bit, followed by the least
	// significant bit.
	//
	// For sequential JPEGs, these parameters are hard-coded to 0/63/0/0, as
	// per table B.3.
	zigStart, zigEnd, ah, al := int32(0), int32(blockSize-1), uint32(0), uint32(0)
	if d.progressive {
		zigStart = int32(d.tmp[1+2*nComp])
		zigEnd = int32(d.tmp[2+2*nComp])
		ah = uint32(d.tmp[3+2*nComp] >> 4)
		al = uint32(d.tmp[3+2*nComp] & 0x0f)
		if (zigStart == 0 && zigEnd != 0) || zigStart > zigEnd || blockSize <= zigEnd {
			return FormatError("bad spectral selection bounds")
		}
		if zigStart != 0 && nComp != 1 {
			return FormatError("progressive AC coefficients for more than one component")
		}
		// Table B.3 limits Ah and Al to 0-13.
		if ah > 13 || al > 13 || (ah != 0 && ah != al+1) {
			return FormatError("bad successive approximation values")
		}
	}

	// Validate and record which coefficient bit positions are being decoded.
	// For progressive JPEGs, ITU-T T.81 Annex G requires each coefficient to
	// be sent first with ah == 0, then refined strictly one bit at a time
	// (ah == prevAl, al == ah-1).
	//
	// For sequential JPEGs (zigStart == 0, zigEnd == 63, ah == 0, al == 0),
	// each component may be scanned only once.
	for i := range nComp {
		compIndex := scan[i].compIndex
		var want uint8
		if ah != 0 {
			want = uint8(ah + 1)
		}
		next := uint8(al + 1)
		for zig := zigStart; zig <= zigEnd; zig++ {
			if d.coefBits[compIndex][zig] != want {
				if d.progressive {
					return FormatError("inconsistent progressive scan")
				}
				return FormatError("duplicate component scan")
			}
			d.coefBits[compIndex][zig] = next
		}
	}

	// mxx and myy are the number of MCUs (Minimum Coded Units) in the image.
	// The MCU dimensions are based on the maximum sampling factors.
	// For standard subsampling, maxH/maxV equals h0/v0 (Y's factors).
	// For flex mode, Y may not have the maximum factors.
	mxx := (d.width + 8*d.maxH - 1) / (8 * d.maxH)
	myy := (d.height + 8*d.maxV - 1) / (8 * d.maxV)
	if d.img1 == nil && d.img3 == nil {
		if d.ext != nil {
			if err := d.ext.makeImg(d, mxx, myy); err != nil {
				return err
			}
		} else {
			d.makeImg(mxx, myy)
		}
	}
	if d.progressive {
		for i := 0; i < nComp; i++ {
			compIndex := scan[i].compIndex
			if d.progCoeffs[compIndex] == nil {
				nBlocks := mxx * myy * d.comp[compIndex].h * d.comp[compIndex].v
				if d.ext != nil {
					d.progCoeffs[compIndex] = d.ext.coeffs(d, int(compIndex), nBlocks)
				} else {
					d.progCoeffs[compIndex] = make([]block, nBlocks)
				}
			}
		}
	}

	d.bits = bits{}
	if !d.decKeepEOBRun {
		d.eobRun = 0
	} else if d.eobRun != 0 {
		d.decKeptEOBRun = true
	}
	if d.ext != nil {
		// The scan goes by value: a pointer to scan or to a struct on this
		// stack would escape through the interface call, and processSOS
		// would allocate on every scan of every decode, Decode's included.
		return d.ext.scan(d, xScan{
			nComp: nComp, comps: scan, mxx: mxx, myy: myy,
			zigStart: zigStart, zigEnd: zigEnd, ah: ah, al: al,
		})
	}
	if !d.progressive {
		return d.decScanSeq(nComp, &scan, mxx, myy)
	}
	return d.decScanProg(nComp, &scan, mxx, myy, zigStart, zigEnd, ah, al)
}

// decProcessRST reads the RST marker expected after a restart interval and
// resets the entropy decoder: the Huffman decoder state and, as per section
// G.1.2.2, the progressive decoder state. The caller resets the DC
// predictions (section F.2.1.3.1).
func (d *decoder) decProcessRST(expectedRST *uint8) error {
	// For well-formed input, the RST[0-7] restart marker follows
	// immediately. For corrupt input, call findRST to try to
	// resynchronize.
	if err := d.readFull(d.tmp[:2]); err != nil {
		return err
	} else if d.tmp[0] != 0xff || d.tmp[1] != *expectedRST {
		if err := d.findRST(*expectedRST); err != nil {
			return err
		}
	}
	*expectedRST++
	if *expectedRST == rst7Marker+1 {
		*expectedRST = rst0Marker
	}
	// Reset the Huffman decoder.
	d.bits = bits{}
	// Reset the progressive decoder state, as per section G.1.2.2.
	d.eobRun = 0
	return nil
}

// decBlockExact decodes one block of a scan with image/jpeg's decoder: it is
// the body of processSOS's block loop. dcH and acH are the scan component's
// DC and AC tables, and dc its DC prediction.
func (d *decoder) decBlockExact(b *block, dcH, acH *huffman, dc *int32, zigStart, zigEnd int32, ah, al uint32) error {
	if ah != 0 {
		return d.refine(b, acH, zigStart, zigEnd, 1<<al)
	}
	zig := zigStart
	if zig == 0 {
		zig++
		// Decode the DC coefficient, as specified in section F.2.2.1.
		value, err := d.decodeHuffman(dcH)
		if err != nil {
			return err
		}
		if value > 16 {
			return UnsupportedError("excessive DC component")
		}
		dcDelta, err := d.receiveExtend(value)
		if err != nil {
			return err
		}
		*dc += dcDelta
		b[0] = *dc << al
	}

	if zig <= zigEnd && d.eobRun > 0 {
		d.eobRun--
		return nil
	}
	// Decode the AC coefficients, as specified in section F.2.2.2.
	for ; zig <= zigEnd; zig++ {
		value, err := d.decodeHuffman(acH)
		if err != nil {
			return err
		}
		val0 := value >> 4
		val1 := value & 0x0f
		if val1 != 0 {
			zig += int32(val0)
			if zig > zigEnd {
				break
			}
			ac, err := d.receiveExtend(val1)
			if err != nil {
				return err
			}
			b[unzig[zig]] = ac << al
		} else {
			if val0 != 0x0f {
				d.eobRun = uint16(1 << val0)
				if val0 != 0 {
					bits, err := d.decodeBits(int32(val0))
					if err != nil {
						return err
					}
					d.eobRun |= uint16(bits)
				}
				d.eobRun--
				break
			}
			zig += 0x0f
		}
	}
	return nil
}

// refine decodes a successive approximation refinement block, as specified in
// section G.1.2.
func (d *decoder) refine(b *block, h *huffman, zigStart, zigEnd, delta int32) error {
	// Refining a DC component is trivial.
	if zigStart == 0 {
		if zigEnd != 0 {
			panic("unreachable")
		}
		bit, err := d.decodeBit()
		if err != nil {
			return err
		}
		if bit {
			b[0] |= delta
		}
		return nil
	}

	// Refining AC components is more complicated; see sections G.1.2.2 and G.1.2.3.
	zig := zigStart
	if d.eobRun == 0 {
	loop:
		for ; zig <= zigEnd; zig++ {
			z := int32(0)
			value, err := d.decodeHuffman(h)
			if err != nil {
				return err
			}
			val0 := value >> 4
			val1 := value & 0x0f

			switch val1 {
			case 0:
				if val0 != 0x0f {
					d.eobRun = uint16(1 << val0)
					if val0 != 0 {
						bits, err := d.decodeBits(int32(val0))
						if err != nil {
							return err
						}
						d.eobRun |= uint16(bits)
					}
					break loop
				}
			case 1:
				z = delta
				bit, err := d.decodeBit()
				if err != nil {
					return err
				}
				if !bit {
					z = -z
				}
			default:
				return FormatError("unexpected Huffman code")
			}

			zig, err = d.refineNonZeroes(b, zig, zigEnd, int32(val0), delta)
			if err != nil {
				return err
			}
			if zig > zigEnd {
				return FormatError("too many coefficients")
			}
			if z != 0 {
				b[unzig[zig]] = z
			}
		}
	}
	if d.eobRun > 0 {
		d.eobRun--
		if _, err := d.refineNonZeroes(b, zig, zigEnd, -1, delta); err != nil {
			return err
		}
	}
	return nil
}

// refineNonZeroes refines non-zero entries of b in zig-zag order. If nz >= 0,
// the first nz zero entries are skipped over.
func (d *decoder) refineNonZeroes(b *block, zig, zigEnd, nz, delta int32) (int32, error) {
	for ; zig <= zigEnd; zig++ {
		u := unzig[zig]
		if b[u] == 0 {
			if nz == 0 {
				break
			}
			nz--
			continue
		}
		bit, err := d.decodeBit()
		if err != nil {
			return 0, err
		}
		if !bit {
			continue
		}
		if b[u] >= 0 {
			b[u] += delta
		} else {
			b[u] -= delta
		}
	}
	return zig, nil
}

func (d *decoder) reconstructProgressiveImage() error {
	// The mxx, by and bx variables have the same meaning as in the
	// processSOS method.
	mxx := (d.width + 8*d.maxH - 1) / (8 * d.maxH)
	for i := 0; i < d.nComp; i++ {
		if d.progCoeffs[i] == nil {
			continue
		}
		v := 8 * d.maxV / d.comp[i].v
		h := 8 * d.maxH / d.comp[i].h
		stride := mxx * d.comp[i].h
		if d.flex {
			for by := 0; by*v < d.height; by++ {
				for bx := 0; bx*h < d.width; bx++ {
					if err := d.reconstructBlock(&d.progCoeffs[i][by*stride+bx], bx, by, i); err != nil {
						return err
					}
				}
			}
			continue
		}
		// reconstructBlock without the per-block set-up.
		qt := &d.decQuant[d.comp[i].tq]
		pix, pixStride, ok := d.decPlane(i)
		if !ok {
			return UnsupportedError("too many components")
		}
		coeffs := d.progCoeffs[i]
		for by := 0; by*v < d.height; by++ {
			row := coeffs[by*stride:]
			for bx := 0; bx*h < d.width; bx++ {
				dct.DequantIDCTStore((*dct.Block)(&row[bx]), qt, pix[8*(by*pixStride+bx):], pixStride)
			}
		}
	}
	return nil
}

// reconstructBlock dequantizes, performs the inverse DCT and stores the block
// to the image. The contents of b are unspecified afterwards.
func (d *decoder) reconstructBlock(b *block, bx, by, compIndex int) error {
	qt := &d.decQuant[d.comp[compIndex].tq]

	var h, v int
	if d.flex {
		// Flex mode: scale bx and by according to the component's sampling factors.
		h = d.comp[compIndex].expandH
		v = d.comp[compIndex].expandV
		bx, by = bx*h, by*v
	}

	dst, stride, ok := d.decPlane(compIndex)
	if !ok {
		return UnsupportedError("too many components")
	}
	dst = dst[8*(by*stride+bx):]

	if d.flex {
		dct.DequantIDCT((*dct.Block)(b), qt)
		// Flex mode: expand each source pixel to h×v destination pixels.
		for y := 0; y < 8; y++ {
			y8 := y * 8
			yv := y * v
			for x := 0; x < 8; x++ {
				val := uint8(max(0, min(255, b[y8+x]+128)))
				xh := x * h
				for yy := 0; yy < v; yy++ {
					for xx := 0; xx < h; xx++ {
						dst[(yv+yy)*stride+xh+xx] = val
					}
				}
			}
		}
		return nil
	}

	// Dequantize, IDCT, level shift by +128, clip to [0, 255], and write to dst.
	dct.DequantIDCTStore((*dct.Block)(b), qt, dst, stride)
	return nil
}

// decPlane returns the sample plane and stride of component compIndex
// (ok is false if there is none).
func (d *decoder) decPlane(compIndex int) (pix []byte, stride int, ok bool) {
	if d.nComp == 1 {
		return d.img1.Pix, d.img1.Stride, true
	}
	switch compIndex {
	case 0:
		return d.img3.Y, d.img3.YStride, true
	case 1:
		return d.img3.Cb, d.img3.CStride, true
	case 2:
		return d.img3.Cr, d.img3.CStride, true
	case 3:
		return d.blackPix, d.blackStride, true
	}
	return nil, 0, false
}

// findRST advances past the next RST restart marker that matches expectedRST.
// Other than I/O errors, it is also an error if we encounter an {0xFF, M}
// two-byte marker sequence where M is not 0x00, 0xFF or the expectedRST.
//
// This is similar to libjpeg's jdmarker.c's next_marker function.
// https://github.com/libjpeg-turbo/libjpeg-turbo/blob/2dfe6c0fe9e18671105e94f7cbf044d4a1d157e6/jdmarker.c#L892-L935
//
// Precondition: d.tmp[:2] holds the next two bytes of JPEG-encoded input
// (input in the d.readFull sense).
func (d *decoder) findRST(expectedRST uint8) error {
	for {
		// i is the index such that, at the bottom of the loop, we read 2-i
		// bytes into d.tmp[i:2], maintaining the invariant that d.tmp[:2]
		// holds the next two bytes of JPEG-encoded input. It is either 0 or 1,
		// so that each iteration advances by 1 or 2 bytes (or returns).
		i := 0

		if d.tmp[0] == 0xff {
			if d.tmp[1] == expectedRST {
				return nil
			} else if d.tmp[1] == 0xff {
				i = 1
			} else if d.tmp[1] != 0x00 {
				// libjpeg's jdmarker.c's jpeg_resync_to_restart does something
				// fancy here, treating RST markers within two (modulo 8) of
				// expectedRST differently from RST markers that are 'more
				// distant'. Until we see evidence that recovering from such
				// cases is frequent enough to be worth the complexity, we take
				// a simpler approach for now. Any marker that's not 0x00, 0xff
				// or expectedRST is a fatal FormatError.
				return FormatError("bad RST marker")
			}

		} else if d.tmp[1] == 0xff {
			d.tmp[0] = 0xff
			i = 1
		}

		if err := d.readFull(d.tmp[i:2]); err != nil {
			return err
		}
	}
}
