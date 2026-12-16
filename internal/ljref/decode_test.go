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

package ljref

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/encoracle"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
)

// encodeCase is the sequential file of a case, the input jpegtran got.
func encodeCase(t *testing.T, c encoracle.Case) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, c.Image(), &jpeg.Options{Quality: c.Quality}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// debugFiles reads the whole jpegtran outputs committed in testdata/jpegenc.
func debugFiles(t *testing.T) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for _, id := range encoracle.DebugIDs {
		b, err := os.ReadFile(filepath.Join("../../testdata/jpegenc", id+".jpg"))
		if err != nil {
			t.Fatal(err)
		}
		files[id] = b
	}
	return files
}

// TestDecodeGolden decodes the committed jpegtran files: each is
// progressive with libjpeg's script, each scan's tables are the port's
// tables for the scan's counts (C-E6 on real jpegtran output, in CI), and
// the coefficients are those of jpeg.Encode's file for the case. The
// sequential file decodes too, and its standard tables are not optimal.
func TestDecodeGolden(t *testing.T) {
	for id, prog := range debugFiles(t) {
		c, ok := encoracle.Lookup(id)
		if !ok {
			t.Fatalf("%s: no such case", id)
		}
		fp, err := Decode(prog)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		// libjpeg's jpeg_simple_progression: 6 scans for one
		// component, 10 for YCbCr.
		if wantScans := map[int]int{1: 6, 3: 10}[len(fp.Comps)]; fp.SOF != 0xC2 || len(fp.Scans) != wantScans {
			t.Errorf("%s: SOF %#02x with %d scans", id, fp.SOF, len(fp.Scans))
		}
		if err := CheckOptimal(fp); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		fs, err := Decode(encodeCase(t, c))
		if err != nil {
			t.Fatalf("%s: sequential: %v", id, err)
		}
		if fs.SOF != 0xC0 || len(fs.Scans) != 1 || fs.Width != c.W || fs.Height != c.H {
			t.Errorf("%s: sequential: SOF %#02x, %d scans, %dx%d", id, fs.SOF, len(fs.Scans), fs.Width, fs.Height)
		}
		if err := SameCoefficients(fs, fp); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		if err := CheckOptimal(fs); err == nil {
			t.Errorf("%s: the standard tables pass CheckOptimal", id)
		}
	}
}

// TestDecodeTruncated: every proper prefix of a file is an error, and no
// single-byte change makes Decode panic.
func TestDecodeTruncated(t *testing.T) {
	files := debugFiles(t)
	for _, id := range []string{"rgba-noise-1x1-q50-auto", "ycc420-photo-17x15-q1-auto"} {
		b := files[id]
		for n := range len(b) {
			if _, err := Decode(b[:n]); err == nil {
				t.Errorf("%s: prefix of %d bytes decodes", id, n)
			}
		}
		m := slices.Clone(b)
		for i := range m {
			for _, x := range []byte{0x01, 0x80, 0xFF} {
				m[i] ^= x
				if f, err := Decode(m); err == nil {
					_ = CheckOptimal(f)
				}
				m[i] ^= x
			}
		}
	}
}

// segment builds a marker segment.
func segment(m byte, p ...byte) []byte {
	return append([]byte{0xFF, m, byte((len(p) + 2) >> 8), byte(len(p) + 2)}, p...)
}

// TestDecodeErrors checks the streams Decode refuses.
func TestDecodeErrors(t *testing.T) {
	seq := encodeCase(t, encoracle.Case{Source: encoracle.Gray, Pattern: encoracle.Photo, W: 16, H: 8, Quality: 75, Subsampling: encoracle.SubsamplingAuto})
	sof := bytes.Index(seq, []byte{0xFF, 0xC0})
	sos := bytes.Index(seq, []byte{0xFF, 0xDA})
	dht := bytes.Index(seq, []byte{0xFF, 0xC4})
	if sof < 0 || sos < 0 || dht < 0 {
		t.Fatal("no SOF, DHT or SOS")
	}
	if _, err := Decode(seq); err != nil {
		t.Fatal(err)
	}
	edit := func(f func(b []byte) []byte) []byte { return f(slices.Clone(seq)) }
	set := func(i int, v byte) []byte { return edit(func(b []byte) []byte { b[i] = v; return b }) }
	insert := func(i int, p []byte) []byte {
		return edit(func(b []byte) []byte { return slices.Insert(b, i, p...) })
	}
	for name, b := range map[string][]byte{
		"no SOI":           seq[2:],
		"no EOI":           seq[:len(seq)-2],
		"bytes after EOI":  append(slices.Clone(seq), 0),
		"EOI first":        []byte{0xFF, 0xD8, 0xFF, 0xD9},
		"garbage":          insert(2, []byte{0x12}),
		"SOF3":             set(sof+1, 0xC3),
		"12-bit":           set(sof+4, 12),
		"zero width":       edit(func(b []byte) []byte { b[sof+7], b[sof+8] = 0, 0; return b }),
		"sampling 0":       set(sof+11, 0x01),
		"two SOFs":         insert(sof, seq[sof:sof+13]),
		"DRI":              insert(2, segment(0xDD, 0, 1)),
		"short DRI":        insert(2, segment(0xDD, 0)),
		"SOS before SOF":   insert(2, seq[sos:sos+10]),
		"bad DHT class":    set(dht+4, 0x20),
		"short DHT":        edit(func(b []byte) []byte { b[dht+3] = 10; return b }),
		"bad segment size": set(sof+3, 1),
		"unknown comp":     set(sos+5, 9),
		"bad table sel":    set(sos+6, 0x40),
		"Se 62":            set(sos+8, 62),
		"Al 1":             set(sos+9, 1),
		"bad code":         append(seq[:sos+10:sos+10], 0xFF, 0x00, 0xFF, 0x00, 0xFF, 0xD9),
		"bad padding":      set(len(seq)-3, seq[len(seq)-3]&^1),
		"extra data":       insert(len(seq)-2, []byte{0x00}),
	} {
		if _, err := Decode(b); err == nil {
			t.Errorf("%s: Decode succeeded", name)
		}
	}
}

// TestCheckOptimalErrors breaks the table bookkeeping of a decoded
// progressive file in each way CheckOptimal must notice.
func TestCheckOptimalErrors(t *testing.T) {
	prog := debugFiles(t)["rgba-photo-17x15-q50-auto"]
	fresh := func() *File {
		f, err := Decode(prog)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := fresh()
	if err := CheckOptimal(f); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(f *File){
		"defined twice":   func(f *File) { f.Scans[0].Tables = append(f.Scans[0].Tables, f.Scans[0].Tables[0]) },
		"not defined":     func(f *File) { f.Scans[1].Tables = nil },
		"not used":        func(f *File) { f.Scans[0].Tables = append(f.Scans[0].Tables, TableDef{Class: 1, ID: 3}) },
		"not optimal":     func(f *File) { f.Scans[1].Tables[0].Table.Huffval[0]++ },
		"incomplete":      func(f *File) { f.Scans[1].Counts[f.Scans[1].Tables[0].Class][f.Scans[1].Tables[0].ID][0] = 2e9 },
		"moved table def": func(f *File) { f.Scans[2].Tables, f.Scans[1].Tables = f.Scans[1].Tables, f.Scans[2].Tables },
	} {
		f := fresh()
		mutate(f)
		if err := CheckOptimal(f); err == nil {
			t.Errorf("%s: CheckOptimal succeeded", name)
		}
	}
	a, b := fresh(), fresh()
	b.Comps[1].Block(1, 0)[5]++
	if err := SameCoefficients(a, b); err == nil || !strings.Contains(err.Error(), "block (1, 0)") {
		t.Errorf("changed coefficient: %v", err)
	}
	b = fresh()
	b.Comps[2].Tq = 3
	if err := SameCoefficients(a, b); err == nil {
		t.Error("changed component: no error")
	}
	b.Width++
	if err := SameCoefficients(a, b); err == nil {
		t.Error("changed frame: no error")
	}
}
