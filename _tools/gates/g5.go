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
	"bytes"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// g5Program is the drop-in program behind the size baselines of
// docs/extended-api.md §11: it decodes and encodes through package jpeg
// and nothing else of the module. The module path is filled in.
const g5Program = `package main

import (
	"bytes"
	"image"
	"os"

	"%s/jpeg"
)

func main() {
	b, _ := os.ReadFile(os.Args[1])
	m, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		panic(err)
	}
	var w bytes.Buffer
	_ = jpeg.Encode(&w, m, nil)
	_ = image.Rect(0, 0, 1, 1)
}
`

// g5Control is added to the codec of the working tree, through an
// overlay, in the control builds of the program: it makes NewXDecoder
// reachable, so the checks must find the extended code there. If they do
// not, they are blind (a toolchain that names symbols or types
// differently) and G5 fails. No environment variable holds a NUL byte,
// but the linker cannot know that.
const g5Control = `package %s

import "os"

var gatesControl any

func init() {
	if os.Getenv("GATES_CONTROL") == "\x00" {
		gatesControl = NewXDecoder()
	}
}
`

// g5Types are the types of the extended decoder's state, which only
// NewXDecoder creates. A program that converts, asserts or calls them
// holds their runtime type names ("*jpeg.extState"), even where the calls
// are inlined and go tool nm shows no symbol of them, and even if it only
// asserts the type. The interface xHooks and xScan, the type of its scan
// method's parameter, are in every build: the decoder's ext field has
// type xHooks (H1). So is any code that their type descriptors reach,
// such as the equality function that the compiler generates for a
// comparable type: G5 checks the generated functions apart (genSymbols).
var g5Types = []string{"extState", "XDecoder"}

// g5NewSymbols are the symbols of the module that the drop-in program may
// link and the base's does not, as the normaliser writes them: the code
// that phase 0 added to the core and G1 lets differ. (*decoder).layout is
// the geometry that makeImg and the header hooks share (§12, phase 0
// step 3). Any other new symbol is code that the drop-in program did not
// run before: an extended function under a name without the prefixes
// that extSymbols knows, a dynamic initializer of a variable in an x_
// file or in a package that only the extended code needs
// (internal/workers), or a change to the core that G1 must show.
var g5NewSymbols = []string{"jpeg.(*decoder).layout"}

// g5Budget is how much the drop-in program may grow over the base's: a
// fraction of the base's file size, applied to the growth of its content
// (contentSize) in builds with -trimpath. The file size moves in whole
// pages of the segments (16 KiB on darwin/arm64, more than the budget of
// about 12 KiB), so it can jump past the budget for a few bytes of code,
// or hide a growth under it, depending on where the base's segments end.
// At phase 0 the content grows by 6104 B on darwin/arm64 and 7521 B on
// amd64, with go1.27.1 and with a patched go1.27.1 in another directory
// alike; the arm64 file grows by 1600 B with the first and by 18112 B
// with the second, whose base ends 16 KiB lower. Comments count too: a
// line added to one moves the code below it, and the line tables change
// size (-86 B on arm64 and -45 B on amd64 for the documentation of H3).
const g5Budget = 0.005

// g5Targets are the builds that G5 checks, with the sizes in the spec
// (go1.27.1 on darwin at 01774b0, the same code as 435f5e4). Those are a
// reference only: the budget applies to the base built now, with the same
// toolchain.
var g5Targets = []struct {
	goarch, goamd64 string
	spec            int64
}{
	{"arm64", "", 2485266},
	{"amd64", "v1", 2654160},
}

func gateG5(base, cur *tree, work string) result {
	r := result{gate: "g5", ok: true}
	fail := func(format string, args ...any) {
		r.ok = false
		r.summary = append(r.summary, fmt.Sprintf(format, args...))
	}

	codecPath := cur.mod.Module.Path + "/" + cur.codec
	extSym := extSymbols(codecPath)
	modSym := regexp.MustCompile(regexp.QuoteMeta(cur.mod.Module.Path) + `/`)
	// The symbol check runs on a build without inlining in the codec: an
	// extended function inlined into the core (a hook calling a small
	// *extState method directly) has no symbol of its own otherwise.
	noInline := "-gcflags=" + codecPath + "=-l"
	baseNoInline := "-gcflags=" + base.mod.Module.Path + "/" + base.codec + "=-l"

	pkg, control, err := writeControl(cur, work)
	if err != nil {
		fail("%v", err)
		return r
	}
	types := make([]string, len(g5Types))
	for i, t := range g5Types {
		types[i] = pkg + "." + t
	}

	for _, tg := range g5Targets {
		env := []string{"GOARCH=" + tg.goarch}
		if tg.goamd64 != "" {
			env = append(env, "GOAMD64="+tg.goamd64)
		}
		fmt.Printf("\n== %s (%s)\n", tg.goarch, strings.Join(env, " "))
		failed := func(format string, args ...any) {
			fail(tg.goarch+": "+format, args...)
		}

		// The size, against the same program at the base. The budget
		// applies to builds with -trimpath: without it, the line tables
		// and DWARF hold the file names of the sources under the two
		// checkouts' directories, and the content would grow or shrink by
		// about 24 B per character of difference in their lengths, not
		// with the code. The file sizes come from builds with the default
		// flags, as the spec's baselines were built.
		sb, err := buildProgram(base, env, work, "")
		if err != nil {
			failed("%v", err)
			continue
		}
		sn, err := buildProgram(cur, env, work, "")
		if err != nil {
			failed("%v", err)
			continue
		}
		tb, err := buildProgram(base, env, work, "trimpath", "-trimpath")
		if err != nil {
			failed("%v", err)
			continue
		}
		tn, err := buildProgram(cur, env, work, "trimpath", "-trimpath")
		if err != nil {
			failed("%v", err)
			continue
		}
		delta := sn.size - sb.size
		pct := 100 * float64(delta) / float64(sb.size)
		cdelta := tn.content - tb.content
		limit := int64(float64(sb.size) * g5Budget)
		verdict := "ok"
		if cdelta > limit {
			verdict = "OVER BUDGET"
			failed("the content grows by %+d B (%+.3f%%) over the base's: more than the budget of %d B (%.1f%% of the base's %d B)",
				cdelta, 100*float64(cdelta)/float64(sb.size), limit, 100*g5Budget, sb.size)
		}
		fmt.Printf("file:    base %d B, working tree %d B: %+d B (%+.3f%%)\n", sb.size, sn.size, delta, pct)
		fmt.Printf("content (-trimpath): base %d B, working tree %d B: %+d B (%+.3f%% of the base's file), budget %+d B (%.1f%%): %s\n",
			tb.content, tn.content, cdelta, 100*float64(cdelta)/float64(sb.size), limit, 100*g5Budget, verdict)
		spec := fmt.Sprintf("%+d B (%+.3f%%) against the spec's %d B", sn.size-tg.spec, 100*float64(sn.size-tg.spec)/float64(tg.spec), tg.spec)
		if runtime.GOOS != "darwin" {
			spec = "the spec's sizes are of darwin builds"
		}
		fmt.Printf("         %s\n", spec)

		// The extended types' names, in the program as built.
		found, err := grepFile(sn.bin, types)
		if err != nil {
			failed("%v", err)
			continue
		}
		fmt.Printf("type names %s: %d found\n", strings.Join(types, ", "), len(found))
		if len(found) > 0 {
			failed("the drop-in program holds the type %s of the extended code", strings.Join(found, ", "))
		}

		// The functions that the compiler generates, new in the working
		// tree. Their names (type:.eq.M20K4M32) give a type's memory
		// layout, not the type, so the extended code's pattern cannot see
		// them; one of a type of the extended code is linked into every
		// program if xHooks reaches the type (a hook's parameter).
		norm := newNormaliser(cur.mod.Module.Path)
		gb, gerr := genSyms(work, tb.bin, norm)
		gn, nerr := genSyms(work, tn.bin, norm)
		if err := errors.Join(gerr, nerr); err != nil {
			failed("%v", err)
			continue
		}
		_, added := setDiff(gb, gn)
		fmt.Printf("generated equality and hash functions: base %d, working tree %d, %d new\n", len(gb), len(gn), len(added))
		printList("", added)
		if len(added) > 0 {
			failed("the drop-in program links %d generated equality or hash function(s) that the base's does not, such as %s: "+
				"a comparable type that a hook's signature reaches (give it a field _ [0]func()), or a comparable type of the core that is new or changed its layout",
				len(added), added[0])
		}

		// The extended code's symbols, without inlining.
		sl, err := buildProgram(cur, env, work, "noinline", noInline)
		if err != nil {
			failed("%v", err)
			continue
		}
		ext, mod, err := nmSyms(work, sl.bin, extSym, modSym)
		if err != nil {
			failed("%v", err)
			continue
		}
		fmt.Printf("nm (%s): %d symbols of the module, %d of the extended code\n", noInline, len(mod), len(ext))
		printList("", ext)
		switch {
		case len(mod) == 0:
			failed("go tool nm shows no symbol of %s: the check is blind", cur.mod.Module.Path)
		case len(ext) > 0:
			failed("the drop-in program links %d symbol(s) of the extended code, such as %s", len(ext), ext[0])
		}

		// Every symbol of the module, against the base's program built
		// the same way: the names of the extended code are a convention,
		// and the other packages of the module have none.
		bl, err := buildProgram(base, env, work, "noinline", baseNoInline)
		if err != nil {
			failed("%v", err)
			continue
		}
		mb, berr := normSyms(work, bl.bin, modSym, norm)
		mn, nerr := normSyms(work, sl.bin, modSym, norm)
		if err := errors.Join(berr, nerr); err != nil {
			failed("%v", err)
			continue
		}
		newSyms, allowed := newSymbols(mb, mn)
		fmt.Printf("symbols of the module: base %d, working tree %d, %d new (%d allowed: %s)\n",
			len(mb), len(mn), len(newSyms)+len(allowed), len(allowed), strings.Join(allowed, ", "))
		printList("", newSyms)
		if len(newSyms) > 0 {
			failed("the drop-in program links %d symbol(s) of the module that the base's does not, such as %s: "+
				"code of the extended API that the drop-in path reaches, or a change to the core (allow it in g5NewSymbols once G1 shows it)",
				len(newSyms), newSyms[0])
		}

		// The controls: the checks must see the extended code where it is.
		if control == "" {
			fmt.Printf("no NewXDecoder in ./%s: no control builds\n", cur.codec)
			continue
		}
		sc, err := buildProgram(cur, env, work, "control", "-overlay", control)
		if err != nil {
			failed("control: %v", err)
			continue
		}
		cfound, err := grepFile(sc.bin, types)
		if err != nil {
			failed("control: %v", err)
			continue
		}
		scl, err := buildProgram(cur, env, work, "control-noinline", "-overlay", control, noInline)
		if err != nil {
			failed("control: %v", err)
			continue
		}
		cext, _, err := nmSyms(work, scl.bin, extSym, modSym)
		if err != nil {
			failed("control: %v", err)
			continue
		}
		mc, err := normSyms(work, scl.bin, modSym, norm)
		if err != nil {
			failed("control: %v", err)
			continue
		}
		cnew, _ := newSymbols(mb, mc)
		fmt.Printf("control (NewXDecoder reachable): type names found: %s; %d symbols of the extended code; %d new symbols of the module\n",
			strings.Join(cfound, ", "), len(cext), len(cnew))
		if len(cfound) == 0 {
			failed("control: a program that links NewXDecoder holds none of the type names %s: the check is blind", strings.Join(types, ", "))
		}
		if len(cext) == 0 {
			failed("control: a program that links NewXDecoder shows no symbol of the extended code: the check is blind")
		}
		if len(cnew) == 0 {
			failed("control: a program that links NewXDecoder shows no symbol of the module that the base's lacks: the check is blind")
		}
		if r.ok {
			r.summary = append(r.summary, fmt.Sprintf("%s: %d B, %+d B (%+.3f%%) over the base, content %+d B of a budget of %d B, %s; no extended code linked, no new symbol of the module but %d allowed (controls: %d symbols, %d new, %d type names)",
				tg.goarch, sn.size, delta, pct, cdelta, limit, spec, len(g5NewSymbols), len(cext), len(cnew), len(cfound)))
		}
	}
	return r
}

// A program is a build of g5Program.
type program struct {
	bin     string
	size    int64 // of the file
	content int64 // contentSize
}

// buildProgram builds g5Program against the tree t, in a module of its own
// that replaces the module with t's directory, as the spec's baselines
// were built (module binsize, a replace to the checkout, the default
// flags), with the build flags flags. The binary is named after t, the
// architecture and variant.
//
// The replace names t's directory through a symbolic link, ./src, so that
// the path that the build information records for the replacement (twice
// in the binary, -trimpath or not) is the same for every tree: with the
// checkout's own path, the content would differ by twice the difference
// in the lengths of the two checkouts' paths, plus alignment.
func buildProgram(t *tree, env []string, work, variant string, flags ...string) (program, error) {
	dir := filepath.Join(work, t.label)
	if err := os.MkdirAll(filepath.Join(dir, "dropin"), 0o777); err != nil {
		return program{}, err
	}
	src := filepath.Join(dir, "src")
	if l, err := os.Readlink(src); err != nil || l != t.dir {
		if err := os.Remove(src); err != nil && !os.IsNotExist(err) {
			return program{}, err
		}
		if err := os.Symlink(t.dir, src); err != nil {
			return program{}, err
		}
	}
	mod := t.mod.Module.Path
	var gomod strings.Builder
	fmt.Fprintf(&gomod, "module binsize\n\ngo %s\n\nrequire %s v0.0.0\n", t.mod.Go, mod)
	if len(t.mod.Require) > 0 {
		gomod.WriteString("\nrequire (\n")
		for _, r := range t.mod.Require {
			fmt.Fprintf(&gomod, "\t%s %s // indirect\n", r.Path, r.Version)
		}
		gomod.WriteString(")\n")
	}
	fmt.Fprintf(&gomod, "\nreplace %s => ./src\n", mod)
	gosum, err := os.ReadFile(filepath.Join(t.dir, "go.sum"))
	if err != nil && !os.IsNotExist(err) {
		return program{}, err
	}
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"go.mod", []byte(gomod.String())},
		{"go.sum", gosum},
		{"dropin/main.go", fmt.Appendf(nil, g5Program, mod)},
	} {
		if err := os.WriteFile(filepath.Join(dir, f.name), f.data, 0o666); err != nil {
			return program{}, err
		}
	}

	name := t.label + "-" + strings.TrimPrefix(env[0], "GOARCH=")
	if variant != "" {
		name += "-" + variant
	}
	bin := filepath.Join(work, name)
	args := slices.Concat([]string{"build", "-buildvcs=false", "-o", bin}, flags, []string{"./dropin"})
	if _, err := goCmd(dir, env, args...); err != nil {
		return program{}, err
	}
	st, err := os.Stat(bin)
	if err != nil {
		return program{}, err
	}
	content, err := contentSize(bin)
	if err != nil {
		return program{}, err
	}
	return program{bin: bin, size: st.Size(), content: content}, nil
}

// contentSize returns the bytes of the executable name that its sections
// hold in the file, and on Mach-O its __LINKEDIT segment (the symbol and
// string tables and the code signature, which are no sections there):
// the file without the padding that aligns the segments to pages.
func contentSize(name string) (int64, error) {
	if f, err := macho.Open(name); err == nil {
		defer f.Close()
		var n int64
		for _, s := range f.Sections {
			switch s.Flags & 0xff { // the section type
			case 0x1, 0xc, 0x12: // S_ZEROFILL, S_GB_ZEROFILL, S_THREAD_LOCAL_ZEROFILL
			default:
				n += int64(s.Size)
			}
		}
		for _, l := range f.Loads {
			if seg, ok := l.(*macho.Segment); ok && seg.Name == "__LINKEDIT" {
				n += int64(seg.Filesz)
			}
		}
		return n, nil
	}
	if f, err := elf.Open(name); err == nil {
		defer f.Close()
		var n int64
		for _, s := range f.Sections {
			if s.Type != elf.SHT_NOBITS {
				n += int64(s.Size)
			}
		}
		return n, nil
	}
	if f, err := pe.Open(name); err == nil {
		defer f.Close()
		var n int64
		for _, s := range f.Sections {
			n += int64(s.Size)
		}
		return n, nil
	}
	return 0, fmt.Errorf("%s: not a Mach-O, ELF or PE file", name)
}

// nmSyms returns the symbols of the binary bin that ext and mod match.
func nmSyms(work, bin string, ext, mod *regexp.Regexp) (extSyms, modSyms []string, err error) {
	out, err := goCmd(work, nil, "tool", "nm", bin)
	if err != nil {
		return nil, nil, err
	}
	return grepSyms(string(out), ext), grepSyms(string(out), mod), nil
}

// genSyms returns the generated equality and hash functions of the
// binary bin (genSymbols), as normSyms does.
func genSyms(work, bin string, norm *normaliser) ([]string, error) {
	return normSyms(work, bin, genSymbols, norm)
}

// normSyms returns the symbols of the binary bin that re matches, sorted
// and without repeats, with the package paths in their names normalised
// by norm: the codec is jpeg at the base of phase 0 and internal/jpeg
// after it, where jpeg is the facade.
func normSyms(work, bin string, re *regexp.Regexp, norm *normaliser) ([]string, error) {
	out, err := goCmd(work, nil, "tool", "nm", bin)
	if err != nil {
		return nil, err
	}
	syms := grepSyms(string(out), re)
	for i, s := range syms {
		syms[i] = norm.str(s)
	}
	slices.Sort(syms)
	return slices.Compact(syms), nil
}

// newSymbols returns the symbols of cur that base lacks, apart from those
// of g5NewSymbols, which it returns as allowed. Both lists are sorted and
// without repeats.
func newSymbols(base, cur []string) (added, allowed []string) {
	for _, s := range cur {
		switch {
		case slices.Contains(base, s):
		case slices.Contains(g5NewSymbols, s):
			allowed = append(allowed, s)
		default:
			added = append(added, s)
		}
	}
	return added, allowed
}

// grepFile returns the strings of list that the file name holds.
func grepFile(name string, list []string) ([]string, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, s := range list {
		if bytes.Contains(b, []byte(s)) {
			found = append(found, s)
		}
	}
	return found, nil
}

// writeControl writes g5Control and an overlay that adds it to the codec
// of t. It returns the codec's package name and the overlay's file name,
// or "" if the codec has no NewXDecoder.
func writeControl(t *tree, work string) (pkg, overlay string, err error) {
	if err := os.MkdirAll(work, 0o777); err != nil {
		return "", "", err
	}
	dir := filepath.Join(t.dir, t.codec)
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return "", "", err
	}
	found := false
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return "", "", err
		}
		pkg = f.Name.Name
		found = found || slices.ContainsFunc(f.Decls, func(d ast.Decl) bool {
			fd, ok := d.(*ast.FuncDecl)
			return ok && fd.Recv == nil && fd.Name.Name == "NewXDecoder" && fd.Type.Params.NumFields() == 0
		})
	}
	if pkg == "" {
		return "", "", fmt.Errorf("%s: no Go files", dir)
	}
	if !found {
		return pkg, "", nil
	}
	src := filepath.Join(work, "zz_gates_control.go")
	if err := os.WriteFile(src, fmt.Appendf(nil, g5Control, pkg), 0o666); err != nil {
		return "", "", err
	}
	// The builds see the tree through buildProgram's link, src; the
	// tree's own path is there too, for a build that names it.
	ov, err := json.Marshal(map[string]map[string]string{
		"Replace": {
			filepath.Join(work, t.label, "src", t.codec, "zz_gates_control.go"): src,
			filepath.Join(dir, "zz_gates_control.go"):                           src,
		},
	})
	if err != nil {
		return "", "", err
	}
	overlay = filepath.Join(work, "control.json")
	return pkg, overlay, os.WriteFile(overlay, ov, 0o666)
}

// extSymbols matches the symbols of the extended code in the codec
// package at path: its x-, X- and ext-prefixed names (x_*.go, §3),
// their methods and the itab of extState as xHooks. go tool nm prints a
// method as path.(*T).m and an itab as go:itab.*path.T,path.I.
func extSymbols(path string) *regexp.Regexp {
	return regexp.MustCompile(regexp.QuoteMeta(path) + `\.(?:\(\*?)?(?:x|X|ext|NewX)`)
}

// genSymbols matches the equality and hash functions that the compiler
// generates for comparable types, named after the type or after its
// memory layout (type:.eq.M20K4M32: 20 bytes of memory, 4 to skip, 32 of
// memory).
var genSymbols = regexp.MustCompile(`^type:\.(?:eq|hash)\.`)

// grepSyms returns the names of the symbols in go tool nm's output that
// re matches.
func grepSyms(nm string, re *regexp.Regexp) []string {
	var out []string
	for _, l := range strings.Split(nm, "\n") {
		f := strings.Fields(l)
		if len(f) < 3 {
			continue
		}
		// address, type, name; the name may hold spaces (go:string."...").
		name := strings.Join(f[2:], " ")
		if re.MatchString(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
