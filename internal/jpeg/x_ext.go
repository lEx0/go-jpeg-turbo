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

// The extended decoder behind package jpegdec (docs/extended-api.md): the
// core decoder of this package with hooks attached. Its code lives in the
// x_*.go files, under x-, X- or ext-prefixed names, and the core reaches it
// only through decoder.ext at these places, none of them per block or per
// MCU row (§10.2):
//
//	H1  ext          the decoder field, set by NewXDecoder only (reset keeps it)
//	H2  sof          decode, after a valid SOF segment
//	H3  sos          decode, at every SOS marker, before processSOS
//	H4  makeImg      processSOS, in place of decoder.makeImg
//	H5  coeffs       processSOS, in place of a component's coefficient make
//	H6  scan         processSOS, in place of decScanSeq and decScanProg
//	H7  reconstruct  decode, in place of reconstructProgressiveImage
//	H8  output       decode, in place of the code that returns the image
//
// Each hook gives the core's result until the track that owns it replaces
// it: a stub runs the core's code or declines (done == false). The stubs
// of the per-scan and final-pass stages are in the files of those tracks
// (x_rst.go, x_pipe.go, x_bands.go, x_prog_kern.go, x_prog_record.go,
// x_prog_pipe.go), so that each track replaces its own file and ships
// alone.

import (
	"image"
	"io"
)

// xHooks are the hooks of the extended decoder. The core calls them only
// through this interface (decoder.ext), never through *extState: Go's
// linker keeps the methods of a type that a reachable function calls
// directly, even through a pointer that is always nil, but keeps the
// methods behind an interface only where a conversion of the type to an
// interface is reachable. NewXDecoder is the only such conversion, so a
// program that uses package jpeg alone links none of the extended code
// (G5, docs/extended-api.md §11).
type xHooks interface {
	// sof runs after processSOF has accepted a SOF segment (H2). An error
	// ends the decode with it.
	sof(d *decoder) error
	// sos runs at every SOS marker before processSOS reads the segment
	// (H3). stop ends the decode, with err as its error and no image:
	// GetFeatures stops at the first SOS marker. The marker may come
	// before any SOF (d.nComp == 0): a hook that stops, or reads the
	// frame, must first return FormatError("missing SOF marker") then,
	// as processSOS and DecodeConfig do, before it computes the MCU
	// counts or calls decoder.layout, which divide by the sampling
	// factors (zero before a frame).
	sos(d *decoder) (stop bool, err error)
	// makeImg allocates the image in place of decoder.makeImg (H4), when
	// the first scan has passed processSOS's checks.
	makeImg(d *decoder, mxx, myy int) error
	// coeffs returns the coefficient buffer of n blocks of component ci of
	// a progressive frame, cleared, in place of processSOS's make at the
	// component's first scan (H5).
	coeffs(d *decoder, ci, n int) []block
	// scan decodes the entropy-coded data of a scan whose header
	// processSOS has read and checked (H6), in place of decScanSeq or
	// decScanProg.
	scan(d *decoder, s xScan) error
	// reconstruct runs the final pass of a progressive frame at EOI (H7),
	// in place of reconstructProgressiveImage.
	reconstruct(d *decoder) error
	// output returns the decoded image (H8), in place of the end of
	// decoder.decode.
	output(d *decoder) (image.Image, error)
}

// xScan is a scan as processSOS hands it to the scan hook (H6): the
// arguments of decScanSeq and decScanProg. It is passed by value (see
// processSOS).
type xScan struct {
	// The field of size zero makes xScan non-comparable, so that the
	// compiler generates no equality function for it. The descriptor of
	// xHooks, which every program that decodes links (the decoder's ext
	// field), reaches xScan's through the scan method's signature, and
	// would otherwise link that function, code of the extended decoder,
	// into the drop-in programs (G5 checks for it).
	_                [0]func()
	nComp            int
	comps            [maxComponents]decScanComp
	mxx, myy         int
	zigStart, zigEnd int32
	ah, al           uint32
}

// extState is the state that the hooks keep for an XDecoder.
type extState struct {
	// counts receives the G7 counts of the hook points (x_count.go). It is
	// nil unless a test or a benchmark attached a set.
	counts *xCounts
}

// sof checks the frame (H2). Stub: there is nothing to check; track 1A
// checks Limits.MaxPixels here.
func (x *extState) sof(d *decoder) error {
	return nil
}

// sos is the header stop (H3). Stub: it never stops, so processSOS reports
// an SOS marker before the frame. Track 1A stops at the first SOS marker
// for GetFeatures, which takes the frame's flex mode and ratio from
// decoder.layout; it must return FormatError("missing SOF marker") first
// when d.nComp == 0 (see xHooks.sos).
func (x *extState) sos(d *decoder) (stop bool, err error) {
	return false, nil
}

// makeImg allocates the image (H4). Stub: decoder.makeImg; track 1A checks
// Limits.MaxMemory against decoder.layout's shape and places the planes in
// memory that it keeps between decodes.
func (x *extState) makeImg(d *decoder, mxx, myy int) error {
	d.makeImg(mxx, myy)
	return nil
}

// coeffs returns a component's coefficient buffer (H5). Stub: a new one,
// as processSOS allocates it; d.decNZ[ci] stays nil, so that decScanProg
// allocates the mask at the component's first AC scan, as in the core.
// Track 1A hands out a buffer that it keeps, cleared, with d.decNZ[ci]
// cleared and d.decNZValid[ci] set: the state that decScanProg sets up
// for a mask it allocates, and nothing reads the mask before then.
func (x *extState) coeffs(d *decoder, ci, n int) []block {
	return make([]block, n)
}

// scan decodes a scan (H6) by the first stage that takes it: for a
// sequential scan, RST groups (x_rst.go), then the pipeline (x_pipe.go),
// then the core loop; for a progressive one, the record pass of the scan
// pipeline (x_prog_record.go), then the serial kernels (x_prog_kern.go).
// A stage that declines (done == false) has not touched the scan. xKnobs
// turns stages off.
func (x *extState) scan(d *decoder, s xScan) error {
	if !d.progressive {
		if !xKnobs.noRST {
			if done, err := x.scanRST(d, &s); done || err != nil {
				return err
			}
		}
		if !xKnobs.noPipe {
			if done, err := x.scanPipe(d, &s); done || err != nil {
				return err
			}
		}
		x.counts.add(xCntSeqCore)
		return d.decScanSeq(s.nComp, &s.comps, s.mxx, s.myy)
	}
	if !xKnobs.noProgPipe {
		if done, err := x.progRecord(d, &s); done || err != nil {
			return err
		}
	}
	if xKnobs.noProgKern {
		x.counts.add(xCntProgCore)
		return d.decScanProg(s.nComp, &s.comps, s.mxx, s.myy, s.zigStart, s.zigEnd, s.ah, s.al)
	}
	return x.scanProg(d, &s)
}

// reconstruct runs a progressive frame's final pass (H7): the scan
// pipeline's run, which decodes the scans that the record pass recorded
// and reconstructs as it goes (x_prog_pipe.go; it must not decline after
// a record pass), else the final pass in bands (x_bands.go), else the
// core pass.
func (x *extState) reconstruct(d *decoder) error {
	if !xKnobs.noProgPipe {
		if done, err := x.progRun(d); done || err != nil {
			return err
		}
	}
	if xKnobs.noBands {
		x.counts.add(xCntReconCore)
		return d.reconstructProgressiveImage()
	}
	return x.reconstructBands(d)
}

// output returns the image (H8). Stub: the end of decoder.decode, repeated
// (TestXStubsNeutral compares the two); track 1A writes DecodeInto's
// formats here.
func (x *extState) output(d *decoder) (image.Image, error) {
	if d.img1 != nil {
		return d.img1, nil
	}
	if d.img3 != nil {
		if d.blackPix != nil {
			return d.applyBlack()
		} else if d.isRGB() {
			return d.convertToRGB()
		}
		return d.img3, nil
	}
	return nil, FormatError("missing SOS marker")
}

// XDecoder is the decoder of package jpegdec: the core decoder, held by
// value so that a decode does not allocate its 15 KB, with the hooks
// attached. Track 1A gives it the methods that package jpegdec calls. It
// is not safe for concurrent use.
type XDecoder struct {
	d   decoder
	ext extState
}

// NewXDecoder returns an XDecoder. It holds the only conversion of
// *extState to xHooks (see xHooks), so only programs that call it link the
// extended decoder.
func NewXDecoder() *XDecoder {
	x := new(XDecoder)
	x.d.ext = &x.ext
	return x
}

// reset prepares x for the next decode (docs/extended-api.md §5.1). It
// zeroes the whole core decoder, the state that Decode starts from: the
// core assumes zero in nComp, maxH and maxV, quant, eobRun, nScans,
// coefBits, bits, bytes, the tables' nCodes, flex, progCoeffs, decNZ and
// decNZValid, and in decKeepEOBRun and decKeptEOBRun, and nothing may carry
// over from the previous input. Then it puts back the hooks and the memory
// that a decode rebuilds before reading it: the fast Huffman tables
// (huffman.decLUT), which decBuildLUT refills because zeroing has cleared
// decLUTValid.
//
// Coefficient and mask buffers kept for reuse must not be put back here: a
// non-nil progCoeffs[ci] skips processSOS's allocation, and
// reconstructProgressiveImage reconstructs every component that has one,
// where Decode leaves the plane of a component that no scan names at
// zero; a non-nil decNZ[ci] skips decScanProg's setting of decNZValid[ci].
// They reach the decoder through the coeffs hook (H5), at their
// component's first scan.
func (x *XDecoder) reset() {
	var luts [maxTc + 1][maxTh + 1]*decLUT
	for tc := range luts {
		for th := range luts[tc] {
			luts[tc][th] = x.d.huff[tc][th].decLUT
		}
	}
	ext := x.d.ext
	x.d = decoder{}
	x.d.ext = ext
	for tc := range luts {
		for th := range luts[tc] {
			x.d.huff[tc][th].decLUT = luts[tc][th]
		}
	}
}

// decode decodes a JPEG image from r through the hooks: with the stubs,
// it returns what Decode returns. x keeps r and the image until the next
// call.
func (x *XDecoder) decode(r io.Reader) (image.Image, error) {
	x.reset()
	return x.d.decode(r, false)
}
