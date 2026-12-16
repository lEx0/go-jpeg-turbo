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

// Package ctxiotest has the helpers that the cancellation and input tests
// of jpegdec, jpegenc and internal/ctxio share: a context that is cancelled
// at a chosen check (Countdown), so that a test can cancel a call at every
// point where it checks its context in turn, a reader that counts the
// Reads made after the cancellation (LateReader), and a reader that
// returns pieces of random sizes (ChunkReader).
//
// They are go-webp v2.1.0's test helpers (countdownCtx and lateReader of
// webp/decode_test.go, chunkReader of decoder/readall_test.go), shared here
// instead of copied into each package. The package is meant for tests
// only.
package ctxiotest

import (
	"context"
	"io"
	"math/rand/v2"
	"sync/atomic"
)

// Countdown is a context that is cancelled by the n+1-th call of its Err
// method, so that a call checking it sees it done at its n+1-th check.
// Only Err counts as a check: code that waits on Done sees the
// cancellation once an Err call has made it. The embedded Context is the
// context inside, whose Err does not count (see LateReader).
//
// The checks of a whole call are counted with NewCountdown(math.MaxInt64)
// and Checks; NewCountdown(k) for k from 0 to that count then cancels the
// call at each of its checks in turn.
type Countdown struct {
	context.Context
	cancel context.CancelFunc
	start  int64
	n      atomic.Int64
}

// NewCountdown returns a Countdown that lets n checks pass.
func NewCountdown(n int64) *Countdown {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Countdown{Context: ctx, cancel: cancel, start: n}
	c.n.Store(n)
	return c
}

// Err cancels c at its n+1-th call and returns the error of the context
// inside.
func (c *Countdown) Err() error {
	if c.n.Add(-1) < 0 {
		c.cancel()
	}
	return c.Context.Err()
}

// Checks returns the number of calls of Err so far.
func (c *Countdown) Checks() int64 { return c.start - c.n.Load() }

// LateReader is R read by a call under Ctx (the Context inside a
// Countdown, whose Err does not count as a check). It counts the Reads,
// those made once Ctx is done, and records whether R has returned io.EOF.
type LateReader struct {
	R   io.Reader
	Ctx context.Context

	Reads int  // calls of Read
	Late  int  // calls of Read made once Ctx was done
	EOF   bool // R has returned io.EOF
}

// Read implements io.Reader.
func (l *LateReader) Read(p []byte) (int, error) {
	l.Reads++
	if l.Ctx.Err() != nil {
		l.Late++
	}
	n, err := l.R.Read(p)
	l.EOF = l.EOF || err == io.EOF
	return n, err
}

// ChunkReader returns the bytes of R in pieces of pseudo-random sizes, from
// 1 to Max bytes, as a network body does.
type ChunkReader struct {
	R   io.Reader
	Max int
	rnd *rand.Rand
}

// NewChunkReader returns a ChunkReader of r whose piece sizes, from 1 to
// maxSize bytes, follow seed.
func NewChunkReader(r io.Reader, maxSize int, seed uint64) *ChunkReader {
	return &ChunkReader{R: r, Max: maxSize, rnd: rand.New(rand.NewPCG(seed, 1))}
}

// Read implements io.Reader.
func (c *ChunkReader) Read(p []byte) (int, error) {
	if n := 1 + c.rnd.IntN(c.Max); len(p) > n {
		p = p[:n]
	}
	return c.R.Read(p)
}
