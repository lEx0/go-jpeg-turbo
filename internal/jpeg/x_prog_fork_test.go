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
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"testing"
)

// The G6 sentinel (docs/extended-api.md §8.3, §11). The serial kernels of
// the extended decoder (x_prog_kern.go, track PD1) are forks of core
// functions: xScanProg copies decScanProg, xBlockACRefine copies
// decBlockACRefine, and xScanProg inlines decBlockDCRefine. A fix to an
// original that does not reach its fork would make jpegdec differ from
// jpeg.Decode only on the inputs the fix is about, which the oracles may
// not have, so a change to an original fails this test until someone has
// looked at the forks and recorded the new sum here.
var xForkOriginals = []struct {
	file, name, sum string
}{
	{"decode_scan.go", "decScanProg", "3e06387c43d9ede47e22a99fa17709d8c8f57584f2d3080fcae22ed47cf5c530"},
	{"decode_progressive.go", "decBlockACRefine", "1c8973f7d11640f8d72d770732039de00a5d0c35707350abdde4329688c0bc77"},
	{"decode_progressive.go", "decBlockDCRefine", "e56f2fe716313578b04f55892372826455ea66dc0d60e53acd70a4b6410ddb06"},
}

// xFuncSum returns the SHA-256 of function name of file as go/printer
// prints it without comments, blank lines removed: a change to comments or
// to the blank lines between statements does not change the sum.
func xFuncSum(tb testing.TB, file, name string) string {
	tb.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
	if err != nil {
		tb.Fatal(err)
	}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name.Name != name {
			continue
		}
		var buf bytes.Buffer
		cfg := printer.Config{Mode: printer.UseSpaces | printer.TabIndent, Tabwidth: 8}
		if err := cfg.Fprint(&buf, fset, fd); err != nil {
			tb.Fatal(err)
		}
		var text []byte
		for line := range bytes.Lines(buf.Bytes()) {
			if len(bytes.TrimSpace(line)) != 0 {
				text = append(text, line...)
			}
		}
		sum := sha256.Sum256(text)
		return hex.EncodeToString(sum[:])
	}
	tb.Fatalf("%s has no function %s", file, name)
	return ""
}

func TestXForkSentinel(t *testing.T) {
	for _, o := range xForkOriginals {
		if got := xFuncSum(t, o.file, o.name); got != o.sum {
			t.Errorf("%s (%s) has changed: sha256 %s, recorded %s.\n"+
				"The serial kernels of x_prog_kern.go fork it (see xForkOriginals): port the change to them, "+
				"or check that it does not apply, then record the new sum in x_prog_fork_test.go.",
				o.name, o.file, got, o.sum)
		}
	}
}
