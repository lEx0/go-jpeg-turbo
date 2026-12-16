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

import "sync/atomic"

// The G7 counters (docs/extended-api.md §11). A fast path that falls back
// gives the same image and error as the path it replaces, so equality
// alone cannot tell a test whether the path it means to test ran. The hook
// points of the extended decoder and encoder count what they did; tests
// assert the counts, and benchmarks print them.

// xCounter names a count.
type xCounter uint8

const (
	// xCntSeqCore counts sequential scans decoded by the core loop
	// (decScanSeq): neither RST groups nor the pipeline took them.
	xCntSeqCore xCounter = iota
	// xCntProgCore counts progressive scans decoded by the core loop
	// (decScanProg).
	xCntProgCore
	// xCntProgKern counts progressive scans decoded by the serial kernels
	// of x_prog_kern.go (xScanProg).
	xCntProgKern
	// xCntReconCore counts progressive final passes run by the core
	// (reconstructProgressiveImage).
	xCntReconCore
	// xCntReconBands counts progressive final passes run in bands
	// (reconstructBands, x_bands.go), with or without helpers.
	xCntReconBands
	// xCntConvCore counts the packed conversions of DecodeInto and
	// DecodeIntoRGBA run in one call on the caller (packBands,
	// x_bands.go).
	xCntConvCore
	// xCntConvBands counts the packed conversions run in bands of rows on
	// parallel, with or without helpers (packBands).
	xCntConvBands
	// xCntHelpers counts the helpers that extState.parallel started
	// (x_bands.go).
	xCntHelpers

	xNumCounters
)

// xCounts holds the counts of one decoder or encoder. The hook points add
// to a field that is nil unless a test or a benchmark attached a set, so
// that outside them each costs one nil check. The counts are atomic
// because helpers count too.
type xCounts [xNumCounters]atomic.Uint64

// add counts one k; it does nothing if c is nil.
func (c *xCounts) add(k xCounter) {
	if c != nil {
		c[k].Add(1)
	}
}

// XCounts is a copy of the G7 counts of an XDecoder, one field per
// xCounter in their order, for the tests of package jpegdec, which cannot
// reach xCounts (TestXCountsForTest checks the fields against the
// counters).
type XCounts struct {
	SeqCore, ProgCore, ProgKern, ReconCore, ReconBands uint64
	ConvCore, ConvBands, Helpers                       uint64
}

// CountsForTest attaches a new set of G7 counts to x, which x's decodes
// add to from then on, and returns a function that reads them. It is for
// the tests of package jpegdec, as XZeroThresholdsForTest is, and must not
// be called while x decodes; the function it returns may be. Package jpeg
// does not reach it, so the drop-in binaries do not link it (G5).
func (x *XDecoder) CountsForTest() func() XCounts {
	c := new(xCounts)
	x.ext.counts = c
	return func() XCounts {
		return XCounts{
			SeqCore:    c[xCntSeqCore].Load(),
			ProgCore:   c[xCntProgCore].Load(),
			ProgKern:   c[xCntProgKern].Load(),
			ReconCore:  c[xCntReconCore].Load(),
			ReconBands: c[xCntReconBands].Load(),
			ConvCore:   c[xCntConvCore].Load(),
			ConvBands:  c[xCntConvBands].Load(),
			Helpers:    c[xCntHelpers].Load(),
		}
	}
}
