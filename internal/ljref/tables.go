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
	"bufio"
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// TableCase is a symbol histogram and the table jpegtran wrote for it: a
// line of testdata/jpegenc/tables.txt, which _tools/progoracle fills with
// the tables of the golden files that needed Annex K.2 length limiting, so
// that the table generators are held against jpegtran in CI too.
type TableCase struct {
	Name  string // where the table comes from: case ID, scan, class and id
	Class int    // 0 DC, 1 AC
	Freq  [257]int64
	Table Table
}

// WriteTableCases writes the cases, one per line, sorted by name:
//
//	name class sym:count,... bits vals
//
// with symbols in two hex digits, bits the 16 counts of code lengths 1..16
// and vals the symbols in code order, both in hex.
func WriteTableCases(w io.Writer, tcs []TableCase) error {
	tcs = slices.Clone(tcs)
	slices.SortFunc(tcs, func(a, b TableCase) int { return strings.Compare(a.Name, b.Name) })
	var b bytes.Buffer
	for _, tc := range tcs {
		var counts []string
		for sym, n := range tc.Freq[:256] {
			if n != 0 {
				counts = append(counts, fmt.Sprintf("%02x:%d", sym, n))
			}
		}
		fmt.Fprintf(&b, "%s %d %s %s %s\n", tc.Name, tc.Class, strings.Join(counts, ","),
			hex.EncodeToString(tc.Table.Bits[1:]), hex.EncodeToString(tc.Table.Symbols()))
	}
	_, err := w.Write(b.Bytes())
	return err
}

// ReadTableCases parses what WriteTableCases writes; lines starting with #
// are comments.
func ReadTableCases(r io.Reader) ([]TableCase, error) {
	var tcs []TableCase
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		bad := func(what string) error { return fmt.Errorf("ljref: table case line %d: bad %s", n, what) }
		if len(f) != 5 {
			return nil, bad("field count")
		}
		tc := TableCase{Name: f[0]}
		var err error
		if tc.Class, err = strconv.Atoi(f[1]); err != nil || tc.Class < 0 || tc.Class > 1 {
			return nil, bad("class")
		}
		for kv := range strings.SplitSeq(f[2], ",") {
			k, v, ok := strings.Cut(kv, ":")
			sym, err1 := strconv.ParseUint(k, 16, 8)
			cnt, err2 := strconv.ParseInt(v, 10, 64)
			if !ok || len(k) != 2 || err1 != nil || err2 != nil || cnt <= 0 || tc.Freq[sym] != 0 {
				return nil, bad("count " + strconv.Quote(kv))
			}
			tc.Freq[sym] = cnt
		}
		bits, err := hex.DecodeString(f[3])
		if err != nil || len(bits) != 16 {
			return nil, bad("bits")
		}
		copy(tc.Table.Bits[1:], bits)
		vals, err := hex.DecodeString(f[4])
		if err != nil || len(vals) != tc.Table.Len() {
			return nil, bad("vals")
		}
		copy(tc.Table.Huffval[:], vals)
		tcs = append(tcs, tc)
	}
	return tcs, sc.Err()
}
