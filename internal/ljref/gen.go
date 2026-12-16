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

// This file is a Go translation of jpeg_gen_optimal_table and of the table
// checks of jpeg_make_c_derived_tbl from libjpeg-turbo 3.2.0, src/jchuff.c
// (lines 930-1091 and 219-310 at tag 3.2.0), whose header reads:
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
// The README.ijg it refers to is libjpeg-turbo 3.2.0's, unaltered, in the
// root of this repository, and the NOTICE file reproduces the IJG license.
// Changes from the C code: it is translated to Go; errors are returned
// instead of ERREXIT; the frequency array is taken by value instead of
// being clobbered; the spots where the C code would index out of bounds, on
// inputs no JPEG coder produces, return an error instead; and bit_pos[0],
// which the C code leaves uninitialized, is 0 (see GenOptimalTable).

// Package ljref holds test references for the progressive encoder of
// docs/extended-api.md: a literal port of libjpeg-turbo 3.2.0's optimal
// Huffman table generator (C-E6), the table checks libjpeg applies before it
// codes with a table, and a coefficient and symbol decoder of Huffman-coded
// JPEG files that recovers, scan by scan, the histograms libjpeg built its
// tables from. Only tests and test tools use it; the drop-in code (jpeg/,
// internal/jpeg and the packages they import) never imports it.
//
// The port is deliberately literal, quirks included: the 1e9 sentinels of
// the merge loop, the pseudo-symbol 256, the tie rule (the larger symbol
// index wins), the Annex K.2 length limiting and the uint8 code-length
// counters. A faster or cleaner generator belongs to the encoder (PE1),
// which this package checks.
package ljref

import "errors"

// maxClen is MAX_CLEN: the longest code length the pure Huffman procedure
// may assign before the Annex K.2 adjustment shortens it to 16.
const maxClen = 32

// The sentinels of the merge loop (jchuff.c:982-983, :1007). A count above
// sentinelSearch is never picked as one of the two smallest, and a merged
// node is marked with sentinelMerged, which is never picked again either.
// They are libjpeg's int literals, not limits of the int64 counts: a node
// whose count exceeds 1e9 is simply left out of later merges, so very large
// histograms end with more than one tree (see Stats.Complete).
const (
	sentinelSearch = 1000000000
	sentinelMerged = 1000000001
)

// Table is a JHUFF_TBL as jpeg_gen_optimal_table fills it: Bits[l] is the
// number of codes of length l (Bits[0] is unused by JPEG and stays 0 for any
// nonempty histogram) and Huffval lists the symbols in code order. These are
// exactly the bytes of a DHT segment's table, after its Tc/Th byte.
type Table struct {
	Bits    [17]uint8
	Huffval [256]uint8
}

// Len is the number of symbols that have a code: the sum of Bits[1..16].
func (t *Table) Len() int {
	n := 0
	for l := 1; l <= 16; l++ {
		n += int(t.Bits[l])
	}
	return n
}

// Symbols returns the coded symbols in code order (a slice of Huffval).
func (t *Table) Symbols() []uint8 {
	return t.Huffval[:min(t.Len(), len(t.Huffval))]
}

// Stats describes a run of jpeg_gen_optimal_table's merge loop.
type Stats struct {
	// NonZero is the number of symbols with a nonzero count, the
	// pseudo-symbol 256 included (it always has count 1).
	NonZero int
	// Merges is the number of times the loop merged two trees.
	Merges int
	// MaxCodeSize is the longest code length the pure Huffman procedure
	// assigned, before the Annex K.2 adjustment.
	MaxCodeSize int
}

// Complete reports whether the merge loop built a single tree, as it always
// does when the counts sum to at most 1e9. Otherwise a count above the
// sentinel kept some trees apart: the code lengths are over-subscribed or a
// counted symbol has none, libjpeg stops with JERR_BAD_HUFF_TABLE or
// JERR_HUFF_MISSING_CODE, and the table GenOptimalTable returns is only what
// the C code would compute (the encoder must not use it; §6.3 "Huge counts").
func (s Stats) Complete() bool { return s.Merges == s.NonZero-1 }

// Errors of GenOptimalTable and MakeCDerivedTbl. The first two are libjpeg's
// own errors; the last two mark inputs on which the C code has undefined
// behaviour, so the port refuses them instead of inventing a result.
var (
	// ErrHuffClenOverflow is JERR_HUFF_CLEN_OVERFLOW: the pure Huffman
	// procedure assigned a code longer than MAX_CLEN (32) bits. Counts that
	// grow like the Fibonacci numbers reach it with totals from 1.5e7 on.
	ErrHuffClenOverflow = errors.New("ljref: Huffman code size table overflow (JERR_HUFF_CLEN_OVERFLOW)")
	// ErrBadHuffTable is JERR_BAD_HUFF_TABLE, from MakeCDerivedTbl.
	ErrBadHuffTable = errors.New("ljref: bogus Huffman table definition (JERR_BAD_HUFF_TABLE)")
	// ErrUndefined reports an input on which jpeg_gen_optimal_table would
	// index an array out of bounds; it needs a histogram no JPEG coder
	// produces (see GenOptimalTable).
	ErrUndefined = errors.New("ljref: jpeg_gen_optimal_table would index out of bounds on this histogram")
)

// GenOptimalTable is jpeg_gen_optimal_table (libjpeg-turbo 3.2.0,
// jchuff.c:930-1091): it builds the table libjpeg writes for the symbol
// counts freq[0..255]. freq[256] is ignored: libjpeg sets it to 1 (the
// pseudo-symbol that keeps the all-ones code unused). Counts are int64 as
// C's long is on the 64-bit Unix systems jpegtran runs on here.
//
// The result is libjpeg's table whenever err is nil and st.Complete() is
// true. Where the C code would index outside an array, GenOptimalTable
// returns ErrUndefined: a length-limiting step or the pseudo-symbol's
// removal that finds no shorter code (bits[-1]), and a symbol whose code
// would land past huffval[255]. The removal reads bits[-1] when every
// counter is zero, which the UINT8 counters below allow: 255 real symbols
// with equal counts and the pseudo-symbol make a complete tree of 256
// leaves of length 8, and bits[8] wraps to 0. The other two spots need
// lengths that no merge of up to 257 leaves has produced in the tests. The
// guards only keep the port from panicking where C is undefined.
//
// One more C detail is kept on purpose: the per-length counters are UINT8,
// so 256 symbols of one length wrap to 0. That needs 255 or 256 real
// symbols, which no JPEG table has (at most 176): with 256 the table ends
// up with no codes, with 255 equal counts C reads bits[-1] (ErrUndefined
// here). TestGenUint8Wrap shows both. Up to 254 real symbols, 255 leaves
// cannot fill a length to 256.
func GenOptimalTable(freq [257]int64) (t Table, st Stats, err error) {
	var (
		// bits[k] = # of symbols with code length k. The C array has
		// MAX_CLEN + 2 entries (a GCC -Wstringop-overflow workaround).
		bits [maxClen + 2]uint8
		// bitPos[k] = # of symbols with smaller code length. bit_pos[0] is
		// never set in C; it is read only for a symbol that no merge
		// reached (code length 0), which happens only when !st.Complete().
		bitPos   [maxClen + 1]int
		codesize [257]int // codesize[k] = code length of symbol k
		nzIndex  [257]int // index of nonzero symbol in the original freq array
		others   [257]int // next symbol in current branch of tree
	)

	// This algorithm is explained in section K.2 of the JPEG standard.
	for i := range others {
		others[i] = -1 // init links to empty
	}

	// Make sure 256 has a nonzero count. Including the pseudo-symbol 256 in
	// the Huffman procedure guarantees that no real symbol is given
	// code-value of all ones, because 256 will be placed last in the largest
	// codeword category.
	freq[256] = 1

	// Group nonzero frequencies together so we can more easily find the
	// smallest. (The C code compacts freq in place; so does this copy.)
	numNZ := 0
	for i := 0; i < 257; i++ {
		if freq[i] != 0 {
			nzIndex[numNZ] = i
			freq[numNZ] = freq[i]
			numNZ++
		}
	}
	st.NonZero = numNZ

	// Huffman's basic algorithm to assign optimal code lengths to symbols.
	for {
		// Find the two smallest nonzero frequencies; set c1, c2 = their
		// symbols. In case of ties, take the larger symbol number. Since
		// the nonzero symbols are grouped together, checking for zero
		// symbols is not necessary.
		c1, c2 := -1, -1
		v, v2 := int64(sentinelSearch), int64(sentinelSearch)
		for i := 0; i < numNZ; i++ {
			if freq[i] <= v2 {
				if freq[i] <= v {
					c2 = c1
					v2 = v
					v = freq[i]
					c1 = i
				} else {
					v2 = freq[i]
					c2 = i
				}
			}
		}

		// Done if we've merged everything into one frequency.
		if c2 < 0 {
			break
		}

		// Else merge the two counts/trees. The merged-away count is set to
		// a very high value instead of zero, so zero need not be checked.
		freq[c1] += freq[c2]
		freq[c2] = sentinelMerged
		st.Merges++

		// Increment the codesize of everything in c1's tree branch.
		codesize[c1]++
		for others[c1] >= 0 {
			c1 = others[c1]
			codesize[c1]++
		}

		others[c1] = c2 // chain c2 onto c1's tree branch

		// Increment the codesize of everything in c2's tree branch.
		codesize[c2]++
		for others[c2] >= 0 {
			c2 = others[c2]
			codesize[c2]++
		}
	}

	// Now count the number of symbols of each code length.
	for i := 0; i < numNZ; i++ {
		// The JPEG standard seems to think that this can't happen, but
		// libjpeg is paranoid, and so is the port.
		if codesize[i] > maxClen {
			return t, st, ErrHuffClenOverflow
		}
		st.MaxCodeSize = max(st.MaxCodeSize, codesize[i])
		bits[codesize[i]]++ // UINT8: wraps at 256 as in C
	}

	// Count the number of symbols with a length smaller than i bits, so the
	// symbol table can be built more efficiently. This includes the
	// pseudo-symbol 256, but since it is the last symbol, it does not
	// affect the table.
	p := 0
	for i := 1; i <= maxClen; i++ {
		bitPos[i] = p
		p += int(bits[i])
	}

	// JPEG doesn't allow symbols with code lengths over 16 bits, so if the
	// pure Huffman procedure assigned any such lengths, the coding must be
	// adjusted (Annex K.2, Figure K.3): since symbols are paired for the
	// longest Huffman code, they are removed from this length category two
	// at a time. The prefix for the pair (which is one bit shorter) is
	// allocated to one of the pair; then, skipping the BITS entry for that
	// prefix length, a code word from the next shortest nonzero BITS entry
	// is converted into a prefix for two code words one bit longer.
	i := maxClen
	for ; i > 16; i-- {
		for bits[i] > 0 {
			j := i - 2 // find length of new prefix to be used
			for j >= 0 && bits[j] == 0 {
				j--
			}
			if j < 0 {
				return t, st, ErrUndefined // C reads bits[-1]
			}

			bits[i] -= 2   // remove two symbols
			bits[i-1]++    // one goes in this length
			bits[j+1] += 2 // two new symbols in this length
			bits[j]--      // symbol of this length is now a prefix
		}
	}

	// Remove the count for the pseudo-symbol 256 from the largest codelength.
	for i >= 0 && bits[i] == 0 { // find largest codelength still in use
		i--
	}
	if i < 0 {
		return t, st, ErrUndefined // C reads bits[-1]
	}
	bits[i]--

	// Return final symbol counts (only for lengths 0..16).
	copy(t.Bits[:], bits[:17])

	// Return a list of the symbols sorted by code length. The code-length
	// changes made above are not considered, as in Annex K.2.
	for i := 0; i < numNZ-1; i++ {
		k := bitPos[codesize[i]]
		if k >= len(t.Huffval) {
			return t, st, ErrUndefined // C writes past htbl->huffval
		}
		t.Huffval[k] = uint8(nzIndex[i])
		bitPos[codesize[i]]++
	}
	return t, st, nil
}

// Derived is a c_derived_tbl: the code and code length of every symbol,
// indexed by symbol value. Size 0 means the symbol has no code.
type Derived struct {
	Code [256]uint32
	Size [256]uint8
}

// MakeCDerivedTbl is jpeg_make_c_derived_tbl (jchuff.c:219-310) for a
// lossy-mode table: it derives the codes of t as Annex C (Figures C.1-C.3)
// does and returns ErrBadHuffTable where libjpeg stops with
// JERR_BAD_HUFF_TABLE: more than 256 codes, a code length that cannot hold
// its codes without the all-ones code (an over-subscribed or reserved-code
// table), a DC symbol above 15, or a duplicated symbol.
func MakeCDerivedTbl(t *Table, isDC bool) (*Derived, error) {
	var (
		huffsize [257]int
		huffcode [257]uint32
		d        Derived
	)

	// Figure C.1: make table of Huffman code length for each symbol.
	p := 0
	for l := 1; l <= 16; l++ {
		i := int(t.Bits[l])
		if p+i > 256 { // protect against table overrun
			return nil, ErrBadHuffTable
		}
		for ; i > 0; i-- {
			huffsize[p] = l
			p++
		}
	}
	huffsize[p] = 0
	lastp := p

	// Figure C.2: generate the codes themselves. The counts must also
	// represent a legal Huffman code tree: after the codes of a length, the
	// next code must still fit in that many bits, since no code is allowed
	// to be all ones.
	code := uint32(0)
	si := huffsize[0]
	p = 0
	for huffsize[p] != 0 {
		for huffsize[p] == si {
			huffcode[p] = code
			p++
			code++
		}
		if int64(code) >= int64(1)<<si {
			return nil, ErrBadHuffTable
		}
		code <<= 1
		si++
	}

	// Figure C.3: generate encoding tables, indexed by symbol value, and
	// check for out-of-range and duplicated symbols: 0..255 for AC, 0..15
	// for DC in lossy mode.
	maxsymbol := 255
	if isDC {
		maxsymbol = 15
	}
	for p := 0; p < lastp; p++ {
		i := int(t.Huffval[p])
		if i > maxsymbol || d.Size[i] != 0 {
			return nil, ErrBadHuffTable
		}
		d.Code[i] = huffcode[p]
		d.Size[i] = uint8(huffsize[p])
	}
	return &d, nil
}
