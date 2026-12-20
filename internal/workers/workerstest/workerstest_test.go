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

package workerstest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/workers"
)

// fakeTB records the errors and cleanups of the helpers under test, so
// that their failures can be checked without failing the test.
type fakeTB struct {
	testing.TB
	errs     []string
	cleanups []func()
}

func (f *fakeTB) Helper() {}

func (f *fakeTB) Errorf(format string, args ...any) {
	f.errs = append(f.errs, fmt.Sprintf(format, args...))
}

func (f *fakeTB) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }

// cleanup runs the cleanups in the order testing does: last in, first out.
func (f *fakeTB) cleanup() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
	f.cleanups = nil
}

// Every test of this package runs CheckNoLeak itself, so that no goroutine
// of a test is still exiting when the next one counts them.

func TestSetBudget(t *testing.T) {
	CheckNoLeak(t)
	defer workers.SetLimitForTest(workers.SetLimitForTest(7))
	f := &fakeTB{TB: t}
	SetBudget(f, 3, false)
	if l := workers.Limit(); l != 3 {
		t.Fatalf("Limit = %d, want 3", l)
	}
	task := workers.Spawn(func() error { return nil })
	if task == nil {
		t.Fatal("Spawn returned nil within the budget")
	}
	if err := task.Wait(); err != nil {
		t.Fatal(err)
	}
	f.cleanup()
	if l := workers.Limit(); l != 7 {
		t.Fatalf("Limit after the cleanup = %d, want 7", l)
	}

	SetBudget(f, 3, true)
	if n := workers.InUse(); n != 3 {
		t.Fatalf("InUse with an exhausted budget = %d, want 3", n)
	}
	if task := workers.Spawn(func() error { return nil }); task != nil {
		task.Wait()
		t.Fatal("Spawn started a helper with an exhausted budget")
	}
	f.cleanup()
	if n, l := workers.InUse(), workers.Limit(); n != 0 || l != 7 {
		t.Fatalf("after the cleanup: InUse = %d, Limit = %d; want 0, 7", n, l)
	}
	if len(f.errs) != 0 {
		t.Fatalf("errors: %q", f.errs)
	}
}

// TestCheckNoLeak checks that CheckNoLeak passes a test that leaves
// nothing behind, and reports a goroutine, a helper slot and a hand-off
// pipeline left behind.
func TestCheckNoLeak(t *testing.T) {
	CheckNoLeak(t) // waits for the goroutine leaked on purpose below
	defer workers.SetLimitForTest(workers.SetLimitForTest(2))
	f := &fakeTB{TB: t}
	CheckNoLeak(f)
	done := make(chan struct{})
	go func() { <-done }()
	close(done) // the goroutine exits while the cleanup waits for it
	f.cleanup()
	if len(f.errs) != 0 {
		t.Fatalf("errors for a test that leaks nothing: %q", f.errs)
	}

	defer func(d time.Duration) { LeakTimeout = d }(LeakTimeout)
	LeakTimeout = 10 * time.Millisecond
	CheckNoLeak(f)
	stop := make(chan struct{})
	defer close(stop)
	go func() { <-stop }()
	if !workers.TryAcquire() {
		t.Fatal("TryAcquire failed within the budget")
	}
	defer workers.Release()
	workers.BeginHandOffs()
	defer workers.EndHandOffs()
	f.cleanup()
	if len(f.errs) != 3 ||
		!strings.HasPrefix(f.errs[0], "1 goroutines leaked:") ||
		f.errs[1] != "1 helper slots still in use" ||
		f.errs[2] != "1 hand-off pipelines still registered" {
		t.Fatalf("errors = %q, want a leaked goroutine, slot and pipeline", f.errs)
	}
}

func TestOnHelper(t *testing.T) {
	CheckNoLeak(t)
	defer workers.SetLimitForTest(workers.SetLimitForTest(1))
	if OnHelper() {
		t.Fatal("OnHelper = true on the test goroutine")
	}
	var on bool
	task := workers.Spawn(func() error {
		on = OnHelper()
		return nil
	})
	if task == nil {
		t.Fatal("Spawn returned nil within the budget")
	}
	if err := task.Wait(); err != nil {
		t.Fatal(err)
	}
	if !on {
		t.Fatal("OnHelper = false on a helper")
	}
}

func TestNumGoroutine(t *testing.T) {
	CheckNoLeak(t)
	before := NumGoroutine()
	stop := make(chan struct{})
	started := make(chan struct{})
	go func() {
		close(started)
		<-stop
	}()
	<-started
	if n := NumGoroutine(); n != before+1 {
		t.Errorf("NumGoroutine = %d with one more goroutine, want %d", n, before+1)
	}
	close(stop)
}
