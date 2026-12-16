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

package workers

import (
	"runtime"
	"testing"
)

// countYields replaces yield with a counter for the rest of the test.
func countYields(t *testing.T) *int {
	t.Helper()
	n := new(int)
	prev := yield
	yield = func() { *n++ }
	t.Cleanup(func() { yield = prev })
	return n
}

// TestHandOffYields checks when HandOff yields: while the calls registered
// by BeginHandOffs occupy at most half of procs, and not beyond.
func TestHandOffYields(t *testing.T) {
	yields := countYields(t)
	HandOff(1)
	if *yields != 1 {
		t.Fatalf("%d yields with no pipeline in progress, want 1", *yields)
	}
	BeginHandOffs()
	BeginHandOffs()
	defer EndHandOffs()
	defer EndHandOffs()
	HandOff(4) // 2 pipelines on 4 processors: spare ones remain
	if *yields != 2 {
		t.Fatalf("%d yields with 2 pipelines on 4 processors, want 2", *yields)
	}
	HandOff(3) // 2 pipelines on 3 processors: none to spare
	if *yields != 2 {
		t.Fatalf("yielded with 2 pipelines on 3 processors")
	}
}

// TestParked checks that Parked is set exactly during Wait, and that its
// HandOff yields only to a parked stage.
func TestParked(t *testing.T) {
	yields := countYields(t)
	var p Parked
	if p.IsParked() {
		t.Fatal("the zero Parked is parked")
	}
	p.HandOff(4)
	if *yields != 0 {
		t.Fatal("HandOff yielded to a stage that is not parked")
	}
	var during bool
	p.Wait(func() {
		during = p.IsParked()
		p.HandOff(4)
	})
	if !during || p.IsParked() {
		t.Fatalf("IsParked = %v during Wait, %v after it; want true, false", during, p.IsParked())
	}
	if *yields != 1 {
		t.Fatalf("%d yields to a parked stage, want 1", *yields)
	}
	// Without spare processors, not even a parked stage gets one.
	BeginHandOffs()
	BeginHandOffs()
	defer EndHandOffs()
	defer EndHandOffs()
	p.Wait(func() { p.HandOff(3) })
	if *yields != 1 {
		t.Fatal("HandOff yielded without spare processors")
	}
}

// TestParkedPipeline runs two stages that hand batches to each other
// through unbuffered channels, as the pipelines of jpegdec and jpegenc
// do, with the real yield: every batch arrives, in order (run it under
// the race detector too).
func TestParkedPipeline(t *testing.T) {
	defer SetLimitForTest(SetLimitForTest(1))
	procs := runtime.GOMAXPROCS(0)
	BeginHandOffs()
	defer EndHandOffs()
	const batches = 1000
	jobs := make(chan int)
	var consumer Parked
	task := Spawn(func() error {
		next := 0
		for {
			var (
				j  int
				ok bool
			)
			consumer.Wait(func() { j, ok = <-jobs })
			if !ok {
				break
			}
			if j != next {
				t.Errorf("batch %d received after %d", j, next-1)
			}
			next++
		}
		if next != batches {
			t.Errorf("%d batches received, want %d", next, batches)
		}
		return nil
	})
	if task == nil {
		t.Fatal("Spawn returned nil with a free slot")
	}
	for i := range batches {
		select {
		case jobs <- i:
			consumer.HandOff(procs)
		case <-task.Done():
			t.Fatal("the consumer returned early")
		}
	}
	close(jobs)
	if err := task.Wait(); err != nil {
		t.Fatal(err)
	}
}
