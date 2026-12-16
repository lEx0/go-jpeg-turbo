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

package jpegdec_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
	"github.com/lEx0/go-jpeg-turbo/internal/workers/workerstest"
	"github.com/lEx0/go-jpeg-turbo/jpegdec"
)

// threadFiles are the inputs of the thread matrix: every kind of frame
// that a parallel stage may take (baseline with and without restart
// intervals, progressive, four components, gray, flex), at sizes from a
// few MCUs to the largest benchmark input.
var threadFiles = []string{
	"../testdata/bench/photo-960x1280-q85-420-prog.jpg",
	"../testdata/bench/photo-960x1280-q92-422-rst.jpg",
	"../testdata/bench/photo-960x1280-q75-420.jpg",
	"../testdata/video-001.cmyk.jpeg",
	"../testdata/video-001.q50.221122.jpeg",
	"../testdata/video-005.gray.q50.2x2.progressive.jpeg",
	"../testdata/corpus/photo33x31_rgb420.jpeg",
	"../testdata/video-001.progressive.truncated.jpeg",
}

// TestThreads is the thread matrix (docs/extended-api.md §7.1, §9):
// UseThreads off and on, the thresholds of the parallel stages as they
// are and at zero (every stage that can go parallel does, even for tiny
// images), a helper budget that is exhausted or holds 1 to 8 helpers, and
// GOMAXPROCS from 1 to the number of CPUs. Every image must be
// reflect.DeepEqual to jpeg.Decode's (C-D1, C-D2), every packed one
// draw.Draw's, every error jpeg.Decode's, and no helper or goroutine may
// outlive its call. Without -short the large inputs also go through the
// package functions concurrently.
//
// The matrix stays meaningful as the parallel stages land (track 1D):
// until then UseThreads changes nothing, and the matrix checks that.
func TestThreads(t *testing.T) {
	type input struct {
		name string
		data []byte
		want result
	}
	var ins []input
	for _, f := range threadFiles {
		data := readFile(t, f)
		ins = append(ins, input{filepath.Base(f), data, oracle(data)})
	}
	procs := []int{1, 2, 4, runtime.NumCPU()}
	budgets := []int{-1, 1, 2, 4, 8} // -1: exhausted
	if short() {
		procs = []int{1, runtime.NumCPU()}
		budgets = []int{-1, 2, 8}
	}
	for _, threads := range []bool{false, true} {
		for _, zero := range []bool{false, true} {
			for _, budget := range budgets {
				for _, p := range procs {
					name := fmt.Sprintf("threads=%v/zero=%v/budget=%d/procs=%d", threads, zero, budget, p)
					t.Run(name, func(t *testing.T) {
						workerstest.CheckNoLeak(t)
						if budget < 0 {
							workerstest.SetBudget(t, 8, true)
						} else {
							workerstest.SetBudget(t, budget, false)
						}
						old := runtime.GOMAXPROCS(p)
						t.Cleanup(func() { runtime.GOMAXPROCS(old) })
						if zero {
							t.Cleanup(core.XZeroThresholdsForTest())
						}
						o := &jpegdec.Options{UseThreads: threads}
						d, err := jpegdec.NewDecoderBytes(nil, o)
						if err != nil {
							t.Fatal(err)
						}
						var s decoderState
						for _, in := range ins {
							d.ResetBytes(in.data)
							checkCalls(t, d, in.name, in.want, &s)
						}
					})
				}
			}
		}
	}
}

// TestConcurrent decodes inputs of every kind from several goroutines at
// once through the package functions (whose Decoders come from a shared
// pool) and through Decoders of their own, with and without UseThreads:
// every result must be jpeg.Decode's. Under the race detector it checks
// that the pool hands a Decoder to one call at a time.
func TestConcurrent(t *testing.T) {
	workerstest.CheckNoLeak(t)
	var ins []input
	for _, f := range nativeFiles {
		ins = append(ins, input{filepath.Base(f), readFile(t, f)})
	}
	for _, f := range threadFiles[:2] {
		ins = append(ins, input{filepath.Base(f), readFile(t, f)})
	}
	wants := make([]result, len(ins))
	for i, in := range ins {
		wants[i] = oracle(in.data)
	}
	rounds := 4
	if short() {
		rounds = 1
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			o := &jpegdec.Options{UseThreads: g%2 == 0}
			var own jpegdec.Decoder
			var nrgba *image.NRGBA
			var native image.Image
			ctx := context.Background()
			for r := range rounds {
				for k := range ins {
					i := (k + 3*g + r) % len(ins)
					in, want := ins[i], wants[i]
					var got result
					var packed bool
					switch (g + k + r) % 5 {
					case 0:
						got = call(func() (image.Image, error) { return jpegdec.Decode(bytes.NewReader(in.data), o) })
					case 1:
						got = call(func() (image.Image, error) { return jpegdec.DecodeContext(ctx, bytes.NewReader(in.data), o) })
					case 2:
						got = call(func() (image.Image, error) { return jpegdec.DecodeIntoNative(bytes.NewReader(in.data), native, o) })
						if got.err == nil && got.panic == nil {
							native = got.img
						}
					case 3:
						packed = true
						got = call(func() (*image.NRGBA, error) { return jpegdec.DecodeInto(bytes.NewReader(in.data), nrgba, o) })
						if got.err == nil && got.panic == nil {
							nrgba = got.img.(*image.NRGBA)
						}
					case 4:
						own.ResetBytes(in.data)
						got = call(own.Decode)
					}
					var msg string
					if packed {
						msg = diffPacked(got, want, false)
					} else {
						msg = diff(got, want)
					}
					if msg != "" {
						t.Errorf("goroutine %d: %s: %s", g, in.name, msg)
					}
				}
			}
		})
	}
	wg.Wait()
}
