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
	"strings"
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
// reflect.DeepEqual to jpeg.Decode's (C-D1), every packed one draw.Draw's
// (C-D3), every error jpeg.Decode's, and no helper or goroutine may
// outlive its subtest. The G7 counts (checkThreadCounts) show which
// stages ran: the progressive final pass in bands (D2) and the packed
// conversion in bands, on helpers as the budget allows. TestConcurrent
// runs the package functions from several goroutines at once.
func TestThreads(t *testing.T) {
	type input struct {
		name string
		data []byte
		want result
		feat jpegdec.Features
	}
	var ins []input
	for _, f := range threadFiles {
		data := readFile(t, f)
		d, err := jpegdec.NewDecoderBytes(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		feat, err := d.GetFeatures()
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		ins = append(ins, input{filepath.Base(f), data, oracle(data), feat})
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
						read := jpegdec.CountsForTest(d)
						var s decoderState
						for _, in := range ins {
							d.ResetBytes(in.data)
							before := read()
							checkCalls(t, d, in.name, in.want, &s)
							ok := in.want.err == nil && in.want.panic == nil
							checkThreadCounts(t, in.name, subCounts(read(), before), in.feat, ok, threads, zero)
						}
						// Over the subtest: helpers as the budget allows,
						// and at the default thresholds the conversion of
						// the 960x1280 frames in bands (TestXPackBandsGates
						// in internal/jpeg checks the thresholds).
						c := read()
						if !threads || budget < 0 {
							if c.Helpers != 0 {
								t.Errorf("%d helpers, want none", c.Helpers)
							}
						} else if c.Helpers == 0 {
							t.Errorf("no helpers, want some (counts %+v)", c)
						}
						if threads && c.ConvBands == 0 {
							t.Errorf("no conversion in bands (counts %+v)", c)
						}
					})
				}
			}
		}
	}
}

// checkCalls' calls of each kind: native ones, whose images are Decode's,
// and packed ones (DecodeInto, DecodeIntoRGBA).
const (
	nativeCalls = 5
	packedCalls = 4
)

// checkThreadCounts checks c, the G7 counts of checkCalls' calls on one
// input with the features f, which decode without an error if ok. The
// serial kernels of the progressive scans always run (PD1), never the core
// loop; each successful call runs one final pass of a progressive frame
// and each packed one a conversion. Without UseThreads none of them runs
// in bands, nor starts a helper. With UseThreads and the thresholds at
// zero, the final pass of every frame but a flex one (which D2 leaves to
// the core) runs in bands, as does every conversion of two rows or more.
func checkThreadCounts(t *testing.T, name string, c core.XCounts, f jpegdec.Features, ok, threads, zero bool) {
	t.Helper()
	var errs []string
	check := func(what string, got, want uint64) {
		if got != want {
			errs = append(errs, fmt.Sprintf("%s %d, want %d", what, got, want))
		}
	}
	check("progCore", c.ProgCore, 0)
	if !threads {
		check("reconBands", c.ReconBands, 0)
		check("convBands", c.ConvBands, 0)
		check("helpers", c.Helpers, 0)
	}
	if !f.Progressive {
		check("progKern", c.ProgKern, 0)
		check("reconCore+reconBands", c.ReconCore+c.ReconBands, 0)
	}
	if ok {
		if f.Progressive {
			if c.ProgKern < nativeCalls+packedCalls {
				errs = append(errs, fmt.Sprintf("progKern %d, want a scan per call at least", c.ProgKern))
			}
			check("reconCore+reconBands", c.ReconCore+c.ReconBands, nativeCalls+packedCalls)
			if threads && zero && !f.Flex {
				check("reconBands", c.ReconBands, nativeCalls+packedCalls)
			}
		}
		check("convCore+convBands", c.ConvCore+c.ConvBands, packedCalls)
		if threads && zero && f.Height >= 2 {
			check("convBands", c.ConvBands, packedCalls)
		}
	}
	if len(errs) > 0 {
		t.Errorf("%s: G7 counts %+v: %s", name, c, strings.Join(errs, "; "))
	}
}

// subCounts returns the counts a minus b.
func subCounts(a, b core.XCounts) core.XCounts {
	return core.XCounts{
		SeqCore:    a.SeqCore - b.SeqCore,
		ProgCore:   a.ProgCore - b.ProgCore,
		ProgKern:   a.ProgKern - b.ProgKern,
		ReconCore:  a.ReconCore - b.ReconCore,
		ReconBands: a.ReconBands - b.ReconBands,
		ConvCore:   a.ConvCore - b.ConvCore,
		ConvBands:  a.ConvBands - b.ConvBands,
		Helpers:    a.Helpers - b.Helpers,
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
