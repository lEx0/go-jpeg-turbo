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

// Command gates runs the drop-in gates of the extended API
// (docs/extended-api.md §11) on the working tree. They check that the code
// of the extended decoder and encoder changes nothing for programs that use
// package jpeg alone:
//
//	g1  the hot functions of the codec (§10.2's list and the encoder's
//	    loops) compile to the same machine code (go build -gcflags=-S) and
//	    get the same inlining and escape decisions (-gcflags=-m=2) as at
//	    the base ref, for GOARCH=arm64 and for amd64 at GOAMD64=v1 and v3,
//	    and no assembly file changed. The functions that the hooks change
//	    (decode, processSOS, makeImg) may differ: their diffs are printed
//	    for review.
//	g4  unsafe.Sizeof(decoder{}) stays in the 16384-byte size class
//	    (TestXDecoderSize).
//	g5  a program that decodes and encodes through package jpeg, built
//	    for arm64 and amd64, holds none of the extended decoder's type
//	    names, links no x-, X- or ext-prefixed function of the codec
//	    package (go tool nm, of a build without inlining in the codec), and
//	    grows by at most 0.5% over the same program built now at the base
//	    ref (its sections, without the padding of the segments to pages,
//	    in builds with -trimpath, so that the checkouts' paths do not
//	    count: see g5Budget), and links no generated equality or hash
//	    function that the base's does not (one of a type of the extended
//	    code is linked if a hook's signature reaches the type), and no
//	    symbol of the module that the base's program, built the same way,
//	    lacks, but the few of g5NewSymbols (a function that phase 0 added
//	    to the core). Control builds that make NewXDecoder reachable must
//	    show the names and the symbols, or the checks are blind.
//	g6  the fork sentinels: the hashes of the originals of the forked
//	    code (TestXForkSentinel, TestXBandsForkSentinel, TestXForkSums)
//	    and the generated strip encoders (TestGenStripFresh).
//	g7  the fast-path counters (TestXCounts).
//
// G2 (benchmarks) and G3 (the test suites, make rosetta) are not here: they
// are the existing make targets.
//
// Run from the repository root, with the gates to run as arguments (all of
// them by default):
//
//	go run ./_tools/gates [-base ref] [-work dir] [-keep] [g1 g4 g5 g6 g7]
//
// or make gates. G1 and G5 check out the base ref with git worktree add
// in the work directory and remove it when they are done, unless -keep is
// given; a kept checkout is used again by the next run with the same work
// directory. The compiler output, the per-function listings and diffs, and
// the binaries stay in the work directory when -work names it, when a
// gate fails, or with -keep.
//
// The default base is 435f5e4, the last commit before phase 0 of the
// extended API: the codec there is in package jpeg, and the gates compare
// it with internal/jpeg (package paths are normalised). Once phase 0 is
// merged, its merge commit is the base for every later change to shared
// code (§10.2).
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

var (
	flagBase  = flag.String("base", "435f5e4", "git `ref` that g1 and g5 compare the working tree with")
	flagWork  = flag.String("work", "", "`directory` for the base checkout, the compiler output and the binaries (default: a new temporary directory)")
	flagKeep  = flag.Bool("keep", false, "keep the base checkout and the work directory")
	flagGo    = flag.String("go", "go", "the go `command`")
	flagLines = flag.Int("difflines", 120, "print at most `n` lines of each diff (0: all of them); the work directory has them in full")
)

// allGates are the gates in the order they run: the quick tests first.
var allGates = []string{"g4", "g6", "g7", "g1", "g5"}

// A result is a gate's verdict and the lines that sum it up.
type result struct {
	gate    string
	ok      bool
	summary []string
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("gates: ")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: go run ./_tools/gates [flags] [%s]\n", strings.Join(allGates, " "))
		flag.PrintDefaults()
	}
	flag.Parse()
	gates, err := selectGates(flag.Args())
	if err != nil {
		log.Print(err)
		flag.Usage()
		os.Exit(2)
	}

	root, err := moduleRoot()
	if err != nil {
		log.Fatal(err)
	}
	work := *flagWork
	tempWork := work == ""
	if tempWork {
		if work, err = os.MkdirTemp("", "gates-"); err != nil {
			log.Fatal(err)
		}
	} else if work, err = filepath.Abs(work); err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o777); err != nil {
		log.Fatal(err)
	}
	// The go commands run in the work directory find it with getcwd, which
	// returns its real path: os/exec sets PWD only for a command without
	// an environment of its own, and the PWD they inherit names the
	// checkout. G5's control overlays a file under the work directory, by
	// name, so the names must be the real ones too: on macOS os.MkdirTemp
	// returns a path under /var/folders, a link to /private/var/folders,
	// and with it the control saw nothing.
	if work, err = filepath.EvalSymlinks(work); err != nil {
		log.Fatal(err)
	}

	cur, err := loadTree("new", "working tree", root)
	if err != nil {
		log.Fatal(err)
	}
	var base *tree
	removeBase := func() {}
	if slices.Contains(gates, "g1") || slices.Contains(gates, "g5") {
		base, removeBase, err = checkoutBase(root, *flagBase, work)
		if err != nil {
			log.Fatal(err)
		}
	}
	fmt.Printf("working tree: %s (codec in %s)\n", cur.dir, cur.codec)
	if base != nil {
		fmt.Printf("base:         %s at %s (codec in %s)\n", base.desc, base.dir, base.codec)
	}
	fmt.Printf("work dir:     %s\n", work)

	var results []result
	for _, g := range gates {
		fmt.Printf("\n==== %s\n", strings.ToUpper(g))
		var r result
		switch g {
		case "g1":
			r = gateG1(base, cur, filepath.Join(work, "g1"))
		case "g5":
			r = gateG5(base, cur, filepath.Join(work, "g5"))
		default:
			r = gateTest(g, cur)
		}
		results = append(results, r)
	}
	removeBase()

	fmt.Printf("\n==== summary\n")
	failed := false
	for _, r := range results {
		verdict := "PASS"
		if !r.ok {
			verdict = "FAIL"
			failed = true
		}
		fmt.Printf("%s  %s\n", strings.ToUpper(r.gate), verdict)
		for _, s := range r.summary {
			fmt.Printf("     %s\n", s)
		}
	}
	switch {
	case *flagKeep || failed:
		fmt.Printf("\nthe outputs are in %s\n", work)
	case tempWork:
		os.RemoveAll(work)
	}
	if failed {
		os.Exit(1)
	}
}

// selectGates returns the gates named in args, in the order of allGates,
// or all of them.
func selectGates(args []string) ([]string, error) {
	if len(args) == 0 {
		return allGates, nil
	}
	for _, a := range args {
		if !slices.Contains(allGates, strings.ToLower(a)) {
			return nil, fmt.Errorf("unknown gate %q", a)
		}
	}
	var gates []string
	for _, g := range allGates {
		if slices.ContainsFunc(args, func(a string) bool { return strings.EqualFold(a, g) }) {
			gates = append(gates, g)
		}
	}
	return gates, nil
}

// A tree is a checkout of the module: the working tree or the base ref.
type tree struct {
	label string // "base" or "new", in file names
	desc  string // the ref and its commit, or "working tree"
	dir   string // absolute
	mod   modFile
	codec string // directory of the codec package: internal/jpeg, or jpeg before phase 0
}

// modFile is the part of go mod edit -json's output that the gates use.
type modFile struct {
	Module  struct{ Path string }
	Go      string
	Require []struct {
		Path    string
		Version string
	}
}

func loadTree(label, desc, dir string) (*tree, error) {
	t := &tree{label: label, desc: desc, dir: dir}
	out, err := goCmd(dir, nil, "mod", "edit", "-json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(out, &t.mod); err != nil {
		return nil, fmt.Errorf("%s: go mod edit -json: %v", dir, err)
	}
	// The codec moved from jpeg to internal/jpeg in phase 0; reader.go is
	// in it on both sides of the move.
	for _, c := range []string{"internal/jpeg", "jpeg"} {
		if _, err := os.Stat(filepath.Join(dir, c, "reader.go")); err == nil {
			t.codec = c
			return t, nil
		}
	}
	return nil, fmt.Errorf("%s: no codec package (internal/jpeg/reader.go or jpeg/reader.go)", dir)
}

// moduleRoot returns the directory of the main module, which must be this
// repository's.
func moduleRoot() (string, error) {
	out, err := goCmd(".", nil, "env", "GOMOD")
	if err != nil {
		return "", err
	}
	gomod := strings.TrimSpace(string(out))
	if gomod == "" || gomod == os.DevNull {
		return "", errors.New("not in a module: run the gates from the repository root")
	}
	return filepath.Dir(gomod), nil
}

// checkoutBase checks ref out with git worktree add, in a directory of
// work named after its commit, or uses the checkout that an earlier run
// with -keep left there. The returned function removes the checkout,
// unless -keep is given.
func checkoutBase(root, ref, work string) (*tree, func(), error) {
	out, err := gitCmd(root, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return nil, nil, fmt.Errorf("base %q is not a commit: %v", ref, err)
	}
	sha := strings.TrimSpace(string(out))
	dir := filepath.Join(work, "base-"+sha[:12])
	if _, err := os.Stat(dir); err == nil {
		// A worktree has a .git file; without one, git would look for the
		// repository above dir.
		head, err := gitCmd(dir, "rev-parse", "HEAD")
		if _, gerr := os.Stat(filepath.Join(dir, ".git")); gerr != nil || err != nil || strings.TrimSpace(string(head)) != sha {
			return nil, nil, fmt.Errorf("%s exists and is not a checkout of %s: remove it or use another -work", dir, sha)
		}
		if st, err := gitCmd(dir, "status", "--porcelain"); err != nil || len(st) > 0 {
			return nil, nil, fmt.Errorf("%s is not a clean checkout of %s: remove it (git worktree remove) or use another -work", dir, sha)
		}
	} else if _, err := gitCmd(root, "worktree", "add", "--detach", "--quiet", dir, sha); err != nil {
		return nil, nil, err
	}
	remove := func() {}
	if !*flagKeep {
		remove = func() {
			if _, err := gitCmd(root, "worktree", "remove", dir); err != nil {
				log.Printf("could not remove the base checkout: %v", err)
			}
		}
	}
	t, err := loadTree("base", fmt.Sprintf("%s (%s)", ref, sha[:12]), dir)
	if err != nil {
		remove()
		return nil, nil, err
	}
	return t, remove, nil
}

// goCmd runs the go command in dir with env added to the environment and
// returns its standard output and error, combined. GOWORK=off keeps a
// go.work file above a checkout out of its builds.
func goCmd(dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command(*flagGo, args...)
	cmd.Dir = dir
	env = append([]string{"GOWORK=off"}, env...)
	cmd.Env = append(os.Environ(), env...)
	return run(cmd, env)
}

func gitCmd(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return run(cmd, nil)
}

// run runs cmd, whose environment has env added, and returns its standard
// output and error, combined.
func run(cmd *exec.Cmd, env []string) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		prefix := strings.Join(env, " ")
		if prefix != "" {
			prefix += " "
		}
		return out.Bytes(), fmt.Errorf("%s%s (in %s): %v\n%s", prefix, strings.Join(cmd.Args, " "), cmd.Dir, err, tail(out.Bytes(), 40))
	}
	return out.Bytes(), nil
}

// tail returns the last n lines of b.
func tail(b []byte, n int) string {
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = append([]string{"..."}, lines[len(lines)-n:]...)
	}
	return strings.Join(lines, "\n")
}

// gateTests are the tests behind the gates that are tests. G6 has one
// per kind of copy of the core: the progressive scan loop
// (TestXForkSentinel), the loop of reconstructProgressiveImage in the
// conversion bands (TestXBandsForkSentinel), the colour conversions and
// makeImg that the output reuses (TestXForkSums), and the strip
// encoders that genstrip generates from the encoder's sources
// (TestGenStripFresh).
var gateTests = map[string][]string{
	"g4": {"TestXDecoderSize"},
	"g6": {"TestXForkSentinel", "TestXBandsForkSentinel", "TestXForkSums", "TestGenStripFresh"},
	"g7": {"TestXCounts"},
}

// gateTest runs the tests behind gate g in the codec package of t. go
// test passes when -run matches no test, so each test's own PASS line
// must be in the output.
func gateTest(g string, t *tree) result {
	names := gateTests[g]
	r := result{gate: g}
	out, err := goCmd(t.dir, nil, "test", "-count=1", "-v", "-run", "^("+strings.Join(names, "|")+")$", "./"+t.codec)
	fmt.Print(string(out))
	var missing []string
	for _, name := range names {
		if !bytes.Contains(out, []byte("--- PASS: "+name+" ")) {
			missing = append(missing, name)
		}
	}
	switch {
	case err != nil:
		r.summary = append(r.summary, strings.Join(names, ", ")+": failed")
	case len(missing) > 0:
		r.summary = append(r.summary, strings.Join(missing, ", ")+" did not run: no such test in ./"+t.codec)
	default:
		r.ok = true
		r.summary = append(r.summary, strings.Join(names, ", ")+" passed")
		// The tests' log lines (t.Logf), such as G4's size.
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "    ") && strings.Contains(l, "_test.go:") {
				r.summary = append(r.summary, strings.TrimSpace(l))
			}
		}
	}
	return r
}
