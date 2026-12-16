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

import "time"

// The thresholds of the extended decoder and encoder (docs/extended-api.md
// §9): below them a stage costs more than it saves, and the serial path
// runs instead. They are variables so that tests can set them to 0 and
// reach every stage with small inputs (xZeroThresholds, in the tests); the
// values are estimates until track 1E calibrates them on the M5.
var (
	// xMinWork and xMinWorkPerHelper gate every fan-out to helpers: the
	// estimated work of all items, and of each helper's share.
	xMinWork          = time.Millisecond
	xMinWorkPerHelper = 250 * time.Microsecond

	// xRSTMinIntervals is the fewest restart intervals in a group that a
	// helper decodes (x_rst.go).
	xRSTMinIntervals = 4

	// xPipeMinBlocks is the smallest sequential scan, in blocks, that the
	// pipeline takes (x_pipe.go): about 0.7 MP at 4:2:0.
	xPipeMinBlocks = 16384

	// xConvMinRows is the fewest pixel rows in a band of the colour
	// conversion that DecodeInto runs at EOI.
	xConvMinRows = 64

	// xProgPipeMinScans and xProgPipeMinBlocks gate the progressive scan
	// pipeline (x_prog_record.go, x_prog_pipe.go): a progressive frame
	// with at least that many scans and blocks (960x1280 at 4:2:0 has
	// 28 800).
	xProgPipeMinScans  = 2
	xProgPipeMinBlocks = 16384

	// xBandsMinRecon is the least estimated time of a progressive final
	// pass that is split into bands (x_bands.go). It keeps 960x1280 files
	// (0.4-1.0 ms) serial.
	xBandsMinRecon = time.Millisecond

	// The encoder splits a sequential image into at least xEncMinBands
	// bands of at least xEncMinBandRows MCU rows, when it has at least
	// xEncMinBandWork of estimated work. The progressive encoder fills its
	// coefficient store in bands under the same rules and codes scans in
	// parallel from xEncProgMinScanWork of estimated entropy coding.
	xEncMinBands        = 2
	xEncMinBandRows     = 8
	xEncMinBandWork     = 2 * time.Millisecond
	xEncProgMinScanWork = time.Millisecond
)

// xBandRows is the number of block rows in a band of the progressive final
// pass (x_bands.go). It is a size, not a threshold: the tests leave it.
var xBandRows = 8

// xKnobs turns stages of the extended decoder off, for the tests that
// compare a stage with the path without it; the dispatch of the scan and
// reconstruct hooks (x_ext.go) reads it. It is all false outside tests,
// and the tests that set it do not run in parallel with other tests.
var xKnobs struct {
	noRST      bool // sequential scans: no RST groups (x_rst.go)
	noPipe     bool // sequential scans: no pipeline (x_pipe.go)
	noProgPipe bool // progressive frames: no scan pipeline (x_prog_record.go, x_prog_pipe.go)
	noProgKern bool // progressive scans: decScanProg, not the forked kernels (x_prog_kern.go)
	noBands    bool // progressive final pass: the core pass, not bands (x_bands.go)
}
