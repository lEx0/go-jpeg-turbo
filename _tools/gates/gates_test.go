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

package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const testModule = "github.com/lEx0/go-jpeg-turbo"

// asmBase and asmNew are go build -gcflags=-S's output for one function,
// as go1.27 prints it on arm64, from two checkouts: the codec before and
// after phase 0's move, in other directories, at other lines, with other
// static temporaries.
const asmBase = "# github.com/lEx0/go-jpeg-turbo/jpeg\n" +
	"github.com/lEx0/go-jpeg-turbo/jpeg.decNonZero STEXT size=16 align=0x0 args=0x8 locals=0x0 funcid=0x0 leaf\n" +
	"\t0x0000 00000 (/a/jpeg/decode_progressive.go:206)\tTEXT\tgithub.com/lEx0/go-jpeg-turbo/jpeg.decNonZero(SB), LEAF|NOFRAME|ABIInternal, $0-8\n" +
	"\t0x0000 00000 (/a/jpeg/decode_progressive.go:209)\tMOVD\t$github.com/lEx0/go-jpeg-turbo/jpeg..stmp_12(SB), R3\n" +
	"\t0x0004 00004 (/a/jpeg/decode_progressive.go:208)\tBLT\t12\n" +
	"\t0x0008 00008 (/a/jpeg/decode_progressive.go:208)\tCBZ\tR1, 4\n" +
	"\t0x000c 00012 (/a/jpeg/decode_progressive.go:212)\tRET\t(R30)\n" +
	"\t0x0000 03 00 00 90 6b fe ff 54 e0 03 01 aa c0 03 5f d6  ....k.....T...._.\n" +
	"\trel 0+8 t=R_ADDRARM64 github.com/lEx0/go-jpeg-turbo/jpeg..stmp_12+0\n" +
	"go:cuinfo.producer.github.com/lEx0/go-jpeg-turbo/jpeg SDWARFCUINFO dupok size=0\n" +
	"\t0x0000 2d 4e  -N\n"

const asmNew = "# github.com/lEx0/go-jpeg-turbo/internal/jpeg\n" +
	"github.com/lEx0/go-jpeg-turbo/internal/jpeg.decNonZero STEXT size=16 align=0x0 args=0x8 locals=0x0 funcid=0x0 leaf\n" +
	"\t0x0000 00000 (/b c/internal/jpeg/decode_progressive.go:306)\tTEXT\tgithub.com/lEx0/go-jpeg-turbo/internal/jpeg.decNonZero(SB), LEAF|NOFRAME|ABIInternal, $0-8\n" +
	"\t0x0000 00000 (/b c/internal/jpeg/decode_progressive.go:309)\tMOVD\t$github.com/lEx0/go-jpeg-turbo/internal/jpeg..stmp_40(SB), R3\n" +
	"\t0x0004 00004 (/b c/internal/jpeg/decode_progressive.go:308)\tBLT\t12\n" +
	"\t0x0008 00008 (/b c/internal/jpeg/decode_progressive.go:308)\tCBZ\tR1, 4\n" +
	"\t0x000c 00012 (/b c/internal/jpeg/decode_progressive.go:312)\tRET\t(R30)\n" +
	"\t0x0000 03 00 00 90 6b fe ff 54 e0 03 01 aa c0 03 5f d6  ....k.....T...._.\n" +
	"\trel 0+8 t=R_ADDRARM64 github.com/lEx0/go-jpeg-turbo/internal/jpeg..stmp_40+0\n"

func TestParseAsm(t *testing.T) {
	n := newNormaliser(testModule)
	a := parseAsm([]byte(asmBase), n)
	b := parseAsm([]byte(asmNew), n)
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("parsed %d and %d functions, want 1 (the cuinfo symbol is data)", len(a), len(b))
	}
	fa, fb := a["jpeg.decNonZero"], b["jpeg.decNonZero"]
	if fa == nil || fb == nil {
		t.Fatalf("no jpeg.decNonZero in %v and %v", keys(a), keys(b))
	}
	if !fa.equal(fb) {
		t.Errorf("the function differs after normalisation:\n%q\n%q", fa.instrs, fb.instrs)
	}
	wantInstrs := []string{
		"TEXT\tjpeg.decNonZero(SB), LEAF|NOFRAME|ABIInternal, $0-8",
		"MOVD\t$jpeg..stmp_N(SB), R3",
		"BLT\t12",
		"CBZ\tR1, 4",
		"RET\t(R30)",
	}
	if !slices.Equal(fa.instrs, wantInstrs) {
		t.Errorf("instructions\n%q, want\n%q", fa.instrs, wantInstrs)
	}
	if want := []string{"03000090" + "6bfeff54" + "e00301aa" + "c0035fd6"}; !slices.Equal(fa.code, want) {
		t.Errorf("code %q, want %q", fa.code, want)
	}
	if want := []string{"0+8 t=R_ADDRARM64 jpeg..stmp_N+0"}; !slices.Equal(fa.rels, want) {
		t.Errorf("relocations %q, want %q", fa.rels, want)
	}
	masked := fa.masked()
	if masked[2] != "BLT\tL" || masked[3] != "CBZ\tR1, L" || masked[1] != wantInstrs[1] {
		t.Errorf("masked %q", masked)
	}

	// One changed byte of machine code, or one instruction, is a difference.
	c := *fb
	c.code = []string{"03000090" + "6bfeff54" + "e00301aa" + "c0035fd7"}
	if fa.equal(&c) {
		t.Error("a change in the machine code compares equal")
	}
	c = *fb
	c.instrs = slices.Clone(fb.instrs)
	c.instrs[2] = "BGE\t12"
	if fa.equal(&c) {
		t.Error("a change in an instruction compares equal")
	}
	if !fa.refs([]string{".stmp_N"}) || fa.refs([]string{"errMissingFF00"}) {
		t.Error("refs")
	}
}

func TestBranchTarget(t *testing.T) {
	for in, want := range map[string]string{
		"JMP\t60":                "JMP\tL",
		"JCS\t1234":              "JCS\tL",
		"B\t8":                   "B\tL",
		"BLS\t1944":              "BLS\tL",
		"TBNZ\t$3, R2, 44":       "TBNZ\t$3, R2, L",
		"CBNZW\tR1, 80":          "CBNZW\tR1, L",
		"BTQ\t$5, AX":            "BTQ\t$5, AX",
		"MOVD\t$1, R2":           "MOVD\t$1, R2",
		"CALL\truntime.f(SB)":    "CALL\truntime.f(SB)",
		"BL\truntime.f(SB)":      "BL\truntime.f(SB)",
		"PCDATA\t$0, $-2":        "PCDATA\t$0, $-2",
		"MOVD\tR1, x..autotmp_3": "MOVD\tR1, x..autotmp_3",
	} {
		if got := branchTarget.ReplaceAllString(in, "${1}L"); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestParseM2(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "internal", "jpeg")
	if err := os.MkdirAll(pkg, 0o777); err != nil {
		t.Fatal(err)
	}
	src := "package jpeg\n" + // 1
		"\n" + // 2
		"var x = func() int { return 1 }\n" + // 3
		"\n" + // 4
		"type decoder struct{}\n" + // 5
		"\n" + // 6
		"func (d *decoder) decode() {\n" + // 7
		"\tf := func() {}\n" + // 8
		"\tf()\n" + // 9
		"}\n" + // 10
		"\n" + // 11
		"func decNonZero() {}\n" // 12
	if err := os.WriteFile(filepath.Join(pkg, "reader.go"), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	scopes, err := funcScopes(dir, []string{"internal/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	out := "# github.com/lEx0/go-jpeg-turbo/internal/jpeg\n" +
		"internal/jpeg/reader.go:3:9: can inline glob..func1 with cost 2 as: func() int { return 1 }\n" +
		"internal/jpeg/reader.go:7:7: d does not escape\n" +
		"internal/jpeg/reader.go:8:7: func literal does not escape\n" +
		"internal/jpeg/reader.go:9:3:   from x (spill) at internal/jpeg/reader.go:8:2\n" +
		"internal/jpeg/reader.go:12:6: can inline decNonZero with cost 0 as: func() {  }\n" +
		"../../go/src/sync/atomic/type.go:67:6: can inline atomic.(*Pointer[...]).Load\n" +
		"<autogenerated>:1: cannot inline type..eq.M18K6M16: marked go:noinline\n"
	m := parseM2([]byte(out), dir, scopes, newNormaliser(testModule))
	want := map[string][]string{
		"jpeg.<package scope>":   {"can inline glob..func1 with cost 2 as: func() int { return 1 }"},
		"jpeg.(*decoder).decode": {"d does not escape", "func literal does not escape", "  from x (spill) at POS"},
		"jpeg.decNonZero":        {"can inline decNonZero with cost 0 as: func() {  }"},
	}
	if len(m) != len(want) {
		t.Errorf("functions %v, want %v", keys(m), keys(want))
	}
	for k, w := range want {
		if !slices.Equal(m[k], w) {
			t.Errorf("%s: %q, want %q", k, m[k], w)
		}
	}
}

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		key, pat string
		want     bool
	}{
		{"jpeg.(*decoder).decScanProg", "jpeg.(*decoder).decScanProg", true},
		{"jpeg.(*decoder).decScanProg.func1", "jpeg.(*decoder).decScanProg", true},
		{"jpeg.(*decoder).decScanProgX", "jpeg.(*decoder).decScanProg", false},
		{"jpeg.(*XDecoder).decode", "jpeg.(*decoder).decode", false},
		{"jpeg.(*encoder).encPairs", "jpeg.(*encoder).encPair*", true},
		{"jpeg.(*encoder).encGrayRow", "jpeg.(*encoder).encGray", false},
	} {
		if got := match(c.key, c.pat); got != c.want {
			t.Errorf("match(%q, %q) = %v", c.key, c.pat, got)
		}
	}
	for key, want := range map[string]string{
		"jpeg.(*decoder).decScanProg.func1":   "jpeg.(*decoder).decScanProg",
		"jpeg.(*decoder).decScanProg.func1.2": "jpeg.(*decoder).decScanProg",
		"jpeg.(*decoder).decScanProg":         "jpeg.(*decoder).decScanProg",
		"jpeg.funcs":                          "jpeg.funcs",
	} {
		if got := declKey(key); got != want {
			t.Errorf("declKey(%q) = %q, want %q", key, got, want)
		}
	}
}

// TestExtSymbols checks G5's pattern on go tool nm's output: the
// extended code's names, methods and itabs, and nothing of the core.
func TestExtSymbols(t *testing.T) {
	re := extSymbols(testModule + "/internal/jpeg")
	nm := ` 100003000 T github.com/lEx0/go-jpeg-turbo/internal/jpeg.(*decoder).decode
 100003100 T github.com/lEx0/go-jpeg-turbo/internal/jpeg.(*decoder).layout
 100003200 T github.com/lEx0/go-jpeg-turbo/internal/jpeg.(*extState).scan
 100003300 T github.com/lEx0/go-jpeg-turbo/internal/jpeg.NewXDecoder
 100003400 T github.com/lEx0/go-jpeg-turbo/internal/jpeg.(*XDecoder).decode
 100003500 D github.com/lEx0/go-jpeg-turbo/internal/jpeg.xKnobs
 100003600 R go:itab.*github.com/lEx0/go-jpeg-turbo/internal/jpeg.extState,github.com/lEx0/go-jpeg-turbo/internal/jpeg.xHooks
 100003700 T github.com/lEx0/go-jpeg-turbo/internal/jpeg.xHooks.scan
 100003800 T github.com/lEx0/go-jpeg-turbo/jpeg.Decode
 100003900 T github.com/lEx0/go-jpeg-turbo/internal/jpeg.decExtend
         U _write
`
	got := grepSyms(nm, re)
	want := []string{
		"github.com/lEx0/go-jpeg-turbo/internal/jpeg.(*XDecoder).decode",
		"github.com/lEx0/go-jpeg-turbo/internal/jpeg.(*extState).scan",
		"github.com/lEx0/go-jpeg-turbo/internal/jpeg.NewXDecoder",
		"github.com/lEx0/go-jpeg-turbo/internal/jpeg.xHooks.scan",
		"github.com/lEx0/go-jpeg-turbo/internal/jpeg.xKnobs",
		"go:itab.*github.com/lEx0/go-jpeg-turbo/internal/jpeg.extState,github.com/lEx0/go-jpeg-turbo/internal/jpeg.xHooks",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%q, want\n%q", got, want)
	}
}

// TestNewSymbols checks G5's comparison of the module's symbols: a
// symbol new in the working tree fails unless g5NewSymbols allows it,
// and one that only the base has does not matter.
func TestNewSymbols(t *testing.T) {
	base := []string{"jpeg.(*decoder).decode", "jpeg.Decode", "jpeg.init.0"}
	cur := []string{"jpeg.(*decoder).decode", "jpeg.(*decoder).layout", "jpeg.Decode", "jpeg.init", "workers.init"}
	added, allowed := newSymbols(base, cur)
	if want := []string{"jpeg.init", "workers.init"}; !slices.Equal(added, want) {
		t.Errorf("added = %q, want %q", added, want)
	}
	if want := []string{"jpeg.(*decoder).layout"}; !slices.Equal(allowed, want) {
		t.Errorf("allowed = %q, want %q", allowed, want)
	}
	norm := newNormaliser(testModule)
	for in, want := range map[string]string{
		testModule + "/internal/jpeg.(*decoder).layout": "jpeg.(*decoder).layout",
		testModule + "/jpeg.(*decoder).layout":          "jpeg.(*decoder).layout",
		testModule + "/internal/workers.init":           "workers.init",
	} {
		if got := norm.str(in); got != want {
			t.Errorf("norm.str(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestGenSymbols checks the pattern of the generated equality and hash
// functions: by layout or by type, and nothing else of the types.
func TestGenSymbols(t *testing.T) {
	nm := ` 100076660 T type:.eq.M20K4M32
 100076700 T type:.hash.github.com/lEx0/go-jpeg-turbo/internal/jpeg.key
 100076800 T type:.eq.[2]interface {}
 100076900 R type:*github.com/lEx0/go-jpeg-turbo/internal/jpeg.xScan
 100076a00 R type:github.com/lEx0/go-jpeg-turbo/internal/jpeg.xScan
 100076b00 R type:.eqfunc.M20K4M32
 100076c00 T github.com/lEx0/go-jpeg-turbo/internal/jpeg.type.eq
`
	got := grepSyms(nm, genSymbols)
	want := []string{
		"type:.eq.M20K4M32",
		"type:.eq.[2]interface {}",
		"type:.hash.github.com/lEx0/go-jpeg-turbo/internal/jpeg.key",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%q, want\n%q", got, want)
	}
	if got, want := newNormaliser(testModule).str(got[2]), "type:.hash.jpeg.key"; got != want {
		t.Errorf("normalised: %q, want %q", got, want)
	}
}

func TestSetDiff(t *testing.T) {
	a, b := setDiff([]string{"x", "y", "y", "z"}, []string{"y", "w", "x", "x"})
	if want := []string{"y", "z"}; !slices.Equal(a, want) {
		t.Errorf("only in a: got %q, want %q", a, want)
	}
	if want := []string{"w", "x"}; !slices.Equal(b, want) {
		t.Errorf("only in b: got %q, want %q", b, want)
	}
}

func TestContentSize(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	st, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	n, err := contentSize(exe)
	if err != nil {
		t.Fatal(err)
	}
	// The padding of the segments is less than a few pages each.
	if n <= 0 || n > st.Size() || st.Size()-n > 1<<20 {
		t.Errorf("contentSize = %d, file size %d", n, st.Size())
	}
	if _, err := contentSize(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("contentSize of a missing file: no error")
	}
}

func TestGrepFile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(name, []byte("\x00*jpeg.decoder\x00*jpeg.extState\x00jpeg.xHooks\x00"), 0o666); err != nil {
		t.Fatal(err)
	}
	got, err := grepFile(name, []string{"jpeg.extState", "jpeg.XDecoder"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"jpeg.extState"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSelectGates(t *testing.T) {
	if g, err := selectGates(nil); err != nil || !slices.Equal(g, allGates) {
		t.Errorf("no arguments: %v, %v", g, err)
	}
	if g, err := selectGates([]string{"G5", "g1"}); err != nil || !slices.Equal(g, []string{"g1", "g5"}) {
		t.Errorf("G5 g1: %v, %v", g, err)
	}
	if _, err := selectGates([]string{"g2"}); err == nil {
		t.Error("g2: no error")
	}
}
