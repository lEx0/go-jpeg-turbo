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
	"container/heap"
	"errors"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
)

// The symbol alphabets of JPEG Huffman tables (8-bit samples): DC
// categories 0..11; AC run/size pairs with sizes 1..10, ZRL and EOB, plus
// the EOBn symbols of progressive scans (n<<4, n = 1..14).
var (
	dcAlphabet = func() (s []int) {
		for v := range 12 {
			s = append(s, v)
		}
		return s
	}()
	acAlphabet = func() (s []int) {
		for r := range 16 {
			for z := 1; z <= 10; z++ {
				s = append(s, r<<4|z)
			}
			if r < 15 {
				s = append(s, r<<4) // EOB (r = 0) and EOBn
			}
		}
		return append(s, 0xF0)
	}()
)

// checkTable verifies what every table GenOptimalTable makes from a
// histogram whose merge completed must satisfy, and returns its derived
// codes:
//   - libjpeg accepts it (MakeCDerivedTbl: Kraft sum below 1 with the
//     all-ones code unused, no duplicate, DC symbols at most 15);
//   - exactly the counted symbols have a code, of at most 16 bits;
//   - Bits[0] is 0 and the codes fill the code space but for one slot of the
//     longest length: the pseudo-symbol's, the all-ones code;
//   - Huffval past the coded symbols is untouched.
func checkTable(t *testing.T, name string, freq *[257]int64, tb Table) *Derived {
	t.Helper()
	isDC := true
	for s := 16; s < 256; s++ {
		isDC = isDC && freq[s] == 0
	}
	d, err := MakeCDerivedTbl(&tb, isDC)
	if err != nil {
		t.Fatalf("%s: libjpeg rejects the table: %v (bits %v)", name, err, tb.Bits)
	}
	for s := range 256 {
		if (freq[s] != 0) != (d.Size[s] != 0) {
			t.Fatalf("%s: symbol %#02x counted %d times has code length %d", name, s, freq[s], d.Size[s])
		}
	}
	if tb.Bits[0] != 0 {
		t.Fatalf("%s: Bits[0] = %d", name, tb.Bits[0])
	}
	k, longest := 0, 0
	for l := 1; l <= 16; l++ {
		k += int(tb.Bits[l]) << (16 - l)
		if tb.Bits[l] > 0 {
			longest = l
		}
	}
	if longest > 0 && 1<<16-k != 1<<(16-longest) {
		t.Fatalf("%s: free code space %d/65536, want one code of the longest length %d (bits %v)", name, 1<<16-k, longest, tb.Bits)
	}
	for i := tb.Len(); i < len(tb.Huffval); i++ {
		if tb.Huffval[i] != 0 {
			t.Fatalf("%s: Huffval[%d] = %d past the %d codes", name, i, tb.Huffval[i], tb.Len())
		}
	}
	return d
}

// huffmanCost is the cost Σ count·length of an optimal prefix code for the
// counts, computed independently of the port: the sum of the weights of the
// internal nodes of any Huffman tree.
func huffmanCost(counts []int64) int64 {
	h := int64Heap(slices.Clone(counts))
	heap.Init(&h)
	cost := int64(0)
	for h.Len() > 1 {
		a, b := heap.Pop(&h).(int64), heap.Pop(&h).(int64)
		cost += a + b
		heap.Push(&h, a+b)
	}
	return cost
}

type int64Heap []int64

func (h int64Heap) Len() int           { return len(h) }
func (h int64Heap) Less(i, j int) bool { return h[i] < h[j] }
func (h int64Heap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *int64Heap) Push(x any)        { *h = append(*h, x.(int64)) }
func (h *int64Heap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// checkOptimal verifies, for a table built without length limiting, that it
// is a Huffman code of the counts plus the pseudo-symbol (minimal cost),
// that a more frequent symbol never has a longer code, and that symbols of
// one length appear in Huffval in increasing order (libjpeg's tie rule).
func checkOptimal(t *testing.T, name string, freq *[257]int64, tb Table, d *Derived) {
	t.Helper()
	var counts []int64
	cost, longest := int64(0), 0
	for s := range 256 {
		if freq[s] != 0 {
			counts = append(counts, freq[s])
			cost += freq[s] * int64(d.Size[s])
			longest = max(longest, int(d.Size[s]))
		}
	}
	// The pseudo-symbol holds the remaining slot of the longest length.
	if want := huffmanCost(append(counts, 1)); cost+int64(longest) != want {
		t.Fatalf("%s: cost %d with the pseudo-symbol, Huffman's is %d", name, cost+int64(longest), want)
	}
	for a := range 256 {
		for b := range 256 {
			if freq[a] > freq[b] && freq[b] != 0 && d.Size[a] > d.Size[b] {
				t.Fatalf("%s: symbol %#02x (count %d) has a longer code than %#02x (count %d)", name, a, freq[a], b, freq[b])
			}
		}
	}
	syms := tb.Symbols()
	for i := 1; i < len(syms); i++ {
		if d.Size[syms[i]] == d.Size[syms[i-1]] && syms[i] < syms[i-1] {
			t.Fatalf("%s: Huffval not in symbol order within length %d", name, d.Size[syms[i]])
		}
	}
}

// histogram puts counts on randomly chosen symbols of an alphabet.
func histogram(rng *rand.Rand, alphabet []int, counts []int64) (f [257]int64) {
	perm := rng.Perm(len(alphabet))
	for i, c := range counts {
		f[alphabet[perm[i%len(perm)]]] += c
	}
	return f
}

// chain returns n counts that, with the pseudo-symbol, make the Huffman
// tree a chain: the Fibonacci numbers 1, 2, 3, 5, ... (the pseudo-symbol is
// the first 1). Every merge joins the tree built so far with the next
// symbol, strictly the two smallest weights, so the depth is n whatever
// symbols carry the counts.
func chain(n int) []int64 {
	f := []int64{1, 2}
	for len(f) < n {
		f = append(f, f[len(f)-1]+f[len(f)-2])
	}
	return f[:n]
}

// TestGenProperties runs the generator on random and adversarial
// histograms over the JPEG alphabets and over arbitrary byte values, and
// checks every result with checkTable, and with checkOptimal when no code
// had to be shortened. Histograms have at most 176 symbols, as JPEG tables
// do (see TestGenUint8Wrap for 256). A tenth of the random histograms in
// -short mode.
func TestGenProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	bytesAlpha := rng.Perm(256)[:len(acAlphabet)]
	alphabets := [][]int{dcAlphabet, acAlphabet, bytesAlpha}
	n := 3000
	if testing.Short() {
		n = 300
	}
	limited := 0
	run := func(name string, freq [257]int64) {
		tb, st, err := GenOptimalTable(freq)
		if err != nil || !st.Complete() {
			t.Fatalf("%s: err %v, stats %+v", name, err, st)
		}
		d := checkTable(t, name, &freq, tb)
		if st.MaxCodeSize <= 16 {
			checkOptimal(t, name, &freq, tb, d)
		} else {
			limited++
		}
	}
	for i := range n {
		alpha := alphabets[i%3]
		k := 1 + rng.IntN(len(alpha))
		counts := make([]int64, k)
		switch i / 3 % 4 {
		case 0: // uniform counts, small or large
			top := []int64{1, 3, 100, 1 << 20}[rng.IntN(4)]
			for j := range counts {
				counts[j] = 1 + rng.Int64N(top)
			}
		case 1: // geometric: deep, often limited trees
			c := int64(1) << 22
			for j := range counts {
				counts[j] = max(c, 1)
				c = c * int64(50+rng.IntN(45)) / 100
			}
		case 2: // all equal: maximal ties
			for j := range counts {
				counts[j] = 7
			}
		case 3: // one dominant symbol and many rare ones
			for j := range counts {
				counts[j] = 1 + rng.Int64N(2)
			}
			counts[0] = 1 << 25
		}
		run("random", histogram(rng, alpha, counts))
	}
	// Chains give the deepest tree for a total: raw depths up to 32
	// (MAX_CLEN), the most length limiting the generator can do.
	for k := 1; k <= 32; k++ {
		for _, alpha := range alphabets[1:] {
			freq := histogram(rng, alpha, chain(k))
			if _, st, _ := GenOptimalTable(freq); st.MaxCodeSize != k {
				t.Fatalf("chain of %d symbols: depth %d", k, st.MaxCodeSize)
			}
			run("chain", freq)
		}
	}
	// Every symbol of an alphabet once, with and without one heavy symbol.
	for _, alpha := range alphabets {
		var f [257]int64
		for _, s := range alpha {
			f[s] = 1
		}
		run("ones", f)
		f[alpha[len(alpha)/2]] = 1 << 20
		run("ones+heavy", f)
	}
	if limited == 0 {
		t.Fatal("no histogram needed length limiting")
	}
	t.Logf("%d histograms needed length limiting", limited)
}

// TestGenKnown pins tables against hand-derived results and the spec's
// examples (docs/extended-api.md §6.3).
func TestGenKnown(t *testing.T) {
	// An empty histogram: only the pseudo-symbol, and no code. libjpeg
	// never builds such a table: every scan codes at least one symbol
	// with each table it uses.
	tb, st, err := GenOptimalTable([257]int64{})
	if err != nil || !st.Complete() || st.NonZero != 1 || tb.Len() != 0 || tb.Bits != [17]uint8{} {
		t.Errorf("empty: %v %+v %v", err, st, tb.Bits)
	}
	// One symbol: the code 0, the pseudo-symbol keeps 1.
	tb, _, err = GenOptimalTable([257]int64{5: 9})
	if err != nil || tb.Bits != [17]uint8{1: 1} || tb.Huffval[0] != 5 {
		t.Errorf("one symbol: %v %v %v", err, tb.Bits, tb.Symbols())
	}
	// Ties go to the larger index, merged trees keeping the index of their
	// first element: with four equal counts and the pseudo-symbol, the
	// pseudo-symbol (index 256) and 3 are merged first, then 2 and 1, then
	// 0 with the pseudo-symbol's tree (weight 2 at index 256, which beats
	// the tree at index 2). So 0, 1 and 2 get two bits, 3 three, and the
	// pseudo-symbol takes the other 3-bit code.
	tb, _, err = GenOptimalTable([257]int64{0: 1, 1: 1, 2: 1, 3: 1})
	if err != nil || tb.Bits != [17]uint8{2: 3, 3: 1} || string(tb.Symbols()) != "\x00\x01\x02\x03" {
		t.Errorf("ties: %v %v %v", err, tb.Bits, tb.Symbols())
	}
	// §6.3: these counts divided by 1e7 make a valid table (Kraft sum
	// 0.875); the counts themselves exceed the 1e9 sentinel once merged,
	// the merge stops with two trees, and the lengths are over-subscribed
	// (Kraft sum 1.75), which libjpeg rejects.
	small := [257]int64{0x00: 50, 0x01: 50, 0x02: 60, 0x11: 60}
	tb, st, err = GenOptimalTable(small)
	if err != nil || !st.Complete() || kraft(tb) != 0.875 {
		t.Errorf("small: %v %+v kraft %v", err, st, kraft(tb))
	}
	huge := [257]int64{0x00: 5e8, 0x01: 5e8, 0x02: 6e8, 0x11: 6e8}
	tb, st, err = GenOptimalTable(huge)
	if err != nil || st.Complete() || kraft(tb) != 1.75 {
		t.Errorf("huge: %v %+v kraft %v", err, st, kraft(tb))
	}
	if _, err := MakeCDerivedTbl(&tb, false); !errors.Is(err, ErrBadHuffTable) {
		t.Errorf("huge: MakeCDerivedTbl = %v, want ErrBadHuffTable", err)
	}
}

func kraft(tb Table) float64 {
	k := 0.0
	for l := 1; l <= 16; l++ {
		k += float64(tb.Bits[l]) / float64(int(1)<<l)
	}
	return k
}

// TestGenSentinel probes the 1e9 sentinels (jchuff.c:982-983, :1007): a
// count equal to 1e9 is still merged, one above is never merged, and
// merged sums above 1e9 are fine as long as nothing needs merging later.
func TestGenSentinel(t *testing.T) {
	for _, tc := range []struct {
		name     string
		freq     [257]int64
		complete bool
	}{
		{"count 1e9", [257]int64{0: 1e9, 1: 1}, true},
		{"count 1e9+1", [257]int64{0: 1e9 + 1, 1: 1}, false},
		{"single count 4e9", [257]int64{0: 4e9, 1: 3, 2: 5}, false},
		{"last merge above 1e9", [257]int64{0: 6e8, 1: 6e8, 2: 1}, true},
		{"total 3e9 in many symbols", func() (f [257]int64) {
			for s := range 30 {
				f[s] = 1e8
			}
			return f
		}(), false},
		{"total just below 1e9", func() (f [257]int64) {
			for s := range 100 {
				f[s] = 9_999_999
			}
			return f
		}(), true},
	} {
		tb, st, err := GenOptimalTable(tc.freq)
		if err != nil || st.Complete() != tc.complete {
			t.Errorf("%s: err %v, stats %+v, want complete %v", tc.name, err, st, tc.complete)
			continue
		}
		if tc.complete {
			checkTable(t, tc.name, &tc.freq, tb)
			continue
		}
		// An incomplete merge leaves a counted symbol without a code or
		// over-subscribes the lengths: libjpeg cannot code with it.
		d, err := MakeCDerivedTbl(&tb, false)
		missing := false
		for s := range 256 {
			missing = missing || err == nil && tc.freq[s] != 0 && d.Size[s] == 0
		}
		if err == nil && !missing {
			t.Errorf("%s: incomplete merge gave a usable table %v", tc.name, tb.Bits)
		}
	}
}

// TestGenClenOverflow: a chain of 33 symbols and the pseudo-symbol needs
// a 33-bit code before limiting, which libjpeg refuses
// (JERR_HUFF_CLEN_OVERFLOW). The total, 1.5e7, is far below the 1e9
// sentinel: a JPEG table can meet it, and the spec's halve-and-rerun rule
// (§6.3, for counts above 1e9 only) does not cover it.
func TestGenClenOverflow(t *testing.T) {
	for k, want := range map[int]error{32: nil, 33: ErrHuffClenOverflow} {
		var f [257]int64
		total := int64(0)
		for i, c := range chain(k) {
			f[acAlphabet[i]] = c
			total += c
		}
		_, st, err := GenOptimalTable(f)
		if total >= 1.5e7 {
			t.Errorf("chain of %d symbols: total %d", k, total)
		}
		if err != want {
			t.Errorf("chain of %d symbols (total %d): err %v (stats %+v), want %v", k, total, err, st, want)
		}
	}
}

// TestGenUint8Wrap shows the C code's UINT8 bits[] counters at work. 256
// symbols with one code length make bits[9] wrap to 0, and the table ends
// up with no codes at all; libjpeg would then fail with
// JERR_HUFF_MISSING_CODE. 255 symbols with equal counts and the
// pseudo-symbol make a complete tree of 256 leaves of length 8: bits[8]
// wraps to 0, every counter is zero, and the search for the longest length
// before the pseudo-symbol's removal reads bits[-1] in C (ErrUndefined).
// No JPEG table has 255 or 256 real symbols (at most 176), so an encoder
// never meets this; the port reproduces it, and the generator of the
// encoder must not be compared with it on such histograms.
func TestGenUint8Wrap(t *testing.T) {
	var f [257]int64
	f[0] = 1000
	for s := 1; s < 256; s++ {
		f[s] = 1
	}
	tb, st, err := GenOptimalTable(f)
	if err != nil || !st.Complete() || st.MaxCodeSize != 9 || tb.Len() != 0 {
		t.Errorf("err %v, stats %+v, %d codes; want a complete merge, depth 9 and no code", err, st, tb.Len())
	}

	for _, c := range []int64{1, 2, 7, 1000} {
		var f [257]int64
		for s := range 255 {
			f[s] = c
		}
		_, st, err := GenOptimalTable(f)
		if err != ErrUndefined || !st.Complete() || st.MaxCodeSize != 8 {
			t.Errorf("255 counts of %d: err %v, stats %+v; want ErrUndefined after a complete merge of depth 8", c, err, st)
		}
		// One symbol fewer: 255 leaves, no wrap.
		f[254] = 0
		if _, st, err := GenOptimalTable(f); err != nil || !st.Complete() {
			t.Errorf("254 counts of %d: err %v, stats %+v", c, err, st)
		}
	}
}

// TestMakeCDerivedTbl checks the table validation against Annex K.3's
// tables and broken variants of them.
func TestMakeCDerivedTbl(t *testing.T) {
	for _, tb := range []Table{stdDCLum, stdACLum} {
		d, err := MakeCDerivedTbl(&tb, tb.Len() == 12)
		if err != nil {
			t.Fatal(err)
		}
		// K.3: EOB (0x00) is 1010, ZRL (0xF0) is 11111111001.
		if tb.Len() == 162 && (d.Code[0x00] != 0b1010 || d.Size[0x00] != 4 || d.Code[0xF0] != 0b11111111001 || d.Size[0xF0] != 11) {
			t.Errorf("AC codes: EOB %b/%d ZRL %b/%d", d.Code[0], d.Size[0], d.Code[0xF0], d.Size[0xF0])
		}
	}
	bad := map[string]Table{}
	tb := stdDCLum
	tb.Bits[9] = 2 // 13 codes: the last is all ones
	bad["all-ones code"] = tb
	tb = stdDCLum
	tb.Bits[1] = 3 // over-subscribed
	bad["over-subscribed"] = tb
	tb = stdDCLum
	tb.Huffval[11] = 16
	bad["DC symbol 16"] = tb
	tb = stdDCLum
	tb.Huffval[11] = 3
	bad["duplicate symbol"] = tb
	tb = Table{}
	tb.Bits[16] = 255
	tb.Bits[15] = 2
	bad["257 codes"] = tb
	for name, tb := range bad {
		if _, err := MakeCDerivedTbl(&tb, true); !errors.Is(err, ErrBadHuffTable) {
			t.Errorf("%s: err %v, want ErrBadHuffTable", name, err)
		}
	}
	// AC symbols may use the whole byte.
	tb = Table{}
	tb.Bits[2] = 3
	tb.Huffval[0], tb.Huffval[1], tb.Huffval[2] = 0xFF, 0x10, 0xA5
	if _, err := MakeCDerivedTbl(&tb, false); err != nil {
		t.Errorf("AC table: %v", err)
	}
}

// TestGenIncomplete runs the port where the C code reads bit_pos[0], which
// it never sets: symbols that no merge reaches (counts above 1e9) keep code
// length 0. The port places them from index 0 (Go zeroes bitPos); the
// result is garbage in C and in Go alike, and Stats says so. Of the other
// out-of-bounds spots, the search for the longest length reads bits[-1]
// after the UINT8 counters wrap (TestGenUint8Wrap); bits[-1] in the length
// limiting and an index past huffval[255] need code lengths that neither
// complete nor incomplete merges of up to 257 symbols have produced in the
// tests. GenOptimalTable returns ErrUndefined there rather than panic.
func TestGenIncomplete(t *testing.T) {
	var f [257]int64
	for s := range 255 {
		f[s] = 2e9
	}
	f[255] = 1
	tb, st, err := GenOptimalTable(f)
	if err != nil || st.Complete() || st.Merges != 1 || st.NonZero != 257 {
		t.Errorf("err %v, stats %+v; want an incomplete merge without error", err, st)
	}
	if d, err := MakeCDerivedTbl(&tb, false); err == nil && d.Size[0] != 0 && d.Size[1] != 0 {
		t.Errorf("the table codes the never-merged symbols: %v", tb.Bits)
	}
}

// TestTableCases holds the port against the tables jpegtran 3.2.0 wrote
// into the golden files where they needed length limiting
// (testdata/jpegenc/tables.txt, written by _tools/progoracle).
func TestTableCases(t *testing.T) {
	data, err := os.ReadFile("../../testdata/jpegenc/tables.txt")
	if err != nil {
		t.Fatal(err)
	}
	tcs, err := ReadTableCases(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(tcs) < 10 {
		t.Fatalf("only %d table cases", len(tcs))
	}
	for _, tc := range tcs {
		tb, st, err := GenOptimalTable(tc.Freq)
		if err != nil || !st.Complete() || st.MaxCodeSize <= 16 {
			t.Errorf("%s: err %v, stats %+v", tc.Name, err, st)
			continue
		}
		if tb.Bits != tc.Table.Bits || !bytes.Equal(tb.Symbols(), tc.Table.Symbols()) {
			t.Errorf("%s: port %v %x, jpegtran %v %x", tc.Name, tb.Bits[1:], tb.Symbols(), tc.Table.Bits[1:], tc.Table.Symbols())
		}
		checkTable(t, tc.Name, &tc.Freq, tb)
	}
	// The file round-trips, comments aside.
	var b bytes.Buffer
	if err := WriteTableCases(&b, tcs); err != nil {
		t.Fatal(err)
	}
	var body []byte
	for line := range bytes.Lines(data) {
		if line[0] != '#' {
			body = append(body, line...)
		}
	}
	if !bytes.Equal(b.Bytes(), body) {
		t.Error("WriteTableCases(ReadTableCases(tables.txt)) differs from tables.txt")
	}
	for _, bad := range []string{
		"x 0 00:1 00 00",
		"x 2 00:1 00010000000000000000000000000000 00",
		"x 0 0:1 00010000000000000000000000000000 00",
		"x 0 00:0 00010000000000000000000000000000 00",
		"x 0 00:1,00:2 00010000000000000000000000000000 00",
		"x 0 00:1 0001 00",
		"x 0 00:1 00010000000000000000000000000000 0001",
	} {
		if _, err := ReadTableCases(bytes.NewReader([]byte(bad))); err == nil {
			t.Errorf("ReadTableCases(%q) succeeded", bad)
		}
	}
}

// FuzzGen checks checkTable's properties on arbitrary histograms whose
// merge completes, read as 16-bit counts so that totals stay below 1e9.
func FuzzGen(f *testing.F) {
	f.Add([]byte{1, 0, 2, 0, 3, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		var freq [257]int64
		for i := 0; i+1 < len(data) && i/2 < 176; i += 2 {
			freq[acAlphabet[i/2]] = int64(data[i]) | int64(data[i+1])<<8
		}
		tb, st, err := GenOptimalTable(freq)
		if err != nil || !st.Complete() {
			if !errors.Is(err, ErrHuffClenOverflow) {
				t.Fatalf("err %v, stats %+v", err, st)
			}
			return
		}
		d := checkTable(t, "fuzz", &freq, tb)
		if st.MaxCodeSize <= 16 {
			checkOptimal(t, "fuzz", &freq, tb, d)
		}
	})
}

// Annex K.3's luminance tables (K.3.1 Table K.3, K.3.2 Table K.5).
var (
	stdDCLum = func() (t Table) {
		copy(t.Bits[1:], []uint8{0, 1, 5, 1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0})
		for i := range 12 {
			t.Huffval[i] = uint8(i)
		}
		return t
	}()
	stdACLum = func() (t Table) {
		copy(t.Bits[1:], []uint8{0, 2, 1, 3, 3, 2, 4, 3, 5, 5, 4, 4, 0, 0, 1, 0x7d})
		copy(t.Huffval[:], []uint8{
			0x01, 0x02, 0x03, 0x00, 0x04, 0x11, 0x05, 0x12, 0x21, 0x31, 0x41, 0x06, 0x13, 0x51, 0x61, 0x07,
			0x22, 0x71, 0x14, 0x32, 0x81, 0x91, 0xa1, 0x08, 0x23, 0x42, 0xb1, 0xc1, 0x15, 0x52, 0xd1, 0xf0,
			0x24, 0x33, 0x62, 0x72, 0x82, 0x09, 0x0a, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x25, 0x26, 0x27, 0x28,
			0x29, 0x2a, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48, 0x49,
			0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69,
			0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7a, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89,
			0x8a, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98, 0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7,
			0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3, 0xc4, 0xc5,
			0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2, 0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda, 0xe1, 0xe2,
			0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9, 0xea, 0xf1, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
			0xf9, 0xfa,
		})
		return t
	}()
)
