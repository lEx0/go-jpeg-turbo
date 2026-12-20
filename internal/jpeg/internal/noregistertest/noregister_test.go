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

package noregistertest

// Package internal/jpeg has the decoder but must not register the "jpeg"
// format with package image: package jpeg registers it, and the other
// packages that import internal/jpeg must leave the registry as it is.
// This test binary links internal/jpeg alone, without package jpeg and
// image/jpeg (TestDeps), so image.Decode finds no decoder for JPEG data
// unless internal/jpeg registered one.

import (
	"bytes"
	"errors"
	"image"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
)

// TestNotRegistered checks that image.Decode and image.DecodeConfig find
// no decoder for a file that internal/jpeg decodes.
func TestNotRegistered(t *testing.T) {
	data, err := os.ReadFile("../../../../testdata/video-001.jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("internal/jpeg.Decode: %v", err)
	}
	if _, name, err := image.Decode(bytes.NewReader(data)); !errors.Is(err, image.ErrFormat) {
		t.Errorf("image.Decode: format %q, error %v, want %v", name, err, image.ErrFormat)
	}
	if _, name, err := image.DecodeConfig(bytes.NewReader(data)); !errors.Is(err, image.ErrFormat) {
		t.Errorf("image.DecodeConfig: format %q, error %v, want %v", name, err, image.ErrFormat)
	}
}

// TestDeps checks that this test binary links internal/jpeg and neither
// package jpeg nor image/jpeg, either of which would register "jpeg".
func TestDeps(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	out, err := exec.Command(goTool, "list", "-deps", "-test", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps -test: %v", err)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, "github.com/lEx0/go-jpeg-turbo/internal/jpeg") {
		t.Fatalf("go list -deps -test does not list internal/jpeg: %q", deps)
	}
	for _, p := range []string{"github.com/lEx0/go-jpeg-turbo/jpeg", "image/jpeg"} {
		if slices.Contains(deps, p) {
			t.Errorf("this test binary links %s", p)
		}
	}
}
