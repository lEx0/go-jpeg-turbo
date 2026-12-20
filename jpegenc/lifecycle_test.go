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

package jpegenc_test

// The API around the encodes: option and argument errors, Append's
// buffers, contexts, Release, and allocations.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"io"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

// countWriter counts the calls of its Write method and the bytes written.
type countWriter struct {
	calls int
	bytes.Buffer
}

func (w *countWriter) Write(p []byte) (int, error) {
	w.calls++
	return w.Buffer.Write(p)
}

// TestOptions checks the validation of the options: invalid ones fail
// NewEncoder, Encode and EncodeContext with an error that wraps
// ErrOptions and names the field, before anything is written; the limits
// of the valid ones pass; options are copied; UseThreads does not change
// the bytes.
func TestOptions(t *testing.T) {
	m := makerNamed("RGBA").make(image.Rect(0, 0, 20, 10), gradient)
	for _, c := range []struct {
		o    jpegenc.Options
		want string
	}{
		{jpegenc.Options{Quality: -1}, "jpegenc: invalid options: Quality -1 is not 0 (the default) or in [1, 100]"},
		{jpegenc.Options{Quality: 101}, "jpegenc: invalid options: Quality 101 is not 0 (the default) or in [1, 100]"},
		{jpegenc.Options{Quality: math.MinInt}, "Quality"},
		{jpegenc.Options{Quality: math.MaxInt}, "Quality"},
		{jpegenc.Options{Subsampling: jpegenc.SubsamplingSource + 1}, "jpegenc: invalid options: Subsampling 7 is not one of the Subsampling constants"},
		{jpegenc.Options{Subsampling: 255, UseThreads: true}, "Subsampling 255"},
		{jpegenc.Options{Quality: 1000, Subsampling: 200}, "Quality 1000"},
		{jpegenc.Options{MaxMemory: -1}, "jpegenc: invalid options: MaxMemory -1 is negative"},
		{jpegenc.Options{Progressive: true, MaxMemory: math.MinInt64}, "MaxMemory -9223372036854775808 is negative"},
		{jpegenc.Options{Subsampling: 9, Progressive: true, MaxMemory: -2}, "Subsampling 9"},
	} {
		check := func(name string, err error) {
			t.Helper()
			if !errors.Is(err, jpegenc.ErrOptions) || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "jpegenc: invalid options: ") {
				t.Errorf("%+v: %s: %v, want ErrOptions with %q", c.o, name, err, c.want)
			}
		}
		e, err := jpegenc.NewEncoder(m, &c.o)
		check("NewEncoder", err)
		if e != nil {
			t.Errorf("%+v: NewEncoder returned an Encoder", c.o)
		}
		var w countWriter
		check("Encode", jpegenc.Encode(&w, m, &c.o))
		check("EncodeContext", jpegenc.EncodeContext(pollCtx, &w, m, &c.o))
		if w.calls != 0 {
			t.Errorf("%+v: %d Writes", c.o, w.calls)
		}
	}
	for _, q := range []int{0, 1, 100} {
		for _, sub := range subsamplings {
			for _, threads := range []bool{false, true} {
				o := &jpegenc.Options{Quality: q, Subsampling: sub, UseThreads: threads}
				if _, err := jpegenc.NewEncoder(m, o); err != nil {
					t.Errorf("%+v: %v", o, err)
				}
				want := entries[0].run(m, &jpegenc.Options{Quality: q, Subsampling: sub})
				for _, en := range entries {
					if d := diff(en.run(m, o), want); d != "" {
						t.Errorf("%+v %s: %s", o, en.name, d)
					}
				}
			}
		}
	}

	// NewEncoder copies the options.
	o := &jpegenc.Options{Quality: 30}
	e, err := jpegenc.NewEncoder(m, o)
	if err != nil {
		t.Fatal(err)
	}
	*o = jpegenc.Options{Quality: 90, Subsampling: jpegenc.Subsampling444}
	if d := diff(run(e.Encode), jpegRun(m, &jpeg.Options{Quality: 30})); d != "" {
		t.Errorf("after changing the options: %s", d)
	}
}

// TestArguments checks the errors for the image: a nil image fails
// NewEncoder and Encode, and an image too large to encode fails them
// with jpeg.Encode's error; neither writes anything.
func TestArguments(t *testing.T) {
	var w countWriter
	if e, err := jpegenc.NewEncoder(nil, nil); err == nil || e != nil || errors.Is(err, jpegenc.ErrOptions) {
		t.Errorf("nil image: %v, %v", e, err)
	}
	if err := jpegenc.Encode(&w, nil, nil); err == nil || err.Error() != "jpegenc: nil image" {
		t.Errorf("Encode of a nil image: %v", err)
	}
	// The option errors come first.
	if err := jpegenc.Encode(&w, nil, &jpegenc.Options{Quality: -1}); !errors.Is(err, jpegenc.ErrOptions) {
		t.Errorf("Encode of a nil image with bad options: %v", err)
	}
	for _, m := range []image.Image{
		image.NewGray(image.Rect(0, 0, 1, 1<<16)),
		image.NewRGBA(image.Rect(-5, 0, 1<<16-5, 1)),
		wrapped{image.NewNRGBA(image.Rect(0, 0, 1<<16+1, 1))},
	} {
		want := jpeg.Encode(io.Discard, m, nil)
		if want == nil {
			t.Fatalf("%v: jpeg.Encode succeeded", m.Bounds())
		}
		for _, sub := range subsamplings {
			o := &jpegenc.Options{Subsampling: sub}
			if e, err := jpegenc.NewEncoder(m, o); e != nil || !sameError(err, want) {
				t.Errorf("%v %s: NewEncoder: %v, want %v", m.Bounds(), subName(sub), err, want)
			}
			for _, en := range entries[:2] {
				if got := en.run(m, o); !sameError(got.err, want) || len(got.out) > 0 {
					t.Errorf("%v %s: %s: %v, %d bytes; want %v", m.Bounds(), subName(sub), en.name, got.err, len(got.out), want)
				}
			}
		}
	}
	if w.calls != 0 {
		t.Errorf("%d Writes", w.calls)
	}
}

// TestAppend checks that Append appends Encode's bytes: to nil, in place
// when dst has room, to a new array when it is one byte short (dst
// unchanged), and returns dst itself on error.
func TestAppend(t *testing.T) {
	m := makerNamed("RGBA").make(image.Rect(0, 0, 50, 37), noise(6, false))
	for _, sub := range subsamplings {
		o := &jpegenc.Options{Quality: 60, Subsampling: sub}
		full := entries[0].run(m, o).out
		e, err := jpegenc.NewEncoder(m, o)
		if err != nil {
			t.Fatal(err)
		}
		for _, ctx := range []context.Context{context.Background(), pollCtx} {
			out, err := e.AppendContext(ctx, nil)
			if err != nil || !bytes.Equal(out, full) {
				t.Fatalf("%s: Append(nil): %v, %d bytes, want %d", subName(sub), err, len(out), len(full))
			}
			dst := make([]byte, 5, 5+len(full))
			copy(dst, "head:")
			out, err = e.AppendContext(ctx, dst)
			if err != nil || string(out[:5]) != "head:" || !bytes.Equal(out[5:], full) || &out[0] != &dst[0] {
				t.Fatalf("%s: Append(dst with room): %v, %d bytes, in place %v", subName(sub), err, len(out), &out[0] == &dst[0])
			}
			dst = make([]byte, 5, 5+len(full)-1)
			copy(dst, "head:")
			out, err = e.AppendContext(ctx, dst)
			if err != nil || string(out[:5]) != "head:" || !bytes.Equal(out[5:], full) || &out[0] == &dst[0] || string(dst) != "head:" {
				t.Fatalf("%s: Append(short dst): %v, %d bytes, in place %v", subName(sub), err, len(out), &out[0] == &dst[0])
			}
		}
		e.Release()
	}

	// Errors return dst: a cancelled context and a released Encoder.
	e, err := jpegenc.NewEncoder(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dst := make([]byte, 3, 100)
	copy(dst, "abc")
	if out, err := e.AppendContext(ctx, dst); err != context.Canceled || len(out) != 3 || cap(out) != 100 || &out[0] != &dst[0] {
		t.Errorf("cancelled: %q (cap %d), %v", out, cap(out), err)
	}
	e.Release()
	if out, err := e.Append(dst); err != jpegenc.ErrReleased || len(out) != 3 || cap(out) != 100 || &out[0] != &dst[0] {
		t.Errorf("released: %q (cap %d), %v", out, cap(out), err)
	}
	if out, err := e.AppendContext(context.Background(), nil); err != jpegenc.ErrReleased || out != nil {
		t.Errorf("released, nil dst: %q, %v", out, err)
	}
}

// TestEncodeContext cancels encodes at each of their context checks in
// turn, through every entry point that takes a context: the encode
// returns ctx.Err() unwrapped and has written a prefix of the file
// (nothing when cancelled at the first check, before any Write), Append
// returns dst; once all checks have passed, the whole file.
func TestEncodeContext(t *testing.T) {
	ims := map[string]image.Image{
		"rgba":     makerNamed("RGBA").make(image.Rect(0, 0, 100, 75), noise(3, false)),
		"gray":     makerNamed("Gray").make(image.Rect(0, 0, 61, 50), noise(4, false)),
		"wrapped":  makerNamed("Wrapped").make(image.Rect(0, 0, 40, 33), noise(4, true)),
		"ycc422":   makerNamed("YCbCr422").make(image.Rect(0, 0, 70, 40), noise(4, false)),
		"empty":    image.NewRGBA(image.Rect(0, 0, 0, 0)),
		"near-max": makerNamed("RGBA").make(image.Rect(math.MaxInt-50, 0, math.MaxInt-10, 20), gradient),
	}
	for name, m := range ims {
		for _, sub := range subsamplings {
			o := &jpegenc.Options{Quality: 80, Subsampling: sub}
			full := entries[0].run(m, o)
			if full.err != nil || full.panic != nil {
				t.Fatalf("%s/%s: %v %v", name, subName(sub), full.err, full.panic)
			}
			e, err := jpegenc.NewEncoder(m, o)
			if err != nil {
				t.Fatal(err)
			}
			calls := []struct {
				name string
				run  func(ctx context.Context) result
			}{
				{"EncodeContext", func(ctx context.Context) result {
					return run(func(w io.Writer) error { return jpegenc.EncodeContext(ctx, w, m, o) })
				}},
				{"Encoder.EncodeContext", func(ctx context.Context) result {
					return run(func(w io.Writer) error { return e.EncodeContext(ctx, w) })
				}},
				{"Encoder.AppendContext", func(ctx context.Context) result {
					return runAppend(appendPrefix, func(dst []byte) ([]byte, error) { return e.AppendContext(ctx, dst) })
				}},
			}
			for _, c := range calls {
				all := ctxiotest.NewCountdown(math.MaxInt64)
				if d := diff(c.run(all), full); d != "" {
					t.Fatalf("%s/%s %s: with a context: %s", name, subName(sub), c.name, d)
				}
				checks := all.Checks()
				if checks < 2 && !m.Bounds().Empty() {
					t.Errorf("%s/%s %s: %d checks", name, subName(sub), c.name, checks)
				}
				for k := int64(0); k <= checks; k++ {
					got := c.run(ctxiotest.NewCountdown(k))
					if k == checks {
						if d := diff(got, full); d != "" {
							t.Errorf("%s/%s %s: cancelled after the last check: %s", name, subName(sub), c.name, d)
						}
						continue
					}
					if got.panic != nil || got.err != context.Canceled || !bytes.HasPrefix(full.out, got.out) || k == 0 && len(got.out) > 0 {
						t.Fatalf("%s/%s %s: cancelled at check %d of %d: err %v, panic %v, %d bytes (of %d)", name, subName(sub), c.name, k, checks, got.err, got.panic, len(got.out), len(full.out))
					}
				}
			}
			e.Release()
		}
	}

	// A done context: its error, unwrapped, and no Write at all.
	m := ims["rgba"]
	e, err := jpegenc.NewEncoder(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Release()
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	var w countWriter
	if err := e.EncodeContext(ctx, &w); err != context.DeadlineExceeded {
		t.Errorf("Encoder.EncodeContext: %v", err)
	}
	if err := jpegenc.EncodeContext(ctx, &w, m, &jpegenc.Options{Subsampling: jpegenc.Subsampling444}); err != context.DeadlineExceeded {
		t.Errorf("EncodeContext: %v", err)
	}
	if w.calls != 0 {
		t.Errorf("%d Writes", w.calls)
	}
}

// TestRelease checks what Release does to later calls, with and without
// Progressive: ErrReleased, no Write, dst returned; and that it is
// idempotent and nil-safe, and that a zero Encoder is a released one.
func TestRelease(t *testing.T) {
	var nilEnc *jpegenc.Encoder
	nilEnc.Release()
	m := makerNamed("RGBA").make(image.Rect(0, 0, 9, 9), gradient)
	e, err := jpegenc.NewEncoder(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Append(nil); err != nil {
		t.Fatal(err)
	}
	e.Release()
	e.Release()
	ep, err := jpegenc.NewEncoder(m, &jpegenc.Options{Progressive: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ep.Append(nil); err != nil {
		t.Fatal(err)
	}
	ep.Release()
	var zero jpegenc.Encoder
	for _, e := range []*jpegenc.Encoder{e, ep, &zero} {
		var w countWriter
		if err := e.Encode(&w); err != jpegenc.ErrReleased {
			t.Errorf("Encode: %v", err)
		}
		if err := e.EncodeContext(pollCtx, &w); err != jpegenc.ErrReleased {
			t.Errorf("EncodeContext: %v", err)
		}
		// Released wins over a done context.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := e.EncodeContext(ctx, &w); err != jpegenc.ErrReleased {
			t.Errorf("EncodeContext with a done context: %v", err)
		}
		if w.calls != 0 {
			t.Errorf("%d Writes", w.calls)
		}
		dst := []byte("abc")
		if out, err := e.Append(dst); err != jpegenc.ErrReleased || &out[0] != &dst[0] || len(out) != 3 {
			t.Errorf("Append: %q, %v", out, err)
		}
		if out, err := e.AppendContext(pollCtx, dst); err != jpegenc.ErrReleased || &out[0] != &dst[0] || len(out) != 3 {
			t.Errorf("AppendContext: %q, %v", out, err)
		}
		e.Release()
	}
	if jpegenc.ErrReleased.Error() != "jpegenc: Encode called after Release" {
		t.Errorf("ErrReleased: %q", jpegenc.ErrReleased)
	}
}

// blockWriter blocks its first Write until unblock is closed, after
// closing entered.
type blockWriter struct {
	entered, unblock chan struct{}
	once             sync.Once
	bytes.Buffer
}

func (w *blockWriter) Write(p []byte) (int, error) {
	w.once.Do(func() {
		close(w.entered)
		<-w.unblock
	})
	return w.Buffer.Write(p)
}

// blockImage blocks its first At until unblock is closed, after closing
// entered.
type blockImage struct {
	image.Image
	entered, unblock chan struct{}
	once             sync.Once
}

func (m *blockImage) At(x, y int) color.Color {
	m.once.Do(func() {
		close(m.entered)
		<-m.unblock
	})
	return m.Image.At(x, y)
}

// TestReleaseWaits checks that Release waits for the calls in progress,
// which complete normally, blocked in a Write (Encode) or in reading the
// image (Append), with and without Progressive.
func TestReleaseWaits(t *testing.T) {
	src := makerNamed("NRGBA").make(image.Rect(0, 0, 64, 48), noise(9, false))
	for _, o := range []*jpegenc.Options{nil, {Progressive: true}} {
		testReleaseWaits(t, src, o)
	}
}

func testReleaseWaits(t *testing.T, src image.Image, o *jpegenc.Options) {
	want := entries[0].run(wrapped{src}, o).out
	for _, appendCall := range []bool{false, true} {
		entered, unblock := make(chan struct{}), make(chan struct{})
		var m image.Image = wrapped{src}
		if appendCall {
			m = &blockImage{Image: src, entered: entered, unblock: unblock}
		}
		e, err := jpegenc.NewEncoder(m, o)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan result)
		go func() {
			if appendCall {
				out, err := e.Append(nil)
				done <- result{out: out, err: err}
				return
			}
			w := &blockWriter{entered: entered, unblock: unblock}
			err := e.Encode(w)
			done <- result{out: w.Bytes(), err: err}
		}()
		<-entered
		released := make(chan struct{})
		go func() {
			e.Release()
			close(released)
		}()
		select {
		case <-released:
			t.Fatalf("append %v: Release returned during a call", appendCall)
		case <-time.After(50 * time.Millisecond):
		}
		close(unblock)
		if got := <-done; got.err != nil || !bytes.Equal(got.out, want) {
			t.Errorf("append %v: the call that Release waited for: %v, %d bytes, want %d", appendCall, got.err, len(got.out), len(want))
		}
		<-released
		if err := e.Encode(io.Discard); err != jpegenc.ErrReleased {
			t.Errorf("append %v: after Release: %v", appendCall, err)
		}
	}
}

// reentrantWriter calls f from inside its first Write.
type reentrantWriter struct {
	f    func()
	once sync.Once
	bytes.Buffer
}

func (w *reentrantWriter) Write(p []byte) (int, error) {
	w.once.Do(w.f)
	return w.Buffer.Write(p)
}

// TestReleaseReentrant checks calls made from inside a call of the same
// Encoder (here from w's Write): they encode the whole file until Release
// begins, and then return ErrReleased at once instead of waiting for
// Release, which waits for the outer call; the outer call completes, and
// then Release returns. With and without Progressive.
func TestReleaseReentrant(t *testing.T) {
	m := makerNamed("RGBA").make(image.Rect(0, 0, 40, 30), noise(11, false))
	for _, o := range []*jpegenc.Options{nil, {Progressive: true}} {
		testReleaseReentrant(t, m, o)
	}
}

func testReleaseReentrant(t *testing.T, m image.Image, o *jpegenc.Options) {
	want := entries[0].run(m, o).out
	e, err := jpegenc.NewEncoder(m, o)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	w := &reentrantWriter{}
	w.f = func() {
		if out, err := e.Append(nil); err != nil || !bytes.Equal(out, want) {
			t.Errorf("inner call before Release: %v, %d bytes, want %d", err, len(out), len(want))
		}
		go func() {
			e.Release()
			close(released)
		}()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var b bytes.Buffer
			err := e.Encode(&b)
			if err == jpegenc.ErrReleased {
				break
			}
			if err != nil || !bytes.Equal(b.Bytes(), want) {
				t.Errorf("inner call: %v, %d bytes, want %d", err, b.Len(), len(want))
				break
			}
			if time.Now().After(deadline) {
				t.Error("Release did not begin")
				break
			}
			runtime.Gosched()
		}
		select {
		case <-released:
			t.Error("Release returned during the outer call")
		default:
		}
	}
	if err := e.Encode(w); err != nil || !bytes.Equal(w.Bytes(), want) {
		t.Errorf("outer call: %v, %d bytes, want %d", err, w.Len(), len(want))
	}
	<-released
	if err := e.Encode(io.Discard); err != jpegenc.ErrReleased {
		t.Errorf("after Release: %v", err)
	}
}

// TestReleaseConcurrent runs every method on one Encoder from several
// goroutines while others release it: every call returns the whole file
// or ErrReleased, and none succeeds after one has returned ErrReleased on
// the same goroutine; Progressive in every other round. Run it with
// -race.
func TestReleaseConcurrent(t *testing.T) {
	m := makerNamed("RGBA").make(image.Rect(0, 0, 64, 48), noise(10, false))
	for round := 0; round < 4; round++ {
		o := &jpegenc.Options{Quality: 85, Subsampling: jpegenc.Subsampling444, Progressive: round%2 == 1}
		want := entries[0].run(m, o).out
		e, err := jpegenc.NewEncoder(m, o)
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				buf := make([]byte, 0, len(want))
				released, after := false, 0
				for i := 0; after < 5 && i < 100000; i++ {
					var out []byte
					var err error
					switch (g + i) % 4 {
					case 0:
						var b bytes.Buffer
						err = e.Encode(&b)
						out = b.Bytes()
					case 1:
						var b bytes.Buffer
						err = e.EncodeContext(pollCtx, &b)
						out = b.Bytes()
					case 2:
						out, err = e.Append(buf[:0])
					case 3:
						out, err = e.AppendContext(pollCtx, buf[:0])
					}
					calls.Add(1)
					switch {
					case err == jpegenc.ErrReleased:
						released = true
						after++
					case released:
						t.Errorf("call %d succeeded after ErrReleased: %v", i, err)
						return
					case err != nil || !bytes.Equal(out, want):
						t.Errorf("call %d: %v, %d bytes, want %d", i, err, len(out), len(want))
						return
					}
				}
			}()
		}
		for calls.Load() < int64(10*(round+1)) {
			runtime.Gosched()
		}
		var rw sync.WaitGroup
		for range 3 {
			rw.Add(1)
			go func() {
				defer rw.Done()
				e.Release()
			}()
		}
		rw.Wait()
		wg.Wait()
	}
}

// TestReleaseDropsSource checks that an Encoder keeps its image until
// Release, and not after, also once it has encoded with Progressive (the
// pooled state of the progressive encodes does not keep it).
func TestReleaseDropsSource(t *testing.T) {
	for _, o := range []*jpegenc.Options{nil, {Progressive: true}} {
		testReleaseDropsSource(t, o)
	}
}

func testReleaseDropsSource(t *testing.T, o *jpegenc.Options) {
	m := image.NewRGBA(image.Rect(0, 0, 8, 8))
	collected := make(chan struct{})
	runtime.AddCleanup(m, func(ch chan struct{}) { close(ch) }, collected)
	e, err := jpegenc.NewEncoder(m, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Encode(io.Discard); err != nil {
		t.Fatal(err)
	}
	m = nil
	gc := func() bool {
		for range 20 {
			runtime.GC()
			select {
			case <-collected:
				return true
			case <-time.After(5 * time.Millisecond):
			}
		}
		return false
	}
	if gc() {
		t.Fatal("the image was collected before Release")
	}
	e.Release()
	if !gc() {
		t.Fatal("the image was not collected after Release")
	}
	runtime.KeepAlive(e)
}

// TestAllocs checks that warm encodes allocate nothing, through every
// entry point and in every layout, with contexts that are never checked
// and with one that is, to writers with and without a buffer, and Append
// into a buffer with room; NewEncoder allocates only the Encoder.
func TestAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("sync.Pool drops items under the race detector")
	}
	ims := []image.Image{
		makerNamed("RGBA").make(image.Rect(0, 0, 200, 100), noise(1, false)),
		makerNamed("Gray").make(image.Rect(0, 0, 200, 100), noise(1, false)),
		makerNamed("YCbCr422").make(image.Rect(0, 0, 200, 100), noise(1, false)),
		makerNamed("CMYK").make(image.Rect(0, 0, 200, 100), noise(1, false)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dst := make([]byte, 0, 1<<20)
	for i, m := range ims {
		for _, o := range []*jpegenc.Options{nil, {}, {Quality: 50}} {
			if n := testing.AllocsPerRun(10, func() {
				if err := jpegenc.Encode(io.Discard, m, o); err != nil {
					t.Fatal(err)
				}
			}); n > 0 {
				t.Errorf("%d/%+v: %v allocations per Encode", i, o, n)
			}
		}
		for _, sub := range subsamplings {
			o := &jpegenc.Options{Subsampling: sub}
			e, err := jpegenc.NewEncoder(m, o)
			if err != nil {
				t.Fatal(err)
			}
			if n := testing.AllocsPerRun(10, func() {
				e, _ := jpegenc.NewEncoder(m, o)
				e.Release()
			}); n > 1 {
				t.Errorf("%d/%s: %v allocations per NewEncoder", i, subName(sub), n)
			}
			for _, c := range []context.Context{context.Background(), ctx} {
				for _, w := range []io.Writer{io.Discard, bufio.NewWriter(io.Discard)} {
					if n := testing.AllocsPerRun(10, func() {
						if err := jpegenc.EncodeContext(c, w, m, o); err != nil {
							t.Fatal(err)
						}
					}); n > 0 {
						t.Errorf("%d/%s/%T: %v allocations per EncodeContext", i, subName(sub), w, n)
					}
					if n := testing.AllocsPerRun(10, func() {
						if err := e.EncodeContext(c, w); err != nil {
							t.Fatal(err)
						}
					}); n > 0 {
						t.Errorf("%d/%s/%T: %v allocations per Encoder.EncodeContext", i, subName(sub), w, n)
					}
				}
				if n := testing.AllocsPerRun(10, func() {
					if _, err := e.AppendContext(c, dst); err != nil {
						t.Fatal(err)
					}
				}); n > 0 {
					t.Errorf("%d/%s: %v allocations per AppendContext", i, subName(sub), n)
				}
			}
			e.Release()
		}
	}
}

// TestNilContext checks that every *Context function and method panics
// on a nil ctx, before it writes or checks anything, with a message that
// names the cause.
func TestNilContext(t *testing.T) {
	m := image.NewGray(image.Rect(0, 0, 8, 8))
	e, err := jpegenc.NewEncoder(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	var nilCtx context.Context
	for _, c := range []struct {
		name string
		f    func()
	}{
		{"EncodeContext", func() { jpegenc.EncodeContext(nilCtx, io.Discard, m, nil) }},
		{"EncodeContext with invalid options", func() { jpegenc.EncodeContext(nilCtx, io.Discard, m, &jpegenc.Options{Quality: -1}) }},
		{"Encoder.EncodeContext", func() { e.EncodeContext(nilCtx, io.Discard) }},
		{"Encoder.AppendContext", func() { e.AppendContext(nilCtx, nil) }},
	} {
		func() {
			defer func() {
				if p := recover(); p != "jpegenc: nil Context" {
					t.Errorf("%s: panic %v, want %q", c.name, p, "jpegenc: nil Context")
				}
			}()
			c.f()
		}()
	}
}
