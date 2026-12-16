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

// Track 1D of docs/extended-api.md: the parallel-for of the extended
// decoder (parallel, parallelRows), and on it the final pass of a
// progressive frame in bands of block rows (D2, §8.2) and the packed
// conversion of DecodeInto and DecodeIntoRGBA in bands of pixel rows
// (§5.3), with UseThreads.
//
// The final pass is reconstructProgressiveImage (scan.go) split into items
// of one component and xBandRows block rows each. Every block is a pure
// function of its coefficients and of the component's quantization table,
// the decQuant of EOI, which nothing changes while the pass runs; it is
// written by the same kernel (dct.DequantIDCTStore) to the same pixels as
// in the core pass, and no two blocks share a pixel or a coefficient. So
// the image is the core pass's whatever the items' order, the helpers and
// the schedule. Flex frames, whose blocks the core writes through
// reconstructBlock's expansion, stay with the core pass: they are rare,
// and the spec keeps them serial.

import (
	"image"
	"sync/atomic"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/dct"
	"github.com/lEx0/go-jpeg-turbo/internal/workers"
)

// xReconBlockCost is the estimated time of dct.DequantIDCTStore for one
// block in the final pass, the unit of the pass's estimate that
// xBandsMinRecon and parallel's thresholds compare. It is a size, not a
// threshold (the tests leave it): on the M5 Pro with the NEON kernel the
// core pass takes 14-15 ns per block at 4:4:4, 16-18 ns at 4:2:0 and
// 17-19 ns in gray (BenchmarkXBandsPass, 960x1280 to 12 MP). Slower
// kernels (purego, older x86) make the estimate low, so that they fan out
// a little later than they could.
const xReconBlockCost = 16 * time.Nanosecond

// reconstructBands runs the final pass of a progressive frame (called by
// the reconstruct hook, H7): with useThreads, outside flex mode, and when
// the pass's estimated time reaches xBandsMinRecon, in items of xBandRows
// block rows of a component on parallel; otherwise the core pass. Either
// way the image is the core pass's (see the top of the file), and so is
// the error: the only one the core pass can return, for a component
// without a plane, comes before any block here and after the earlier
// components' blocks there, and an error discards the image. In bands it
// polls the call's context at each item, and returns its error if one of
// them saw it done (xStop).
func (x *extState) reconstructBands(d *decoder) error {
	if !x.useThreads || d.flex {
		x.counts.add(xCntReconCore)
		return d.reconstructProgressiveImage()
	}
	// first[c] is the first item of component c, bands[c] its number of
	// items; blocks counts the blocks of the pass, for the estimate.
	var first, bands [maxComponents]int
	n, blocks := 0, 0
	for c := 0; c < d.nComp; c++ {
		if d.progCoeffs[c] == nil {
			continue // Never scanned: its plane stays as allocated, as in the core.
		}
		if _, _, ok := d.decPlane(c); !ok {
			return UnsupportedError("too many components")
		}
		rows, cols := xReconGrid(d, c)
		first[c], bands[c] = n, (rows+xBandRows-1)/xBandRows
		n += bands[c]
		blocks += rows * cols
	}
	cost := time.Duration(blocks) * xReconBlockCost
	if cost < xBandsMinRecon {
		x.counts.add(xCntReconCore)
		return d.reconstructProgressiveImage()
	}
	x.counts.add(xCntReconBands)
	stop := xStop{ctx: x.src.ctx}
	x.parallel(n, cost, func(i int) {
		if stop.stopped() {
			return
		}
		c := 0
		for bands[c] == 0 || i >= first[c]+bands[c] {
			c++
		}
		by0 := (i - first[c]) * xBandRows
		xReconRows(d, c, by0, by0+xBandRows)
	})
	return x.cancelled(&stop)
}

// xPackPixelCost returns the estimated time of xPackRows per pixel of the
// frame that d has decoded, in picoseconds: the unit of packBands'
// estimate, which xMinWork and parallel's thresholds compare. It is a
// size, not a threshold (the tests leave it). The values are the serial
// conversion on the M5 Pro (BenchmarkXPackRows, medians of 10 rounds on
// 960x1280 frames, 150x103 for CMYK and YCCK), rounded down, so that
// slower machines (purego, older x86) fan out a little later than they
// could: 0.46-0.47 ns for gray, 1.59-1.68 for 4:4:4, 4:4:0, 4:2:2 and
// 4:2:0, 2.86-2.97 for 4:1:1 and 4:1:0, 1.01 for RGB, 3.16 for CMYK and
// 3.50 for YCCK.
func xPackPixelCost(d *decoder) int64 {
	switch {
	case d.img1 != nil:
		return 400
	case d.blackPix != nil:
		return 3000
	case d.isRGB():
		return 1000
	}
	switch d.img3.SubsampleRatio {
	case image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410:
		return 2800
	}
	return 1500
}

// packBands writes the packed pixels of every row of b, the frame's
// bounds, into pix: resultPacked's conversion at EOI (docs/extended-api.md
// §5.3). With useThreads, when the rows make at least two bands of
// xConvMinRows and the estimated time reaches xMinWork, it runs in bands
// of at least xConvMinRows rows on parallelRows; otherwise in one call.
// The bytes are the same either way: xPackRows converts each row on its
// own, and the bands write disjoint rows of pix. In bands it polls the
// call's context at each band, and returns its error if one of them saw
// it done (xStop).
func (x *extState) packBands(d *decoder, pix []byte, b image.Rectangle) error {
	rows := b.Dy()
	cost := time.Duration(int64(b.Dx()) * int64(rows) * xPackPixelCost(d) / 1000)
	if !x.useThreads || rows < 2*max(xConvMinRows, 1) || cost < xMinWork {
		x.counts.add(xCntConvCore)
		xPackRows(d, pix, 0, rows)
		return nil
	}
	x.counts.add(xCntConvBands)
	stop := xStop{ctx: x.src.ctx}
	x.parallelRows(rows, xConvMinRows, 1, cost, func(y0, y1 int) {
		if !stop.stopped() {
			xPackRows(d, pix, y0, y1)
		}
	})
	return x.cancelled(&stop)
}

// xStop is the cancellation of one run of parallel: each item polls the
// call's context when it is claimed (docs/extended-api.md §9, per band
// claim), and once an item has seen the context done the later ones skip
// their work without polling it again. After parallel the caller returns
// extState.cancelled's error, so that the call returns ctx.Err() itself.
// A nil ctx (no context, or one that cannot be done) is never polled.
type xStop struct {
	ctx  XContext
	done atomic.Bool
	// err is the error of the first item that saw ctx done: written once
	// by that item, read by the caller after parallel has returned, which
	// orders the write before the read.
	err error
}

// stopped reports whether the item that calls it must skip its work: the
// context is done, now or at an earlier item's poll.
func (s *xStop) stopped() bool {
	if s.ctx == nil {
		return false
	}
	if s.done.Load() {
		return true
	}
	if err := s.ctx.Err(); err != nil {
		if s.done.CompareAndSwap(false, true) {
			s.err = err
		}
		return true
	}
	return false
}

// cancelled returns the error of a run of parallel that s stopped, nil if
// every item did its work. It records the error as the reader's polls do
// (xSliceReader.err), so that the call returns it whatever the core makes
// of the decode's failure.
func (x *extState) cancelled(s *xStop) error {
	if s.err != nil {
		x.src.err = s.err
	}
	return s.err
}

// xReconGrid returns the block rows and columns of component c that the
// final pass reconstructs: those with by*v < height and bx*h < width, in
// reconstructProgressiveImage's terms.
//
// It and xReconRows are functions, not methods of decoder: the type data
// of *decoder, which every program that decodes links, lists the names of
// all its methods, so that the drop-in programs would carry their names,
// though not their code, and differ from the base's (G5).
func xReconGrid(d *decoder, c int) (rows, cols int) {
	v := 8 * d.maxV / d.comp[c].v
	h := 8 * d.maxH / d.comp[c].h
	return (d.height + v - 1) / v, (d.width + h - 1) / h
}

// xReconRows reconstructs the block rows [by0, by1) of component c (rows
// past the grid of xReconGrid are skipped): reconstructProgressiveImage's
// loop for one component outside flex mode, restricted to those rows, with
// the same kernel, table and destination per block. The caller has
// checked that the component has coefficients and a plane.
//
// It is a copy of that loop: a change to reconstructProgressiveImage must
// reach it, which TestXBandsForkSentinel enforces.
func xReconRows(d *decoder, c, by0, by1 int) {
	// The mxx, by and bx variables have the same meaning as in the
	// processSOS method.
	mxx := (d.width + 8*d.maxH - 1) / (8 * d.maxH)
	v := 8 * d.maxV / d.comp[c].v
	h := 8 * d.maxH / d.comp[c].h
	stride := mxx * d.comp[c].h
	qt := &d.decQuant[d.comp[c].tq]
	pix, pixStride, _ := d.decPlane(c)
	coeffs := d.progCoeffs[c]
	for by := by0; by < by1 && by*v < d.height; by++ {
		row := coeffs[by*stride:]
		for bx := 0; bx*h < d.width; bx++ {
			dct.DequantIDCTStore((*dct.Block)(&row[bx]), qt, pix[8*(by*pixStride+bx):], pixStride)
		}
	}
}

// parallel calls item(i) for every i in [0, n) and returns when all calls
// have returned. cost is the estimated time of all n items together. When
// it is at least xMinWork, it runs the items on the caller and on up to
// xHelpers(n, cost) helpers, as many as the process-wide budget of
// internal/workers has free (TryAcquire: it never waits for one); else, or
// when no helper is free, it calls them in order, on the caller.
//
// The workers claim the items in increasing order through an atomic
// counter, so that a slow item or a late helper delays no other one; an
// item's result must therefore not depend on which goroutine runs it or
// when, and an item must not wait for another one, which may run after it
// on the same goroutine. Items that write to memory must write disjoint
// memory: parallel's return orders all their writes before the caller's
// next statement.
//
// Cancellation is the items' business: an item that sees a cancelled
// context returns at once, and the caller checks the context after
// parallel (xStop). A panic of an item (or a runtime.Goexit) stops the other
// workers from claiming further items; parallel waits for every helper,
// then re-raises it on the caller: the caller's own panic as it is, a
// helper's as the *workers.PanicError that workers.Task.Wait raises. No
// helper outlives the call.
func (x *extState) parallel(n int, cost time.Duration, item func(i int)) {
	helpers := xHelpers(n, cost)
	if helpers > 0 {
		// No more helpers than the budget's limit in all: a helper returns
		// its slot when it runs out of items, and another one started in
		// that slot would find none.
		helpers = min(helpers, workers.Limit())
	}
	if helpers == 0 {
		for i := range n {
			item(i)
		}
		return
	}
	// next is the next item to claim; stopped, far above any n, ends
	// every worker's loop at its next claim.
	const stopped = 1 << 62
	var next atomic.Int64
	work := func() {
		for {
			i := next.Add(1) - 1
			if i >= int64(n) {
				return
			}
			item(int(i))
		}
	}
	helper := func() error {
		returned := false
		defer func() {
			if !returned {
				next.Store(stopped) // A panic or Goexit: stop the others.
			}
		}()
		work()
		returned = true
		return nil
	}
	tasks := make([]*workers.Task, 0, helpers)
	for range helpers {
		t := workers.Spawn(helper)
		if t == nil {
			break
		}
		x.counts.add(xCntHelpers)
		tasks = append(tasks, t)
	}
	finished := false
	defer func() {
		if !finished {
			next.Store(stopped) // The caller's item panicked: stop the helpers.
		}
		// Every helper has returned before anything is re-raised.
		var failed *workers.Task
		for _, t := range tasks {
			if t.Panicked() && failed == nil {
				failed = t
			}
		}
		if finished && failed != nil {
			failed.Wait() // Re-raises the helper's panic.
		}
	}()
	work()
	finished = true
}

// xHelpers returns how many helpers parallel asks for, for n items of
// cost in all: none below xMinWork or for fewer than two items, otherwise
// at most n-1 (the caller takes an item too), and few enough that every
// worker, the caller included, gets at least xMinWorkPerHelper of the
// work. The budget may grant fewer.
func xHelpers(n int, cost time.Duration) int {
	if n < 2 || cost < xMinWork {
		return 0
	}
	h := n - 1
	if xMinWorkPerHelper > 0 {
		h = min(h, int(cost/xMinWorkPerHelper)-1)
	}
	return max(h, 0)
}

// parallelRows calls f(y0, y1) on parallel for consecutive bands [y0, y1)
// that cover the rows [0, rows) exactly once, for work split by rows such
// as DecodeInto's colour conversion at EOI (packBands, with xConvMinRows).
// Every band starts at a multiple of align (at least 1), for kernels that
// take rows in groups (two rows that share a chroma row, an MCU row), and
// has at least minRows rows, unless it is the only one; the last band
// takes the rows after the last complete group. cost is the estimated
// time of all rows, as for parallel.
func (x *extState) parallelRows(rows, minRows, align int, cost time.Duration, f func(y0, y1 int)) {
	if rows <= 0 {
		return
	}
	align = max(align, 1)
	// Band i has the groups i*groups/n up to (i+1)*groups/n of align rows:
	// at least minGroups each, since n <= groups/minGroups.
	groups := rows / align
	minGroups := max((minRows+align-1)/align, 1)
	n := max(groups/minGroups, 1)
	x.parallel(n, cost, func(i int) {
		y0, y1 := i*groups/n*align, (i+1)*groups/n*align
		if i == n-1 {
			y1 = rows
		}
		f(y0, y1)
	})
}
