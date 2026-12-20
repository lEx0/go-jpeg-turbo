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

// The reference encoder of the subsamplings (C-E0, docs/extended-api.md
// §7.2) is package internal/encref, so that the tests of package jpegenc
// share it: image/jpeg's writer generalised to sampling factors, written
// apart from the strip pipelines that it checks. Its header segments and
// Huffman codes come from image/jpeg's own output, and its transform is
// dct.FDCTQuantRef, the drop-in encoder's oracle. This file adapts it to
// the tests of this package.

import (
	"fmt"
	"image"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/encref"
)

// xRefLayout is the layout of the reference encoder: N components, luma
// sampled H x V, chroma 1x1.
type xRefLayout = encref.Layout

// xRefLayoutOf returns the layout that sub asks for with m, resolved as
// package jpegenc documents it (by encref, independently of xEncRoute).
func xRefLayoutOf(m image.Image, sub XSubsampling) xRefLayout {
	l, ok := encref.LayoutOf(m, int(sub))
	if !ok {
		panic(fmt.Sprintf("invalid subsampling %d", sub))
	}
	return l
}

// xRefRun runs the reference encoder, recovering a panic.
func xRefRun(m image.Image, q int, l xRefLayout) (res encodeResult) {
	defer func() {
		if p := recover(); p != nil {
			res.panic = p
		}
	}()
	res.out = encref.Encode(m, q, l)
	return res
}

// TestXRefSubsamplings checks that encref numbers the subsamplings as
// XSubsampling does.
func TestXRefSubsamplings(t *testing.T) {
	for _, c := range []struct {
		x XSubsampling
		r int
	}{
		{XSubsamplingAuto, encref.SubAuto},
		{XSubsampling444, encref.Sub444},
		{XSubsampling422, encref.Sub422},
		{XSubsampling420, encref.Sub420},
		{XSubsampling440, encref.Sub440},
		{XSubsamplingGray, encref.SubGray},
		{XSubsamplingSource, encref.SubSource},
	} {
		if int(c.x) != c.r {
			t.Errorf("%v is %d, encref's %d", c.x, c.x, c.r)
		}
	}
}
