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

package jpegenc_test

// Helpers of the tests: the images of the matrices (every kind of image
// that the encoder reads differently), their sizes and origins, and
// encodes through jpegenc, jpeg.Encode, image/jpeg and the reference
// encoder of the subsamplings (internal/encref) that recover a panic.

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/color/palette"
	std "image/jpeg"
	"io"
	"math/rand"

	"github.com/lEx0/go-jpeg-turbo/internal/encref"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

// maker makes an image of rectangle r whose pixel (x, y) has color
// fill(x, y), as near as its type can hold it.
type maker struct {
	name string
	make func(r image.Rectangle, fill func(x, y int) color.NRGBA64) image.Image
}

func setAll(m interface {
	Set(x, y int, c color.Color)
	Bounds() image.Rectangle
}, fill func(x, y int) color.NRGBA64) {
	b := m.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			m.Set(x, y, fill(x, y))
		}
	}
}

func ycbcrImage(r image.Rectangle, ratio image.YCbCrSubsampleRatio, fill func(x, y int) color.NRGBA64) *image.YCbCr {
	m := image.NewYCbCr(r, ratio)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := fill(x, y)
			yy, cb, cr := color.RGBToYCbCr(uint8(c.R>>8), uint8(c.G>>8), uint8(c.B>>8))
			m.Y[m.YOffset(x, y)] = yy
			// NewYCbCr allocates too few chroma samples for some
			// rectangles with negative coordinates (truncating
			// division); image/jpeg then panics on them, and so must
			// the encoder.
			if ci := m.COffset(x, y); ci >= 0 && ci < len(m.Cb) {
				m.Cb[ci] = cb
				m.Cr[ci] = cr
			}
		}
	}
	return m
}

// wrapped hides the concrete type of an image, so that it is read with At.
type wrapped struct{ image.Image }

// settable is an image with a Set method.
type settable interface {
	image.Image
	Set(x, y int, c color.Color)
}

// setMaker makes images of mk and sets their pixels with Set.
func setMaker(name string, mk func(r image.Rectangle) settable) maker {
	return maker{name, func(r image.Rectangle, f func(x, y int) color.NRGBA64) image.Image {
		m := mk(r)
		setAll(m, f)
		return m
	}}
}

func yccMaker(ratio image.YCbCrSubsampleRatio) maker {
	return maker{"YCbCr" + fmt.Sprint(ratio)[len("YCbCrSubsampleRatio"):], func(r image.Rectangle, f func(x, y int) color.NRGBA64) image.Image {
		return ycbcrImage(r, ratio, f)
	}}
}

// subMaker makes a sub-image of a larger image of mk: its rows do not
// start at Pix[0] (or Y[0]).
func subMaker(mk maker) maker {
	return maker{mk.name + "Sub", func(r image.Rectangle, f func(x, y int) color.NRGBA64) image.Image {
		big := mk.make(image.Rect(r.Min.X-3, r.Min.Y-5, r.Max.X+4, r.Max.Y+2), f)
		return big.(interface {
			SubImage(image.Rectangle) image.Image
		}).SubImage(r)
	}}
}

// makers are the source types of the matrices: every type that jpeg.Encode
// reads in its own way, the YCbCr ratios that the subsamplings keep or
// convert, an image read with At, and sub-images.
var makers = func() []maker {
	ms := []maker{
		setMaker("RGBA", func(r image.Rectangle) settable {
			return image.NewRGBA(r)
		}),
		{"RGBAraw", func(r image.Rectangle, f func(x, y int) color.NRGBA64) image.Image {
			// Not premultiplied: channels above alpha, as some code
			// produces.
			m := image.NewRGBA(r)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					c := f(x, y)
					i := m.PixOffset(x, y)
					m.Pix[i], m.Pix[i+1], m.Pix[i+2], m.Pix[i+3] = uint8(c.R>>8), uint8(c.G>>8), uint8(c.B>>8), uint8(c.A>>8)
				}
			}
			return m
		}},
		setMaker("NRGBA", func(r image.Rectangle) settable {
			return image.NewNRGBA(r)
		}),
		setMaker("RGBA64", func(r image.Rectangle) settable {
			return image.NewRGBA64(r)
		}),
		setMaker("NRGBA64", func(r image.Rectangle) settable {
			return image.NewNRGBA64(r)
		}),
		setMaker("Gray", func(r image.Rectangle) settable {
			return image.NewGray(r)
		}),
		setMaker("Gray16", func(r image.Rectangle) settable {
			return image.NewGray16(r)
		}),
		setMaker("Alpha", func(r image.Rectangle) settable {
			return image.NewAlpha(r)
		}),
		setMaker("Alpha16", func(r image.Rectangle) settable {
			return image.NewAlpha16(r)
		}),
		setMaker("CMYK", func(r image.Rectangle) settable {
			return image.NewCMYK(r)
		}),
		setMaker("Paletted", func(r image.Rectangle) settable {
			return image.NewPaletted(r, palette.Plan9)
		}),
		setMaker("PalettedShort", func(r image.Rectangle) settable {
			// A palette of fewer than 256 colors.
			return image.NewPaletted(r, palette.WebSafe[:100])
		}),
	}
	for _, ratio := range []image.YCbCrSubsampleRatio{
		image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420,
		image.YCbCrSubsampleRatio440, image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410,
	} {
		ms = append(ms, yccMaker(ratio))
	}
	ms = append(ms,
		maker{"NYCbCrA420", func(r image.Rectangle, f func(x, y int) color.NRGBA64) image.Image {
			m := image.NewNYCbCrA(r, image.YCbCrSubsampleRatio420)
			m.YCbCr = *ycbcrImage(r, image.YCbCrSubsampleRatio420, f)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					m.A[m.AOffset(x, y)] = uint8(f(x, y).A >> 8)
				}
			}
			return m
		}},
		maker{"Wrapped", func(r image.Rectangle, f func(x, y int) color.NRGBA64) image.Image {
			m := image.NewNRGBA(r)
			setAll(m, f)
			return wrapped{m}
		}},
	)
	for _, name := range []string{"RGBA", "Gray", "YCbCr422", "YCbCr420", "YCbCr440"} {
		for _, mk := range ms {
			if mk.name == name {
				ms = append(ms, subMaker(mk))
			}
		}
	}
	return ms
}()

// makerNamed returns the maker called name.
func makerNamed(name string) maker {
	for _, mk := range makers {
		if mk.name == name {
			return mk
		}
	}
	panic("no maker " + name)
}

// noise returns pixels of random colors (seeded), opaque or not.
func noise(seed int64, alpha bool) func(x, y int) color.NRGBA64 {
	rng := rand.New(rand.NewSource(seed))
	tab := make([]uint16, 4*1024)
	for i := range tab {
		tab[i] = uint16(rng.Intn(1 << 16))
	}
	return func(x, y int) color.NRGBA64 {
		i := 4 * ((x*31 + y*17) & 1023)
		a := uint16(0xffff)
		if alpha {
			a = tab[i+3]
		}
		return color.NRGBA64{tab[i], tab[i+1], tab[i+2], a}
	}
}

// gradient returns smooth pixels, which code to longer zero runs.
func gradient(x, y int) color.NRGBA64 {
	return color.NRGBA64{uint16(x * 2311), uint16(y * 1999), uint16((x + y) * 997), 0xffff}
}

// sizePairs are the sizes of the matrices: every width from 1 to 70 with
// two heights (the same, and a random one), and the cross product of the
// sizes around the MCU edges (with -short, a sample of both).
func sizePairs(short bool) []image.Point {
	rng := rand.New(rand.NewSource(1))
	var ps []image.Point
	edges := []int{1, 2, 7, 8, 9, 15, 16, 17, 23, 24, 25, 31, 32, 33, 63, 64, 65, 70}
	if short {
		edges = []int{1, 7, 8, 9, 16, 17, 33, 70}
		for _, w := range edges {
			ps = append(ps, image.Pt(w, 1+rng.Intn(70)))
		}
	} else {
		for w := 1; w <= 70; w++ {
			ps = append(ps, image.Pt(w, w), image.Pt(w, 1+rng.Intn(70)))
		}
	}
	for _, w := range edges {
		for _, h := range edges {
			ps = append(ps, image.Pt(w, h))
		}
	}
	return ps
}

// origins are the origins of the rectangles, used in turn.
var origins = []image.Point{{0, 0}, {1, 3}, {0, 0}, {-3, -5}, {2, 2}, {7, -1}, {0, 0}, {-8, 6}}

// qualities are the qualities of the matrices, used in turn.
var qualities = []int{1, 10, 50, 75, 90, 100}

var subsamplings = []jpegenc.Subsampling{
	jpegenc.SubsamplingAuto, jpegenc.Subsampling444, jpegenc.Subsampling422, jpegenc.Subsampling420,
	jpegenc.Subsampling440, jpegenc.SubsamplingGray, jpegenc.SubsamplingSource,
}

var subNames = [...]string{"Auto", "444", "422", "420", "440", "Gray", "Source"}

func subName(s jpegenc.Subsampling) string {
	if int(s) < len(subNames) {
		return subNames[s]
	}
	return fmt.Sprintf("Subsampling(%d)", s)
}

// pollCtx is never done but has a Done channel, so that the encoder
// checks it: with it, jpeg.Encode's layouts run the extended encoder's
// strip pipeline instead of jpeg.Encode.
var pollCtx, _ = context.WithCancel(context.Background())

// result is the outcome of an encode: the bytes written, the error, or
// the value of a panic.
type result struct {
	out   []byte
	err   error
	panic any
}

// run runs an encode to a bytes.Buffer, recovering a panic.
func run(f func(w io.Writer) error) (res result) {
	var buf bytes.Buffer
	defer func() {
		if p := recover(); p != nil {
			res.panic = p
			res.out = buf.Bytes()
		}
	}()
	res.err = f(&buf)
	res.out = buf.Bytes()
	return res
}

// runAppend runs an append to a copy of prefix, recovering a panic, and
// returns what it appended after the prefix. It fails the result if the
// prefix changed or, on error, the slice returned is not dst.
func runAppend(prefix []byte, f func(dst []byte) ([]byte, error)) (res result) {
	defer func() {
		if p := recover(); p != nil {
			res.panic = p
		}
	}()
	dst := append([]byte(nil), prefix...)
	out, err := f(dst)
	switch {
	case !bytes.HasPrefix(out, prefix):
		res.err = fmt.Errorf("the prefix changed: %q", out[:min(len(out), len(prefix))])
	case err != nil && (len(out) != len(dst) || cap(out) != cap(dst) || len(dst) > 0 && &out[0] != &dst[0]):
		res.err = fmt.Errorf("error %v with a slice that is not dst", err)
	default:
		res.out, res.err = out[len(prefix):], err
		if err != nil {
			res.out = nil
		}
	}
	return res
}

// stdRun encodes with image/jpeg, jpegRun with jpeg.Encode and refRun with
// the reference encoder, recovering a panic.
func stdRun(m image.Image, o *std.Options) result {
	return run(func(w io.Writer) error { return std.Encode(w, m, o) })
}

func jpegRun(m image.Image, o *jpeg.Options) result {
	return run(func(w io.Writer) error { return jpeg.Encode(w, m, o) })
}

func refRun(m image.Image, q int, l encref.Layout) (res result) {
	defer func() {
		if p := recover(); p != nil {
			res.panic = p
		}
	}()
	res.out = encref.Encode(m, q, l)
	return res
}

// refLayout is the layout that sub asks for with m.
func refLayout(m image.Image, sub jpegenc.Subsampling) encref.Layout {
	l, ok := encref.LayoutOf(m, int(sub))
	if !ok {
		panic(fmt.Sprintf("invalid subsampling %d", sub))
	}
	return l
}

// sameError reports whether a and b are both nil or have the same text.
func sameError(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Error() == b.Error()
}

// diff describes how got differs from want: panicking or not, the error
// text, the bytes. Panic values are not compared, nor the bytes written
// before a panic.
func diff(got, want result) string {
	if (got.panic == nil) != (want.panic == nil) {
		return fmt.Sprintf("panic %v, want %v", got.panic, want.panic)
	}
	if got.panic != nil {
		return ""
	}
	if !sameError(got.err, want.err) {
		return fmt.Sprintf("error %v, want %v", got.err, want.err)
	}
	if !bytes.Equal(got.out, want.out) {
		i := 0
		for i < len(got.out) && i < len(want.out) && got.out[i] == want.out[i] {
			i++
		}
		return fmt.Sprintf("output differs at byte %d (len %d, want %d)", i, len(got.out), len(want.out))
	}
	return ""
}
