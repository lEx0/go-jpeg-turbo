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

// Benchmarks of the progressive final pass in bands (D2, x_bands.go),
// against the core pass, for the claims and the calibration of
// xBandsMinRecon. Each input runs at GOMAXPROCS 4 and NumCPU (procs=all),
// which the benchmark sets itself, so that one run has both; the budget
// is GOMAXPROCS-1 helpers. Compare the modes with benchstat:
//
//	go test -run '^$' -bench 'XBands$|XBandsAlloc$|XBandsPass$' -benchtime 20x -count 10 ./internal/jpeg > bands.txt
//	go test -run '^$' -bench 'XBandsSat$' -benchtime 300x -count 10 ./internal/jpeg > sat.txt
//	benchstat -col /mode bands.txt sat.txt
//
// The 12 MP inputs are benchmarks/gen.sh's, in $JPEG_BENCH_DATA or
// benchmarks/data; without them only the 960x1280 ones run. The modes:
//
//	serial  without useThreads: the core pass, as jpeg.Decode runs it
//	bands   useThreads at the default thresholds
//	forced  useThreads with xBandsMinRecon, xMinWork and xMinWorkPerHelper
//	        at 0, for the frames that the defaults keep serial: what the
//	        bands would give them
//
// Each benchmark prints the G7 counts per operation (bands/op, helpers/op).

import (
	"bytes"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"
)

// xBandsBenchFiles are the progressive inputs, relative to the data
// directory of benchmarks/ (see xBandsBenchData).
var xBandsBenchFiles = []struct{ name, path string }{
	{"c12_p420", "photo-4000x3000-q90-420-prog.jpg"},
	{"c12_p444", "photo-4000x3000-q90-444-prog.jpg"},
	{"c12_pgray", "photo-4000x3000-q90-gray-prog.jpg"},
	{"c12_p420spec", "photo-4000x3000-q90-420-prog-spectral.jpg"},
	// Between the two sizes, for the threshold; gen.sh does not make
	// them: jpegtran -copy none -progressive of testdata/bench's
	// photo-1920x2560-q85-420.jpg and photo-1920x2560-q85-gray.jpg.
	{"c1920_p420", "photo-1920x2560-q85-420-prog.jpg"},
	{"c1920_pgray", "photo-1920x2560-q85-gray-prog.jpg"},
	{"c960_p420", "prog/photo-960x1280-q90-420-prog.jpg"},
	{"c960_p444", "prog/photo-960x1280-q90-444-prog.jpg"},
	{"c960_pgray", "prog/photo-960x1280-q90-gray-prog.jpg"},
	{"c960_p420spec", "prog/photo-960x1280-q90-420-prog-spectral.jpg"},
}

// xBandsBenchData returns the file of xBandsBenchFiles at path: in
// $JPEG_BENCH_DATA if it is set and has it, else in benchmarks/data.
func xBandsBenchData(path string) ([]byte, error) {
	if dir := os.Getenv("JPEG_BENCH_DATA"); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, path)); err == nil {
			return b, nil
		}
	}
	return os.ReadFile(filepath.Join("../../benchmarks/data", path))
}

// xBandsModes are the modes of the benchmarks (see the top of the file).
var xBandsModes = []string{"serial", "bands", "forced"}

// xBandsMode sets the thresholds of mode until the end of the benchmark
// and returns its useThreads.
func xBandsMode(b *testing.B, mode string) bool {
	if mode == "forced" {
		for _, p := range []*time.Duration{&xBandsMinRecon, &xMinWork, &xMinWorkPerHelper} {
			v := *p
			*p = 0
			b.Cleanup(func() { *p = v })
		}
	}
	return mode != "serial"
}

// xBandsBench runs the benchmarks of each input and mode: run(b, data,
// useThreads, counts) is the loop. forced runs only for the frames that
// the defaults keep serial.
func xBandsBench(b *testing.B, run func(b *testing.B, data []byte, useThreads bool, counts *xCounts)) {
	xBandsSetUp(b)
	for _, f := range xBandsBenchFiles {
		data, err := xBandsBenchData(f.path)
		if err != nil {
			b.Logf("%s: %v (benchmarks/gen.sh makes the 12 MP inputs)", f.name, err)
			continue
		}
		x := NewXDecoder()
		m, err := x.decode(bytes.NewReader(data))
		if err != nil {
			b.Fatalf("%s: %v", f.name, err)
		}
		blocks := 0
		for c := range x.d.nComp {
			rows, cols := xReconGrid(&x.d, c)
			blocks += rows * cols
		}
		serialByDefault := time.Duration(blocks)*xReconBlockCost < xBandsMinRecon
		for _, procs := range []string{"4", "all"} {
			for _, mode := range xBandsModes {
				if mode == "forced" && !serialByDefault {
					continue
				}
				b.Run("img="+f.name+"/procs="+procs+"/mode="+mode, func(b *testing.B) {
					n := runtime.NumCPU()
					if procs != "all" {
						n, _ = strconv.Atoi(procs)
					}
					xSetProcs(b, n)
					useThreads := xBandsMode(b, mode)
					b.SetBytes(int64(m.Bounds().Dx() * m.Bounds().Dy()))
					b.ReportAllocs()
					counts := new(xCounts)
					run(b, data, useThreads, counts)
					c := counts.snapshot()
					b.ReportMetric(float64(c[xCntReconBands])/float64(b.N), "bands/op")
					b.ReportMetric(float64(c[xCntHelpers])/float64(b.N), "helpers/op")
				})
			}
		}
	}
}

// xBandsReuse returns a function that decodes data, as an XDecoder with
// ext's hooks would, into the memory of an earlier decode, as
// BenchmarkDecodeReuse does: the image, and the coefficients and masks
// cleared as a new allocation is. Each function has memory of its own.
func xBandsReuse(b *testing.B, data []byte, ext *extState) func() image.Image {
	var d0 decoder
	if _, err := d0.decode(bytes.NewReader(data), false); err != nil {
		b.Fatal(err)
	}
	mxx := (d0.width + 8*d0.maxH - 1) / (8 * d0.maxH)
	myy := (d0.height + 8*d0.maxV - 1) / (8 * d0.maxV)
	l := d0.layout(mxx, myy)
	d, r := new(decoder), new(bytes.Reader)
	return func() image.Image {
		*d = decoder{img1: d0.img1, img3: d0.img3, flex: l.flex, blackPix: d0.blackPix, blackStride: l.blackStride, ext: ext}
		for ci, c := range d0.progCoeffs {
			if c != nil {
				clear(c)
				d.progCoeffs[ci] = c
			}
			if nz := d0.decNZ[ci]; nz != nil {
				clear(nz)
				d.decNZ[ci], d.decNZValid[ci] = nz, true
			}
		}
		r.Reset(data)
		m, err := d.decode(r, false)
		if err != nil {
			b.Fatal(err)
		}
		return m
	}
}

// BenchmarkXBands decodes the progressive inputs into the memory of an
// earlier decode (xBandsReuse) through the hooks: entropy decoding and
// the final pass, without the allocation and first touch of the memory
// (92 MB for a 12 MP 4:2:0 frame), which make the times noisier. This is
// what a jpegdec Decoder that keeps its memory does (D1, track 1A).
func BenchmarkXBands(b *testing.B) {
	xBandsBench(b, func(b *testing.B, data []byte, useThreads bool, counts *xCounts) {
		redecode := xBandsReuse(b, data, &extState{useThreads: useThreads, counts: counts})
		if s := diffImages(redecode(), decodeOurs(bytes.NewReader(data)).img); s != "" {
			b.Fatal(s)
		}
		*counts = xCounts{}
		for b.Loop() {
			redecode()
		}
	})
}

// xBandsSatFiles are the inputs of BenchmarkXBandsSat: the sizes around
// the threshold, and one 12 MP file.
var xBandsSatFiles = []string{"c12_p420", "c1920_p420", "c960_p420", "c960_p444", "c960_pgray", "c960_p420spec"}

// BenchmarkXBandsSat decodes as BenchmarkXBands does, on GOMAXPROCS (all
// processors) goroutines at once, each with its own memory: a saturated
// server, where the helpers of one decode take processors from the
// others' decodes. ns/op is the time per decode of the whole process, the
// inverse of its throughput. Run it with a -benchtime of a few hundred
// iterations (300x), so that every goroutine decodes many times.
func BenchmarkXBandsSat(b *testing.B) {
	xBandsSetUp(b)
	procs := runtime.NumCPU()
	for _, f := range xBandsBenchFiles {
		if !slices.Contains(xBandsSatFiles, f.name) {
			continue
		}
		data, err := xBandsBenchData(f.path)
		if err != nil {
			b.Logf("%s: %v (benchmarks/gen.sh makes the 12 MP inputs)", f.name, err)
			continue
		}
		var d0 decoder
		if _, err := d0.decode(bytes.NewReader(data), false); err != nil {
			b.Fatalf("%s: %v", f.name, err)
		}
		blocks := 0
		for c := range d0.nComp {
			rows, cols := xReconGrid(&d0, c)
			blocks += rows * cols
		}
		serialByDefault := time.Duration(blocks)*xReconBlockCost < xBandsMinRecon
		for _, mode := range xBandsModes {
			if mode == "forced" && !serialByDefault {
				continue
			}
			b.Run("img="+f.name+"/procs=all/mode="+mode, func(b *testing.B) {
				xSetProcs(b, procs)
				useThreads := xBandsMode(b, mode)
				counts := new(xCounts)
				// One decoder per goroutine, made before the timer starts.
				pool := make(chan func() image.Image, procs)
				for range procs {
					pool <- xBandsReuse(b, data, &extState{useThreads: useThreads, counts: counts})
				}
				b.SetParallelism(1)
				b.ReportAllocs()
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					redecode := <-pool
					for pb.Next() {
						redecode()
					}
				})
				b.StopTimer()
				c := counts.snapshot()
				b.ReportMetric(float64(c[xCntReconBands])/float64(b.N), "bands/op")
				b.ReportMetric(float64(c[xCntHelpers])/float64(b.N), "helpers/op")
			})
		}
	}
}

// BenchmarkXBandsAlloc decodes the progressive inputs with a new XDecoder
// call each time, which allocates the image and the coefficients as
// Decode does: the setting of the research prototype's figures
// (docs/extended-api.md §8.2, P6).
func BenchmarkXBandsAlloc(b *testing.B) {
	xBandsBench(b, func(b *testing.B, data []byte, useThreads bool, counts *xCounts) {
		x := NewXDecoder()
		x.ext.useThreads = useThreads
		x.ext.counts = counts
		r := new(bytes.Reader)
		for b.Loop() {
			r.Reset(data)
			if _, err := x.decode(r); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkXBandsPass runs the final pass alone, on the coefficients of a
// decode without EOI, and reports its time per block (ns/block), the
// measure of xReconBlockCost. A kernel that leaves the coefficients
// unspecified (the portable Go one) gets them back, outside the timer,
// before every pass.
func BenchmarkXBandsPass(b *testing.B) {
	xBandsBench(b, func(b *testing.B, data []byte, useThreads bool, counts *xCounts) {
		d := new(decoder)
		ext := &extState{useThreads: useThreads, counts: counts}
		d.ext = ext
		// Without EOI the decode ends with an error before the final pass,
		// with every scan's coefficients in place.
		end := bytes.LastIndex(data, []byte{0xff, eoiMarker})
		if end < 0 {
			b.Fatal("no EOI")
		}
		if _, err := d.decode(bytes.NewReader(data[:end]), false); err == nil {
			b.Fatal("the decode without EOI succeeded")
		}
		saved := make([][]block, d.nComp)
		blocks := 0
		for c := range d.nComp {
			saved[c] = append([]block(nil), d.progCoeffs[c]...)
			rows, cols := xReconGrid(d, c)
			blocks += rows * cols
		}
		pass := func() {
			if err := ext.reconstruct(d); err != nil {
				b.Fatal(err)
			}
		}
		pass()
		restore := false
		for c := range d.nComp {
			for k := range saved[c] {
				restore = restore || d.progCoeffs[c][k] != saved[c][k]
			}
		}
		*counts = xCounts{}
		b.ResetTimer()
		for b.Loop() {
			if restore {
				b.StopTimer()
				for c := range d.nComp {
					copy(d.progCoeffs[c], saved[c])
				}
				b.StartTimer()
			}
			pass()
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(blocks), "ns/block")
	})
}
