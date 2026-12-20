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

package suite

// The progressive decode workloads (docs/extended-api.md §14). They are
// apart from the Decode workloads so that run.sh measures them only on
// request (PROG=1) and the README's tables keep their meaning.
//
// Every input is a lossless transcode by libjpeg-turbo's jpegtran of a
// sequential encode of the generated 12 MP photo (data.go): the same DCT
// coefficients in progressive scans, so that the workloads differ in how
// the coefficients are stored and not in the picture. The sequential
// files are
//
//   - 4:2:0: the photo's q90 JPEG (420q90_4000x3000, image/jpeg's encode);
//   - gray: image/jpeg's q90 encode of the photo converted to *image.Gray;
//   - 4:4:4: cjpeg's q90 encode with -sample 1x1, since no Go encoder
//     writes 4:4:4 yet (jpegenc will, track 3A).
//
// The scans follow libjpeg's default progressive script (jpegtran
// -progressive, what libjpeg-based encoders write by default), except in
// two inputs: one with spectral selection only (that script without its
// successive approximation, so no refinement scans; gen.sh's -scans
// script), and one with a restart marker after every MCU row, on 4:4:4
// (jpegtran -restart 1). image/jpeg rejects a restart interval in the
// single-component scans of a component sampled above 1x1, such as the
// luma AC scans of a progressive 4:2:0 file, so a 4:2:0 file with restart
// markers would not decode.
//
// The 960x1280 inputs are crops at (480, 640), the middle of the photo that
// data.go tiles, made in the same jpegtran call; they are committed in
// benchmarks/data/prog (850 KB). The 12 MP inputs (7.6 MB, and 4.1 MB of
// the 4:4:4 and gray sequential files) are made at run time by gen.sh into
// DataDir, next to the photo, and their workloads are skipped until they
// are there. Once jpegenc writes progressive files (track PE1), it replaces
// cjpeg and jpegtran there. By contract its files equal jpegtran's of its
// sequential encode from SOF2 to EOI (C-E2), and that encode is
// image/jpeg's (C-E0): the 4:2:0 and gray inputs keep their scans and
// only their headers change, while the 4:4:4 ones get jpegenc's
// coefficients.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// ProgFile is a progressive decode workload.
type ProgFile struct {
	Name string // sub-benchmark name
	File string // file name in ProgDir, or for a Generated input in DataDir
	// Generated reports a 12 MP input that gen.sh makes at run time.
	Generated bool
}

// ProgressiveFiles are the pictures of the progressive decode benchmarks.
// The names follow DecodeFiles': sampling, quality, prog (the default
// script), progspec (spectral selection only) or progrst (a restart
// interval), size.
var ProgressiveFiles = []ProgFile{
	{"420q90prog_960x1280", "photo-960x1280-q90-420-prog.jpg", false},
	{"444q90prog_960x1280", "photo-960x1280-q90-444-prog.jpg", false},
	{"grayq90prog_960x1280", "photo-960x1280-q90-gray-prog.jpg", false},
	{"420q90progspec_960x1280", "photo-960x1280-q90-420-prog-spectral.jpg", false},
	{"444q90progrst_960x1280", "photo-960x1280-q90-444-prog-rst.jpg", false},
	{"420q90prog_4000x3000", "photo-4000x3000-q90-420-prog.jpg", true},
	{"444q90prog_4000x3000", "photo-4000x3000-q90-444-prog.jpg", true},
	{"grayq90prog_4000x3000", "photo-4000x3000-q90-gray-prog.jpg", true},
	{"420q90progspec_4000x3000", "photo-4000x3000-q90-420-prog-spectral.jpg", true},
}

// ProgRSSFile is the input of the progressive peak-memory measurement
// (RSSMain's mode decprog12): the 12 MP 4:2:0 file, whose DCT
// coefficients alone take 72 MB (256 bytes per block) while it decodes.
var ProgRSSFile = ProgressiveFiles[5]

// ProgDir returns the directory of the committed progressive inputs,
// benchmarks/data/prog. It does not move with $JPEG_BENCH_DATA, which
// moves only what is generated.
func ProgDir() string {
	return filepath.Join(sourceDir(), "..", "data", "prog")
}

// Path returns the path of the file.
func (f ProgFile) Path() string {
	if f.Generated {
		return filepath.Join(DataDir(), f.File)
	}
	return filepath.Join(ProgDir(), f.File)
}

// errNotGenerated marks a generated input that gen.sh has not made.
var errNotGenerated = errors.New("run benchmarks/gen.sh first (it needs libjpeg-turbo's jpegtran and cjpeg), or run.sh with PROG=1")

// Read returns the contents of the file. For a generated input that is not
// there, the error wraps errNotGenerated.
func (f ProgFile) Read() ([]byte, error) {
	b, err := os.ReadFile(f.Path())
	if f.Generated && errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("suite: %s: %w", f.Path(), errNotGenerated)
	}
	return b, err
}

// DecodeProgressive benchmarks one Decode of an in-memory progressive file
// per operation: DecodeProgressive/img=<name>. It skips the 12 MP inputs
// until gen.sh has made them.
//
// Registration point of the extended API's decoder (track 1A): jpegdec's
// adapter runs these workloads through the same Codec interface, one build
// per configuration (serial, reuse, bands, pipeline; docs/extended-api.md
// §14), registered in run.sh like the turbo builds; see the comment there.
func DecodeProgressive(b *testing.B, c Codec) {
	for _, f := range ProgressiveFiles {
		b.Run("img="+f.Name, func(b *testing.B) {
			data, err := f.Read()
			if errors.Is(err, errNotGenerated) {
				b.Skip(err)
			}
			if err != nil {
				b.Fatal(err)
			}
			decodeLoop(b, c, data, mustPixels(b, f.Name, data))
		})
	}
}
