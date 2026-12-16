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
// have returned. It runs items on helpers borrowed from the process-wide
// budget when cost, the estimated time of all items, is worth it
// (xMinWork, xMinWorkPerHelper; track 1D).
//
// Stub: it calls them in order, on the caller.
func (x *extState) parallel(n int, cost time.Duration, item func(i int)) {
	for i := range n {
		item(i)
	}
}
