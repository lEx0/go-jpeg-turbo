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

// Tests of the packed conversion of DecodeInto and DecodeIntoRGBA in bands
// of rows (packBands, x_bands.go). The oracle is the one of the serial
// conversion, draw.Draw of Decode's image (xDiffPacked, docs/extended-api.md
// §5.2): every band size, budget and GOMAXPROCS must give its bytes, into
// a dirty destination, and the G7 counters must show that the bands, and
// their helpers, ran.

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
	"github.com/lEx0/go-jpeg-turbo/internal/workers/workerstest"
)

// xPackInput is an input of the tests and Decode's result for it.
type xPackInput struct {
	name string
	data []byte
	want decodeResult
}

// xPackInputs returns the frames of every type, ratio and kind of
// xNativeInputs (gray, 4:4:4 to 4:1:0, flex, RGB, CMYK, YCCK, components
// that no scan names, zero heights, a truncated file) and the 960x1280
// bench files, with Decode's results.
func xPackInputs(tb testing.TB) []xPackInput {
	tb.Helper()
	ins := xNativeInputs(tb)
	for _, f := range []string{
		"../../testdata/bench/photo-960x1280-q75-420.jpg",
		"../../testdata/bench/photo-960x1280-q92-422-rst.jpg",
		"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
	} {
		ins = append(ins, xInput{filepath.Base(f), readFile(tb, f)})
	}
	out := make([]xPackInput, len(ins))
	for i, in := range ins {
		out[i] = xPackInput{in.name, in.data, decodeOurs(bytes.NewReader(in.data))}
	}
	return out
}

// xPackDst returns a packed destination of n bytes of capacity filled
// with 0xA5, with bogus fields: DecodeInto writes every byte it returns.
func xPackDst(rgba bool, n int) image.Image {
	pix := make([]byte, n)
	xFill(pix, 0xA5)
	if rgba {
		return &image.RGBA{Pix: pix[:1], Stride: 3, Rect: xBogusRect}
	}
	return &image.NRGBA{Pix: pix[:1], Stride: 3, Rect: xBogusRect}
}

// xPackCheck makes a DecodeInto and a DecodeIntoRGBA call of x on in, into
// dirty destinations, and compares them with draw.Draw of Decode's image.
// Where the decode succeeds, it checks the counts of the conversion: one
// conversion per call, in bands when the frame has at least 2 rows (the
// thresholds must be 0 and the band size xConvMinRows), with
// min(bands-1, budget) helpers each, none if the budget is exhausted. The
// final pass of a progressive frame must not run in bands (the noBands
// knob), so that the helpers are the conversion's.
func xPackCheck(t *testing.T, x *XDecoder, counts *xCounts, prefix string, in xPackInput, budget int, exhausted bool) {
	t.Helper()
	for _, rgba := range []bool{false, true} {
		before := counts.snapshot()
		n := 4096
		if in.want.img != nil {
			b := in.want.img.Bounds()
			n += 4 * b.Dx() * b.Dy()
		}
		x.ResetBytes(in.data)
		got := xCall(x, xModePacked, xPackDst(rgba, n))
		if d := xDiffPacked(got, in.want, rgba); d != "" {
			t.Errorf("%s/%s: rgba %v: %s", prefix, in.name, rgba, d)
			continue
		}
		if in.want.err != nil || in.want.panic != nil {
			continue
		}
		after := counts.snapshot()
		var want [xNumCounters]uint64
		rows := in.want.img.Bounds().Dy()
		if bands := xPackBands(rows); bands >= 2 {
			want[xCntConvBands] = 1
			if !exhausted {
				want[xCntHelpers] = uint64(min(bands-1, budget))
			}
		} else {
			want[xCntConvCore] = 1
		}
		for _, k := range []xCounter{xCntConvCore, xCntConvBands, xCntHelpers, xCntReconBands} {
			if got := after[k] - before[k]; got != want[k] {
				t.Errorf("%s/%s: rgba %v: %s %d, want %d (all counts %v)", prefix, in.name, rgba, xCounterNames[k], got, want[k], counts)
			}
		}
	}
}

// xPackBands returns the number of bands that packBands splits rows into
// (parallelRows with xConvMinRows and an alignment of 1), or 1 if it
// converts them in one call; xMinWork must be 0.
func xPackBands(rows int) int {
	if rows < 2*max(xConvMinRows, 1) {
		return 1
	}
	return max(rows/max(xConvMinRows, 1), 1)
}

// xPackSetUp prepares a test of the conversion bands: thresholds 0, and the
// final pass of progressive frames in the core (see xPackCheck).
func xPackSetUp(tb testing.TB) {
	xZeroThresholds(tb)
	saved := xKnobs
	tb.Cleanup(func() { xKnobs = saved })
	xKnobs.noBands = true
}

// TestXPackBandsEqual is C-D3's packed comparison with the conversion in
// bands of single rows (thresholds 0) over the matrix budget {exhausted,
// 1, 2, 4, 8} x GOMAXPROCS {1, 2, 4, NumCPU}: every result must be
// draw.Draw's, and the counts show the bands and their helpers.
func TestXPackBandsEqual(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xPackSetUp(t)
	inputs := xPackInputs(t)
	procs := xProcs()
	budgets := xBudgets
	if testing.Short() {
		procs = []int{1, procs[len(procs)-1]}
		budgets = []struct {
			limit     int
			exhausted bool
		}{xBudgets[0], xBudgets[2], xBudgets[4]}
	}
	for _, p := range procs {
		for _, b := range budgets {
			name := fmt.Sprintf("procs%d/budget%d", p, b.limit)
			if b.exhausted {
				name = fmt.Sprintf("procs%d/exhausted", p)
			}
			t.Run(name, func(t *testing.T) {
				xSetProcs(t, p)
				workerstest.SetBudget(t, b.limit, b.exhausted)
				x, counts := xBandsDecoder()
				for _, in := range inputs {
					xPackCheck(t, x, counts, name, in, b.limit, b.exhausted)
				}
				if c := counts.snapshot(); c[xCntConvBands] == 0 || (c[xCntHelpers] == 0) != b.exhausted {
					t.Errorf("counts %v: the bands did not run, or their helpers did not as the budget allows", counts)
				}
			})
		}
	}
}

// TestXPackBandsRows varies the least rows of a band, xConvMinRows, from
// one row to more than any frame has: the bands, the last one taking the
// rest of the rows, must give draw.Draw's bytes.
func TestXPackBandsRows(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xPackSetUp(t)
	workerstest.SetBudget(t, 3, false)
	inputs := xPackInputs(t)
	for _, rows := range []int{1, 2, 3, 7, 64, 1 << 20} {
		xConvMinRows = rows
		x, counts := xBandsDecoder()
		for _, in := range inputs {
			xPackCheck(t, x, counts, fmt.Sprintf("rows%d", rows), in, 3, false)
		}
	}
}

// xPackCost returns packBands' estimate for the frame of data.
func xPackCost(tb testing.TB, data []byte) time.Duration {
	d := new(decoder)
	m, err := d.decode(bytes.NewReader(data), false)
	if err != nil {
		tb.Fatal(err)
	}
	b := m.Bounds()
	return time.Duration(int64(b.Dx()) * int64(b.Dy()) * xPackPixelCost(d) / 1000)
}

// TestXPackBandsGates checks when the conversion goes to bands: never
// without UseThreads, nor when the rows make fewer than two bands of
// xConvMinRows, nor below xMinWork of estimated work (xPackPixelCost per
// pixel); at the defaults a 960x1280 4:2:0 frame, about 1.8 ms of
// conversion on the M5, goes to bands and a 150x103 one does not.
func TestXPackBandsGates(t *testing.T) {
	workerstest.CheckNoLeak(t)
	big := readFile(t, "../../testdata/bench/photo-960x1280-q75-420.jpg")
	small := readFile(t, "../../testdata/video-001.q50.420.jpeg")
	run := func(name string, x *XDecoder, counts *xCounts, data []byte, wantBands bool) {
		t.Helper()
		before := counts.snapshot()
		x.ResetBytes(data)
		if d := xDiffPacked(xCall(x, xModePacked, nil), decodeOurs(bytes.NewReader(data)), false); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		after := counts.snapshot()
		bands, core := after[xCntConvBands]-before[xCntConvBands], after[xCntConvCore]-before[xCntConvCore]
		if wantBands && (bands != 1 || core != 0) || !wantBands && (bands != 0 || core != 1) {
			t.Errorf("%s: %d conversions in bands, %d in one call; want bands %v", name, bands, core, wantBands)
		}
	}
	x, counts := xBandsDecoder()
	run("default, 960x1280", x, counts, big, true)
	run("default, 150x103", x, counts, small, false)
	x.SetUseThreads(false)
	run("no UseThreads", x, counts, big, false)
	x.SetUseThreads(true)

	// The estimate against xMinWork: the big frame's, just below and at.
	cost := xPackCost(t, big)
	if cost < xMinWork {
		t.Errorf("the 960x1280 frame's estimate %v is below xMinWork %v", cost, xMinWork)
	}
	saved, savedRows := xMinWork, xConvMinRows
	t.Cleanup(func() { xMinWork, xConvMinRows = saved, savedRows })
	xMinWork = cost + 1
	run("below xMinWork", x, counts, big, false)
	xMinWork = cost
	run("at xMinWork", x, counts, big, true)

	// The rows: the big frame has 1280.
	xMinWork = 0
	xConvMinRows = 641
	run("one band of rows", x, counts, big, false)
	xConvMinRows = 640
	run("two bands of rows", x, counts, big, true)
}

// TestXPackBandsCancel is C-D5 for the conversion in bands: every band
// polls the call's context once, on top of the polls of a serial
// conversion; a context done at any poll, those of the bands included,
// gives its error itself and no image, and leaves dst's fields as they
// were; a live one gives draw.Draw's bytes. With and without helpers.
func TestXPackBandsCancel(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xPackSetUp(t)
	xConvMinRows = 16
	files := []string{
		"../../testdata/bench/photo-960x1280-q75-420.jpg",
		"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
		"../../testdata/video-001.cmyk.jpeg",
		"../../testdata/video-005.gray.q50.jpeg",
	}
	for _, b := range []struct {
		limit     int
		exhausted bool
	}{{2, true}, {3, false}} {
		name := fmt.Sprintf("budget%d", b.limit)
		if b.exhausted {
			name = "exhausted"
		}
		t.Run(name, func(t *testing.T) {
			workerstest.SetBudget(t, b.limit, b.exhausted)
			x, counts := xBandsDecoder()
			for _, f := range files {
				data := readFile(t, f)
				want := decodeOurs(bytes.NewReader(data))
				name := filepath.Base(f)
				bands := int64(xPackBands(want.img.Bounds().Dy()))
				n := 4 * want.img.Bounds().Dx() * want.img.Bounds().Dy()
				dst := xPackDst(false, n)
				hdr := xHeaders(dst)
				x.ResetBytes(data)
				live := ctxiotest.NewCountdown(math.MaxInt64)
				x.SetUseThreads(false)
				xCallCtx(live, x, xModePacked, xPackDst(false, n))
				serial := live.Checks()
				x.SetUseThreads(true)
				live = ctxiotest.NewCountdown(math.MaxInt64)
				before := counts.snapshot()
				got := xCallCtx(live, x, xModePacked, xPackDst(false, n))
				if d := xDiffPacked(got, want, false); d != "" {
					t.Fatalf("%s: live ctx: %s", name, d)
				}
				if c := counts.snapshot()[xCntConvBands] - before[xCntConvBands]; c != 1 || bands < 2 {
					t.Fatalf("%s: %d conversions in %d bands, want 1 in at least 2", name, c, bands)
				}
				polls := live.Checks()
				if polls != serial+bands {
					t.Errorf("%s: %d polls in bands, want the serial call's %d and one per band, %d", name, polls, serial, bands)
				}
				// -short: every 24th poll of the reads, and every poll of
				// the bands, the last ones.
				step := int64(1)
				if testing.Short() {
					step = max(1, polls/24)
				}
				for k := range polls {
					if k%step != 0 && k < polls-bands {
						continue
					}
					got := xCallCtx(ctxiotest.NewCountdown(k), x, xModePacked, dst)
					if got.err != context.Canceled || got.img != nil || got.panic != nil {
						t.Errorf("%s: done at poll %d of %d: %v", name, k+1, polls, got)
					}
					if after := xHeaders(dst); after != hdr {
						t.Errorf("%s: done at poll %d changed dst: %s, was %s", name, k+1, after, hdr)
					}
				}
			}
		})
	}
}
