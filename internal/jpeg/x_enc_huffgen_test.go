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
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/draw"
	std "image/jpeg"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/encoracle"
	"github.com/lEx0/go-jpeg-turbo/internal/ljref"
)

// The tests of the table generator (docs/extended-api.md §7.2, C-E6):
// every table is valid (xHuffCheck), and equal to the one internal/ljref's
// literal port of libjpeg-turbo 3.2.0's jpeg_gen_optimal_table makes, or,
// where its merge loop ends with several trees, to the one it makes from
// the counts halved as §6.3 says (xHuffRule). The port itself is held
// against jpegtran by internal/ljref's tests; TestHuffGenTableCases,
// TestHuffGenPhoto and TestHuffGenJpegtranLive hold the generator against
// jpegtran's tables directly.

func xHuffGen(freq []int64) *xHuffTable {
	t := new(xHuffTable)
	t.gen(freq)
	return t
}

// xHuffLJ runs the port on freq (at most 256 counts).
func xHuffLJ(freq []int64) (ljref.Table, ljref.Stats, error) {
	var f [257]int64
	copy(f[:], freq)
	return ljref.GenOptimalTable(f)
}

// xHuffRule returns the table that §6.3's rule makes with the port:
// libjpeg's table where its merge completes, otherwise the table of the
// counts halved, rounding up, as many times (halvings) as it takes. st is
// the port's report on its last run. ok is false where the port has no
// table to give: on a complete merge it fails with JERR_HUFF_CLEN_OVERFLOW,
// or the histogram has 255 or 256 symbols, where its uint8 counters wrap
// (ljref.GenOptimalTable).
func xHuffRule(freq []int64) (tb ljref.Table, st ljref.Stats, halvings int, ok bool) {
	f := slices.Clone(freq)
	nz := 0
	for i, c := range f {
		if c > 0 {
			nz++
		} else {
			f[i] = 0 // gen takes negative counts as 0
		}
	}
	if nz > 254 {
		return tb, st, 0, false
	}
	for {
		var err error
		tb, st, err = xHuffLJ(f)
		if st.Complete() {
			return tb, st, halvings, err == nil
		}
		for i := range f {
			f[i] -= f[i] >> 1
		}
		halvings++
	}
}

// xHuffCheck verifies what every table of gen must satisfy (C-E6), on any
// histogram: exactly the counted symbols have a code, each once, of at most
// 16 bits; the Kraft sum is below 1, the codes filling the code space but
// for the one slot of the longest length that the pseudo-symbol held (the
// all-ones code); libjpeg accepts the table (jpeg_make_c_derived_tbl, as a
// DC table when every counted symbol is below 16); and lut holds the codes
// that libjpeg derives from it.
func xHuffCheck(t testing.TB, name string, freq []int64, tb *xHuffTable) {
	t.Helper()
	counted, dc := 0, true
	for s, c := range freq {
		if c > 0 {
			counted++
			dc = dc && s < 16
		}
	}
	total, kraft, longest := 0, 0, 0
	for l, c := range tb.count {
		total += int(c)
		kraft += int(c) << (15 - l)
		if c > 0 {
			longest = l + 1
		}
	}
	if total != tb.n || tb.n != counted {
		t.Fatalf("%s: %d codes, n = %d, %d counted symbols", name, total, tb.n, counted)
	}
	if counted > 0 && 1<<16-kraft != 1<<(16-longest) {
		t.Fatalf("%s: free code space %d/65536, want one code of the longest length %d (counts %v)", name, 1<<16-kraft, longest, tb.count)
	}
	var lt ljref.Table
	copy(lt.Bits[1:], tb.count[:])
	copy(lt.Huffval[:], tb.vals[:tb.n])
	d, err := ljref.MakeCDerivedTbl(&lt, dc)
	if err != nil {
		t.Fatalf("%s: libjpeg rejects the table: %v (counts %v)", name, err, tb.count)
	}
	for s := range 256 {
		c := int64(0)
		if s < len(freq) {
			c = freq[s]
		}
		want := uint32(0)
		if d.Size[s] != 0 {
			want = uint32(d.Size[s])<<24 | d.Code[s]
		}
		if (c > 0) != (d.Size[s] != 0) || tb.lut[s] != want {
			t.Fatalf("%s: symbol %#02x counted %d times: lut %#x, libjpeg's code %#x", name, s, c, tb.lut[s], want)
		}
	}
}

// xHuffSame fails unless tb is the port's table ref.
func xHuffSame(t testing.TB, name string, tb *xHuffTable, ref *ljref.Table) {
	t.Helper()
	if ref.Bits[0] != 0 || !bytes.Equal(tb.count[:], ref.Bits[1:]) || !bytes.Equal(tb.vals[:tb.n], ref.Symbols()) {
		t.Fatalf("%s: gen %v %x, port %v %x", name, tb.count, tb.vals[:tb.n], ref.Bits[1:], ref.Symbols())
	}
}

// xHuffAlphabets are symbol sets to put counts on: JPEG's DC categories
// (0..11), its AC symbols (run/size pairs with sizes 1..10, ZRL, EOB and
// the progressive EOBn, 176 in all) and arbitrary byte values.
var xHuffAlphabets = func() (a [3][]int) {
	for v := range 12 {
		a[0] = append(a[0], v)
	}
	for r := range 16 {
		for z := 1; z <= 10; z++ {
			a[1] = append(a[1], r<<4|z)
		}
		if r < 15 {
			a[1] = append(a[1], r<<4)
		}
	}
	a[1] = append(a[1], 0xF0)
	for v := range 256 {
		a[2] = append(a[2], v)
	}
	return a
}()

// xHuffPlace puts counts on len(counts) symbols chosen at random from the
// smallest alphabet that has enough, in a histogram of 16 entries for DC
// symbols and 256 otherwise.
func xHuffPlace(rng *rand.Rand, counts []int64) []int64 {
	alpha := xHuffAlphabets[2]
	for _, a := range xHuffAlphabets[:2] {
		if len(counts) <= len(a) && rng.IntN(2) == 0 {
			alpha = a
			break
		}
	}
	freq := make([]int64, 256)
	if alpha[len(alpha)-1] < 16 {
		freq = freq[:16]
	}
	for i, j := range rng.Perm(len(alpha))[:len(counts)] {
		freq[alpha[j]] = counts[i]
	}
	return freq
}

// xHuffChain returns n counts that make the Huffman tree a chain, with the
// pseudo-symbol as the first 1: 1, 2, 3, 5, 8, ... (each merge joins the
// tree so far with the next symbol), so the depth is n.
func xHuffChain(n int) []int64 {
	f := []int64{1, 2}
	for len(f) < n {
		f = append(f, f[len(f)-1]+f[len(f)-2])
	}
	return f[:n]
}

// xHuffShapes make k counts of a kind: flat, skewed, power-law,
// geometric, Fibonacci (deep trees, so length limiting) and equal (the
// most ties). Their totals stay below 1e9 for k ≤ 254, so the port's merge
// completes.
var xHuffShapes = []struct {
	name string
	make func(rng *rand.Rand, k int) []int64
}{
	{"flat", func(rng *rand.Rand, k int) []int64 {
		top := []int64{1, 3, 100, 1 << 20, 3_000_000}[rng.IntN(5)]
		c := make([]int64, k)
		for i := range c {
			c[i] = 1 + rng.Int64N(top)
		}
		return c
	}},
	{"skewed", func(rng *rand.Rand, k int) []int64 {
		c := make([]int64, k)
		for i := range c {
			c[i] = 1 + rng.Int64N(3)
		}
		c[0] = 1 << (10 + rng.IntN(16))
		return c
	}},
	{"power", func(rng *rand.Rand, k int) []int64 {
		s := 0.5 + 2.5*rng.Float64()
		top := math.Pow(10, float64(2+rng.IntN(5)))
		c := make([]int64, k)
		for i := range c {
			c[i] = max(1, int64(top/math.Pow(float64(i+1), s)))
		}
		return c
	}},
	{"geometric", func(rng *rand.Rand, k int) []int64 {
		r := 0.5 + 0.45*rng.Float64()
		v := float64(int64(1) << 22)
		c := make([]int64, k)
		for i := range c {
			c[i] = max(1, int64(v))
			v *= r
		}
		return c
	}},
	{"fibonacci", func(rng *rand.Rand, k int) []int64 {
		c := xHuffChain(min(k, 17+rng.IntN(26)))
		for len(c) < k {
			c = append(c, 1+rng.Int64N(2))
		}
		return c
	}},
	{"equal", func(rng *rand.Rand, k int) []int64 {
		v := []int64{1, 2, 7, 1000, 3_000_000}[rng.IntN(5)]
		c := make([]int64, k)
		for i := range c {
			c[i] = v
		}
		return c
	}},
}

// TestHuffGen holds gen against the port on histograms of every size from
// 1 to 254 symbols and of every shape, plus random ones (a tenth in -short
// mode), single symbols and pairs. Every histogram here has a total below
// 1e9, where the port's merge always completes; the only port failures are
// JERR_HUFF_CLEN_OVERFLOW (TestHuffGenDeep).
func TestHuffGen(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	var compared, limited, overflow int
	run := func(name string, freq []int64) {
		t.Helper()
		tb := xHuffGen(freq)
		xHuffCheck(t, name, freq, tb)
		ref, st, err := xHuffLJ(freq)
		switch {
		case err == nil && st.Complete():
			xHuffSame(t, name, tb, &ref)
			compared++
			if st.MaxCodeSize > 16 {
				limited++
			}
		case errors.Is(err, ljref.ErrHuffClenOverflow):
			overflow++
		default:
			t.Fatalf("%s: the port fails: %v (stats %+v)", name, err, st)
		}
	}
	for k := 1; k <= 254; k++ {
		for _, sh := range xHuffShapes {
			run(fmt.Sprintf("%s k=%d", sh.name, k), xHuffPlace(rng, sh.make(rng, k)))
		}
	}
	n := 6000
	if testing.Short() {
		n = 600
	}
	for i := range n {
		sh := xHuffShapes[i%len(xHuffShapes)]
		k := 1 + rng.IntN(254)
		if i%3 == 0 {
			k = 1 + rng.IntN(40) // JPEG tables are mostly small
		}
		run(fmt.Sprintf("random %s k=%d", sh.name, k), xHuffPlace(rng, sh.make(rng, k)))
	}
	for _, c := range []int64{1, 2, 3, 1000, 999_999_999, 1_000_000_000} {
		for _, s := range []int{0, 1, 0x11, 0xF0, 0xFF} {
			f := make([]int64, 256)
			f[s] = c
			run(fmt.Sprintf("single %#02x=%d", s, c), f)
			for _, c2 := range []int64{1, 2, c, 1000} {
				for _, s2 := range []int{0, 0x80, 0xFF} {
					if s2 != s && c+c2 < 1e9 {
						f := slices.Clone(f)
						f[s2] = c2
						run(fmt.Sprintf("pair %#02x=%d %#02x=%d", s, c, s2, c2), f)
					}
				}
			}
		}
	}
	if limited < 200 || overflow == 0 {
		t.Errorf("%d tables needed length limiting, %d overflowed MAX_CLEN in the port", limited, overflow)
	}
	t.Logf("%d tables equal to the port's, %d of them length-limited; %d where the port overflows MAX_CLEN", compared, limited, overflow)
}

// TestHuffGenKnown pins small tables, worked by hand from libjpeg's rules
// (the port's TestGenKnown has the same).
func TestHuffGenKnown(t *testing.T) {
	// No counts: no code (libjpeg never builds such a table, since every
	// scan codes symbols with each table it uses).
	for _, f := range [][]int64{nil, {0}, make([]int64, 256), {-5, 0}} {
		tb := xHuffGen(f)
		if tb.n != 0 || tb.count != [16]uint8{} || tb.lut != [256]uint32{} {
			t.Errorf("%v: %d codes, counts %v", f, tb.n, tb.count)
		}
	}
	// One symbol gets the code 0; the pseudo-symbol keeps 1.
	tb := xHuffGen([]int64{5: 9})
	if tb.n != 1 || tb.count != [16]uint8{0: 1} || tb.vals[0] != 5 || tb.lut[5] != 1<<24 {
		t.Errorf("one symbol: %d codes, counts %v, vals %x, lut %#x", tb.n, tb.count, tb.vals[:tb.n], tb.lut[5])
	}
	// Ties go to the larger symbol, merged trees keeping the index of
	// the first one: the pseudo-symbol and 3 merge first, then 2 and 1,
	// then 0 with the pseudo-symbol's tree. So 0, 1 and 2 get two bits.
	tb = xHuffGen([]int64{1, 1, 1, 1})
	if tb.count != [16]uint8{1: 3, 2: 1} || string(tb.vals[:tb.n]) != "\x00\x01\x02\x03" {
		t.Errorf("ties: counts %v, vals %x", tb.count, tb.vals[:tb.n])
	}
	// A negative count is no count.
	tb = xHuffGen([]int64{3, -1, 3})
	if tb.n != 2 || tb.lut[1] != 0 {
		t.Errorf("negative count: %d codes, lut[1] %#x", tb.n, tb.lut[1])
	}
	defer func() {
		if recover() == nil {
			t.Error("gen took 257 counts")
		}
	}()
	xHuffGen(make([]int64, 257))
}

// TestHuffGenHuge checks §6.3's rule for counts above libjpeg's 1e9
// sentinel: where the port's merge ends with several trees (the table it
// returns is one libjpeg rejects), gen's table is the port's table of the
// counts halved, rounding up, until the merge completes. The cases are the
// spec's example, single counts above 1e9, totals above 1e9 in many
// symbols, counts up to the int64 limit, and random histograms with
// totals up to 1e15; the controls just below the sentinel need no halving.
func TestHuffGenHuge(t *testing.T) {
	huge := func(n int, c int64) []int64 {
		f := make([]int64, 256)
		for s := range n {
			f[s] = c
		}
		return f
	}
	for _, tc := range []struct {
		name     string
		freq     []int64
		halvings int // -1: any number above 0
	}{
		// §6.3 (and fc-encdec-4XiSqP/genopt): the port's lengths are
		// over-subscribed (Kraft sum 1.75); one halving completes.
		{"spec", []int64{0x00: 5e8, 0x01: 5e8, 0x02: 6e8, 0x11: 6e8}, 1},
		// The same divided by 1e7: a valid table (Kraft sum 0.875).
		{"spec/1e7", []int64{0x00: 50, 0x01: 50, 0x02: 60, 0x11: 60}, 0},
		{"count 1e9", []int64{0: 1e9, 1: 1}, 0},
		{"count 1e9+1", []int64{0: 1e9 + 1, 1: 1}, 1},
		{"single count 4e9", []int64{0: 4e9, 1: 3, 2: 5}, 2},
		{"last merge above 1e9", []int64{0: 6e8, 1: 6e8, 2: 1}, 0},
		{"total 3e9 in 30 symbols", huge(30, 1e8), -1},
		{"total 2.5e10 in 254 symbols", huge(254, 1e8), -1},
		{"total just below 1e9", huge(100, 9_999_999), 0},
		{"int64 limit", huge(10, math.MaxInt64), -1},
		{"int64 limit and ones", []int64{0: math.MaxInt64, 1: 1, 2: 1, 0xF0: math.MaxInt64 - 1}, -1},
		{"256 symbols at the int64 limit", huge(256, math.MaxInt64), -2},
		{"255 symbols of 4e9", huge(255, 4e9), -2},
		{"chain then 1e9", append(xHuffChain(30), 1e9, 1e9), 1},
	} {
		tb := xHuffGen(tc.freq)
		xHuffCheck(t, tc.name, tc.freq, tb)
		_, st0, _ := xHuffLJ(tc.freq)
		ref, _, halvings, ok := xHuffRule(tc.freq)
		switch {
		case tc.halvings == -2: // 255 or 256 symbols: no port table
			if ok {
				t.Errorf("%s: the port gives a table", tc.name)
			}
			continue
		case !ok:
			t.Errorf("%s: the port gives no table", tc.name)
			continue
		case tc.halvings == -1 && halvings == 0, tc.halvings >= 0 && halvings != tc.halvings:
			t.Errorf("%s: %d halvings, want %d", tc.name, halvings, tc.halvings)
		case (halvings == 0) != st0.Complete():
			t.Errorf("%s: %d halvings, but the port's merge on the counts completes: %v", tc.name, halvings, st0.Complete())
		}
		xHuffSame(t, tc.name, tb, &ref)
	}

	// Random histograms with large totals: the counts of a few symbols
	// or of many, up to 1e12 each.
	rng := rand.New(rand.NewPCG(3, 5))
	n, halved := 3000, 0
	if testing.Short() {
		n = 300
	}
	for i := range n {
		k := 1 + rng.IntN(254)
		top := int64(1) << (20 + rng.IntN(21))
		c := make([]int64, k)
		for j := range c {
			c[j] = 1 + rng.Int64N(top)
		}
		if i%4 == 0 {
			c[0] = 1e9 + rng.Int64N(4e9)
		}
		freq := xHuffPlace(rng, c)
		name := fmt.Sprintf("random huge k=%d top=%d", k, top)
		tb := xHuffGen(freq)
		xHuffCheck(t, name, freq, tb)
		if ref, _, h, ok := xHuffRule(freq); ok {
			xHuffSame(t, name, tb, &ref)
			if h > 0 {
				halved++
			}
		}
	}
	if halved < n/4 {
		t.Errorf("only %d of %d random histograms needed halving", halved, n)
	}
}

// TestHuffGenDeep covers the deepest trees: counts like the Fibonacci
// numbers make a chain as deep as there are symbols, the port fails with
// JERR_HUFF_CLEN_OVERFLOW above 32 (as libjpeg does), and gen shortens the
// codes to 16 bits all the same. Chains of more than 42 symbols pass the
// 1e9 sentinel and get halved; no merge reaches xHuffMaxDepth.
func TestHuffGenDeep(t *testing.T) {
	deepest := 0
	for k := 1; k <= 120; k++ {
		freq := make([]int64, 256)
		copy(freq[256-k:], xHuffChain(k))
		tb := xHuffGen(freq)
		name := fmt.Sprintf("chain of %d", k)
		xHuffCheck(t, name, freq, tb)
		ref, st, err := xHuffLJ(freq)
		switch {
		case err == nil && st.Complete():
			xHuffSame(t, name, tb, &ref)
		case k > 32 && errors.Is(err, ljref.ErrHuffClenOverflow):
		case !st.Complete():
			if ref, _, _, ok := xHuffRule(freq); ok {
				xHuffSame(t, name, tb, &ref)
			}
		default:
			t.Fatalf("%s: the port: %v %+v", name, err, st)
		}
		var keys [258]uint64
		n, top := 0, int64(0)
		for s, c := range freq {
			if c > 0 {
				keys[n] = xHuffKey(c, s)
				top = max(top, c)
				n++
			}
		}
		keys[n] = xHuffKey(1, 256)
		var depth [513]uint8
		if top <= xHuffSentinel && xHuffMerge(&keys, n+1, &depth) {
			d := int(slices.Max(depth[:257]))
			if d != k {
				t.Errorf("%s: depth %d", name, d)
			}
			deepest = max(deepest, d)
		}
	}
	if deepest != 42 {
		t.Errorf("the deepest chain has depth %d, want 42", deepest)
	}
}

// TestHuffGenTableCases holds gen against the tables that jpegtran 3.2.0
// wrote into the golden files where they needed length limiting
// (testdata/jpegenc/tables.txt, written by _tools/progoracle).
func TestHuffGenTableCases(t *testing.T) {
	tcs, err := ljref.ReadTableCases(bytes.NewReader(readFile(t, "../../testdata/jpegenc/tables.txt")))
	if err != nil {
		t.Fatal(err)
	}
	if len(tcs) < 10 {
		t.Fatalf("only %d table cases", len(tcs))
	}
	for _, tc := range tcs {
		tb := xHuffGen(tc.Freq[:256])
		xHuffCheck(t, tc.Name, tc.Freq[:256], tb)
		xHuffSame(t, tc.Name, tb, &tc.Table)
	}
}

// TestHuffGenCodes checks codes and encEntries against the drop-in
// encoder's derivations of the Annex K.3 tables: huffmanLUT.init and
// encBuildHuff (encHuffTables); and spec against the tables' specs.
func TestHuffGenCodes(t *testing.T) {
	for i, spec := range theHuffmanSpec {
		var tb xHuffTable
		tb.count = spec.count
		tb.n = copy(tb.vals[:], spec.value)
		tb.codes()
		var lut huffmanLUT
		lut.init(spec)
		for s := range 256 {
			want := uint32(0)
			if s < len(lut) {
				want = lut[s]
			}
			if tb.lut[s] != want {
				t.Fatalf("table %d: lut[%#02x] = %#x, huffmanLUT %#x", i, s, tb.lut[s], want)
			}
		}
		h := &encHuffTables[i/2]
		want := h.ac[:]
		if i%2 == 0 {
			want = h.dc[:]
		}
		got := make([]uint64, len(want))
		tb.encEntries(got)
		if !slices.Equal(got, want) {
			t.Errorf("table %d: encEntries differ from encBuildHuff's", i)
		}
		if sp := tb.spec(); sp.count != spec.count || !bytes.Equal(sp.value, spec.value) {
			t.Errorf("table %d: spec %v %x", i, sp.count, sp.value)
		}
	}
	// gen leaves no code of an earlier table behind.
	var tb xHuffTable
	tb.gen([]int64{0xF0: 1, 0xF1: 2, 0xF2: 3})
	tb.gen([]int64{4, 5})
	xHuffCheck(t, "reused", []int64{4, 5}, &tb)
}

// TestHuffGenAllocs: gen allocates nothing (its scratch is on the stack).
func TestHuffGenAllocs(t *testing.T) {
	if encRaceEnabled {
		t.Skip("allocation counts under the race detector")
	}
	freq := xHuffPhoto(t)[1].Freq
	var tb xHuffTable
	if n := testing.AllocsPerRun(100, func() { tb.gen(freq[:256]) }); n != 0 {
		t.Errorf("gen: %v allocations", n)
	}
}

// xHuffPhotoCases are the histograms of the 10 tables of the progressive
// RGBA q75 encode of testdata/photo-960x1280.jpg (Encode, then jpegtran
// 3.2.0 -copy none -progressive), with the tables jpegtran wrote, as
// TestHuffGenJpegtranLive extracts them (it checks this text), in
// testdata/jpegenc/tables.txt's format. BenchmarkHuffGen times the
// generators on them.
const xHuffPhotoCases = `
rgba-q75/s0/dc0 0 00:3169,01:3543,02:4196,03:3472,04:2483,05:1647,06:607,07:83 00020301010100000000000000000000 0102000304050607
rgba-q75/s0/dc1 0 00:5135,01:2746,02:1099,03:517,04:96,05:7 01010101010100000000000000000000 000102030405
rgba-q75/s1/ac0 1 00:6555,01:8500,02:5279,03:3057,04:1168,05:206,10:1156,11:3786,12:1798,13:782,14:177,15:21,20:407,21:1123,22:353,23:113,24:23,30:138,31:660,32:250,33:125,34:24,35:4,40:64,41:387,42:46,43:13,44:4,50:17 00010401030205040202030101000000 0100020311120410211331052022324114233033404224341543503544
rgba-q75/s2/ac1 1 00:693,01:703,02:221,03:33,10:180,11:495,12:127,13:26,20:149,21:56,22:8,30:99,31:77,32:9,33:1,40:57,41:21,42:3,50:16,51:11,61:4,71:2 00020103030402030101010100000000 00011102102012303103132140415022325161427133
rgba-q75/s3/ac1 1 00:763,01:775,02:353,03:72,04:7,10:182,11:390,12:151,13:36,14:5,20:86,21:82,22:15,23:1,30:68,31:93,32:15,33:2,40:24,41:44,42:1,50:15,51:18,52:1,60:4,61:2,70:2,71:2,90:1 00020201030303040201040301000000 0001021110122031032130134041223250510414603361707123425290
rgba-q75/s4/ac0 1 00:4134,01:4329,02:1995,03:436,04:24,10:1082,11:1908,12:423,13:53,20:643,21:1599,22:280,23:17,30:400,31:1329,32:485,33:114,40:155,41:498,42:57,43:4,44:1,50:46,51:404,52:29,53:1,61:395,62:35,71:311,72:41,73:1,81:217,82:22,91:234,92:31,a1:86,a2:4,b1:44,b2:1,c1:16,d1:9,e1:10,e2:1,f0:7 00020004020903020405040202020300 000102112131102003122230324151617140819133a1134250b104526272922382c1e1d1f043a2445373b2e2
rgba-q75/s5/ac0 1 00:14006,01:24140,10:1075,11:11526,20:207,21:5730,30:69,31:3991,40:36,41:2464,50:7,51:1903,61:1362,71:977,81:590,91:468,a1:311,b1:216,c1:136,d1:105,e1:70,f0:88,f1:40 00030002010402010403010101000000 000111213141105161718191a120b1c1d130e1f0f14050
rgba-q75/s7/ac1 1 00:1583,01:2444,10:347,11:1192,20:195,21:370,30:98,31:231,40:15,41:112,50:3,51:71,61:44,71:23,81:5,91:4,a1:6,b1:2,c1:2,d1:2,f0:4 00030002020301000201040300000000 00011110212031304151614071a1508191f0b1c1d1
rgba-q75/s8/ac1 1 00:1458,01:2237,10:301,11:1166,20:152,21:348,30:97,31:243,40:43,41:132,51:75,61:51,71:13,81:8,91:15,a1:4,b1:4,c1:3,d1:2,e1:3,f0:1,f1:1 00030002020203000201050101000000 000111102120313041405161719181a1b1c1d1e1f0f1
rgba-q75/s9/ac0 1 00:17498,01:63512,10:263,11:24368,20:34,21:11499,30:23,31:6917,40:30,41:4593,50:1,51:3324,61:2436,71:1641,81:1066,91:867,a1:686,b1:496,c1:473,d1:344,e1:122,f0:197,f1:53 01000202020201040301000301010000 0100112131415161718191a1b1c110d1f0e12040f13050
`

func xHuffPhoto(tb testing.TB) []ljref.TableCase {
	tb.Helper()
	tcs, err := ljref.ReadTableCases(strings.NewReader(xHuffPhotoCases))
	if err != nil {
		tb.Fatal(err)
	}
	if len(tcs) != 10 {
		tb.Fatalf("%d photo histograms, want 10", len(tcs))
	}
	return tcs
}

// TestHuffGenPhoto holds gen against jpegtran's tables of xHuffPhotoCases.
func TestHuffGenPhoto(t *testing.T) {
	for _, tc := range xHuffPhoto(t) {
		tb := xHuffGen(tc.Freq[:256])
		xHuffCheck(t, tc.Name, tc.Freq[:256], tb)
		xHuffSame(t, tc.Name, tb, &tc.Table)
	}
}

// xHuffJpegtranCases encodes m at quality q with Encode, makes the file
// progressive with jpegtran -copy none -progressive and returns every
// table jpegtran wrote with the counts of the symbols that its scan coded
// with it, named prefix/s<scan>/<dc|ac><id>.
func xHuffJpegtranCases(t *testing.T, path, prefix string, m image.Image, q int) []ljref.TableCase {
	t.Helper()
	var seq bytes.Buffer
	if err := Encode(&seq, m, &Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	prog, err := encoracle.Jpegtran(path, seq.Bytes(), encoracle.ProgressiveArgs...)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ljref.Decode(prog)
	if err != nil {
		t.Fatalf("%s: jpegtran's file: %v", prefix, err)
	}
	var tcs []ljref.TableCase
	for si, s := range f.Scans {
		for _, d := range s.Tables {
			if !s.Used[d.Class][d.ID] {
				t.Fatalf("%s: scan %d does not use its table %d/%d", prefix, si, d.Class, d.ID)
			}
			tcs = append(tcs, ljref.TableCase{
				Name:  fmt.Sprintf("%s/s%d/%s%d", prefix, si, [2]string{"dc", "ac"}[d.Class], d.ID),
				Class: d.Class,
				Freq:  s.Freq(d.Class, d.ID),
				Table: d.Table,
			})
		}
	}
	return tcs
}

// TestHuffGenJpegtranLive runs libjpeg-turbo 3.2.x's jpegtran, named by
// $JPEGTURBO_JPEGTRAN, on encodes of testdata/photo-960x1280.jpg as RGBA
// and gray at four qualities, and of crops at odd sizes: gen must make
// every table jpegtran wrote from the counts of its scan, and the RGBA q75
// tables must be xHuffPhotoCases. Skipped without jpegtran, with another
// release, and in -short mode.
func TestHuffGenJpegtranLive(t *testing.T) {
	path := os.Getenv(encoracle.JpegtranEnv)
	if path == "" {
		t.Skipf("$%s is not set", encoracle.JpegtranEnv)
	}
	if testing.Short() {
		t.Skip("-short")
	}
	if _, err := encoracle.JpegtranVersion(path); errors.Is(err, encoracle.ErrJpegtranVersion) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
	src, err := std.Decode(bytes.NewReader(readFile(t, "../../testdata/photo-960x1280.jpg")))
	if err != nil {
		t.Fatal(err)
	}
	b := src.Bounds()
	rgba := image.NewRGBA(b)
	draw.Draw(rgba, b, src, b.Min, draw.Src)
	gray := image.NewGray(b)
	draw.Draw(gray, b, src, b.Min, draw.Src)
	n := 0
	for _, in := range []struct {
		name string
		m    image.Image
	}{
		{"rgba", rgba},
		{"gray", gray},
		{"rgba333x211", rgba.SubImage(image.Rect(17, 29, 350, 240))},
		{"gray150x103", gray.SubImage(image.Rect(401, 3, 551, 106))},
	} {
		for _, q := range []int{1, 50, 75, 90, 100} {
			prefix := fmt.Sprintf("%s-q%d", in.name, q)
			tcs := xHuffJpegtranCases(t, path, prefix, in.m, q)
			for _, tc := range tcs {
				tb := xHuffGen(tc.Freq[:256])
				xHuffCheck(t, tc.Name, tc.Freq[:256], tb)
				xHuffSame(t, tc.Name, tb, &tc.Table)
				n++
			}
			if prefix != "rgba-q75" {
				continue
			}
			var buf bytes.Buffer
			if err := ljref.WriteTableCases(&buf, tcs); err != nil {
				t.Fatal(err)
			}
			if got := buf.String(); got != strings.TrimPrefix(xHuffPhotoCases, "\n") {
				t.Errorf("xHuffPhotoCases differ from the tables of jpegtran's file; they are:\n%s", got)
			}
		}
	}
	t.Logf("%d tables equal to jpegtran's", n)
}

// FuzzHuffGen checks xHuffCheck's properties on any histogram the bytes
// make, and gen against xHuffRule wherever the port gives a table. The
// first byte picks the width of the counts (1, 2, 4 or 8 bytes, little
// endian, the sign bit cleared: totals far above 1e9 too), whether they
// come as (symbol, count) pairs or one per symbol from 0 on, and a DC-size
// histogram (16 entries) or a full one.
func FuzzHuffGen(f *testing.F) {
	f.Add([]byte{0x00, 1, 1, 2, 2, 3, 3})
	f.Add([]byte{0x04, 1, 1, 1, 1, 1, 1, 1, 1})
	f.Add(append([]byte{0x04}, bytes.Repeat([]byte{7}, 256)...))
	f.Add(append([]byte{0x04}, bytes.Repeat([]byte{7}, 255)...))
	f.Add(append([]byte{0x05}, bytes.Repeat([]byte{0xff, 0x01}, 200)...))
	spec := []byte{0x03}
	for _, p := range [][2]int64{{0x00, 5e8}, {0x01, 5e8}, {0x02, 6e8}, {0x11, 6e8}} {
		spec = append(spec, byte(p[0]))
		spec = binary.LittleEndian.AppendUint64(spec, uint64(p[1]))
	}
	f.Add(spec)
	chain := []byte{0x07}
	for _, c := range xHuffChain(45) {
		chain = binary.LittleEndian.AppendUint64(chain, uint64(c))
	}
	f.Add(chain)
	dc := []byte{0x0c, 1, 0, 0, 0, 2, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}
	f.Add(dc)
	f.Fuzz(func(t *testing.T, data []byte) {
		freq := xHuffFuzzHist(data)
		tb := xHuffGen(freq)
		xHuffCheck(t, "fuzz", freq, tb)
		if ref, _, _, ok := xHuffRule(freq); ok {
			xHuffSame(t, "fuzz", tb, &ref)
		}
	})
}

// xHuffFuzzHist is FuzzHuffGen's histogram of data.
func xHuffFuzzHist(data []byte) []int64 {
	if len(data) == 0 {
		return nil
	}
	mode := data[0]
	data = data[1:]
	width := 1 << (mode & 3)
	freq := make([]int64, 256)
	if mode&8 != 0 {
		freq = freq[:16]
	}
	read := func() int64 {
		var b [8]byte
		copy(b[:], data[:width])
		data = data[width:]
		return int64(binary.LittleEndian.Uint64(b[:]) & math.MaxInt64)
	}
	if mode&4 != 0 {
		for s := 0; s < len(freq) && len(data) >= width; s++ {
			freq[s] = read()
		}
		return freq
	}
	for len(data) > width {
		s := int(data[0]) % len(freq)
		data = data[1:]
		freq[s] = read()
	}
	return freq
}

// xHuffProto is the table generator of the fastest progressive encoder
// prototype (extended-api-v2-research encmap/repo/jpeg/xprog_test.go,
// genOptimal), copied for BenchmarkHuffGen only: a dense search of all 257
// counts per merge and a dense HUFFVAL sort, with libjpeg's tie rules.
func xHuffProto(in *[257]int64) (spec huffmanSpec) {
	freq := *in
	var codesize, others [257]int
	var nb [33]int
	for i := range others {
		others[i] = -1
	}
	freq[256] = 1
	for {
		c1, v := -1, int64(1000000000)
		for i := 0; i <= 256; i++ {
			if freq[i] != 0 && freq[i] <= v {
				v, c1 = freq[i], i
			}
		}
		c2 := -1
		v = 1000000000
		for i := 0; i <= 256; i++ {
			if freq[i] != 0 && freq[i] <= v && i != c1 {
				v, c2 = freq[i], i
			}
		}
		if c2 < 0 {
			break
		}
		freq[c1] += freq[c2]
		freq[c2] = 0
		codesize[c1]++
		for others[c1] >= 0 {
			c1 = others[c1]
			codesize[c1]++
		}
		others[c1] = c2
		codesize[c2]++
		for others[c2] >= 0 {
			c2 = others[c2]
			codesize[c2]++
		}
	}
	for i := 0; i <= 256; i++ {
		if codesize[i] != 0 {
			nb[codesize[i]]++
		}
	}
	for i := 32; i > 16; i-- {
		for nb[i] > 0 {
			j := i - 2
			for nb[j] == 0 {
				j--
			}
			nb[i] -= 2
			nb[i-1]++
			nb[j+1] += 2
			nb[j]--
		}
	}
	i := 16
	for nb[i] == 0 {
		i--
	}
	nb[i]--
	for k := 1; k <= 16; k++ {
		spec.count[k-1] = byte(nb[k])
	}
	for l := 1; l <= 32; l++ {
		for j := 0; j <= 255; j++ {
			if codesize[j] == l {
				spec.value = append(spec.value, byte(j))
			}
		}
	}
	return spec
}

// BenchmarkHuffGen times the 10 tables of a progressive RGBA q75 encode of
// the 960x1280 photo (xHuffPhotoCases, real histograms) per op: gen
// (tables and codes), the port (tables only), the prototype's generator
// (tables only) and the prototype's generator with huffmanLUT.init (tables
// and codes, as the prototype did per scan).
func BenchmarkHuffGen(b *testing.B) {
	tcs := xHuffPhoto(b)
	for _, tc := range tcs {
		if sp := xHuffProto(&tc.Freq); sp.count != [16]uint8(tc.Table.Bits[1:]) || !bytes.Equal(sp.value, tc.Table.Symbols()) {
			b.Fatalf("%s: the prototype's table differs", tc.Name)
		}
	}
	b.Run("impl=gen", func(b *testing.B) {
		b.ReportAllocs()
		var tb xHuffTable
		for b.Loop() {
			for i := range tcs {
				tb.gen(tcs[i].Freq[:256])
			}
		}
	})
	b.Run("impl=ljref", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for i := range tcs {
				if _, _, err := ljref.GenOptimalTable(tcs[i].Freq); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
	b.Run("impl=proto", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for i := range tcs {
				xHuffProto(&tcs[i].Freq)
			}
		}
	})
	b.Run("impl=proto+lut", func(b *testing.B) {
		b.ReportAllocs()
		var lut huffmanLUT
		for b.Loop() {
			for i := range tcs {
				lut.init(xHuffProto(&tcs[i].Freq))
			}
		}
	})
}
