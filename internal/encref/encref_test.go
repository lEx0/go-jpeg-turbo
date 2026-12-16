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

package encref

import (
	"bytes"
	"image"
	"image/color"
	"image/color/palette"
	std "image/jpeg"
	"math/rand"
	"testing"
)

// wrapped hides the concrete type of an image, so that image/jpeg reads it
// with At.
type wrapped struct{ image.Image }

// TestEncodeIsStd checks Encode on the layouts of image/jpeg: it must
// write image/jpeg's bytes for every kind of image it reads differently,
// at every quality, sizes around the MCU edges and odd origins.
func TestEncodeIsStd(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	sizes := []int{1, 2, 7, 8, 9, 15, 16, 17, 24, 31, 33, 47}
	for i := 0; i < 300; i++ {
		o := image.Pt(rng.Intn(9)-4, rng.Intn(9)-4)
		r := image.Rectangle{o, o.Add(image.Pt(sizes[rng.Intn(len(sizes))], sizes[rng.Intn(len(sizes))]))}
		q := 1 + rng.Intn(100)
		pix := func(x, y int) color.NRGBA {
			return color.NRGBA{uint8(rng.Intn(256)), uint8(x * 37), uint8(y*11 + rng.Intn(9)), uint8(rng.Intn(256))}
		}
		var m image.Image
		switch i % 6 {
		case 0:
			im := image.NewRGBA(r)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					im.Set(x, y, pix(x, y))
				}
			}
			m = im
		case 1:
			im := image.NewGray(r)
			for k := range im.Pix {
				im.Pix[k] = uint8(rng.Intn(256))
			}
			m = im
		case 2:
			ratios := []image.YCbCrSubsampleRatio{
				image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
				image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410,
			}
			im := image.NewYCbCr(image.Rectangle{Max: r.Size()}, ratios[rng.Intn(len(ratios))])
			for _, p := range [][]byte{im.Y, im.Cb, im.Cr} {
				for k := range p {
					p[k] = uint8(rng.Intn(256))
				}
			}
			m = im
		case 3:
			im := image.NewPaletted(r, palette.Plan9)
			for k := range im.Pix {
				im.Pix[k] = uint8(rng.Intn(256))
			}
			m = im
		case 4:
			im := image.NewNRGBA(r)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					im.Set(x, y, pix(x, y))
				}
			}
			m = wrapped{im}
		case 5:
			im := image.NewGray(r)
			for k := range im.Pix {
				im.Pix[k] = uint8(rng.Intn(256))
			}
			m = wrapped{im} // gray, read with At: 4:2:0
		}
		var want bytes.Buffer
		if err := std.Encode(&want, m, &std.Options{Quality: q}); err != nil {
			t.Fatal(err)
		}
		l, ok := LayoutOf(m, SubAuto)
		if !ok {
			t.Fatal("SubAuto rejected")
		}
		if got := Encode(m, q, l); !bytes.Equal(got, want.Bytes()) {
			t.Fatalf("%d: %T %v q%d (%v): %d bytes, want image/jpeg's %d", i, m, r, q, l, len(got), want.Len())
		}
	}
}

// TestLayoutOf checks the layouts that the subsamplings resolve to.
func TestLayoutOf(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 1, 1))
	rgba := image.NewRGBA(image.Rect(0, 0, 1, 1))
	ycc := func(r image.YCbCrSubsampleRatio) image.Image { return image.NewYCbCr(image.Rect(0, 0, 1, 1), r) }
	for _, c := range []struct {
		m    image.Image
		sub  int
		want Layout
	}{
		{gray, SubAuto, Gray},
		{rgba, SubAuto, L420},
		{gray, Sub420, L420},
		{rgba, SubGray, Gray},
		{rgba, Sub444, L444},
		{rgba, Sub422, L422},
		{rgba, Sub440, L440},
		{gray, SubSource, Gray},
		{rgba, SubSource, L420},
		{ycc(image.YCbCrSubsampleRatio444), SubSource, L444},
		{ycc(image.YCbCrSubsampleRatio422), SubSource, L422},
		{ycc(image.YCbCrSubsampleRatio420), SubSource, L420},
		{ycc(image.YCbCrSubsampleRatio440), SubSource, L440},
		{ycc(image.YCbCrSubsampleRatio411), SubSource, L420},
		{ycc(image.YCbCrSubsampleRatio410), SubSource, L420},
		{image.NewNYCbCrA(image.Rect(0, 0, 1, 1), image.YCbCrSubsampleRatio444), SubSource, L420},
	} {
		if got, ok := LayoutOf(c.m, c.sub); !ok || got != c.want {
			t.Errorf("%T sub %d: %v, %v; want %v", c.m, c.sub, got, ok, c.want)
		}
	}
	if _, ok := LayoutOf(rgba, SubSource+1); ok {
		t.Errorf("sub %d accepted", SubSource+1)
	}
	if s := L422.String() + " " + Gray.String(); s != "2x1 gray" {
		t.Errorf("String: %q", s)
	}
}
