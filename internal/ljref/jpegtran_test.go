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
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/encoracle"
)

// The tests in this file run libjpeg-turbo 3.2.x's jpegtran, named by
// $JPEGTURBO_JPEGTRAN; they are skipped without it (CI has none) and with
// another release. They are
// the independent check of the port: jpegtran -optimize builds its tables
// with the real jpeg_gen_optimal_table from the counts of the scan it
// writes, so decoding the scan with its own tables, counting its symbols
// and running the port on the counts must give back the file's tables.

// jpegtran returns the jpegtran to test against or skips the test: without
// one, or with another release than 3.2.x. A jpegtran that is missing or
// fails is an error.
func jpegtran(t *testing.T) string {
	t.Helper()
	path := os.Getenv(encoracle.JpegtranEnv)
	if path == "" {
		t.Skipf("$%s is not set", encoracle.JpegtranEnv)
	}
	_, err := encoracle.JpegtranVersion(path)
	if errors.Is(err, encoracle.ErrJpegtranVersion) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// optimize runs jpegtran -optimize on a sequential file, checks that the
// result has the same coefficients and libjpeg's optimal tables, and
// returns it decoded.
func optimize(t *testing.T, path, name string, seq []byte) *File {
	t.Helper()
	out, err := encoracle.Jpegtran(path, seq, "-copy", "none", "-optimize")
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	fs, err := Decode(seq)
	if err != nil {
		t.Fatalf("%s: input: %v", name, err)
	}
	fo, err := Decode(out)
	if err != nil {
		t.Fatalf("%s: jpegtran's file: %v", name, err)
	}
	if fo.SOF == 0xC2 || len(fo.Scans) != 1 {
		t.Fatalf("%s: jpegtran's file: SOF %#02x with %d scans", name, fo.SOF, len(fo.Scans))
	}
	if err := SameCoefficients(fs, fo); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := CheckOptimal(fo); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return fo
}

// TestJpegtranOptimize holds the port against jpegtran -optimize on
// jpeg.Encode's files: gray, 4:2:0 and 4:4:4, sizes multiple of 16 (whole
// MCUs, so the coefficients jpegtran codes are exactly the input's), every
// pattern and the qualities from 1 to 100.
func TestJpegtranOptimize(t *testing.T) {
	path := jpegtran(t)
	sizes := [][2]int{{16, 16}, {48, 32}, {128, 96}, {320, 240}}
	if !testing.Short() {
		sizes = append(sizes, [2]int{960, 1280})
	}
	tables, deepest := 0, 0
	for _, src := range []string{encoracle.Gray, encoracle.RGBA, encoracle.YCbCr444} {
		for _, pat := range []string{encoracle.Flat, encoracle.Gradient, encoracle.Noise, encoracle.Edges, encoracle.Photo} {
			for _, sz := range sizes {
				for _, q := range []int{1, 50, 90, 100} {
					c := encoracle.Case{Source: src, Pattern: pat, W: sz[0], H: sz[1], Quality: q, Subsampling: encoracle.SubsamplingAuto}
					f := optimize(t, path, c.ID(), encodeCase(t, c))
					for _, d := range f.Scans[0].Tables {
						_, st, _ := GenOptimalTable(f.Scans[0].Freq(d.Class, d.ID))
						tables++
						deepest = max(deepest, st.MaxCodeSize)
					}
				}
			}
		}
	}
	t.Logf("%d tables equal, longest code before limiting %d bits", tables, deepest)
}

// chainFile writes a gray baseline JPEG whose AC symbols follow chain(n):
// with the pseudo-symbol, its optimal tree is a chain of depth n, the
// deepest tree for its total, so jpegtran -optimize must shorten codes from
// n bits to 16 (Annex K.2), or fail for n > 32. Every block fills all 63 AC
// positions, so there is no EOB to disturb the chain, and the image has bw
// blocks per row. It returns the file and its AC histogram.
func chainFile(n, bw int) ([]byte, [257]int64) {
	// The largest counts go to the 1-position run-0 symbols 0x01..0x0A,
	// the rest to runs 1, 2 and 3 (2 to 4 positions).
	counts := chain(n)
	var syms []int
	for r := 0; len(syms) < n; r++ {
		for z := 1; z <= 10 && len(syms) < n; z++ {
			syms = append(syms, r<<4|z)
		}
	}
	var freq [257]int64
	positions := int64(0)
	for i, s := range syms {
		c := counts[n-1-i]
		freq[s] = c
		positions += c * int64(s>>4+1)
	}
	// Round the blocks up to whole rows; the largest count takes the
	// extra positions, which keeps the chain (it is merged last).
	blocks := (positions + 62) / 63
	blocks = (blocks + int64(bw) - 1) / int64(bw) * int64(bw)
	freq[syms[0]] += 63*blocks - positions

	dc, _ := MakeCDerivedTbl(&stdDCLum, true)
	ac, _ := MakeCDerivedTbl(&stdACLum, false)
	var w bitWriter
	left := freq
	var multi, single []int // symbols with counts left, by width
	for _, s := range syms {
		if s>>4 == 0 {
			single = append(single, s)
		} else {
			multi = append(multi, s)
		}
	}
	emit := func(s int) {
		z := s & 15
		w.put(ac.Code[s], int(ac.Size[s]))
		w.put(1<<(z-1), z) // a positive value of category z
		if left[s]--; left[s] == 0 {
			if s>>4 == 0 {
				single = single[1:]
			} else {
				multi = multi[1:]
			}
		}
	}
	for range blocks {
		w.put(dc.Code[0], int(dc.Size[0])) // DC difference 0
		pos := 0
		for len(multi) > 0 && pos+multi[0]>>4+1 <= 63 {
			pos += multi[0]>>4 + 1
			emit(multi[0])
		}
		for ; pos < 63; pos++ {
			emit(single[0])
		}
	}
	if len(single)+len(multi) != 0 {
		panic("chainFile: symbols left")
	}
	w.flush()

	bh := int(blocks) / bw
	var b []byte
	b = append(b, 0xFF, 0xD8)
	b = append(b, segment(0xDB, append([]byte{0}, ones(64)...)...)...)
	b = append(b, segment(0xC0, 8, byte(bh*8>>8), byte(bh*8), byte(bw*8>>8), byte(bw*8), 1, 1, 0x11, 0)...)
	dht := []byte{0x00}
	dht = append(dht, stdDCLum.Bits[1:]...)
	dht = append(dht, stdDCLum.Symbols()...)
	dht = append(dht, 0x10)
	dht = append(dht, stdACLum.Bits[1:]...)
	dht = append(dht, stdACLum.Symbols()...)
	b = append(b, segment(0xC4, dht...)...)
	b = append(b, segment(0xDA, 1, 1, 0x00, 0, 63, 0)...)
	b = append(b, w.b...)
	return append(b, 0xFF, 0xD9), freq
}

func ones(n int) []byte { return []byte(strings.Repeat("\x01", n)) }

// bitWriter writes entropy-coded data with byte stuffing.
type bitWriter struct {
	b    []byte
	acc  uint64
	nacc int
}

func (w *bitWriter) put(code uint32, size int) {
	w.acc = w.acc<<size | uint64(code)&(1<<size-1)
	w.nacc += size
	for w.nacc >= 8 {
		w.nacc -= 8
		c := byte(w.acc >> w.nacc)
		w.b = append(w.b, c)
		if c == 0xFF {
			w.b = append(w.b, 0)
		}
	}
}

// flush pads the last byte with 1-bits.
func (w *bitWriter) flush() {
	if w.nacc > 0 {
		w.put(1<<(8-w.nacc)-1, 8-w.nacc)
	}
}

// TestJpegtranLengthLimit makes jpegtran -optimize shorten codes from every
// depth between 17 and 32 bits, the whole range of Annex K.2's adjustment,
// and checks the port against each table. It then shows that a 33-deep
// chain, with a total of 1.5e7 symbols (far below the 1e9 sentinel), stops
// jpegtran with JERR_HUFF_CLEN_OVERFLOW, as the port does: an encoder fed
// such counts must not run the C generator on them unchanged.
func TestJpegtranLengthLimit(t *testing.T) {
	path := jpegtran(t)
	last := 32
	if testing.Short() {
		last = 26
	}
	for n := 17; n <= last; n++ {
		seq, freq := chainFile(n, 64)
		f := optimize(t, path, fmt.Sprintf("chain %d", n), seq)
		if got := f.Scans[0].Freq(1, 0); got != freq {
			t.Fatalf("chain %d: the file's AC counts differ from the planned ones", n)
		}
		if _, st, _ := GenOptimalTable(freq); st.MaxCodeSize != n {
			t.Fatalf("chain %d: depth %d", n, st.MaxCodeSize)
		}
	}
	if testing.Short() {
		return
	}
	seq, freq := chainFile(33, 512)
	if _, _, err := GenOptimalTable(freq); err != ErrHuffClenOverflow {
		t.Errorf("port: %v, want ErrHuffClenOverflow", err)
	}
	_, err := encoracle.Jpegtran(path, seq, "-copy", "none", "-optimize")
	if err == nil || !strings.Contains(err.Error(), "Huffman code size table overflow") {
		t.Errorf("jpegtran: %v, want JERR_HUFF_CLEN_OVERFLOW", err)
	}
}
