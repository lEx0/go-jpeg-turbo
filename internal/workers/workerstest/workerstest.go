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

// Package workerstest has the helpers that the tests of the packages using
// internal/workers share: a helper budget set for one test, possibly
// exhausted (SetBudget), a check that a test leaves no goroutine or helper
// slot behind (CheckNoLeak), and a way for code to tell whether it runs on a
// helper (OnHelper).
//
// They are go-webp v2.1.0's test helpers (setBudget and checkNoLeak of
// internal/vp8/threads_test.go, onHelperGoroutine and numGoroutine of
// encoder/parallel_test.go), shared here instead of copied into each
// package. Import it from test files only: it imports package testing,
// which no program should link.
package workerstest

import (
	"bytes"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/workers"
)

// SetBudget sets the helper budget to limit (workers.SetLimitForTest) for
// the rest of the test. With exhausted, it also takes every slot, so that
// workers.Spawn returns nil and every parallel path falls back to the
// caller. The cleanup returns the slots and restores the previous budget.
func SetBudget(t testing.TB, limit int, exhausted bool) {
	t.Helper()
	old := workers.SetLimitForTest(limit)
	taken := 0
	for exhausted && workers.TryAcquire() {
		taken++
	}
	t.Cleanup(func() {
		for ; taken > 0; taken-- {
			workers.Release()
		}
		workers.SetLimitForTest(old)
	})
}

// LeakTimeout is how long CheckNoLeak waits for the goroutines of a test
// to exit: a joined helper may still be returning when its call does.
var LeakTimeout = 5 * time.Second

// CheckNoLeak fails the test if goroutines started during it are still
// running at its end (after LeakTimeout), if helper slots are still in
// use, or if calls registered by workers.BeginHandOffs are still in
// progress. Call it first: it counts the goroutines at the call, and its
// cleanup runs after those registered later.
func CheckNoLeak(t testing.TB) {
	t.Helper()
	before := NumGoroutine()
	t.Cleanup(func() {
		deadline := time.Now().Add(LeakTimeout)
		for NumGoroutine() > before && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if n := NumGoroutine(); n > before {
			buf := make([]byte, 1<<20)
			t.Errorf("%d goroutines leaked:\n%s", n-before, buf[:runtime.Stack(buf, true)])
		}
		if n := workers.InUse(); n != 0 {
			t.Errorf("%d helper slots still in use", n)
		}
		if n := workers.HandOffs(); n != 0 {
			t.Errorf("%d hand-off pipelines still registered", n)
		}
	})
}

// NumGoroutine is runtime.NumGoroutine without the goroutine that the
// js/wasm runtime starts, and keeps, to wait for events from JavaScript.
func NumGoroutine() int {
	n := runtime.NumGoroutine()
	if runtime.GOOS != "js" {
		return n
	}
	buf := make([]byte, 1<<20)
	return n - bytes.Count(buf[:runtime.Stack(buf, true)], []byte("\nruntime.handleEvent()"))
}

// helperFrame is the name of the function that runs every helper in a
// stack trace. It starts with the full import path of package workers, so
// that the helpers of go-webp's copy of the package do not match.
var helperFrame = []byte(reflect.TypeFor[workers.Task]().PkgPath() + ".(*Task).run(")

// OnHelper reports whether the caller runs on a helper goroutine started
// by workers.Spawn.
func OnHelper() bool {
	buf := make([]byte, 64<<10)
	n := runtime.Stack(buf, false)
	return bytes.Contains(buf[:n], helperFrame)
}
