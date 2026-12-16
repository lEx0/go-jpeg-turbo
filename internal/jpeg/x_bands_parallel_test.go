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

// Tests of the parallel-for of the extended decoder (parallel, xHelpers,
// parallelRows in x_bands.go): every item runs exactly once whatever the
// budget, below the thresholds on the caller in order, and a panic of an
// item reaches the caller after every helper has returned.

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/workers"
	"github.com/lEx0/go-jpeg-turbo/internal/workers/workerstest"
)

// xBudgets are the budgets of the matrix (docs/extended-api.md §7.1):
// exhausted (every slot taken), then 1, 2, 4 and 8 helpers.
var xBudgets = []struct {
	limit     int
	exhausted bool
}{{2, true}, {1, false}, {2, false}, {4, false}, {8, false}}

// TestXHelpers checks the helpers that parallel asks for.
func TestXHelpers(t *testing.T) {
	ms, us := time.Millisecond, time.Microsecond
	for _, tc := range []struct {
		n    int
		cost time.Duration
		want int
	}{
		{0, 10 * ms, 0},
		{1, 10 * ms, 0},
		{2, 999 * us, 0},
		{2, 1 * ms, 1},
		{100, 1 * ms, 3},    // 4 workers of 250 us.
		{100, 1249 * us, 3}, // Not 5 of 249.8.
		{100, 1250 * us, 4},
		{5, 100 * ms, 4},
		{100, 5 * ms, 19},
	} {
		if got := xHelpers(tc.n, tc.cost); got != tc.want {
			t.Errorf("xHelpers(%d, %v) = %d, want %d", tc.n, tc.cost, got, tc.want)
		}
	}
	xZeroThresholds(t)
	for _, n := range []int{0, 1, 2, 9} {
		if got, want := xHelpers(n, 0), max(n-1, 0); got != want {
			t.Errorf("thresholds 0: xHelpers(%d, 0) = %d, want %d", n, got, want)
		}
	}
}

// TestXParallelItems checks parallel's contract over item counts, costs
// and budgets: every item runs exactly once, its writes are visible when
// parallel returns, at most the budget's limit of helpers start, and below
// the thresholds (or with the budget exhausted) all items run in order on
// the caller.
func TestXParallelItems(t *testing.T) {
	workerstest.CheckNoLeak(t)
	for _, b := range xBudgets {
		for _, n := range []int{0, 1, 2, 3, 7, 64, 1000} {
			for _, cost := range []time.Duration{0, xMinWork - 1, xMinWork, 100 * xMinWork} {
				t.Run(fmt.Sprintf("budget%d,%v/n%d/cost%v", b.limit, b.exhausted, n, cost), func(t *testing.T) {
					workerstest.SetBudget(t, b.limit, b.exhausted)
					var x extState
					counts := new(xCounts)
					x.counts = counts
					runs := make([]int32, n) // Plain writes: parallel orders them.
					var mu sync.Mutex
					var order []int
					onHelper := false
					x.parallel(n, cost, func(i int) {
						runs[i]++
						h := workerstest.OnHelper()
						mu.Lock()
						order = append(order, i)
						onHelper = onHelper || h
						mu.Unlock()
					})
					for i, r := range runs {
						if r != 1 {
							t.Errorf("item %d ran %d times", i, r)
						}
					}
					helpers := counts.snapshot()[xCntHelpers]
					serial := cost < xMinWork || n < 2 || b.exhausted
					if serial && (helpers != 0 || onHelper || !slices.IsSorted(order)) {
						t.Errorf("%d helpers, items on a helper %v, order %v; want all in order on the caller", helpers, onHelper, order)
					}
					if !serial && helpers == 0 {
						t.Errorf("no helper started")
					}
					// Never more than the limit, even when a helper that has
					// run out of items frees its slot early.
					if helpers > uint64(b.limit) {
						t.Errorf("%d helpers started, budget %d", helpers, b.limit)
					}
				})
			}
		}
	}
}

// TestXParallelHelperRuns checks that the items do run on the helpers:
// the caller's first item waits until a helper has run one.
func TestXParallelHelperRuns(t *testing.T) {
	workerstest.CheckNoLeak(t)
	workerstest.SetBudget(t, 2, false)
	var x extState
	var helperRan atomic.Bool
	started := make(chan struct{})
	var once sync.Once
	x.parallel(16, 100*xMinWork, func(i int) {
		if workerstest.OnHelper() {
			helperRan.Store(true)
			once.Do(func() { close(started) })
			return
		}
		select {
		case <-started:
		case <-time.After(10 * time.Second):
		}
	})
	if !helperRan.Load() {
		t.Error("no item ran on a helper")
	}
}

// TestXParallelPanic checks that a panic of an item, on a helper or on the
// caller, and a helper's runtime.Goexit, reach the caller after every
// helper has returned, and leave no helper slot or goroutine behind.
func TestXParallelPanic(t *testing.T) {
	type boom struct{ n int }
	for _, tc := range []struct {
		name     string
		onHelper bool
		goexit   bool
	}{
		{"helper", true, false},
		{"caller", false, false},
		{"helper goexit", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerstest.CheckNoLeak(t)
			workerstest.SetBudget(t, 3, false)
			var x extState
			// helperIn and callerIn are closed when a helper, and the
			// caller, have claimed an item.
			helperIn, callerIn := make(chan struct{}), make(chan struct{})
			var helperOnce, callerOnce sync.Once
			var after atomic.Int32 // Items claimed after the panic.
			var panicked atomic.Bool
			got := func() (r any) {
				defer func() { r = recover() }()
				x.parallel(1000, 100*xMinWork, func(i int) {
					if panicked.Load() {
						// Slow, so that the workers that go on claiming
						// items would take many fewer than 1000.
						after.Add(1)
						time.Sleep(time.Millisecond)
						return
					}
					h := workerstest.OnHelper()
					if h {
						helperOnce.Do(func() { close(helperIn) })
					} else {
						callerOnce.Do(func() { close(callerIn) })
					}
					if h != tc.onHelper {
						// Not where the panic is to happen: wait until a
						// worker of that kind has claimed an item, so
						// that one does whatever the schedule (the others
						// would otherwise claim all items first).
						wait := helperIn
						if !tc.onHelper {
							wait = callerIn
						}
						select {
						case <-wait:
						case <-time.After(10 * time.Second):
						}
						return
					}
					if !panicked.CompareAndSwap(false, true) {
						return
					}
					if tc.goexit {
						runtime.Goexit()
					}
					panic(boom{i})
				})
				return nil
			}()
			if workers.InUse() != 0 {
				t.Errorf("%d helper slots in use after parallel", workers.InUse())
			}
			switch {
			case !tc.onHelper:
				if _, ok := got.(boom); !ok {
					t.Fatalf("recovered %#v, want the caller's boom", got)
				}
			default:
				pe, ok := got.(*workers.PanicError)
				if !ok {
					t.Fatalf("recovered %#v, want a *workers.PanicError", got)
				}
				if _, isBoom := pe.Value.(boom); tc.goexit && !errors.Is(pe, workers.ErrGoexit) || !tc.goexit && !isBoom {
					t.Errorf("PanicError value %#v", pe.Value)
				}
			}
			// The others stop claiming items soon after the panic.
			if n := after.Load(); n >= 500 {
				t.Errorf("%d items claimed after the panic", n)
			}
		})
	}
}

// TestXParallelRows checks the bands of parallelRows: they cover the rows
// once, in order of their starts, start at multiples of align, and have at
// least minRows rows unless there is one band.
func TestXParallelRows(t *testing.T) {
	workerstest.CheckNoLeak(t)
	workerstest.SetBudget(t, 3, false)
	var x extState
	for _, rows := range []int{0, 1, 2, 7, 15, 16, 17, 63, 64, 65, 127, 128, 129, 1000, 1281} {
		for _, minRows := range []int{0, 1, 2, 3, 16, 64, 100} {
			for _, align := range []int{0, 1, 2, 8, 16} {
				var mu sync.Mutex
				var bands [][2]int
				x.parallelRows(rows, minRows, align, 100*xMinWork, func(y0, y1 int) {
					mu.Lock()
					bands = append(bands, [2]int{y0, y1})
					mu.Unlock()
				})
				slices.SortFunc(bands, func(a, b [2]int) int { return a[0] - b[0] })
				name := fmt.Sprintf("rows %d, minRows %d, align %d: bands %v", rows, minRows, align, bands)
				y := 0
				for _, b := range bands {
					if b[0] != y || b[1] <= b[0] || b[0]%max(align, 1) != 0 || len(bands) > 1 && b[1]-b[0] < minRows {
						t.Errorf("%s: bad band %v", name, b)
						break
					}
					y = b[1]
				}
				if y != rows {
					t.Errorf("%s: cover [0, %d), want [0, %d)", name, y, rows)
				}
				if want := max(rows/max(align, 1)/max((minRows+max(align, 1)-1)/max(align, 1), 1), 1); rows > 0 && len(bands) != want {
					t.Errorf("%s: %d bands, want %d", name, len(bands), want)
				}
			}
		}
	}
}
