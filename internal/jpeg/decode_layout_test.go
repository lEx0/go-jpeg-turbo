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
	"path/filepath"
	"reflect"
	"testing"
)

// TestDecLayout checks decoder.layout against the image that makeImg
// allocated for every file of the corpus that decodes, and that it does
// not change the decoder.
func TestDecLayout(t *testing.T) {
	var checked, gray, flex, four int
	for _, f := range corpusFiles(t) {
		data := readFile(t, f)
		var d decoder
		if _, err := d.decode(bytes.NewReader(data), false); err != nil || d.img1 == nil && d.img3 == nil {
			continue
		}
		name := filepath.Base(f)
		mxx := (d.width + 8*d.maxH - 1) / (8 * d.maxH)
		myy := (d.height + 8*d.maxV - 1) / (8 * d.maxV)
		before := d
		l := d.layout(mxx, myy)
		if !reflect.DeepEqual(&before, &d) {
			t.Errorf("%s: layout changed the decoder", name)
		}
		checked++
		empty := d.width == 0 || d.height == 0 // The subimage has no planes.
		if d.nComp == 1 {
			gray++
			if l.flex || l.ratio != 0 || l.blackStride != 0 || l.blackRows != 0 {
				t.Errorf("%s: gray layout %+v", name, l)
			}
			if !empty && (d.img1.Stride != l.w || len(d.img1.Pix) != l.w*l.h) {
				t.Errorf("%s: layout %+v, image stride %d, %d bytes", name, l, d.img1.Stride, len(d.img1.Pix))
			}
			continue
		}
		if l.flex != d.flex || l.ratio != d.img3.SubsampleRatio {
			t.Errorf("%s: layout flex %v ratio %v, decoder flex %v ratio %v", name, l.flex, l.ratio, d.flex, d.img3.SubsampleRatio)
		}
		if !empty && (d.img3.YStride != l.w || len(d.img3.Y) != l.w*l.h) {
			t.Errorf("%s: layout %+v, Y stride %d, %d bytes", name, l, d.img3.YStride, len(d.img3.Y))
		}
		if d.flex {
			flex++
		}
		if d.nComp == 4 {
			four++
			if d.blackStride != l.blackStride || len(d.blackPix) != l.blackStride*l.blackRows {
				t.Errorf("%s: layout %+v, black stride %d, %d bytes", name, l, d.blackStride, len(d.blackPix))
			}
		} else if l.blackStride != 0 || l.blackRows != 0 {
			t.Errorf("%s: layout %+v has a fourth plane", name, l)
		}
	}
	if checked < 100 || gray == 0 || flex == 0 || four == 0 {
		t.Fatalf("checked %d images (%d gray, %d flex, %d with four components): too few", checked, gray, flex, four)
	}
}
