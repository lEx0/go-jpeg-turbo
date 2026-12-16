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
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"
	"time"
)

// xThresholds returns the thresholds of x_knobs.go by name.
func xThresholds() (ints map[string]*int, durations map[string]*time.Duration) {
	return map[string]*int{
		"xRSTMinIntervals":   &xRSTMinIntervals,
		"xPipeMinBlocks":     &xPipeMinBlocks,
		"xConvMinRows":       &xConvMinRows,
		"xProgPipeMinScans":  &xProgPipeMinScans,
		"xProgPipeMinBlocks": &xProgPipeMinBlocks,
		"xEncMinBands":       &xEncMinBands,
		"xEncMinBandRows":    &xEncMinBandRows,
	}, map[string]*time.Duration{
		"xMinWork":            &xMinWork,
		"xMinWorkPerHelper":   &xMinWorkPerHelper,
		"xBandsMinRecon":      &xBandsMinRecon,
		"xEncMinBandWork":     &xEncMinBandWork,
		"xEncProgMinScanWork": &xEncProgMinScanWork,
	}
}

// xZeroThresholds sets every threshold to 0 until the end of the test, so
// that every stage takes inputs of any size. The tests that call it must
// not run in parallel with others.
func xZeroThresholds(tb testing.TB) {
	ints, durations := xThresholds()
	for _, p := range ints {
		v := *p
		*p = 0
		tb.Cleanup(func() { *p = v })
	}
	for _, p := range durations {
		v := *p
		*p = 0
		tb.Cleanup(func() { *p = v })
	}
}

// TestXZeroThresholds checks that xThresholds names every variable of the
// first var block of x_knobs.go, the thresholds, and that
// xZeroThresholds zeroes them for the test only.
func TestXZeroThresholds(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "x_knobs.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, decl := range f.Decls {
		if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.VAR {
			for _, spec := range g.Specs {
				for _, n := range spec.(*ast.ValueSpec).Names {
					declared = append(declared, n.Name)
				}
			}
			break
		}
	}
	ints, durations := xThresholds()
	var named []string
	for n := range ints {
		named = append(named, n)
	}
	for n := range durations {
		named = append(named, n)
	}
	slices.Sort(declared)
	slices.Sort(named)
	if !slices.Equal(declared, named) {
		t.Fatalf("x_knobs.go declares the thresholds %v, xThresholds names %v", declared, named)
	}

	t.Run("zero", func(t *testing.T) {
		xZeroThresholds(t)
		for n, p := range ints {
			if *p != 0 {
				t.Errorf("%s = %d", n, *p)
			}
		}
		for n, p := range durations {
			if *p != 0 {
				t.Errorf("%s = %v", n, *p)
			}
		}
	})
	for n, p := range ints {
		if *p == 0 {
			t.Errorf("%s is still 0 after the test", n)
		}
	}
	for n, p := range durations {
		if *p == 0 {
			t.Errorf("%s is still 0 after the test", n)
		}
	}
}
