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
	"bufio"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// g1Funcs are the functions that must compile to the same machine code as
// at the base ref: §10.2's list (entropy decoding, the progressive
// refinement, the final pass and the IDCT entry) and §11's encoder loops.
// The names are normalised (see normaliser): the package's last element,
// then the receiver. A trailing * matches any suffix, and a name also
// matches its closures (name.func1 and so on).
var g1Funcs = []string{
	"jpeg.(*decoder).decBlockSeq",
	"jpeg.(*decoder).decodeHuffman",
	"jpeg.(*decoder).decBlockExact",
	"jpeg.(*decoder).decScanSeq",
	"jpeg.(*decoder).decScanProg",
	"jpeg.(*decoder).decBlockDCFirst",
	"jpeg.(*decoder).decBlockDCRefine",
	"jpeg.(*decoder).decBlockACFirst",
	"jpeg.decNonZero",
	"jpeg.(*decoder).decBlockACRefine",
	"jpeg.(*decoder).reconstructProgressiveImage",
	"jpeg.(*decoder).reconstructBlock",
	"dct.DequantIDCTStore",
	"jpeg.(*encoder).encCode",
	"jpeg.(*encoder).encColor",
	"jpeg.(*encoder).encPair*",
	"jpeg.(*encoder).encQuant",
	"jpeg.(*encoder).encGray",
}

// g1Review are the functions that phase 0 changed on purpose: decode and
// processSOS get the hook branches (H2-H8), makeImg calls layout. They may
// differ by those changes only, which a person checks: their diffs are
// printed and never fail the gate.
var g1Review = []string{
	"jpeg.(*decoder).decode",
	"jpeg.(*decoder).processSOS",
	"jpeg.(*decoder).makeImg",
}

// g1Targets are the builds that G1 compares. Cross-compiled, so any host
// checks all three.
var g1Targets = []struct{ name, goarch, goamd64 string }{
	{"arm64", "arm64", ""},
	{"amd64-v1", "amd64", "v1"},
	{"amd64-v3", "amd64", "v3"},
}

// errVars are the error variables that a9b3117 made interface-typed
// (§10.1): the functions that return them compile differently against a
// base without that change, and G1 is waived for them (G2 applies).
var errVars = []string{"errMissingFF00", "errShortHuffmanData"}

// A compiled is one tree's compiler output for one target.
type compiled struct {
	asm map[string]*asmFunc // by normalised symbol
	m2  map[string][]string // -m=2 messages by enclosing function, in output order
}

func gateG1(base, cur *tree, work string) result {
	r := result{gate: "g1", ok: true}
	fail := func(format string, args ...any) {
		r.ok = false
		r.summary = append(r.summary, fmt.Sprintf(format, args...))
	}

	// A base from before a9b3117 declares the error variables as
	// FormatError values, and the functions that return them are waived.
	waiver, err := errVarsUntyped(base)
	if err != nil {
		fail("%v", err)
		return r
	}
	if waiver {
		fmt.Printf("the base declares %s as FormatError values: functions that return them may differ (§10.1)\n", strings.Join(errVars, " and "))
	}

	for _, tg := range g1Targets {
		dir := filepath.Join(work, tg.name)
		if err := os.MkdirAll(dir, 0o777); err != nil {
			fail("%v", err)
			return r
		}
		env := []string{"GOARCH=" + tg.goarch}
		if tg.goamd64 != "" {
			env = append(env, "GOAMD64="+tg.goamd64)
		}
		b, err := compile(base, env, dir)
		if err != nil {
			fail("%s: %v", tg.name, err)
			continue
		}
		n, err := compile(cur, env, dir)
		if err != nil {
			fail("%s: %v", tg.name, err)
			continue
		}
		fmt.Printf("\n== %s (%s)\n", tg.name, strings.Join(env, " "))
		failures, summary := compareG1(tg.name, b, n, waiver, dir)
		for _, s := range failures {
			fail("%s", s)
		}
		if len(failures) == 0 {
			r.summary = append(r.summary, tg.name+": "+summary)
		}
	}

	if bad := compareAsmFiles(base, cur); len(bad) > 0 {
		fail("assembly files changed: %s", strings.Join(bad, ", "))
	} else {
		fmt.Printf("\nassembly files (*.s): none changed or removed\n")
	}
	return r
}

// compile builds the codec and internal/dct of t with -gcflags=-S and
// with -gcflags=-m=2, keeps the output in dir, and parses it. The go
// command replays a cached compilation's output, so a second run of the
// gates costs little.
func compile(t *tree, env []string, dir string) (*compiled, error) {
	n := newNormaliser(t.mod.Module.Path)
	pkgs := []string{"./" + t.codec, "./internal/dct"}
	c := &compiled{}
	for _, flag := range []string{"-S", "-m=2"} {
		// -trimpath=false: parseM2 finds the functions by the file names in
		// the messages, which a -trimpath in GOFLAGS would rewrite.
		args := append([]string{"build", "-trimpath=false", "-gcflags=" + flag}, pkgs...)
		out, err := goCmd(t.dir, env, args...)
		if err != nil {
			return nil, err
		}
		name := filepath.Join(dir, t.label+"."+strings.NewReplacer("-", "", "=", "").Replace(flag)+".txt")
		if err := os.WriteFile(name, out, 0o666); err != nil {
			return nil, err
		}
		if flag == "-S" {
			c.asm = parseAsm(out, n)
			continue
		}
		scopes, err := funcScopes(t.dir, pkgs)
		if err != nil {
			return nil, err
		}
		c.m2 = parseM2(out, t.dir, scopes, n)
	}
	// An empty side would compare equal to anything.
	if len(c.asm) == 0 || len(c.m2) == 0 {
		return nil, fmt.Errorf("%s: no functions in the compiler output (%d in -S, %d in -m=2): has its format changed?", t.dir, len(c.asm), len(c.m2))
	}
	return c, nil
}

// compareG1 prints G1's table for one target and the review diffs, and
// returns the failures and a summary.
func compareG1(target string, b, n *compiled, waiver bool, dir string) (failures []string, summary string) {
	waived := func(key string) bool {
		return waiver && (b.asm[key].refs(errVars) || n.asm[key].refs(errVars))
	}
	// G1's list: every pattern must match the same functions on both sides.
	var same int
	var waivedFuncs, reviewed []string
	fmt.Printf("%-9s %-9s %s\n", "-S", "-m=2", "function")
	for _, pat := range g1Funcs {
		keys := union(matchKeys(b.asm, pat), matchKeys(n.asm, pat))
		if len(keys) == 0 {
			failures = append(failures, fmt.Sprintf("%s: no function matches %s", target, pat))
			fmt.Printf("%-9s %-9s %s\n", "MISSING", "", pat)
			continue
		}
		for _, k := range keys {
			fa, fb := b.asm[k], n.asm[k]
			if fa == nil || fb == nil {
				side := "base"
				if fa == nil {
					side = "working tree"
				}
				failures = append(failures, fmt.Sprintf("%s: %s is only in the %s", target, k, side))
				fmt.Printf("%-9s %-9s %s (only in the %s)\n", "MISSING", "", k, side)
				continue
			}
			asm, m2 := "same", "same"
			if !fa.equal(fb) {
				asm = "DIFFERENT"
				if waived(k) {
					asm = "waived"
				}
			}
			dk := declKey(k)
			if !slices.Equal(sorted(b.m2[dk]), sorted(n.m2[dk])) {
				m2 = "DIFFERENT"
				if waived(k) || waived(dk) {
					m2 = "waived"
				}
			}
			note := fmt.Sprintf("(%d instructions)", len(fb.instrs))
			if asm == "waived" || m2 == "waived" {
				note = "(returns " + strings.Join(errVars, " or ") + ": waived, §10.1; diff below)"
			}
			fmt.Printf("%-9s %-9s %s %s\n", asm, m2, k, note)
			switch {
			case asm == "DIFFERENT" || m2 == "DIFFERENT":
				failures = append(failures, fmt.Sprintf("%s: %s: -S %s, -m=2 %s", target, k, asm, m2))
			case asm == "waived" || m2 == "waived":
				waivedFuncs = append(waivedFuncs, k)
			default:
				same++
			}
			if asm != "same" || m2 != "same" {
				printDiffs(dir, k, fa, fb, b.m2[dk], n.m2[dk])
			}
		}
	}

	// The functions that the hooks changed, for review.
	fmt.Printf("\nreview (may differ by the hooks only):\n")
	for _, pat := range g1Review {
		for _, k := range union(matchKeys(b.asm, pat), matchKeys(n.asm, pat)) {
			fa, fb := b.asm[k], n.asm[k]
			dk := declKey(k)
			switch {
			case fa == nil || fb == nil:
				fmt.Printf("  %s: only in one tree\n", k)
			case fa.equal(fb) && slices.Equal(sorted(b.m2[dk]), sorted(n.m2[dk])):
				fmt.Printf("  %s: identical\n", k)
			default:
				reviewed = append(reviewed, k)
				printDiffs(dir, k, fa, fb, b.m2[dk], n.m2[dk])
			}
		}
	}

	// Every other function of the two packages, for the record.
	var identical int
	var differ, onlyBase, onlyNew []string
	for _, k := range union(keys(b.asm), keys(n.asm)) {
		fa, fb := b.asm[k], n.asm[k]
		switch {
		case fa == nil:
			onlyNew = append(onlyNew, k)
		case fb == nil:
			onlyBase = append(onlyBase, k)
		case fa.equal(fb):
			identical++
		default:
			tag := ""
			switch {
			case matchAny(k, g1Review):
				tag = " (review)"
			case waived(k):
				tag = " (error variables)"
			case matchAny(k, g1Funcs):
				tag = " (G1)"
			}
			differ = append(differ, k+tag)
		}
	}
	var m2diff []string
	for _, k := range union(keys(b.m2), keys(n.m2)) {
		mb, mn := b.m2[k], n.m2[k]
		if mb != nil && mn != nil && !slices.Equal(sorted(mb), sorted(mn)) {
			m2diff = append(m2diff, k)
		}
	}
	fmt.Printf("\nall functions of the two packages (-S): %d identical, %d different, %d only in the base, %d only in the working tree\n",
		identical, len(differ), len(onlyBase), len(onlyNew))
	printList("different", differ)
	printList("only in the base", onlyBase)
	printList("only in the working tree", onlyNew)
	fmt.Printf("functions in both trees whose -m=2 messages differ: %d\n", len(m2diff))
	printList("", m2diff)
	// The package scope (variable declarations, types) is no function, so
	// no diff of it is printed above; its messages are few.
	for _, k := range m2diff {
		if strings.HasSuffix(k, ".<package scope>") {
			rm, add := setDiff(b.m2[k], n.m2[k])
			fmt.Printf("%s, -m=2:\n", k)
			printList("only in the base", rm)
			printList("only in the working tree", add)
		}
	}

	summary = fmt.Sprintf("%d of G1's functions identical (-S and -m=2)", same)
	if len(waivedFuncs) > 0 {
		summary += fmt.Sprintf(", %d waived (error variables): %s", len(waivedFuncs), strings.Join(waivedFuncs, ", "))
	}
	if len(reviewed) > 0 {
		summary += fmt.Sprintf("; for review: %s", strings.Join(reviewed, ", "))
	}
	summary += fmt.Sprintf("; package: %d identical, %d different", identical, len(differ))
	return failures, summary
}

// printDiffs writes the listings of one function on both sides to dir
// and prints their diffs: the instructions, masked (see asmFunc.masked),
// and the -m=2 messages.
func printDiffs(dir, key string, fa, fb *asmFunc, ma, mb []string) {
	stem := fileStem(key)
	fmt.Printf("\n-- %s\n", key)
	if !fa.equal(fb) {
		ta := strings.Join(append([]string{fa.header}, fa.masked()...), "\n") + "\n"
		tb := strings.Join(append([]string{fb.header}, fb.masked()...), "\n") + "\n"
		d, err := diff(dir, stem+".S", ta, tb)
		printDiff("-S (branch targets and temporaries masked)", d, err)
	}
	if !slices.Equal(sorted(ma), sorted(mb)) {
		d, err := diff(dir, stem+".m2", strings.Join(ma, "\n")+"\n", strings.Join(mb, "\n")+"\n")
		printDiff("-m=2", d, err)
	}
}

func printDiff(what string, d string, err error) {
	if err != nil {
		fmt.Printf("   (%s: %v)\n", what, err)
		return
	}
	// diff -u's first two lines name the files, with their times.
	lines := strings.Split(strings.TrimRight(d, "\n"), "\n")
	if len(lines) >= 2 && strings.HasPrefix(lines[0], "--- ") && strings.HasPrefix(lines[1], "+++ ") {
		lines = lines[2:]
	}
	var add, del int
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "+"):
			add++
		case strings.HasPrefix(l, "-"):
			del++
		}
	}
	fmt.Printf("   %s: +%d -%d lines\n", what, add, del)
	if *flagLines > 0 && len(lines) > *flagLines {
		lines = append(lines[:*flagLines], fmt.Sprintf("... (%d more lines in the work directory)", len(lines)-*flagLines))
	}
	for _, l := range lines {
		fmt.Printf("   %s\n", l)
	}
}

// diff writes a and b to dir/stem.base and dir/stem.new and returns
// diff -u's output, which it also keeps as dir/stem.diff.
func diff(dir, stem, a, b string) (string, error) {
	for _, f := range []struct{ name, text string }{{stem + ".base", a}, {stem + ".new", b}} {
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.text), 0o666); err != nil {
			return "", err
		}
	}
	cmd := exec.Command("diff", "-u", stem+".base", stem+".new")
	cmd.Dir = dir
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		err = nil // The files differ.
	}
	if err != nil {
		return "", fmt.Errorf("diff: %v", err)
	}
	return string(out), os.WriteFile(filepath.Join(dir, stem+".diff"), out, 0o666)
}

func printList(title string, list []string) {
	if len(list) == 0 {
		return
	}
	if title != "" {
		fmt.Printf("  %s:\n", title)
	}
	for _, s := range list {
		fmt.Printf("    %s\n", s)
	}
}

// A normaliser rewrites the names in the compiler output that differ
// between the trees but not in the machine code: the package paths (the
// codec is github.com/lEx0/go-jpeg-turbo/jpeg at the base and .../internal/jpeg
// after phase 0; both become "jpeg.") and the numbering of static
// temporaries (..stmp_N), which counts over the whole package.
type normaliser struct {
	pkg, stmp, pos *regexp.Regexp
}

func newNormaliser(module string) *normaliser {
	return &normaliser{
		pkg:  regexp.MustCompile(regexp.QuoteMeta(module) + `/(?:internal/)?([A-Za-z0-9_]+)\.`),
		stmp: regexp.MustCompile(`\.\.stmp_\d+`),
		pos:  regexp.MustCompile(`[^\s()]+\.go:\d+(:\d+)?`),
	}
}

func (n *normaliser) str(s string) string {
	s = n.pkg.ReplaceAllString(s, "$1.")
	return n.stmp.ReplaceAllString(s, "..stmp_N")
}

// msg normalises a -m=2 message: positions inside it (flows, inlining
// sites) move with every edit above them, and temporaries are numbered
// per function.
func (n *normaliser) msg(s string) string {
	s = n.pos.ReplaceAllString(s, "POS")
	s = autotmp.ReplaceAllString(s, "autotmp_N")
	return n.str(s)
}

// An asmFunc is a function of go build -gcflags=-S's output, without the
// offsets and source positions, which move with every edit elsewhere in a
// file.
type asmFunc struct {
	header string   // the STEXT line after the name: size, args, locals, flags
	instrs []string // instructions
	code   []string // machine code, hex
	rels   []string // relocations
}

func (f *asmFunc) equal(g *asmFunc) bool {
	return f.header == g.header && slices.Equal(f.instrs, g.instrs) &&
		slices.Equal(f.code, g.code) && slices.Equal(f.rels, g.rels)
}

// refs reports whether f mentions one of the package-level names.
func (f *asmFunc) refs(names []string) bool {
	if f == nil {
		return false
	}
	for _, l := range slices.Concat(f.instrs, f.rels) {
		for _, name := range names {
			if strings.Contains(l, "jpeg."+name) {
				return true
			}
		}
	}
	return false
}

// branchTarget matches a branch to an offset in the function (JMP 60,
// BLT 12, CBZ R1, 80, TBNZ $3, R2, 44): amd64's J*, arm64's B*, CB* and
// TB*, whose last operand is a number.
var branchTarget = regexp.MustCompile(`^((?:J|B|CB|TB)[A-Z.]*\t(?:.*, )?)\d+$`)

// autotmp matches the compiler's temporaries, numbered per function.
var autotmp = regexp.MustCompile(`autotmp_\d+`)

// masked returns the instructions with the branch targets replaced by L
// and the temporaries by autotmp_N: for a diff of two versions of a
// function, in which an added branch moves every target after it and
// renumbers the temporaries.
func (f *asmFunc) masked() []string {
	out := make([]string, len(f.instrs))
	for i, s := range f.instrs {
		s = branchTarget.ReplaceAllString(s, "${1}L")
		out[i] = autotmp.ReplaceAllString(s, "autotmp_N")
	}
	return out
}

// parseAsm parses go build -gcflags=-S's output: a function starts with
// "name STEXT ...", and its lines are tab-indented instructions
// ("\t0x0000 00000 (file.go:12)\tMOVD\t..."), machine code
// ("\t0x0000 e1 03 1f aa ...  ascii") and relocations ("\trel 16+8 t=..."),
// until the next line that is not indented.
func parseAsm(out []byte, n *normaliser) map[string]*asmFunc {
	funcs := map[string]*asmFunc{}
	var cur *asmFunc
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if line[0] != '\t' {
			cur = nil
			if name, rest, ok := strings.Cut(line, " STEXT"); ok {
				cur = &asmFunc{header: "STEXT" + n.str(rest)}
				funcs[n.str(name)] = cur
			}
			continue
		}
		if cur == nil {
			continue
		}
		if rel, ok := strings.CutPrefix(line, "\trel "); ok {
			cur.rels = append(cur.rels, n.str(rel))
		} else if ins, ok := instruction(line); ok {
			cur.instrs = append(cur.instrs, n.str(ins))
		} else if hex, ok := machineCode(line); ok {
			cur.code = append(cur.code, hex)
		}
	}
	return funcs
}

// instruction returns the instruction of a line "\t0x0000 00000
// (position)\tINSTRUCTION".
func instruction(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, "\t0x")
	if !ok {
		return "", false
	}
	_, rest, ok = strings.Cut(rest, " ")
	if !ok || len(rest) < 7 || !isDigits(rest[:5]) || rest[5] != ' ' || rest[6] != '(' {
		return "", false
	}
	_, ins, ok := strings.Cut(rest, ")\t")
	return ins, ok
}

// machineCode returns the bytes of a line "\t0x0000 e1 03 1f aa ...
// ascii" as hex, without the offset and the ascii column.
func machineCode(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, "\t0x")
	if !ok {
		return "", false
	}
	_, rest, ok = strings.Cut(rest, " ")
	if !ok {
		return "", false
	}
	var hex []byte
	for len(rest) >= 2 && isHex(rest[0]) && isHex(rest[1]) && (len(rest) == 2 || rest[2] == ' ') {
		hex = append(hex, rest[:2]...)
		rest = rest[min(3, len(rest)):]
	}
	return string(hex), len(hex) > 0
}

func isDigits(s string) bool {
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f'
}

// A scope is the lines of a function declaration.
type scope struct {
	start, end int
	key        string
}

// funcScopes returns the function declarations of the packages in the
// directories pkgs (relative to root) by absolute file name, named as in
// -S's output after normalisation: "jpeg.(*decoder).decode".
func funcScopes(root string, pkgs []string) (map[string][]scope, error) {
	scopes := map[string][]scope{}
	fset := token.NewFileSet()
	for _, p := range pkgs {
		dir := filepath.Join(root, p)
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			return nil, err
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			list := []scope{} // Non-nil: the file is the package's.
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				list = append(list, scope{
					start: fset.Position(fd.Pos()).Line,
					end:   fset.Position(fd.End()).Line,
					key:   f.Name.Name + "." + recvPrefix(fd) + fd.Name.Name,
				})
			}
			scopes[name] = list
		}
	}
	return scopes, nil
}

// recvPrefix returns "(*T)." or "T." for a method on T, as -S names it.
func recvPrefix(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	t := fd.Recv.List[0].Type
	star := false
	if s, ok := t.(*ast.StarExpr); ok {
		star, t = true, s.X
	}
	switch x := t.(type) {
	case *ast.IndexExpr:
		t = x.X
	case *ast.IndexListExpr:
		t = x.X
	}
	name := "?"
	if id, ok := t.(*ast.Ident); ok {
		name = id.Name
	}
	if star {
		return "(*" + name + ")."
	}
	return name + "."
}

var m2Line = regexp.MustCompile(`^(.+?\.go):(\d+):\d+: (.*)$`)

// parseM2 parses go build -gcflags=-m=2's output, "file.go:line:col:
// message" per line, into the messages of each function declaration of
// scopes. Messages at package scope go to "pkg.<package scope>", and
// those about code of other packages (inlined generic code of the
// standard library, <autogenerated> equality functions) are left out.
func parseM2(out []byte, root string, scopes map[string][]scope, n *normaliser) map[string][]string {
	m := map[string][]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		sub := m2Line.FindStringSubmatch(sc.Text())
		if sub == nil {
			continue
		}
		file := sub[1]
		if !filepath.IsAbs(file) {
			file = filepath.Join(root, file)
		}
		list, ok := scopes[filepath.Clean(file)]
		if !ok {
			continue
		}
		line, _ := strconv.Atoi(sub[2])
		key := filepath.Base(filepath.Dir(file)) + ".<package scope>"
		for _, s := range list {
			if s.start <= line && line <= s.end {
				key = s.key
				break
			}
		}
		m[key] = append(m[key], n.msg(sub[3]))
	}
	return m
}

// setDiff returns the lines of a that b lacks and those of b that a lacks,
// counting repeated lines.
func setDiff(a, b []string) (onlyA, onlyB []string) {
	count := map[string]int{}
	for _, l := range a {
		count[l]++
	}
	for _, l := range b {
		count[l]--
	}
	for _, l := range sorted(a) {
		if count[l] > 0 {
			onlyA = append(onlyA, l)
			count[l]--
		}
	}
	for _, l := range sorted(b) {
		if count[l] < 0 {
			onlyB = append(onlyB, l)
			count[l]++
		}
	}
	return onlyA, onlyB
}

// errVarsUntyped reports whether the codec of t declares errVars as
// FormatError values (before a9b3117) rather than as error.
func errVarsUntyped(t *tree) (bool, error) {
	fset := token.NewFileSet()
	files, err := filepath.Glob(filepath.Join(t.dir, t.codec, "*.go"))
	if err != nil {
		return false, err
	}
	untyped := false
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		ast.Inspect(f, func(x ast.Node) bool {
			vs, ok := x.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for _, id := range vs.Names {
				if slices.Contains(errVars, id.Name) {
					if typ, ok := vs.Type.(*ast.Ident); !ok || typ.Name != "error" {
						untyped = true
					}
				}
			}
			return false
		})
	}
	return untyped, nil
}

// compareAsmFiles compares the assembly files of the two trees (the
// kernels), with the codec's directory as the same name on both sides. It
// returns those changed or removed; new files are for new kernels.
func compareAsmFiles(base, cur *tree) []string {
	read := func(t *tree) map[string][]byte {
		files := map[string][]byte{}
		filepath.WalkDir(t.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(t.dir, path)
			if d.IsDir() {
				// Hidden and _-prefixed directories (.git, editor and
				// agent worktrees, _tools), testdata, and other modules
				// (benchmarks) hold no kernel of this module.
				name := d.Name()
				if rel != "." && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata") {
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(path, "go.mod")); rel != "." && err == nil {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, ".s") {
				b, _ := os.ReadFile(path)
				rel = filepath.ToSlash(rel)
				if r, ok := strings.CutPrefix(rel, t.codec+"/"); ok {
					rel = "<codec>/" + r
				}
				files[rel] = b
			}
			return nil
		})
		return files
	}
	a, b := read(base), read(cur)
	var bad []string
	for _, name := range keys(a) {
		if nb, ok := b[name]; !ok {
			bad = append(bad, name+" (removed)")
		} else if !bytes.Equal(a[name], nb) {
			bad = append(bad, name)
		}
	}
	fmt.Printf("\nassembly files: %d in the base, %d in the working tree\n", len(a), len(b))
	return bad
}

// matchKeys returns the keys of m that pat matches (see g1Funcs).
func matchKeys[V any](m map[string]V, pat string) []string {
	var out []string
	for k := range m {
		if match(k, pat) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func match(key, pat string) bool {
	if p, ok := strings.CutSuffix(pat, "*"); ok {
		return strings.HasPrefix(key, p)
	}
	return key == pat || strings.HasPrefix(key, pat+".func")
}

func matchAny(key string, pats []string) bool {
	return slices.ContainsFunc(pats, func(p string) bool { return match(key, p) })
}

// declKey returns the function declaration of a symbol: closures
// (f.func1, f.func1.2) and their wrappers belong to f.
func declKey(key string) string {
	if i := strings.Index(key, ".func"); i >= 0 && i+5 < len(key) && key[i+5] >= '0' && key[i+5] <= '9' {
		return key[:i]
	}
	return key
}

// fileStem turns a function name into a file name.
func fileStem(key string) string {
	r := strings.NewReplacer("(*", "", ")", "", "*", "", "/", "_")
	return r.Replace(key)
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func union(a, b []string) []string {
	out := slices.Concat(a, b)
	sort.Strings(out)
	return slices.Compact(out)
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	sort.Strings(s)
	return s
}
