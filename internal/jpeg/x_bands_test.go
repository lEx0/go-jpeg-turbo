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

package jpeg

// Tests of the progressive final pass in bands (D2, x_bands.go); those
// of the parallel-for under it are in x_bands_parallel_test.go. The oracle
// of D2 is Decode, whose final pass is the core's (C-D1,
// docs/extended-api.md §7.1): every image and error must be Decode's for
// any thresholds, budget, GOMAXPROCS and band size, and the G7 counters
// must show that the bands, and the helpers, ran.

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
	"github.com/lEx0/go-jpeg-turbo/internal/workers/workerstest"
)

// xBandsSetUp prepares a test of the bands: no other stage may take the
// frame's final pass (the scan pipeline of PD2 reconstructs as it goes),
// so that the bands are what the test compares.
func xBandsSetUp(tb testing.TB) {
	saved := xKnobs
	tb.Cleanup(func() { xKnobs = saved })
	xKnobs.noProgPipe = true
}

// xBandsDecoder returns an XDecoder with UseThreads, set as jpegdec sets
// it, and a set of counts.
func xBandsDecoder() (*XDecoder, *xCounts) {
	x := NewXDecoder()
	x.SetUseThreads(true)
	counts := new(xCounts)
	x.ext.counts = counts
	return x, counts
}

// xBandsInput is a file of the tests and Decode's result for it.
type xBandsInput struct {
	name string
	data []byte
	want decodeResult
}

// xBandsFiles returns the progressive files of the corpus (testdata,
// testdata/corpus, testdata/bench) and the progressive bench inputs of
// benchmarks/data/prog, every step-th of the small ones (the 960x1280
// files always).
func xBandsFiles(tb testing.TB, step int) []xBandsInput {
	tb.Helper()
	files := corpusFiles(tb)
	more, err := filepath.Glob("../../benchmarks/data/prog/*.jpg")
	if err != nil {
		tb.Fatal(err)
	}
	if len(more) == 0 {
		tb.Fatal("no progressive inputs in benchmarks/data/prog")
	}
	files = append(files, more...)
	var in []xBandsInput
	k := 0
	x := NewXDecoder()
	for _, f := range files {
		data := readFile(tb, f)
		if xDecode(x, data); !x.d.progressive {
			continue
		}
		if k++; k%step != 0 && len(data) < 64<<10 {
			continue
		}
		in = append(in, xBandsInput{filepath.Base(f), data, decodeOurs(bytes.NewReader(data))})
	}
	if len(in) < 50/step {
		tb.Fatalf("only %d progressive files", len(in))
	}
	return in
}

// xBandsGenerated returns n progressive streams of pgRandomJPEG without
// deliberate invalidity, of every kind it makes: odd sizes, one, three
// and four components, flex sampling, components that no scan names, DQT
// segments between the scans. It fails the test unless each of those
// kinds is among the streams that decode.
func xBandsGenerated(tb testing.TB, n int) []xBandsInput {
	tb.Helper()
	rng := rand.New(rand.NewSource(1))
	var in []xBandsInput
	var flex, four, missing, decoded int
	x := NewXDecoder()
	for i := range n {
		data := pgRandomJPEG(rng, []int{16, 40, 100, 200}[rng.Intn(4)], true, i%5 == 4)
		want := decodeOurs(bytes.NewReader(data))
		in = append(in, xBandsInput{fmt.Sprintf("gen%d", i), data, want})
		if want.err != nil || want.panic != nil {
			continue
		}
		decoded++
		xDecode(x, data)
		if x.d.flex {
			flex++
		}
		if x.d.nComp == 4 {
			four++
		}
		for c := range x.d.nComp {
			if x.d.progCoeffs[c] == nil {
				missing++
				break
			}
		}
	}
	if flex == 0 || four == 0 || missing == 0 || decoded < n/2 {
		tb.Fatalf("of %d streams %d decode: %d flex, %d with four components, %d with a component no scan names",
			n, decoded, flex, four, missing)
	}
	return in
}

// xBandsItems returns the items of the final pass in bands of the frame
// that d decoded: reconstructBands's plan, computed again from the frame.
func xBandsItems(d *decoder) int {
	n := 0
	for c := range d.nComp {
		if d.progCoeffs[c] != nil {
			v := 8 * d.maxV / d.comp[c].v
			rows := (d.height + v - 1) / v
			n += (rows + xBandRows - 1) / xBandRows
		}
	}
	return n
}

// xBandsCheck decodes in with x, compares the result with Decode's, and,
// where the decode succeeded (so that it ran the final pass), checks the
// counts of the final pass: it ran in bands (in the core for flex
// frames), and with min(items-1, budget) helpers, none if the budget is
// exhausted; the thresholds must be 0. The counts of the scans are other
// tracks' and are left out.
func xBandsCheck(t *testing.T, x *XDecoder, counts *xCounts, prefix string, in xBandsInput, budget int, exhausted bool) {
	t.Helper()
	before := counts.snapshot()
	if d := diffDecode(xDecode(x, in.data), in.want); d != "" {
		t.Errorf("%s/%s: %s", prefix, in.name, d)
		return
	}
	if in.want.err != nil || in.want.panic != nil || !x.d.progressive {
		return
	}
	after := counts.snapshot()
	var want [xNumCounters]uint64
	if x.d.flex {
		want[xCntReconCore] = 1
	} else {
		want[xCntReconBands] = 1
		if !exhausted {
			want[xCntHelpers] = uint64(max(min(xBandsItems(&x.d)-1, budget), 0))
		}
	}
	for _, k := range []xCounter{xCntReconCore, xCntReconBands, xCntHelpers} {
		if got := after[k] - before[k]; got != want[k] {
			t.Errorf("%s/%s: %s %d, want %d (all counts %v)", prefix, in.name, xCounterNames[k], got, want[k], counts)
		}
	}
}

// xProcs returns the GOMAXPROCS values of the matrix: 1, 2, 4 and NumCPU.
func xProcs() []int {
	return slices.Compact(slices.Sorted(slices.Values([]int{1, 2, 4, runtime.NumCPU()})))
}

// xSetProcs sets GOMAXPROCS for the rest of the test.
func xSetProcs(tb testing.TB, n int) {
	old := runtime.GOMAXPROCS(n)
	tb.Cleanup(func() { runtime.GOMAXPROCS(old) })
}

// TestXBandsEqual is C-D1 for D2: the progressive files and generated
// streams decode with the final pass in bands, at thresholds 0, over the
// matrix budget {exhausted, 1, 2, 4, 8} x GOMAXPROCS {1, 2, 4, NumCPU}, to
// Decode's image or error; the counts show the bands and their helpers.
func TestXBandsEqual(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xBandsSetUp(t)
	xZeroThresholds(t)
	step, gen := 1, 300
	if testing.Short() {
		step, gen = 4, 60
	}
	inputs := slices.Concat(xBandsFiles(t, step), xBandsGenerated(t, gen))
	for _, procs := range xProcs() {
		for _, b := range xBudgets {
			name := fmt.Sprintf("procs%d/budget%d", procs, b.limit)
			if b.exhausted {
				name = fmt.Sprintf("procs%d/exhausted", procs)
			}
			t.Run(name, func(t *testing.T) {
				xSetProcs(t, procs)
				workerstest.SetBudget(t, b.limit, b.exhausted)
				x, counts := xBandsDecoder()
				for _, in := range inputs {
					xBandsCheck(t, x, counts, name, in, b.limit, b.exhausted)
				}
				if c := counts.snapshot(); c[xCntReconBands] == 0 || (c[xCntHelpers] == 0) != b.exhausted {
					t.Errorf("counts %v: the bands did not run, or their helpers did not as the budget allows", counts)
				}
				t.Logf("counts %v", counts)
			})
		}
	}
}

// TestXBandsRows varies the size of the bands, from one block row to the
// whole component, and the item order that follows from it.
func TestXBandsRows(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xBandsSetUp(t)
	xZeroThresholds(t)
	workerstest.SetBudget(t, 3, false)
	saved := xBandRows
	t.Cleanup(func() { xBandRows = saved })
	inputs := slices.Concat(xBandsFiles(t, 8), xBandsGenerated(t, 60))
	for _, rows := range []int{1, 2, 3, 7, 8, 64, 1 << 20} {
		xBandRows = rows
		x, counts := xBandsDecoder()
		for _, in := range inputs {
			xBandsCheck(t, x, counts, fmt.Sprintf("rows%d", rows), in, 3, false)
		}
	}
}

// TestXBandsMutations decodes truncations and mutations of progressive
// files, and generated streams with deliberate invalidity, with the bands
// and one XDecoder, so that each decode starts from what the previous one
// (often failed) left: every result must be Decode's.
func TestXBandsMutations(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xBandsSetUp(t)
	xZeroThresholds(t)
	workerstest.SetBudget(t, 4, false)
	x, counts := xBandsDecoder()
	points, mutations, gen := 48, 24, 400
	if testing.Short() {
		points, mutations, gen = 12, 6, 100
	}
	rng := rand.New(rand.NewSource(3))
	for _, f := range []string{
		"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
		"../../testdata/video-001.q50.410.progressive.jpeg",
		"../../testdata/video-001.separate.dc.progression.progressive.jpeg",
		"../../testdata/video-005.gray.q50.2x2.progressive.jpeg",
		"../../testdata/corpus/video001cmyk_scans21.jpeg",
		"../../testdata/corpus/photo257x131_411_prog.jpeg",
		"../../testdata/corpus/photo33x31_412111_prog.jpeg",
		"../../testdata/corpus/video150x103_444_progrst.jpeg",
	} {
		data := readFile(t, f)
		name := filepath.Base(f)
		check := func(name string, data []byte) {
			want := decodeOurs(bytes.NewReader(data))
			if d := diffDecode(xDecode(x, data), want); d != "" {
				t.Errorf("%s: %s", name, d)
			}
		}
		for i := 0; i <= points; i++ {
			n := i * len(data) / points
			check(fmt.Sprintf("%s[:%d]", name, n), data[:n])
		}
		for i := range mutations {
			check(fmt.Sprintf("%s/mut%d", name, i), mutate(rng, data))
		}
		check(name, data)
	}
	for i := range gen {
		data := pgRandomJPEG(rng, []int{16, 40, 100}[rng.Intn(3)], false, i%5 == 4)
		if d := diffDecode(xDecode(x, data), decodeOurs(bytes.NewReader(data))); d != "" {
			t.Errorf("gen%d: %s", i, d)
		}
	}
	if counts.snapshot()[xCntReconBands] == 0 {
		t.Errorf("counts %v: the bands never ran", counts)
	}
}

// TestXBandsThreshold checks the gates of the bands: without UseThreads
// (XDecoder.SetUseThreads, as jpegdec sets it), for flex frames, and below xBandsMinRecon the core pass runs; at it, the
// bands; and the default keeps a 960x1280 file serial (0.4-1.0 ms of
// reconstruction, docs/extended-api.md §9).
func TestXBandsThreshold(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xBandsSetUp(t)
	data := readFile(t, "../../testdata/bench/photo-960x1280-q85-420-prog.jpg")
	want := decodeOurs(bytes.NewReader(data))
	run := func(name string, x *XDecoder, counts *xCounts, wantBands bool) {
		t.Helper()
		before := counts.snapshot()
		if d := diffDecode(xDecode(x, data), want); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		after := counts.snapshot()
		bands, core := after[xCntReconBands]-before[xCntReconBands], after[xCntReconCore]-before[xCntReconCore]
		if wantBands && (bands != 1 || core != 0) || !wantBands && (bands != 0 || core != 1) {
			t.Errorf("%s: %d passes in bands, %d in the core; want bands %v", name, bands, core, wantBands)
		}
	}

	x, counts := xBandsDecoder()
	run("default", x, counts, false)
	blocks := 0
	for c := range x.d.nComp {
		rows, cols := xReconGrid(&x.d, c)
		blocks += rows * cols
	}
	if blocks != 28800 {
		t.Fatalf("%d blocks, want 960x1280 at 4:2:0's 28800", blocks)
	}
	cost := time.Duration(blocks) * xReconBlockCost
	if cost >= xBandsMinRecon {
		t.Errorf("the default xBandsMinRecon %v takes a 960x1280 file (%v estimated)", xBandsMinRecon, cost)
	}

	saved := xBandsMinRecon
	t.Cleanup(func() { xBandsMinRecon = saved })
	xBandsMinRecon = cost + 1
	run("below", x, counts, false)
	xBandsMinRecon = cost
	run("at", x, counts, true)

	x.SetUseThreads(false)
	run("no UseThreads", x, counts, false)

	xBandsMinRecon = 0
	flex := readFile(t, "../../testdata/corpus/photo33x31_221122_prog.jpeg")
	x.SetUseThreads(true)
	before := counts.snapshot()
	if d := diffDecode(xDecode(x, flex), decodeOurs(bytes.NewReader(flex))); d != "" {
		t.Fatal(d)
	}
	if !x.d.flex {
		t.Fatal("the 2x2,1x1,2x2 file is not flex")
	}
	if after := counts.snapshot(); after[xCntReconCore] != before[xCntReconCore]+1 || after[xCntReconBands] != before[xCntReconBands] {
		t.Errorf("flex: counts %v, want the core pass", counts)
	}
}

// TestXBandsCancel is C-D5 for the bands (docs/extended-api.md §9): with
// UseThreads at thresholds 0, every item of the final pass polls the
// call's context once, on top of the polls of a serial decode; a context
// done at any poll, those of the items included, gives its error itself
// and no image, with helpers and without; a live one gives Decode's
// result. No helper outlives a call.
func TestXBandsCancel(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xBandsSetUp(t)
	xZeroThresholds(t)
	files := []string{
		"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
		"../../testdata/video-005.gray.q50.2x2.progressive.jpeg",
		"../../testdata/corpus/photo17x15_rgbprog.jpeg",
		"../../testdata/corpus/video001cmyk_scans21.jpeg",
	}
	for _, b := range []struct {
		limit     int
		exhausted bool
	}{{2, true}, {3, false}} {
		name := fmt.Sprintf("budget%d", b.limit)
		if b.exhausted {
			name = "exhausted"
		}
		t.Run(name, func(t *testing.T) {
			workerstest.SetBudget(t, b.limit, b.exhausted)
			x, counts := xBandsDecoder()
			for _, f := range files {
				data := readFile(t, f)
				want := decodeOurs(bytes.NewReader(data))
				name := filepath.Base(f)
				x.ResetBytes(data)
				live := ctxiotest.NewCountdown(math.MaxInt64)
				x.SetUseThreads(false)
				xCallCtx(live, x, xModeNew, nil)
				serial := live.Checks()
				x.SetUseThreads(true)
				live = ctxiotest.NewCountdown(math.MaxInt64)
				before := counts.snapshot()
				if d := diffDecode(xCallCtx(live, x, xModeNew, nil), want); d != "" {
					t.Fatalf("%s: live ctx: %s", name, d)
				}
				polls := live.Checks()
				if bands := counts.snapshot()[xCntReconBands] - before[xCntReconBands]; bands != 1 {
					t.Fatalf("%s: %d passes in bands, want 1", name, bands)
				}
				items := int64(xBandsItems(&x.d))
				if polls != serial+items {
					t.Errorf("%s: %d polls in bands, want the serial decode's %d and one per item, %d", name, polls, serial, items)
				}
				// -short: every 24th poll of the reads, and every poll of
				// the items, the last ones.
				step := int64(1)
				if testing.Short() {
					step = max(1, polls/24)
				}
				for k := range polls {
					if k%step != 0 && k < polls-items {
						continue
					}
					got := xCallCtx(ctxiotest.NewCountdown(k), x, xModeNew, nil)
					if got.err != context.Canceled || got.img != nil || got.panic != nil {
						t.Errorf("%s: done at poll %d of %d: %v", name, k+1, polls, got)
					}
				}
			}
		})
	}
}

// TestXBandsConcurrent runs XDecoders with the bands on several goroutines
// at once, sharing the budget: each result must be Decode's (and -race
// must find nothing).
func TestXBandsConcurrent(t *testing.T) {
	workerstest.CheckNoLeak(t)
	xBandsSetUp(t)
	xZeroThresholds(t)
	workerstest.SetBudget(t, 3, false)
	inputs := xBandsFiles(t, 16)
	var wg sync.WaitGroup
	errs := make(chan string, 4*len(inputs))
	for g := range 4 {
		wg.Go(func() {
			x, _ := xBandsDecoder()
			for k := range inputs {
				in := inputs[(k+g*len(inputs)/4)%len(inputs)]
				if d := diffDecode(xDecode(x, in.data), in.want); d != "" {
					errs <- fmt.Sprintf("goroutine %d: %s: %s", g, in.name, d)
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

// TestXBandsForkSentinel is the G6 sentinel of xReconRows, a copy of the
// loop of reconstructProgressiveImage (see xForkOriginals): a change to
// the original fails it until the copy has been checked and the sum
// recorded here.
func TestXBandsForkSentinel(t *testing.T) {
	const sum = "a64f8291112ce726543bc8c97f03c61aedb4a83b4d7c40884a02a20468d7b43d"
	if got := xFuncSum(t, "scan.go", "reconstructProgressiveImage"); got != sum {
		t.Errorf("reconstructProgressiveImage (scan.go) has changed: sha256 %s, recorded %s.\n"+
			"xReconRows (x_bands.go) copies its loop: port the change to it, or check that it does not apply, "+
			"then record the new sum in x_bands_test.go.", got, sum)
	}
}

// FuzzXBands generates a progressive stream from the fuzzer's bytes (as
// FuzzDecProgGen) and decodes it with the bands at thresholds 0, with
// helpers and with an XDecoder that keeps its state between inputs, and
// compares it with Decode.
func FuzzXBands(f *testing.F) {
	for i := range 32 {
		b := make([]byte, 8+i%24)
		rand.New(rand.NewSource(int64(i))).Read(b)
		f.Add(b)
	}
	xBandsSetUp(f)
	xZeroThresholds(f)
	workerstest.SetBudget(f, 3, false)
	x, _ := xBandsDecoder()
	f.Fuzz(func(t *testing.T, seed []byte) {
		rng := rand.New(&pgByteSource{b: seed})
		data := pgRandomJPEG(rng, []int{16, 40, 100, 160}[rng.Intn(4)], len(seed)%3 == 0, len(seed)%5 == 4)
		saved := xBandRows
		xBandRows = 1 + len(seed)%9
		defer func() { xBandRows = saved }()
		if d := diffDecode(xDecode(x, data), decodeOurs(bytes.NewReader(data))); d != "" {
			t.Errorf("%s\n% x", d, data)
		}
	})
}
