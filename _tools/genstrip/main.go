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

// Command genstrip generates internal/jpeg/x_enc_strip_gen.go, the strip
// pipeline of the drop-in encoder with its quantized blocks passed to a
// sink (docs/extended-api.md §6.3), from encode_strip.go and encode_std.go.
//
// It copies every method of *encoder in those files that codes blocks: the
// ones that call e.encCode(), and the ones that call a copied method
// (encScan, encColor, encGray, encScanStd, encStdCode today). A copy
// differs from its method in these ways only:
//
//   - the method m becomes the function xM(e *encoder, s xEncSink, ...),
//     whose doc comment is m's, renamed;
//   - e.encCode() becomes s.blocks(e), and a call of a copied method calls
//     its copy;
//   - the statements "if cap(e.out)-len(e.out) < encOutReserve {
//     e.drain(false) }", which make room in the output for the next
//     blocks, are deleted: a sink that writes output makes its own room;
//   - the loops listed in polls start every iteration with "if s.poll() {
//     break }", so that a cancelled context stops the encode: the strip
//     loops, and the coordinate loops of encScanStd, which run without end
//     where image/jpeg's do.
//
// Everything they call (the colour conversion, the chroma downsampling,
// encQuant and with it dct.FDCTQuant, the pixel readers) is called, not
// copied, so the blocks that reach the sink are the ones jpeg.Encode codes.
// genstrip fails if a copied function still touches the output (e.out,
// drain, write, flush, encCode, ...) after the rewrite, directly or through
// a method of *encoder or a function of the package that it calls (in any
// file of the codec, so that a helper outside the sources cannot write
// around the sink), if a listed loop is missing, or if a copied method is
// used other than by a call: the copies would then differ from their
// methods in more than the ways above.
//
// Run from the repository root:
//
//	go run ./_tools/genstrip
//
// TestGenStripFresh (internal/jpeg) runs it with -o and fails when the
// committed file differs from its output.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var (
	flagDir = flag.String("dir", "internal/jpeg", "the `directory` of the codec")
	flagOut = flag.String("o", "", "the output `file` (default x_enc_strip_gen.go in -dir; - for standard output)")
)

// sources are the files of the strip pipeline, in the order in which their
// functions are written out.
var sources = []string{"encode_strip.go", "encode_std.go"}

// genFile is the name of the generated file.
const genFile = "x_enc_strip_gen.go"

// polls names, per method, the variables of the loops whose iterations
// start with a poll of the sink. The strip loops poll once per 16 (8 for
// gray) rows. encScanStd runs image/jpeg's own coordinate loops where its
// arithmetic overflows, and those can run without end, so both of its
// loops poll.
var polls = map[string][]string{
	"encColor":   {"y"},
	"encGray":    {"y"},
	"encScanStd": {"y", "x"},
}

// outputFields are the fields and methods of *encoder that write output.
// No copy may use one after the rewrite: its sink owns the output.
var outputFields = []string{"out", "drain", "write", "writeByte", "flush", "encCode", "encFinish", "encByte", "w", "bw", "raw", "mode"}

func main() {
	log.SetFlags(0)
	log.SetPrefix("genstrip: ")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	src, err := generate(*flagDir)
	if err != nil {
		log.Fatal(err)
	}
	out := *flagOut
	switch out {
	case "-":
		_, err = os.Stdout.Write(src)
	case "":
		out = filepath.Join(*flagDir, genFile)
		fallthrough
	default:
		err = os.WriteFile(out, src, 0o666)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// A source is a parsed input file.
type source struct {
	name string
	src  []byte
	fset *token.FileSet
	file *ast.File
}

// off returns the offset of p in s.src.
func (s *source) off(p token.Pos) int { return s.fset.Position(p).Offset }

// A method is a method of *encoder in a source.
type method struct {
	s    *source
	decl *ast.FuncDecl
	// calls are the methods of e that the body calls, encCode included.
	calls map[string]bool
}

func generate(dir string) ([]byte, error) {
	var srcs []*source
	var methods []*method
	byName := map[string]*method{}
	for _, name := range sources {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, b, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		s := &source{name: name, src: b, fset: fset, file: f}
		srcs = append(srcs, s)
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || !isEncoderRecv(fd) {
				continue
			}
			m := &method{s: s, decl: fd, calls: map[string]bool{}}
			if fd.Body != nil {
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					if c, ok := n.(*ast.CallExpr); ok {
						if name, ok := eSel(c.Fun); ok {
							m.calls[name] = true
						}
					}
					return true
				})
			}
			methods = append(methods, m)
			byName[fd.Name.Name] = m
		}
	}

	// The methods that code blocks: the callers of encCode and, to a fixed
	// point, the callers of those.
	copied := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, m := range methods {
			name := m.decl.Name.Name
			if copied[name] {
				continue
			}
			for c := range m.calls {
				if c == "encCode" || copied[c] {
					copied[name] = true
					changed = true
					break
				}
			}
		}
	}
	if len(copied) == 0 {
		return nil, errors.New("no method of *encoder calls e.encCode()")
	}
	for name := range polls {
		if !copied[name] {
			return nil, fmt.Errorf("polls names %s, which is not copied", name)
		}
	}

	var funcs bytes.Buffer
	imports := map[string]bool{}
	for _, m := range methods {
		if !copied[m.decl.Name.Name] {
			continue
		}
		text, err := rewrite(m, copied)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %v", m.s.name, m.decl.Name.Name, err)
		}
		funcs.WriteString("\n")
		funcs.Write(text)
		funcs.WriteString("\n")
		for _, p := range usedImports(m) {
			imports[p] = true
		}
	}

	var out bytes.Buffer
	fmt.Fprintf(&out, "// Code generated by _tools/genstrip from %s; DO NOT EDIT.\n\n", strings.Join(sources, " and "))
	for _, s := range srcs {
		lic := license(s)
		if lic == "" {
			return nil, fmt.Errorf("%s: no license comment before the package clause", s.name)
		}
		out.WriteString(lic)
		out.WriteString("\n")
	}
	out.WriteString("package jpeg\n\n")
	if len(imports) > 0 {
		out.WriteString("import (\n")
		paths := make([]string, 0, len(imports))
		for p := range imports {
			paths = append(paths, p)
		}
		slices.Sort(paths)
		for _, p := range paths {
			fmt.Fprintf(&out, "\t%s\n", strconv.Quote(p))
		}
		out.WriteString(")\n\n")
	}
	out.WriteString(intro)
	out.Write(funcs.Bytes())
	src, err := format.Source(out.Bytes())
	if err != nil {
		return nil, fmt.Errorf("formatting the output: %v\n%s", err, out.Bytes())
	}
	users, err := outputUsers(dir)
	if err != nil {
		return nil, err
	}
	if err := check(src, copied, users); err != nil {
		return nil, err
	}
	return src, nil
}

// intro is the comment at the top of the generated file.
const intro = `// The strip pipeline of the drop-in encoder with its quantized blocks
// passed to a sink, for the extended encoder (docs/extended-api.md §6.3,
// x_enc.go): every method of encode_strip.go and encode_std.go that codes
// blocks, copied by _tools/genstrip with these changes only:
//
//   - the method m of *encoder is the function xM(e *encoder, s xEncSink, ...);
//   - e.encCode() is s.blocks(e), and the calls of the other copied
//     methods call their copies;
//   - the checks that drain e.out before the next blocks are gone: a sink
//     that writes output makes its own room (xEncSeqSink);
//   - the loops over the strips, and both coordinate loops of encScanStd,
//     start every iteration with s.poll(), which reports a cancelled
//     context.
//
// The colour conversion, the chroma downsampling, encQuant and
// dct.FDCTQuant are called, not copied, so the blocks that reach the sink
// are those that jpeg.Encode codes, in the same order. TestGenStripFresh
// fails when this file is not what genstrip generates from the sources as
// they are.
`

// isEncoderRecv reports whether fd is a method of *encoder with the
// receiver e.
func isEncoderRecv(fd *ast.FuncDecl) bool {
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return false
	}
	f := fd.Recv.List[0]
	st, ok := f.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := st.X.(*ast.Ident)
	return ok && id.Name == "encoder" && len(f.Names) == 1 && f.Names[0].Name == "e"
}

// eSel returns sel if x is the selector e.sel.
func eSel(x ast.Expr) (string, bool) {
	se, ok := x.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	id, ok := se.X.(*ast.Ident)
	if !ok || id.Name != "e" {
		return "", false
	}
	return se.Sel.Name, true
}

// copyName is the name of the copy of the method name.
func copyName(name string) string {
	return "x" + strings.ToUpper(name[:1]) + name[1:]
}

// An edit replaces s.src[start:end] with text.
type edit struct {
	start, end int
	text       string
}

// rewrite returns the copy of m: its doc comment and declaration, with the
// edits of the package comment applied.
func rewrite(m *method, copied map[string]bool) ([]byte, error) {
	s, fd := m.s, m.decl
	name := fd.Name.Name
	var edits []edit

	// The doc comment, renamed.
	start := s.off(fd.Pos())
	if fd.Doc != nil {
		start = s.off(fd.Doc.Pos())
		doc := string(s.src[start:s.off(fd.Doc.End())])
		if !strings.HasPrefix(doc, "// "+name+" ") {
			return nil, fmt.Errorf("the doc comment does not start with the name")
		}
		doc = "// " + copyName(name) + doc[len("// "+name):]
		doc += fmt.Sprintf("\n//\n// It is (*encoder).%s of %s, rewritten by _tools/genstrip.", name, s.name)
		edits = append(edits, edit{start, s.off(fd.Doc.End()), doc})
	}

	// The signature: func xM(e *encoder, s xEncSink, params) results {
	params := strings.TrimSpace(string(s.src[s.off(fd.Type.Params.Opening)+1 : s.off(fd.Type.Params.Closing)]))
	sig := "func " + copyName(name) + "(e *encoder, s xEncSink"
	if params != "" {
		sig += ", " + params
	}
	sig += ")"
	if fd.Type.Results != nil {
		sig += " " + string(s.src[s.off(fd.Type.Results.Pos()):s.off(fd.Type.Results.End())])
	}
	edits = append(edits, edit{s.off(fd.Pos()), s.off(fd.Body.Lbrace), sig + " "})

	var err error
	fail := func(format string, args ...any) {
		if err == nil {
			err = fmt.Errorf(format, args...)
		}
	}
	calls := map[*ast.SelectorExpr]bool{}
	removed := map[ast.Node]bool{}
	pollVars := polls[name]
	polled := map[string]int{}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if removed[n] {
			return false
		}
		switch n := n.(type) {
		case *ast.BlockStmt:
			for _, st := range n.List {
				if is, ok := st.(*ast.IfStmt); ok && isDrainCheck(s, is) {
					lo, hi, ok := wholeLines(s.src, s.off(is.Pos()), s.off(is.End()))
					if !ok {
						fail("%s: the drain check shares a line with other code", s.fset.Position(is.Pos()))
					}
					edits = append(edits, edit{lo, hi, ""})
					removed[is] = true
				}
			}
		case *ast.ForStmt:
			if as, ok := n.Post.(*ast.AssignStmt); ok && as.Tok == token.ADD_ASSIGN && len(as.Lhs) == 1 {
				if id, ok := as.Lhs[0].(*ast.Ident); ok && slices.Contains(pollVars, id.Name) {
					p := s.off(n.Body.Lbrace) + 1
					edits = append(edits, edit{p, p, "\nif s.poll() {\nbreak\n}"})
					polled[id.Name]++
				}
			}
		case *ast.CallExpr:
			callee, ok := eSel(n.Fun)
			if !ok {
				break
			}
			calls[n.Fun.(*ast.SelectorExpr)] = true
			switch {
			case callee == "encCode":
				if len(n.Args) != 0 {
					fail("%s: encCode with arguments", s.fset.Position(n.Pos()))
				}
				edits = append(edits, edit{s.off(n.Pos()), s.off(n.End()), "s.blocks(e)"})
			case copied[callee]:
				text := copyName(callee) + "(e, s"
				if len(n.Args) > 0 {
					text += ", "
				}
				edits = append(edits, edit{s.off(n.Fun.Pos()), s.off(n.Lparen) + 1, text})
			}
		case *ast.SelectorExpr:
			if sel, ok := eSel(n); ok && copied[sel] && !calls[n] {
				fail("%s: e.%s is used other than by a call", s.fset.Position(n.Pos()), sel)
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	for _, v := range pollVars {
		if polled[v] == 0 {
			return nil, fmt.Errorf("no loop over %s to poll in", v)
		}
	}

	// Apply the edits from the last one back, so that the offsets of the
	// others stay valid.
	end := s.off(fd.End())
	text := slices.Clone(s.src[start:end])
	slices.SortFunc(edits, func(a, b edit) int { return b.start - a.start })
	for i, ed := range edits {
		if i > 0 && ed.end > edits[i-1].start {
			return nil, fmt.Errorf("overlapping edits at offsets %d and %d", ed.start, edits[i-1].start)
		}
		text = slices.Concat(text[:ed.start-start], []byte(ed.text), text[ed.end-start:])
	}
	return text, nil
}

// isDrainCheck reports whether is is the statement
//
//	if cap(e.out)-len(e.out) < encOutReserve {
//		e.drain(false)
//	}
func isDrainCheck(s *source, is *ast.IfStmt) bool {
	if is.Init != nil || is.Else != nil || len(is.Body.List) != 1 {
		return false
	}
	cond := string(s.src[s.off(is.Cond.Pos()):s.off(is.Cond.End())])
	st := is.Body.List[0]
	body := string(s.src[s.off(st.Pos()):s.off(st.End())])
	return cond == "cap(e.out)-len(e.out) < encOutReserve" && body == "e.drain(false)"
}

// wholeLines extends [lo, hi) to the whole lines it is on, the newline
// after it included, and reports whether those lines hold nothing else.
func wholeLines(src []byte, lo, hi int) (int, int, bool) {
	for lo > 0 && (src[lo-1] == ' ' || src[lo-1] == '\t') {
		lo--
	}
	if lo > 0 && src[lo-1] != '\n' {
		return 0, 0, false
	}
	if hi < len(src) && src[hi] == '\n' {
		hi++
	} else {
		return 0, 0, false
	}
	return lo, hi, true
}

// usedImports returns the paths of the imports of m's file that m's
// declaration uses.
func usedImports(m *method) []string {
	byName := map[string]string{}
	for _, im := range m.s.file.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		n := p[strings.LastIndex(p, "/")+1:]
		if im.Name != nil {
			n = im.Name.Name
		}
		byName[n] = p
	}
	var out []string
	ast.Inspect(m.decl, func(n ast.Node) bool {
		if se, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := se.X.(*ast.Ident); ok && id.Obj == nil {
				if p, ok := byName[id.Name]; ok {
					out = append(out, p)
				}
			}
		}
		return true
	})
	return out
}

// license returns the comment that precedes the package clause of s.
func license(s *source) string {
	for _, cg := range s.file.Comments {
		if cg.End() < s.file.Package {
			return string(s.src[s.off(cg.Pos()):s.off(cg.End())]) + "\n"
		}
	}
	return ""
}

// check parses the generated file and verifies that no copy touches the
// output, directly or through a method or function in users (outputUsers),
// and that every copy of a caller of encCode passes blocks to the sink.
func check(src []byte, copied map[string]bool, users *outputUse) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, genFile, src, 0)
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				sel, ok := eSel(n)
				switch {
				case ok && slices.Contains(outputFields, sel):
					errs = append(errs, fmt.Errorf("%s: %s uses e.%s after the rewrite", fset.Position(n.Pos()), fd.Name.Name, sel))
				case ok && users.methods[sel] != "":
					errs = append(errs, fmt.Errorf("%s: %s uses e.%s, which touches the output (%s)", fset.Position(n.Pos()), fd.Name.Name, sel, users.methods[sel]))
				case !ok && isEncoderType(n.X) && users.methods[n.Sel.Name] != "":
					errs = append(errs, fmt.Errorf("%s: %s uses (*encoder).%s, which touches the output (%s)", fset.Position(n.Pos()), fd.Name.Name, n.Sel.Name, users.methods[n.Sel.Name]))
				}
			case *ast.Ident:
				if why := users.funcs[n.Name]; why != "" {
					errs = append(errs, fmt.Errorf("%s: %s uses %s, which touches the output (%s)", fset.Position(n.Pos()), fd.Name.Name, n.Name, why))
				}
			}
			return true
		})
	}
	n := 0
	for _, d := range f.Decls {
		if _, ok := d.(*ast.FuncDecl); ok {
			n++
		}
	}
	if n != len(copied) {
		errs = append(errs, fmt.Errorf("%d functions generated, want %d", n, len(copied)))
	}
	return errors.Join(errs...)
}

// outputUse holds the methods of *encoder and the functions of the codec
// package that touch the output, each with the way it does: an output
// field it uses (outputFields), or a call of another such method or
// function.
type outputUse struct {
	methods, funcs map[string]string
}

// outputUsers parses every Go file of the codec in dir, test files and the
// generated file excepted, and returns what touches the output. A method
// of *encoder (with any receiver name) or a function touches it if its
// body uses an output field of a parameter or receiver of type *encoder,
// or a method of *encoder or a function of the package that touches it,
// as a call or as a value. Files of every build configuration count: a
// helper that writes output on one platform writes it there.
func outputUsers(dir string) (*outputUse, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	type fn struct {
		direct  string          // the output field it uses, if any
		methods map[string]bool // the selectors on its *encoder variables
		funcs   map[string]bool // the identifiers it uses
	}
	methods, funcs := map[string]*fn{}, map[string]*fn{}
	for _, name := range names {
		base := filepath.Base(name)
		if strings.HasSuffix(base, "_test.go") || base == genFile {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			u := &fn{methods: map[string]bool{}, funcs: map[string]bool{}}
			enc := map[string]bool{} // the variables of type *encoder
			addParams := func(fl *ast.FieldList) {
				if fl == nil {
					return
				}
				for _, p := range fl.List {
					if st, ok := p.Type.(*ast.StarExpr); ok && isIdent(st.X, "encoder") {
						for _, n := range p.Names {
							enc[n.Name] = true
						}
					}
				}
			}
			addParams(fd.Recv)
			addParams(fd.Type.Params)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncLit:
					addParams(n.Type.Params)
				case *ast.SelectorExpr:
					if id, ok := n.X.(*ast.Ident); ok && enc[id.Name] {
						if slices.Contains(outputFields, n.Sel.Name) && u.direct == "" {
							u.direct = "it uses " + id.Name + "." + n.Sel.Name
						}
						u.methods[n.Sel.Name] = true
					} else if isEncoderType(n.X) {
						u.methods[n.Sel.Name] = true
					}
				case *ast.Ident:
					u.funcs[n.Name] = true
				}
				return true
			})
			switch {
			case fd.Recv == nil:
				funcs[fd.Name.Name] = u
			case len(fd.Recv.List) == 1 && isEncoderType(fd.Recv.List[0].Type):
				methods[fd.Name.Name] = u
			}
		}
	}

	// To a fixed point: a method or function touches the output if it
	// uses a field of it or something that touches it.
	use := &outputUse{methods: map[string]string{}, funcs: map[string]string{}}
	for changed := true; changed; {
		changed = false
		for _, set := range []struct {
			fns  map[string]*fn
			use  map[string]string
			kind string
		}{{methods, use.methods, "(*encoder)."}, {funcs, use.funcs, ""}} {
			for name, u := range set.fns {
				if set.use[name] != "" {
					continue
				}
				why := u.direct
				for m := range u.methods {
					if why == "" && use.methods[m] != "" && methods[m] != nil {
						why = "it calls (*encoder)." + m
					}
				}
				for f := range u.funcs {
					if why == "" && use.funcs[f] != "" && f != name {
						why = "it calls " + f
					}
				}
				if why != "" {
					set.use[name] = why
					changed = true
				}
			}
		}
	}
	if use.methods["encCode"] == "" {
		return nil, errors.New("(*encoder).encCode does not touch the output: the output fields are out of date")
	}
	return use, nil
}

// isIdent reports whether x is the identifier name.
func isIdent(x ast.Expr, name string) bool {
	id, ok := x.(*ast.Ident)
	return ok && id.Name == name
}

// isEncoderType reports whether x is *encoder or (*encoder).
func isEncoderType(x ast.Expr) bool {
	if p, ok := x.(*ast.ParenExpr); ok {
		x = p.X
	}
	st, ok := x.(*ast.StarExpr)
	return ok && isIdent(st.X, "encoder")
}
