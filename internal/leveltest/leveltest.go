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

// Package leveltest selects the SIMD level of the kernels for the tests of
// the packages that reach them through the codec (jpegdec, jpegenc), as
// internal/jpeg's tests select it for themselves (level_test.go there):
// the environment variable JPEG_TURBO_LEVEL (go, sse41, avx2 or avx512;
// empty or unset: the default, cpuinfo.Max) sets the level of both
// internal/dct and internal/ycc. make rosetta runs every package's tests
// once per level that way; without it, those packages would run at the
// default level in every leg.
//
// Only tests import it.
package leveltest

import (
	"fmt"
	"os"
	"runtime"

	"github.com/lEx0/go-jpeg-turbo/internal/cpuinfo"
	"github.com/lEx0/go-jpeg-turbo/internal/dct"
	"github.com/lEx0/go-jpeg-turbo/internal/ycc"
)

// Env is the environment variable that selects the level.
const Env = "JPEG_TURBO_LEVEL"

// Set selects the level that Env names in dct and ycc, and returns it. An
// empty or unset Env keeps the default, which it checks is the same in
// both. It fails for a level the machine does not support, as
// internal/jpeg's tests do: a leg of make rosetta that asks for AVX2
// without ROSETTA_ADVERTISE_AVX must not pass at a lower level.
func Set() (cpuinfo.Level, error) {
	s := os.Getenv(Env)
	if s == "" {
		l := dct.Level()
		if y := ycc.Level(); y != l {
			return l, fmt.Errorf("default levels differ: dct %v, ycc %v", l, y)
		}
		return l, nil
	}
	l, err := cpuinfo.ParseLevel(s)
	if err != nil {
		return 0, fmt.Errorf("%s=%s: %v", Env, s, err)
	}
	if l > cpuinfo.Max {
		return 0, fmt.Errorf("%s=%s: this machine (%s) supports up to %v (%v)", Env, s, runtime.GOARCH, cpuinfo.Max, cpuinfo.Levels())
	}
	dct.SetLevel(l)
	ycc.SetLevel(l)
	if dct.Level() != l || ycc.Level() != l {
		return 0, fmt.Errorf("%s=%s: levels after SetLevel: dct %v, ycc %v", Env, s, dct.Level(), ycc.Level())
	}
	return l, nil
}

// Main is the TestMain of a package's tests: it selects the level (Set),
// runs the tests, and fails the run if a test changed the level without
// restoring it. name prefixes its messages.
func Main(m interface{ Run() int }, name string) int {
	l, err := Set()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s tests: %v\n", name, err)
		return 2
	}
	code := m.Run()
	if dct.Level() != l || ycc.Level() != l {
		fmt.Fprintf(os.Stderr, "%s tests: levels changed during the run: dct %v, ycc %v, want %v\n", name, dct.Level(), ycc.Level(), l)
		if code == 0 {
			code = 1
		}
	}
	return code
}
