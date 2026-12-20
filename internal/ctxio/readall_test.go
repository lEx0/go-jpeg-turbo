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

package ctxio

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"unsafe"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
)

// testData returns n bytes of a pattern that does not repeat every 256
// bytes, so that a misplaced piece shows.
func testData(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>8)
	}
	return b
}

// plainReader reads r without the Len method of a *bytes.Reader, so that
// ReadAll sees a reader of unknown size. A pointer to it boxes in an
// interface without an allocation.
type plainReader struct{ r io.Reader }

func (p *plainReader) Read(b []byte) (int, error) { return p.r.Read(b) }

// lenReader is a reader of known size Len (which may lie).
type lenReader struct {
	io.Reader
	n int
}

func (l lenReader) Len() int { return l.n }

// readerKinds returns the readers ReadAll is checked with, by name, and
// whether ReadAll knows their size: in memory, in one piece, through the
// bufio.Reader of image.Decode, one byte at a time, half of what is asked,
// the data with io.EOF, and pieces of random sizes.
func readerKinds(data []byte) []struct {
	name  string
	r     io.Reader
	known bool
} {
	return []struct {
		name  string
		r     io.Reader
		known bool
	}{
		{"bytes.Reader", bytes.NewReader(data), true},
		{"bytes.Buffer", bytes.NewBuffer(bytes.Clone(data)), true},
		{"strings.Reader", strings.NewReader(string(data)), true},
		{"plain", &plainReader{bytes.NewReader(data)}, false},
		{"bufio", bufio.NewReader(bytes.NewReader(data)), false},
		{"onebyte", iotest.OneByteReader(bytes.NewReader(data)), false},
		{"half", iotest.HalfReader(bytes.NewReader(data)), false},
		{"dataerr", iotest.DataErrReader(bytes.NewReader(data)), false},
		{"chunks", ctxiotest.NewChunkReader(bytes.NewReader(data), 700, uint64(len(data))), false},
	}
}

// TestReadAll checks that every kind of reader is read whole, into one
// allocation of the exact size plus one byte when the size is known, and
// into a buffer that starts at 64 KiB and at most doubles past the data
// otherwise.
func TestReadAll(t *testing.T) {
	for _, n := range []int{0, 1, 511, 4096, initialReadSize - 1, initialReadSize, initialReadSize + 1, initialReadSize + 2, 300000} {
		data := testData(n)
		for _, k := range readerKinds(data) {
			b, err := ReadAll(nil, k.r, nil)
			msg := fmt.Sprintf("%d bytes, %s reader", n, k.name)
			if err != nil {
				t.Fatalf("%s: %v", msg, err)
			}
			if !bytes.Equal(b, data) {
				t.Fatalf("%s: data differs", msg)
			}
			if k.known && cap(b) != n+1 {
				t.Fatalf("%s: cap %d, want %d", msg, cap(b), n+1)
			}
			if lim := max(initialReadSize+1, 2*n); !k.known && cap(b) > lim {
				t.Fatalf("%s: cap %d, want <= %d", msg, cap(b), lim)
			}
		}
	}
}

// TestReadAllBuf checks that buf's memory is used when it is large enough,
// left alone when it is not, and that reading into it allocates nothing.
func TestReadAllBuf(t *testing.T) {
	data := testData(100000)
	same := func(a, b []byte) bool { return unsafe.SliceData(a) == unsafe.SliceData(b) }
	for _, k := range readerKinds(data) {
		buf := make([]byte, 7, len(data)+1)
		b, err := ReadAll(nil, k.r, buf)
		if err != nil || !bytes.Equal(b, data) || !same(b, buf) {
			t.Fatalf("%s reader: %v, equal %v, in buf %v; want the data in buf", k.name, err, bytes.Equal(b, data), same(b, buf))
		}
	}
	// A known size that does not fit with its spare byte: a new buffer,
	// and buf is not written.
	buf := bytes.Repeat([]byte{0xA5}, len(data))
	b, err := ReadAll(nil, bytes.NewReader(data), buf[:0])
	if err != nil || !bytes.Equal(b, data) || same(b, buf) || cap(b) != len(data)+1 {
		t.Fatalf("buf one byte short: %v, cap %d, in buf %v", err, cap(b), same(b, buf))
	}
	if !bytes.Equal(buf, bytes.Repeat([]byte{0xA5}, len(data))) {
		t.Fatal("buf written although a new buffer was allocated")
	}
	// Of unknown size, a small buf grows from where it is.
	b, err = ReadAll(nil, &plainReader{bytes.NewReader(data)}, make([]byte, 0, 10))
	if err != nil || !bytes.Equal(b, data) {
		t.Fatalf("small buf: %v, equal %v", err, bytes.Equal(b, data))
	}

	// No allocation once buf is large enough, with or without a ctx that
	// can be cancelled.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	br := bytes.NewReader(data)
	pr := &plainReader{br}
	buf = make([]byte, 0, len(data)+1)
	for _, c := range []struct {
		name string
		ctx  context.Context
		r    io.Reader
	}{
		{"known", nil, br},
		{"known, ctx", ctx, br},
		{"unknown", nil, pr},
		{"unknown, ctx", ctx, pr},
	} {
		allocs := testing.AllocsPerRun(10, func() {
			br.Reset(data)
			b, err := ReadAll(c.ctx, c.r, buf)
			if err != nil || len(b) != len(data) {
				t.Fatalf("%s: %d bytes, %v", c.name, len(b), err)
			}
		})
		if allocs != 0 {
			t.Errorf("%s: %v allocations, want 0", c.name, allocs)
		}
	}
}

// TestReadAllSize checks the readers whose size is not trusted: a size of
// 1 GiB or more, or a negative one, is read like an unknown size, and a
// size that is wrong still gives all of the data.
func TestReadAllSize(t *testing.T) {
	data := testData(5000)
	for _, n := range []int{maxHint, math.MaxInt, -1} {
		b, err := ReadAll(nil, lenReader{bytes.NewReader(data), n}, nil)
		if err != nil || !bytes.Equal(b, data) || cap(b) != initialReadSize+1 {
			t.Fatalf("Len %d: %v, cap %d; want the data in a 64 KiB buffer", n, err, cap(b))
		}
	}
	for _, n := range []int{0, 1, 4999, 5001, 100000} {
		b, err := ReadAll(nil, lenReader{bytes.NewReader(data), n}, nil)
		if err != nil || !bytes.Equal(b, data) {
			t.Fatalf("Len %d of 5000 bytes: %v, equal %v", n, err, bytes.Equal(b, data))
		}
	}
}

// TestReadAllFile checks that a regular file is read into one allocation
// of its size plus one byte, and a pipe like a reader of unknown size.
func TestReadAllFile(t *testing.T) {
	data := testData(150000)
	name := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, err := ReadAll(nil, f, nil)
	if err != nil || !bytes.Equal(b, data) || cap(b) != len(data)+1 {
		t.Fatalf("file: %v, equal %v, cap %d; want cap %d", err, bytes.Equal(b, data), cap(b), len(data)+1)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Skipf("no pipe: %v", err)
	}
	defer pr.Close()
	go func() {
		pw.Write(data)
		pw.Close()
	}()
	b, err = ReadAll(nil, pr, nil)
	if err != nil || !bytes.Equal(b, data) || cap(b) > 2*len(data) {
		t.Fatalf("pipe: %v, equal %v, cap %d", err, bytes.Equal(b, data), cap(b))
	}
}

// TestReadAllErrors checks that an error of the reader is returned as is,
// io.ErrUnexpectedEOF included, with the bytes read before it.
func TestReadAllErrors(t *testing.T) {
	errRead := errors.New("read failed")
	data := testData(100000)
	for _, n := range []int{0, 5, 11, 12, 4096, initialReadSize + 1, len(data)} {
		for _, rerr := range []error{errRead, io.ErrUnexpectedEOF} {
			for _, kind := range []string{"plain", "onebyte", "known"} {
				var r io.Reader = io.MultiReader(bytes.NewReader(data[:n]), iotest.ErrReader(rerr))
				switch kind {
				case "onebyte":
					r = iotest.OneByteReader(r)
				case "known":
					r = lenReader{r, n}
				}
				b, err := ReadAll(nil, r, nil)
				if err != rerr || !bytes.Equal(b, data[:n]) {
					t.Fatalf("%s reader failing after %d bytes: %d bytes, error %v; want %d bytes, %v", kind, n, len(b), err, n, rerr)
				}
			}
		}
	}
}

// panicReader fails the test if ReadAll uses it at all.
type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("Read called") }
func (panicReader) Len() int                 { panic("Len called") }

// neverDone is a context that cannot be done: ReadAll must not check it.
type neverDone struct{ context.Context }

func (neverDone) Err() error { panic("Err called on a context whose Done is nil") }

// TestReadAllContextDone checks that a ctx done on entry stops ReadAll
// before it uses r or allocates, and that a ctx that cannot be done is
// never checked.
func TestReadAllContextDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	allocs := testing.AllocsPerRun(10, func() {
		b, err := ReadAll(ctx, panicReader{}, nil)
		if b != nil || err != context.Canceled {
			t.Fatalf("ReadAll = %v, %v; want nil, context.Canceled", b, err)
		}
	})
	if allocs != 0 {
		t.Fatalf("%v allocations with a cancelled ctx, want 0", allocs)
	}
	buf := make([]byte, 3, 10)
	if b, err := ReadAll(ctx, panicReader{}, buf); err != context.Canceled || len(b) != 0 || unsafe.SliceData(b) != unsafe.SliceData(buf) {
		t.Fatalf("ReadAll = %v, %v; want buf[:0], context.Canceled", b, err)
	}
	data := testData(70000)
	for _, k := range readerKinds(data) {
		b, err := ReadAll(neverDone{context.Background()}, k.r, nil)
		if err != nil || !bytes.Equal(b, data) {
			t.Fatalf("%s reader under a ctx that cannot be done: %v", k.name, err)
		}
	}
}

// checkedReader fails the test when two Reads come without a check of c
// between them, or one comes before the first check.
type checkedReader struct {
	t      *testing.T
	r      io.Reader
	c      *ctxiotest.Countdown
	checks int64 // c.Checks() at the last Read
}

func (cr *checkedReader) Read(p []byte) (int, error) {
	n := cr.c.Checks()
	if n == cr.checks {
		cr.t.Errorf("a Read after %d checks without a check since the previous one", n)
	}
	cr.checks = n
	return cr.r.Read(p)
}

// TestReadAllCancel cancels ReadAll at each of the points where it checks
// ctx in turn: it returns ctx.Err() itself, makes no Read once it has seen
// ctx done, returns a prefix of the data read so far, and checks ctx
// before every Read and after every allocation.
func TestReadAllCancel(t *testing.T) {
	for _, in := range []struct {
		name  string
		n     int
		known bool // ReadAll is told the size
		mk    func(data []byte) io.Reader
	}{
		{"known", 300000, true, func(data []byte) io.Reader { return bytes.NewReader(data) }},
		{"chunks", 300000, false, func(data []byte) io.Reader {
			return ctxiotest.NewChunkReader(bytes.NewReader(data), 8192, 1)
		}},
		{"onebyte", 300, false, func(data []byte) io.Reader { return iotest.OneByteReader(bytes.NewReader(data)) }},
		{"empty", 0, false, func(data []byte) io.Reader { return bytes.NewReader(data) }},
	} {
		data := testData(in.n)
		run := func(c *ctxiotest.Countdown) (*ctxiotest.LateReader, []byte, error) {
			late := &ctxiotest.LateReader{R: &checkedReader{t: t, r: in.mk(data), c: c}, Ctx: c.Context}
			var r io.Reader = late
			if in.known {
				r = lenReader{late, in.n}
			}
			b, err := ReadAll(c, r, nil)
			return late, b, err
		}
		all := ctxiotest.NewCountdown(math.MaxInt64)
		r, b, err := run(all)
		if err != nil || !bytes.Equal(b, data) {
			t.Fatalf("%s: %v", in.name, err)
		}
		// One check on entry, one before each Read and one after each
		// growth of the buffer (a doubling from its first size).
		growths := int64(0)
		c := initialReadSize + 1
		if in.known {
			c = in.n + 1
		}
		for ; c < cap(b); c *= 2 {
			growths++
		}
		checks := all.Checks()
		if want := 1 + int64(r.Reads) + growths; c != cap(b) || checks != want {
			t.Fatalf("%s: %d checks for %d Reads and %d growths to cap %d, want %d", in.name, checks, r.Reads, growths, cap(b), want)
		}
		for k := range checks {
			r, b, err := run(ctxiotest.NewCountdown(k))
			msg := fmt.Sprintf("%s cancelled at check %d of %d", in.name, k+1, checks)
			switch {
			case err != context.Canceled:
				t.Fatalf("%s: error %v, want context.Canceled itself", msg, err)
			case r.Late != 0:
				t.Fatalf("%s: %d Reads after the cancellation", msg, r.Late)
			case !bytes.Equal(b, data[:len(b)]):
				t.Fatalf("%s: the %d bytes returned are not a prefix of the data", msg, len(b))
			}
		}
	}
}

// cancelReader cancels a context at its Read number at, and then returns
// err (io.EOF with the rest of the data, or a failure).
type cancelReader struct {
	r      io.Reader
	cancel context.CancelFunc
	at     int
	err    error
	reads  int
}

func (c *cancelReader) Read(p []byte) (int, error) {
	c.reads++
	if c.reads < c.at {
		if len(p) > 100 {
			p = p[:100]
		}
		return c.r.Read(p)
	}
	c.cancel()
	if c.err == io.EOF {
		n, _ := io.ReadFull(c.r, p)
		return n, io.EOF
	}
	return 0, c.err
}

// TestReadAllCancelRace checks a ctx done during a Read: a failure of that
// Read, which the cancellation may have caused, gives ctx.Err(); a Read
// that ends the input does not; and a failure with ctx not done is
// returned as is.
func TestReadAllCancelRace(t *testing.T) {
	errClosed := errors.New("body closed")
	data := testData(1000)
	for _, rerr := range []error{errClosed, io.ErrUnexpectedEOF} {
		ctx, cancel := context.WithCancel(context.Background())
		b, err := ReadAll(ctx, &cancelReader{r: bytes.NewReader(data), cancel: cancel, at: 3, err: rerr}, nil)
		if err != context.Canceled || !bytes.Equal(b, data[:200]) {
			t.Fatalf("Read failing with %v as ctx is cancelled: %d bytes, %v; want 200 bytes, context.Canceled", rerr, len(b), err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	b, err := ReadAll(ctx, &cancelReader{r: bytes.NewReader(data), cancel: cancel, at: 3, err: io.EOF}, nil)
	if err != nil || !bytes.Equal(b, data) {
		t.Fatalf("io.EOF as ctx is cancelled: %d bytes, %v; want all of the data", len(b), err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	b, err = ReadAll(ctx, io.MultiReader(bytes.NewReader(data), iotest.ErrReader(errClosed)), nil)
	if err != errClosed || !bytes.Equal(b, data) {
		t.Fatalf("failure with ctx not done: %v, want %v", err, errClosed)
	}
}

// TestReadAllReader checks that ReadAll unwraps a *Reader when it is given
// no ctx (sizing its buffer from R and checking Ctx), and reads it like
// any reader when it is.
func TestReadAllReader(t *testing.T) {
	data := testData(70000)
	ctx, cancel := context.WithCancel(context.Background())
	b, err := ReadAll(nil, &Reader{Ctx: ctx, R: bytes.NewReader(data)}, nil)
	if err != nil || !bytes.Equal(b, data) || cap(b) != len(data)+1 {
		t.Fatalf("unwrapped: %v, cap %d; want the data in %d bytes", err, cap(b), len(data)+1)
	}
	cancel()
	br := bytes.NewReader(data)
	if b, err := ReadAll(nil, &Reader{Ctx: ctx, R: br}, nil); b != nil || err != context.Canceled || br.Len() != len(data) {
		t.Fatalf("unwrapped, cancelled: %d bytes, %v, %d bytes left; want nil, context.Canceled, R unread", len(b), err, br.Len())
	}
	b, err = ReadAll(context.Background(), &Reader{Ctx: ctx, R: br}, nil)
	if len(b) != 0 || err != context.Canceled || br.Len() != len(data) || cap(b) != initialReadSize+1 {
		t.Fatalf("with a ctx: %d bytes (cap %d), %v; want the error of Reader.Read in a 64 KiB buffer", len(b), cap(b), err)
	}
}
