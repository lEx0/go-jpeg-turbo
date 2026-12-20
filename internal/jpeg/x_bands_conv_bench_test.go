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

// Benchmarks of the packed conversion of DecodeInto and DecodeIntoRGBA
// (xPackRows, packBands in x_bands.go), for the estimate behind
// xPackPixelCost and for the calibration of xConvMinRows (track 1E):
//
//	go test -run '^$' -bench 'XPackRows$' -count 10 ./internal/jpeg > pack.txt
//	go test -run '^$' -bench 'XPackBands$' -count 10 ./internal/jpeg > bands.txt
//	benchstat pack.txt; benchstat -col /mode bands.txt
//
// XPACK_BENCH_FILES, a list of paths separated as in PATH, replaces the
// inputs: for example 960x1280 frames of every sampling that cjpeg makes
// from djpeg's output of testdata/bench/photo-960x1280-q75-420.jpg (-sample
// 4x1,1x1,1x1 for 4:1:1, -rgb for an RGB frame).

import (
	"bytes"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
)

// xPackBenchFiles are frames of every kind that xPackPixelCost tells
// apart: gray, 4:2:0, 4:2:2 and 4:4:4 (the 960x1280 and 1920x2560 bench
// files), 4:1:1 and 4:1:0 (the generic path), RGB, and CMYK, whose YCCK
// variant xPackBenchInputs adds. The small ones are what testdata has.
var xPackBenchFiles = []string{
	"../../testdata/bench/photo-1920x2560-q85-gray.jpg",
	"../../testdata/bench/photo-960x1280-q75-420.jpg",
	"../../testdata/bench/photo-960x1280-q92-422-rst.jpg",
	"../../benchmarks/data/prog/photo-960x1280-q90-444-prog.jpg",
	"../../testdata/video-001.q50.411.jpeg",
	"../../testdata/video-001.q50.410.jpeg",
	"../../testdata/corpus/photo257x131_rgb.jpeg",
	"../../testdata/video-001.cmyk.jpeg",
}

// xPackBenchInputs returns the inputs of the benchmarks: xPackBenchFiles
// or XPACK_BENCH_FILES, and the YCCK variant of each CMYK file (its Adobe
// transform set to 2).
func xPackBenchInputs(b *testing.B) []xInput {
	files := xPackBenchFiles
	if env := os.Getenv("XPACK_BENCH_FILES"); env != "" {
		files = filepath.SplitList(env)
	}
	var ins []xInput
	for _, f := range files {
		data := readFile(b, f)
		name := filepath.Base(f)
		ins = append(ins, xInput{name, data})
		if i := bytes.Index(data, []byte("Adobe")); i > 0 && len(data) > i+11 && bytes.Contains([]byte(name), []byte("cmyk")) {
			ycck := slices.Clone(data)
			ycck[i+11] = 2
			ins = append(ins, xInput{name + "/ycck", ycck})
		}
	}
	return ins
}

// xPackBenchFrame decodes data with the core decoder, which keeps the
// frame's planes (img1 or img3, and blackPix) after the decode, and returns
// it with the bounds of its packed output.
func xPackBenchFrame(b *testing.B, data []byte) (*decoder, image.Rectangle) {
	d := new(decoder)
	if _, err := d.decode(bytes.NewReader(data), false); err != nil {
		b.Fatal(err)
	}
	if d.img1 != nil {
		return d, d.img1.Rect
	}
	return d, d.img3.Rect
}

// BenchmarkXPackRows times xPackRows over a whole frame on the caller, the
// serial conversion, and reports it per pixel (ns/px) beside the estimate
// that packBands uses for the frame (est-ns/px).
func BenchmarkXPackRows(b *testing.B) {
	for _, in := range xPackBenchInputs(b) {
		b.Run(in.name, func(b *testing.B) {
			d, r := xPackBenchFrame(b, in.data)
			pix := make([]byte, 4*r.Dx()*r.Dy())
			for b.Loop() {
				xPackRows(d, pix, 0, r.Dy())
			}
			px := float64(r.Dx() * r.Dy())
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/px, "ns/px")
			b.ReportMetric(float64(xPackPixelCost(d))/1000, "est-ns/px")
		})
	}
}

// BenchmarkXPackBands times packBands over a whole frame at GOMAXPROCS 4
// and NumCPU (procs=all), with the budget GOMAXPROCS-1, in the modes
//
//	serial  without useThreads: one call on the caller
//	bands   useThreads at the default thresholds
//	forced  useThreads with xMinWork and xMinWorkPerHelper at 0 (the bands
//	        keep xConvMinRows): what the bands give frames that the
//	        defaults keep serial
//
// and prints the G7 counts per operation (bands/op, helpers/op).
func BenchmarkXPackBands(b *testing.B) {
	procs := []int{4, runtime.NumCPU()}
	for _, in := range xPackBenchInputs(b) {
		for _, p := range procs {
			pname := strconv.Itoa(p)
			if p == runtime.NumCPU() {
				pname = "all"
			}
			for _, mode := range []string{"serial", "bands", "forced"} {
				b.Run(in.name+"/procs="+pname+"/mode="+mode, func(b *testing.B) {
					old := runtime.GOMAXPROCS(p)
					b.Cleanup(func() { runtime.GOMAXPROCS(old) })
					if mode == "forced" {
						savedWork, savedPer := xMinWork, xMinWorkPerHelper
						xMinWork, xMinWorkPerHelper = 0, 0
						b.Cleanup(func() { xMinWork, xMinWorkPerHelper = savedWork, savedPer })
					}
					d, r := xPackBenchFrame(b, in.data)
					pix := make([]byte, 4*r.Dx()*r.Dy())
					counts := new(xCounts)
					x := &extState{useThreads: mode != "serial", counts: counts}
					for b.Loop() {
						if err := x.packBands(d, pix, r); err != nil {
							b.Fatal(err)
						}
					}
					c := counts.snapshot()
					b.ReportMetric(float64(c[xCntConvBands])/float64(b.N), "bands/op")
					b.ReportMetric(float64(c[xCntHelpers])/float64(b.N), "helpers/op")
				})
			}
		}
	}
}
