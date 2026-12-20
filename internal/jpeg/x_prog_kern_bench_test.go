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

import (
	"bytes"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// xProgBenchFiles are the inputs of BenchmarkXProgDecode: the progressive
// files of the benchmarks module (960x1280: libjpeg's default script on
// 4:2:0, 4:4:4 and gray, spectral selection only, and 4:4:4 with a restart
// interval) and of testdata.
var xProgBenchFiles = []string{
	"../../benchmarks/data/prog/photo-960x1280-q90-420-prog.jpg",
	"../../benchmarks/data/prog/photo-960x1280-q90-444-prog.jpg",
	"../../benchmarks/data/prog/photo-960x1280-q90-gray-prog.jpg",
	"../../benchmarks/data/prog/photo-960x1280-q90-420-prog-spectral.jpg",
	"../../benchmarks/data/prog/photo-960x1280-q90-444-prog-rst.jpg",
	"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
	"../../testdata/video-001.progressive.jpeg",
	"../../testdata/video-001.q50.444.progressive.jpeg",
	"../../testdata/video-005.gray.q50.progressive.jpeg",
}

// BenchmarkXProgDecode decodes progressive files with Decode (impl=jpeg),
// with an XDecoder whose scans run decScanProg (impl=core, the noProgKern
// knob) and with one whose scans run the serial kernels of
// x_prog_kern.go (impl=kern). The two XDecoders differ only in the scan
// loop, in one binary, so kern against core measures the kernels without
// the effects of code placement that a comparison of two builds has, and
// kern against jpeg is the kill criterion of docs/extended-api.md §8.3.
// Nothing else of the XDecoder differs from Decode yet, apart from the
// decoder that it keeps. XPROG_BENCH_FILES, a list of paths separated as
// in PATH, replaces the inputs, e.g. with the 12 MP ones that
// benchmarks/gen.sh makes. Before it times a file, it checks that each
// XDecoder decodes it as Decode does; the G7 counts of that decode are
// reported as metrics per decode (progKern/op, progCore/op, ...).
func BenchmarkXProgDecode(b *testing.B) {
	files := xProgBenchFiles
	if s := os.Getenv("XPROG_BENCH_FILES"); s != "" {
		files = filepath.SplitList(s)
	}
	saved := xKnobs.noProgKern
	defer func() { xKnobs.noProgKern = saved }()
	for _, f := range files {
		data := readFile(b, f)
		name := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
		cfg, err := DecodeConfig(bytes.NewReader(data))
		if err != nil {
			b.Fatal(err)
		}
		want := decodeOurs(bytes.NewReader(data))
		x := NewXDecoder()
		for _, impl := range []struct {
			name   string
			noKern bool
			decode func(io.Reader) (image.Image, error)
		}{
			{"jpeg", false, Decode},
			{"core", true, x.decode},
			{"kern", false, x.decode},
		} {
			xKnobs.noProgKern = impl.noKern
			var g7 [xNumCounters]uint64
			if impl.name != "jpeg" {
				var counts xCounts
				x.ext.counts = &counts
				if d := diffDecode(xDecode(x, data), want); d != "" {
					b.Fatalf("%s: %s: %s", name, impl.name, d)
				}
				x.ext.counts = nil
				g7 = counts.snapshot()
			}
			b.Run("img="+name+"/impl="+impl.name, func(b *testing.B) {
				b.SetBytes(int64(cfg.Width * cfg.Height))
				b.ReportAllocs()
				r := bytes.NewReader(data)
				for b.Loop() {
					r.Reset(data)
					if _, err := impl.decode(r); err != nil {
						b.Fatal(err)
					}
				}
				for k, n := range g7 {
					if n != 0 {
						b.ReportMetric(float64(n), xCounterNames[k]+"/op")
					}
				}
			})
		}
	}
}
