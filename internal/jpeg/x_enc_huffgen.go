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

// The table generator below computes what jpeg_gen_optimal_table of
// libjpeg-turbo 3.2.0 (src/jchuff.c, lines 930-1091 at tag 3.2.0) computes.
// Changes from the C code: the merge loop is another algorithm with the
// same result (see xHuffTable.gen); where the C code's merge ends with more
// than one tree, the counts are halved and the merge runs again (§6.3 of
// docs/extended-api.md); codes longer than MAX_CLEN are shortened instead
// of failing; the code-length counters are int32, not UINT8; negative
// counts count as 0; and the codes of the symbols are derived too. That
// file carries:
//
//	This file was part of the Independent JPEG Group's software:
//	Copyright (C) 1991-1997, Thomas G. Lane.
//	Lossless JPEG Modifications:
//	Copyright (C) 1999, Ken Murchison.
//	libjpeg-turbo Modifications:
//	Copyright (C) 2009-2011, 2014-2016, 2018-2026, D. R. Commander.
//	Copyright (C) 2015, Matthieu Darbois.
//	Copyright (C) 2018, Matthias Räncker.
//	Copyright (C) 2020, Arm Limited.
//	Copyright (C) 2022, Felix Hanau.
//	For conditions of distribution and use, see the accompanying README.ijg
//	file.
//
// This software is based in part on the work of the Independent JPEG Group.
// README.ijg is in the root of this repository, and NOTICE reproduces the
// IJG license.

package jpeg

import "slices"

// Optimal Huffman tables for the progressive encoder (docs/extended-api.md
// §6.3, "Tables" and "Huge counts"). Every scan that codes symbols gets
// tables built from its own symbol counts, and from the SOF2 marker on the
// file must equal what jpegtran 3.2.0 writes, so the tables must be
// exactly libjpeg-turbo 3.2.0's: Huffman's procedure with the pseudo-symbol
// 256 of count 1 (it keeps the all-ones code unused), ties broken towards
// the larger symbol, the 1e9 sentinels of the merge loop, the Annex K.2
// adjustment of the code lengths to at most 16 bits, and HUFFVAL ordered by
// the code lengths before that adjustment, then by symbol. internal/ljref
// holds a literal port of the C function, against which the tests hold
// this one (C-E6).

// xHuffSentinel is the sentinel of libjpeg-turbo 3.2.0's merge loop
// (jchuff.c:982-983, :1007): a tree whose count exceeds it is never picked
// as one of the two smallest, so it is never merged again. This is the
// literal of the C code, not a limit of the int64 counts.
const xHuffSentinel = 1000000000

// xHuffMaxDepth bounds the depth of the trees that gen builds before
// Annex K.2 shortens their codes. Every merge takes two trees whose counts
// are at most xHuffSentinel, so the root's count is at most 2e9, and a tree
// of height h built by Huffman's procedure from counts of at least 1
// weighs at least the Fibonacci number F(h+2) (the sibling of a child of
// height h-1 weighs at least that child's heavier child): F(47) > 2e9, so
// h ≤ 44. libjpeg stops with JERR_HUFF_CLEN_OVERFLOW above 32 (MAX_CLEN);
// gen shortens such codes like any other (see gen).
const xHuffMaxDepth = 44

// xHuffTable is a Huffman table of one class (DC or AC) that gen built
// from symbol counts: the contents of its DHT segment and the code of
// every symbol. The zero value has no code.
type xHuffTable struct {
	// count[l-1] is the number of codes of length l (BITS).
	count [16]uint8
	// n is the number of symbols with a code; vals[:n] lists them in code
	// order (HUFFVAL).
	n    int
	vals [256]uint8
	// lut[s] is the code of symbol s in huffmanLUT's layout: the length
	// (1..16) in the high 8 bits and the code in the low 24 bits, 0 for a
	// symbol without code. gen clears only the entries of vals[:n], so
	// lut must not hold codes of other symbols.
	lut [256]uint32
}

// spec returns the table as xWriteDHT writes it. Its value slice aliases
// t, which must not change while the spec is in use.
func (t *xHuffTable) spec() huffmanSpec {
	return huffmanSpec{count: t.count, value: t.vals[:t.n]}
}

// encEntries sets dst[s], for every symbol s < len(dst), to the code of s
// in encHuff's layout (encode_huff.go): the code shifted left by s&15, the
// size of the value bits that follow a DC or AC symbol, and the length of
// the code plus s&15 in the high 32 bits, so that a symbol and its value v
// are entry&0xffffffff | v, entry>>32 bits long. Symbols without a code
// have length 0, as in encBuildHuff. dst is a DC table of 16 entries
// (encHuff.dc) or an AC table of 256 (encHuff.ac); the EOBn symbols of a
// progressive AC scan (n<<4, n = 1..14) are followed by n bits that this
// layout does not count.
func (t *xHuffTable) encEntries(dst []uint64) {
	for s := range dst {
		c := t.lut[uint8(s)]
		v := uint(s & 15)
		dst[s] = uint64(c&0xffffff)<<v | uint64(c>>24+uint32(v))<<32
	}
}

// gen builds the optimal table for the counts freq[s] of the symbols s <
// len(freq) ≤ 256, as libjpeg-turbo 3.2.0's jpeg_gen_optimal_table does:
// every symbol with a positive count gets a code of at most 16 bits, the
// others none, and no code is all ones. A negative count is taken as 0
// (statistics never make one).
//
// Wherever the C function makes a table that libjpeg can code with, gen
// makes the same: the C code's merge loop never merges a tree whose count
// exceeds 1e9 (xHuffSentinel) and then ends with several trees and a table
// libjpeg rejects (JERR_BAD_HUFF_TABLE or a missing code). In that case gen
// halves every count, rounding up so that none becomes 0, and runs again
// until one tree is left (§6.3 "Huge counts"); such counts take more than
// 1e9 symbols in one scan. gen also builds a table where libjpeg stops
// with JERR_HUFF_CLEN_OVERFLOW, on counts that grow like the Fibonacci
// numbers (from a total of about 1.5e7): it shortens codes longer than 32
// bits with Annex K.2's procedure, as it does those of 17 to 32 bits. The
// C code's uint8 length counters, which wrap only with 255 or 256 symbols
// (JPEG tables have at most 176), are int32 here.
//
// The merge differs from the C code's, which searches all trees for the
// two smallest counts at each step (O(n²) for n symbols): gen sorts the
// symbols with a positive count once and keeps the merged trees in a
// second queue, in the order they are made (the two-queue Huffman
// construction, O(n log n)). It merges the same trees in the same order:
// both pick the two smallest by count, then larger index first, where a
// merged tree keeps the index of the first of the two trees it joins in
// that order (c1 in the C code), and the queue of merged trees is in that
// order (see xHuffMerge). The code lengths are the depths of the leaves in the
// final tree, which is what the C code's codesize counts. The input is
// read once, without a branch on the counts, so that the cost of the
// 256-entry histograms of AC tables, mostly zeros, stays low.
func (t *xHuffTable) gen(freq []int64) {
	if len(freq) > 256 {
		panic("jpeg: Huffman counts of more than 256 symbols")
	}
	var (
		// The symbols with a positive count, in increasing order: the
		// leaves of the tree, with the pseudo-symbol 256 after them.
		syms [256]uint8
		// The leaves' keys for xHuffMerge.
		keys [258]uint64
		// depth[s] is the code length of leaf s before Annex K.2 (the
		// rest is xHuffMerge's).
		depth [513]uint8
	)
	n, top := 0, int64(0)
	for s, c := range freq {
		// Without a branch: a slot is kept only for a positive count.
		syms[n] = uint8(s)
		keys[n] = xHuffKey(c, s)
		top = max(top, c)
		inc := 0
		if c > 0 {
			inc = 1
		}
		n += inc
	}
	keys[n] = xHuffKey(1, 256)
	if top > xHuffSentinel || !xHuffMerge(&keys, n+1, &depth) {
		xHuffHalve(freq, syms[:n], &depth)
	}

	// The number of leaves of each length, and the start in HUFFVAL of
	// each length's symbols (bit_pos), before Annex K.2.
	var bits, pos [xHuffMaxDepth + 1]int32
	bits[depth[256]]++
	maxLen := int(depth[256])
	for _, s := range syms[:n] {
		d := depth[s]
		bits[d]++
		maxLen = max(maxLen, int(d))
	}
	p := int32(0)
	for l := 1; l <= maxLen; l++ {
		pos[l] = p
		p += bits[l]
	}

	// Annex K.2, Figure K.3: the longest codes come in pairs; one of a
	// pair takes the prefix one bit shorter, and a code of the next
	// shorter length in use becomes the prefix of the other and of the
	// code it displaces. The C code starts at MAX_CLEN, where the counts
	// above maxLen are all 0.
	for i := maxLen; i > 16; i-- {
		for bits[i] > 0 {
			j := i - 2
			for bits[j] == 0 {
				j--
			}
			bits[i] -= 2
			bits[i-1]++
			bits[j+1] += 2
			bits[j]--
		}
	}
	// The pseudo-symbol has the longest code (it is merged first, and the
	// first two trees merged end deepest), so its slot is the last one of
	// the longest length left after the adjustment.
	i := 16
	for bits[i] == 0 {
		i--
	}
	bits[i]--
	for l := 1; l <= 16; l++ {
		t.count[l-1] = uint8(bits[l])
	}

	// HUFFVAL in the order of the lengths before the adjustment, then of
	// the symbols (Annex K.2 sorts before it adjusts). The pseudo-symbol
	// takes no place: its length is the longest, so it would come last.
	// codes sets only the entries of the symbols coded now: clear those
	// of the previous table first.
	for _, s := range t.vals[:t.n] {
		t.lut[s] = 0
	}
	for _, s := range syms[:n] {
		d := depth[s]
		t.vals[pos[d]] = s
		pos[d]++
	}
	t.n = n
	t.codes()
}

// codes sets t.lut from t.count and t.vals as Annex C assigns the codes
// (and huffmanLUT.init does, without allocating). The entries of the
// symbols without a code must be 0 already.
func (t *xHuffTable) codes() {
	code, k := uint32(0), 0
	for l := range t.count {
		size := uint32(l+1) << 24
		for range t.count[l] {
			t.lut[t.vals[k]] = size | code
			code++
			k++
		}
		code <<= 1
	}
}

// A tree of the merge is a key: its count above xHuffIdxBits bits that
// hold its index inverted, so that of two trees of the same count the one
// with the larger index sorts first. A leaf's index is its symbol (256 for
// the pseudo-symbol), which also names it for xHuffMerge's depths; a
// merged tree's index is that of the one of the two trees it joins whose
// key is smaller (c1 in the C code). Two live trees never share an index, so keys are
// distinct. Counts of up to 2·xHuffSentinel fit.
const xHuffIdxBits = 9

func xHuffKey(count int64, sym int) uint64 {
	return uint64(count)<<xHuffIdxBits | uint64(1<<xHuffIdxBits-1-sym)
}

// xHuffMerge runs Huffman's procedure on the n leaves keys[:n] (every count
// at most xHuffSentinel; one leaf is the pseudo-symbol) as
// jpeg_gen_optimal_table's loop does, and sets depth[s] to the code length
// of the leaf of symbol s. It reports false, as soon as it knows, when the
// loop would end with more than one tree: a merged count above the
// sentinel would be left out of later merges. It sorts keys[:n] and
// overwrites keys[n].
//
// The leaves are sorted once; the merged trees queue in the order they
// are made, which is their key order: a merge produces a count at least
// the previous one's, and if two merges A, then B, produce the same count
// c, the four trees they join each weigh c/2 (B's trees weigh at least
// A's, and A's are the two smallest), so all were candidates when A was
// made (a tree made after A weighs at least c), A took the two with the
// larger indexes, and A's index, that of the larger of its two, exceeds
// B's. Merged trees are numbered from 257 in the order they are made,
// which is their place in the queue: only the last merge may exceed the
// sentinel without failing.
func xHuffMerge(keys *[258]uint64, n int, depth *[513]uint8) bool {
	const none = ^uint64(0)
	slices.Sort(keys[:n])
	keys[n] = none
	var (
		merged [257]uint64
		parent [513]uint16 // by leaf symbol or merged tree number
	)
	merged[0] = none
	i1, i2, n2 := 0, 0, 0
	for {
		// The two smallest trees, a and b: c1 and c2 of the C code.
		var a, b uint64
		var ia, ib int
		if merged[i2] < keys[i1] {
			a, ia = merged[i2], 257+i2
			i2++
		} else {
			a, ia = keys[i1], 1<<xHuffIdxBits-1-int(keys[i1]&(1<<xHuffIdxBits-1))
			i1++
		}
		if a == none {
			break
		}
		if merged[i2] < keys[i1] {
			b, ib = merged[i2], 257+i2
			i2++
		} else {
			b, ib = keys[i1], 1<<xHuffIdxBits-1-int(keys[i1]&(1<<xHuffIdxBits-1))
			i1++
		}
		if b == none {
			break
		}
		parent[ia] = uint16(257 + n2)
		parent[ib] = uint16(257 + n2)
		c := a>>xHuffIdxBits + b>>xHuffIdxBits
		if c > xHuffSentinel && (keys[i1] != none || merged[i2] != none) {
			return false
		}
		merged[n2] = c<<xHuffIdxBits | a&(1<<xHuffIdxBits-1)
		n2++
		merged[n2] = none
	}
	// Parents are made after their children: the depths of the merged
	// trees come in decreasing order from the root's 0, then the leaves'.
	root := 257 + n2 - 1
	if n2 == 0 {
		root = 256 // the pseudo-symbol alone
	}
	depth[root] = 0
	for id := root - 1; id >= 257; id-- {
		depth[id] = depth[parent[id]] + 1
	}
	for _, k := range keys[:n] {
		s := 1<<xHuffIdxBits - 1 - int(k&(1<<xHuffIdxBits-1))
		if s != root {
			depth[s] = depth[parent[s]] + 1
		}
	}
	return true
}

// xHuffHalve is gen's rule for counts above the sentinel (§6.3): it halves
// the counts of syms, rounding up, and runs the merge again, until the
// merge completes, and sets depth as xHuffMerge does.
func xHuffHalve(freq []int64, syms []uint8, depth *[513]uint8) {
	var (
		w    [256]int64
		keys [258]uint64
	)
	for k, s := range syms {
		w[k] = freq[s]
	}
	for {
		top := int64(0)
		for k := range syms {
			w[k] -= w[k] >> 1
			top = max(top, w[k])
		}
		if top > xHuffSentinel {
			continue // a leaf that no merge takes: the merge fails
		}
		for k, s := range syms {
			keys[k] = xHuffKey(w[k], int(s))
		}
		keys[len(syms)] = xHuffKey(1, 256)
		if xHuffMerge(&keys, len(syms)+1, depth) {
			return
		}
	}
}
