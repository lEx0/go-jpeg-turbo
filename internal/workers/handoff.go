// The MIT License (MIT)
//
// Copyright (c) 2019 Amangeldy Kadyl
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

package workers

import (
	"runtime"
	"sync/atomic"
)

// This file is the hand-off of go-webp v2.1.0's pipelines: the parked type
// of internal/vp8/threads.go:152-183 (exported as Parked) and the handOff
// method of decoder/alpha_helper.go:113-126 (HandOff), so that every
// pipeline of jpegdec and jpegenc yields the same way.

// yield is runtime.Gosched; tests replace it to count the yields.
var yield = runtime.Gosched

// Parked is set while a pipeline stage is blocked waiting for another
// stage. The zero value is not parked.
//
// When a goroutine wakes a blocked one (a channel send) and keeps running,
// the runtime queues the woken goroutine in the waker's own next-to-run
// slot, from which other threads only take it after a back-off: the woken
// stage then starts tens of microseconds late on darwin, and hundreds on
// Linux (measured in go-webp: a median of 160-440 us in Docker linux/arm64
// with 4 CPUs, against 7-9 us with HandOff). The waker therefore yields
// once after waking a parked stage, so that the woken stage runs at once
// on this thread while the waker continues on another one (idle threads
// take it from the global run queue without the back-off). This is no
// wait: Gosched returns at once when nothing else is runnable.
type Parked struct{ on atomic.Bool }

// Wait runs the blocking receive f with p set.
func (p *Parked) Wait(f func()) {
	p.on.Store(true)
	f()
	p.on.Store(false)
}

// IsParked reports whether a Wait is in progress.
func (p *Parked) IsParked() bool { return p.on.Load() }

// HandOff is called after a send that may have woken the stage that p
// belongs to: it yields (see HandOff, the function) if that stage is
// parked. procs is the GOMAXPROCS the call read when it started.
func (p *Parked) HandOff(procs int) {
	if p.on.Load() {
		HandOff(procs)
	}
}

// HandOff yields the processor after the caller has woken another
// goroutine of its call while it keeps working, so that the woken one
// starts at once (see Parked). procs is the GOMAXPROCS the call read when
// it started: when the calls registered by BeginHandOffs occupy the
// processors, no idle one would take the waker over, and it does not
// yield, which would only add a context switch to every hand-off (see
// SpareProcs).
func HandOff(procs int) {
	if SpareProcs(procs) {
		yield()
	}
}
