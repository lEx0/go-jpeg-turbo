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
// decoder (parallel, parallelRows), on the process-wide helper budget of
// internal/workers.

import (
	"sync/atomic"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/workers"
)

// reconstructBands runs the final pass of a progressive frame, in bands of
// xBandRows block rows on helpers when it is large enough (track 1D, D2 of
// docs/extended-api.md §8.2), else as the core does.
//
// Stub: the core pass.
func (x *extState) reconstructBands(d *decoder) error {
	x.counts.add(xCntReconCore)
	return d.reconstructProgressiveImage()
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
// parallel. A panic of an item (or a runtime.Goexit) stops the other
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
// as DecodeInto's colour conversion at EOI (track 1A, with xConvMinRows).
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
