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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// genStripInputs returns the files that _tools/genstrip reads when it
// generates from dir: its own sources and every Go file of the codec but
// the tests and the generated file (the call graph of its guard spans all
// of them, whatever their build constraints).
func genStripInputs(t *testing.T, dir string) []string {
	t.Helper()
	tool, err := filepath.Glob(filepath.Join("..", "..", "_tools", "genstrip", "*.go"))
	if err != nil || len(tool) == 0 {
		t.Fatalf("the sources of _tools/genstrip: %v", err)
	}
	codec, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range codec {
		if !strings.HasSuffix(f, "_test.go") && filepath.Base(f) != "x_enc_strip_gen.go" {
			out = append(out, f)
		}
	}
	return append(tool, out...)
}

// runGenStrip runs _tools/genstrip on the codec in dir (relative to the
// repository root, or absolute) and returns its output and error.
func runGenStrip(t *testing.T, dir string) ([]byte, []byte, error) {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	out := filepath.Join(t.TempDir(), "x_enc_strip_gen.go")
	cmd := exec.Command(goTool, "run", "./_tools/genstrip", "-dir", dir, "-o", out)
	cmd.Dir = filepath.Join("..", "..")
	if msg, err := cmd.CombinedOutput(); err != nil {
		return nil, msg, err
	}
	got, err := os.ReadFile(out)
	return got, nil, err
}

// TestGenStripFresh checks that x_enc_strip_gen.go is what _tools/genstrip
// generates from encode_strip.go and encode_std.go as they are, so that a
// change to the drop-in strip pipeline reaches the extended encoder. It
// runs with -short too: it takes about a second, and a stale file is a
// silent divergence otherwise.
func TestGenStripFresh(t *testing.T) {
	// go test caches a result with the files that the test process
	// opened: reading genstrip's inputs here, and not only in the child
	// process, makes a change to the tool or to a file of the codec that
	// this build does not compile run the test again.
	for _, f := range genStripInputs(t, ".") {
		if _, err := os.ReadFile(f); err != nil {
			t.Fatal(err)
		}
	}
	got, msg, err := runGenStrip(t, "internal/jpeg")
	if err != nil {
		t.Fatalf("go run ./_tools/genstrip: %v\n%s", err, msg)
	}
	want, err := os.ReadFile("x_enc_strip_gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("x_enc_strip_gen.go is out of date: run go run ./_tools/genstrip")
	}
}

// TestGenStripGuard checks that genstrip refuses a strip pipeline that
// writes output around the sink through a helper outside its sources: a
// method of *encoder, or a function (through another), in another file of
// the codec that calls encCode, called next to the pipeline's encCode.
func TestGenStripGuard(t *testing.T) {
	strip, err := os.ReadFile("encode_strip.go")
	if err != nil {
		t.Fatal(err)
	}
	const call = "\t\t\t\te.encCode()\n"
	if !bytes.Contains(strip, []byte(call)) {
		t.Fatalf("encode_strip.go has no line %q to replace", call)
	}
	for _, c := range []struct {
		name, helper, call string
	}{
		{"method", "func (x *encoder) encCodeTail() {\n\tif cap(x.out)-len(x.out) < encOutReserve {\n\t\tx.drain(false)\n\t}\n\tx.encCode()\n}\n", "e.encCodeTail()"},
		{"function", "func encCodeTail(e *encoder) { encCodeTail2(e) }\n\nfunc encCodeTail2(enc *encoder) { enc.encCode() }\n", "encCodeTail(e)"},
	} {
		dir := t.TempDir()
		for _, f := range genStripInputs(t, ".") {
			if filepath.Dir(f) != "." {
				continue // genstrip's own sources
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if f == "encode_strip.go" {
				// The helper before the call, which keeps the method a
				// caller of encCode, and so copied.
				b = bytes.Replace(b, []byte(call), []byte("\t\t\t\t"+c.call+"\n"+call), 1)
			}
			if err := os.WriteFile(filepath.Join(dir, f), b, 0o666); err != nil {
				t.Fatal(err)
			}
		}
		helper := "package jpeg\n\n" + c.helper
		if err := os.WriteFile(filepath.Join(dir, "zz_helper.go"), []byte(helper), 0o666); err != nil {
			t.Fatal(err)
		}
		_, msg, err := runGenStrip(t, dir)
		if err == nil || !bytes.Contains(msg, []byte("which touches the output")) {
			t.Errorf("%s: genstrip: %v\n%s\nwant it to refuse the helper", c.name, err, msg)
		} else {
			t.Logf("%s: %s", c.name, bytes.TrimSpace(msg))
		}
	}
}
