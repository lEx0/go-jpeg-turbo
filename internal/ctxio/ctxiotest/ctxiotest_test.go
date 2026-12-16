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

package ctxiotest

import (
	"bytes"
	"context"
	"io"
	"math"
	"testing"
)

func TestCountdown(t *testing.T) {
	c := NewCountdown(2)
	for i := range 2 {
		if err := c.Err(); err != nil {
			t.Fatalf("check %d: %v, want nil", i+1, err)
		}
	}
	select {
	case <-c.Done():
		t.Fatal("Done closed before the third check")
	default:
	}
	if err := c.Err(); err != context.Canceled {
		t.Fatalf("third check: %v, want context.Canceled", err)
	}
	select {
	case <-c.Done():
	default:
		t.Fatal("Done not closed after the third check")
	}
	if err := c.Err(); err != context.Canceled {
		t.Fatalf("fourth check: %v, want context.Canceled", err)
	}
	if n := c.Checks(); n != 4 {
		t.Fatalf("Checks = %d, want 4", n)
	}
	// The context inside does not count.
	if c.Context.Err() != context.Canceled || c.Checks() != 4 {
		t.Fatal("the context inside counted as a check")
	}
	all := NewCountdown(math.MaxInt64)
	for range 5 {
		all.Err()
	}
	if n := all.Checks(); n != 5 || all.Context.Err() != nil {
		t.Fatalf("Checks = %d, Err = %v; want 5, nil", n, all.Context.Err())
	}
}

func TestLateReader(t *testing.T) {
	c := NewCountdown(0)
	l := &LateReader{R: bytes.NewReader([]byte("abc")), Ctx: c.Context}
	p := make([]byte, 2)
	if n, err := l.Read(p); n != 2 || err != nil || l.Late != 0 || l.EOF {
		t.Fatalf("Read = %d, %v; Late %d, EOF %v", n, err, l.Late, l.EOF)
	}
	c.Err() // cancels
	if _, err := io.ReadAll(l); err != nil {
		t.Fatal(err)
	}
	if l.Reads != 3 || l.Late != 2 || !l.EOF {
		t.Fatalf("Reads %d, Late %d, EOF %v; want 3, 2, true", l.Reads, l.Late, l.EOF)
	}
}

func TestChunkReader(t *testing.T) {
	data := make([]byte, 10000)
	for i := range data {
		data[i] = byte(i * 7)
	}
	r := NewChunkReader(bytes.NewReader(data), 70, 1)
	var got []byte
	p := make([]byte, 100)
	sizes := map[int]bool{}
	for {
		n, err := r.Read(p)
		if n > 70 {
			t.Fatalf("a piece of %d bytes, want at most 70", n)
		}
		sizes[n] = true
		got = append(got, p[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, data) {
		t.Fatal("data differs")
	}
	if len(sizes) < 20 {
		t.Fatalf("%d distinct piece sizes, want pieces of random sizes", len(sizes))
	}
}
