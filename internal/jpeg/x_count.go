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
