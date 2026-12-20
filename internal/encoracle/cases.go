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

// Package encoracle is the byte oracle of the progressive encoder
// (docs/extended-api.md, contract C-E2): the deterministic list of cases of
// the golden manifest testdata/jpegenc/golden.txt, the images they encode,
// the extraction of the bytes the manifest hashes (from the SOF2 marker to
// EOI), the manifest format, and the jpegtran runner that _tools/progoracle
// and the live test share.
//
// For every case the oracle is libjpeg-turbo 3.2.0's
//
//	jpegtran -copy none -progressive
//
// applied to the sequential file that the case's encoder writes (for
// SubsamplingAuto, jpeg.Encode with the case's quality; for the other
// subsamplings, jpegenc's encode with that Subsampling, which
// _tools/progoracle checks against internal/encref). jpegtran keeps the
// quantized coefficients and recodes them with libjpeg's default scan script
// and a Huffman table optimized per scan, so from the SOF2 marker on its
// output is what jpegenc's Progressive option must write.
//
// The package imports only the standard library: the encoder is passed in
// (EncodeFunc), so the codec's own white-box tests in internal/jpeg can
// import it without an import cycle, and the drop-in code (jpeg/,
// internal/jpeg and the packages they import) never imports it.
//
// Changing a case, the image generator or the ID format changes the
// manifest: regenerate it with go run ./_tools/progoracle (which needs
// libjpeg-turbo 3.2.x) and update the pinned image hash in the tests.
package encoracle

import (
	"fmt"
	"image"
	"slices"
	"strings"
)

// Source image types. jpeg.Encode writes gray for *image.Gray and 4:2:0 for
// everything else; the YCbCr sources take its YCbCr paths (encode_strip.go),
// with chroma generated at the source's own sampling.
const (
	RGBA     = "rgba"
	Gray     = "gray"
	YCbCr420 = "ycc420"
	YCbCr444 = "ycc444"
)

// Patterns of the generated images. All are integer functions of the pixel
// coordinates (no floating point, whose fused multiply-add differs between
// architectures), so every machine generates the same pixels.
const (
	Flat     = "flat"     // one colour: every AC coefficient 0, long EOB runs
	Gradient = "gradient" // smooth ramps: few small AC coefficients
	Noise    = "noise"    // uniform noise: every coefficient, deep tables at q100
	Edges    = "edges"    // flat cells, stripes, lines and 1-pixel checkers
	Photo    = "photo"    // smooth waves with edges and mild noise
)

// Subsamplings, the last part of a case ID. SubsamplingAuto is
// jpeg.Encode's choice (gray for *image.Gray, else 4:2:0),
// jpegenc.SubsamplingAuto, the only subsampling of phase 0; the others are
// jpegenc's Subsampling444, Subsampling422, Subsampling440,
// SubsamplingGray and Subsampling420, added after track 3A without
// changing the IDs of the existing cases. The cases use SubsamplingGray
// only with colour sources and Subsampling420 only with Gray (three
// components from one), where they differ from SubsamplingAuto.
const (
	SubsamplingAuto = "auto"
	Subsampling444  = "444"
	Subsampling422  = "422"
	Subsampling440  = "440"
	SubsamplingGray = "gray"
	Subsampling420  = "420"
)

// The offset of a sub-image case inside its parent image, and the parent's
// extra size beyond the sub-image. Odd offsets misalign the 4:2:0 chroma.
const (
	subX, subY = 5, 3
	subPad     = 4
)

// Case is one entry of the golden manifest.
type Case struct {
	Source  string // RGBA, Gray, YCbCr420 or YCbCr444
	Pattern string // Flat, Gradient, Noise, Edges or Photo
	W, H    int
	// Sub makes the image a SubImage of a larger one (non-zero Min, stride
	// above the width), as a cropped source is.
	Sub         bool
	Quality     int
	Subsampling string // one of the Subsampling constants
}

// ID names the case in the manifest, e.g. "rgba-photo-17x15-q75-auto",
// "ycc420-photo-333x211-sub-q75-auto" or "gray-noise-150x103-q90-422".
func (c Case) ID() string {
	sub := ""
	if c.Sub {
		sub = "-sub"
	}
	return fmt.Sprintf("%s-%s-%dx%d%s-q%d-%s", c.Source, c.Pattern, c.W, c.H, sub, c.Quality, c.Subsampling)
}

var (
	sources4  = []string{RGBA, Gray, YCbCr420, YCbCr444}
	patterns  = []string{Flat, Gradient, Noise, Edges, Photo}
	qualities = []int{1, 10, 50, 75, 90, 100}

	// smallSizes samples 1..70: 1-pixel rows and columns, sizes just below,
	// at and above the 8×8 block and the 16×16 4:2:0 MCU, and sizes whose
	// luma block counts are odd, which give 4:2:0 files the dummy blocks of
	// jpegtran's interleaved DC scans (§6.3).
	smallSizes = []image.Point{
		{1, 1}, {1, 9}, {2, 3}, {3, 2}, {7, 5}, {8, 8}, {9, 17}, {15, 16},
		{16, 15}, {16, 16}, {17, 15}, {23, 41}, {24, 24}, {31, 33}, {33, 31},
		{40, 7}, {47, 49}, {48, 48}, {56, 17}, {63, 65}, {64, 1}, {65, 64},
		{69, 51}, {70, 70},
	}
	mediumSizes = []image.Point{{150, 103}, {333, 211}, {257, 131}}
)

// DebugIDs are the cases whose jpegtran output testdata/jpegenc keeps as a
// file (<id>.jpg) for debugging, so that a failing encoder can be compared
// with jpegtran's file segment by segment without running jpegtran. They
// cover gray, 4:2:0 with dummy blocks (1×1 has three per DC scan), a
// sub-image, q1, q100, and a refinement scan whose correction bits force a
// flush (more than 937 buffered, ycc444-gradient-257x131-q90). Sorted.
var DebugIDs = []string{
	"gray-edges-31x33-q100-auto",
	"rgba-noise-1x1-q50-auto",
	"rgba-noise-33x31-q100-auto",
	"rgba-photo-150x103-sub-q75-auto",
	"rgba-photo-17x15-q50-auto",
	"ycc420-photo-150x103-q50-auto",
	"ycc420-photo-17x15-q1-auto",
	"ycc444-gradient-257x131-q90-auto",
}

var cases = buildCases()

// buildCases enumerates about 700 cases. With SubsamplingAuto: every small
// size with every source and a rotating subset of qualities and patterns;
// the medium sizes with every pattern and quality (the source rotating)
// plus sub-images; 960×1280 with every quality; and two 2048×1032 images
// whose 33 024 luma blocks force the 0x7FFF EOB-run flush. With the other
// subsamplings (buildOtherCases): the same sizes, fewer cases of each.
func buildCases() []Case {
	var cs []Case
	add := func(src, pat string, sz image.Point, sub bool, q int) {
		cs = append(cs, Case{Source: src, Pattern: pat, W: sz.X, H: sz.Y, Sub: sub, Quality: q, Subsampling: SubsamplingAuto})
	}
	// Small sizes: 5 qualities for RGBA and gray, 3 and 2 for the YCbCr
	// sources, spread over the six qualities; patterns rotate.
	perSource := map[string]int{RGBA: 5, Gray: 5, YCbCr420: 3, YCbCr444: 2}
	for si, sz := range smallSizes {
		for ti, src := range sources4 {
			n := perSource[src]
			for j := range n {
				q := qualities[(si+ti+j*6/n)%6]
				add(src, patterns[(si+2*ti+j)%5], sz, false, q)
			}
		}
	}
	// Medium sizes: every pattern at every quality, the source rotating,
	// and a sub-image of each colour source.
	for si, sz := range mediumSizes {
		for pi, pat := range patterns {
			for qi, q := range qualities {
				add(sources4[(si+pi+qi)%4], pat, sz, false, q)
			}
		}
		for _, src := range []string{RGBA, YCbCr420} {
			add(src, Photo, sz, true, 75)
		}
	}
	// 960×1280, the size of testdata/photo-960x1280.jpg.
	big := image.Pt(960, 1280)
	for _, src := range []string{RGBA, Gray, YCbCr420} {
		for _, q := range qualities {
			add(src, Photo, big, false, q)
		}
	}
	for _, src := range []string{RGBA, Gray} {
		add(src, Noise, big, false, 90)
		add(src, Noise, big, false, 100)
	}
	add(RGBA, Edges, big, false, 50)
	add(RGBA, Edges, big, false, 100)
	add(YCbCr444, Gradient, big, false, 75)
	add(Gray, Flat, big, false, 75)
	// More than 32 767 blocks in one component: EOBRUN reaches 0x7FFF.
	huge := image.Pt(2048, 1032)
	add(Gray, Flat, huge, false, 75)
	add(RGBA, Gradient, huge, false, 50)
	cs = append(cs, buildOtherCases()...)

	slices.SortFunc(cs, func(a, b Case) int { return strings.Compare(a.ID(), b.ID()) })
	for i := 1; i < len(cs); i++ {
		if cs[i].ID() == cs[i-1].ID() {
			panic("encoracle: duplicate case " + cs[i].ID())
		}
	}
	return cs
}

// buildOtherCases enumerates the cases of the subsamplings other than
// SubsamplingAuto. jpeg.Encode writes only gray and 4:2:0, whose
// interleaved DC scans get libjpeg's dummy blocks at odd luma block
// counts; 4:2:2 and 4:4:0 get them at odd counts across or down only,
// 4:4:4 has none and codes chroma grids as large as the luma's. So: every
// small size with 4:4:4, 4:2:2 and 4:4:0 for two sources each, the
// source, pattern and quality rotating, and with gray from a colour
// source or 4:2:0 from gray in turn; the medium sizes with every pattern
// in 4:4:4, 4:2:2 and 4:4:0 (source and quality rotating), a sub-image
// in 4:2:2 and 4:4:0, and gray and 4:2:0 once each; the 960×1280 photo in
// every layout at q75; and three 2048×1032 images whose 33 024 luma (and
// in 4:4:4 chroma) blocks force the 0x7FFF EOB-run flush.
func buildOtherCases() []Case {
	var cs []Case
	add := func(src, pat string, sz image.Point, sub bool, q int, ss string) {
		cs = append(cs, Case{Source: src, Pattern: pat, W: sz.X, H: sz.Y, Sub: sub, Quality: q, Subsampling: ss})
	}
	three := []string{Subsampling444, Subsampling422, Subsampling440}
	colour := []string{RGBA, YCbCr420, YCbCr444}
	for si, sz := range smallSizes {
		for oi, ss := range three {
			for j := range 2 {
				add(sources4[(si+oi+2*j)%4], patterns[(si+oi+3*j)%5], sz, false, qualities[(si+2*oi+3*j)%6], ss)
			}
		}
		if si%2 == 0 {
			add(colour[si/2%3], patterns[(si+3)%5], sz, false, qualities[(si+1)%6], SubsamplingGray)
		} else {
			add(Gray, patterns[(si+1)%5], sz, false, qualities[(si+4)%6], Subsampling420)
		}
	}
	for si, sz := range mediumSizes {
		for oi, ss := range three {
			for pi, pat := range patterns {
				add(sources4[(si+oi+pi)%4], pat, sz, false, qualities[(si+oi+pi)%6], ss)
			}
		}
		add(RGBA, Photo, sz, true, 75, Subsampling422)
		add(YCbCr420, Photo, sz, true, 75, Subsampling440)
		add(colour[si], Edges, sz, false, qualities[si+2], SubsamplingGray)
		add(Gray, Noise, sz, false, qualities[si+3], Subsampling420)
	}
	big := image.Pt(960, 1280)
	for _, ss := range three {
		add(RGBA, Photo, big, false, 75, ss)
	}
	add(RGBA, Photo, big, false, 75, SubsamplingGray)
	add(Gray, Photo, big, false, 75, Subsampling420)
	huge := image.Pt(2048, 1032)
	add(RGBA, Flat, huge, false, 75, Subsampling422)
	add(RGBA, Gradient, huge, false, 50, Subsampling440)
	add(YCbCr444, Flat, huge, false, 75, Subsampling444)
	return cs
}

// Cases returns the cases of the manifest, sorted by ID.
func Cases() []Case { return slices.Clone(cases) }

// Lookup returns the case with the given ID.
func Lookup(id string) (Case, bool) {
	i, ok := slices.BinarySearchFunc(cases, id, func(c Case, id string) int { return strings.Compare(c.ID(), id) })
	if !ok {
		return Case{}, false
	}
	return cases[i], true
}

// Image generates the case's source image. Equal cases give equal images on
// every machine; cases that differ only in quality give the same image.
func (c Case) Image() image.Image {
	x0, y0, w, h := 0, 0, c.W, c.H
	if c.Sub {
		x0, y0, w, h = subX, subY, c.W+subX+subPad, c.H+subY+subPad
	}
	full := image.Rect(0, 0, w, h)
	g := newGen(c.Pattern, w, h)
	var m interface {
		image.Image
		SubImage(image.Rectangle) image.Image
	}
	switch c.Source {
	case RGBA:
		p := image.NewRGBA(full)
		for y := range h {
			for x := range w {
				o := p.PixOffset(x, y)
				p.Pix[o+0] = g.at(x, y, 0)
				p.Pix[o+1] = g.at(x, y, 1)
				p.Pix[o+2] = g.at(x, y, 2)
				p.Pix[o+3] = 0xFF
			}
		}
		m = p
	case Gray:
		p := image.NewGray(full)
		for y := range h {
			for x := range w {
				p.Pix[p.PixOffset(x, y)] = g.at(x, y, 0)
			}
		}
		m = p
	case YCbCr420, YCbCr444:
		ratio, s := image.YCbCrSubsampleRatio444, 1
		if c.Source == YCbCr420 {
			ratio, s = image.YCbCrSubsampleRatio420, 2
		}
		p := image.NewYCbCr(full, ratio)
		for y := range h {
			for x := range w {
				p.Y[p.YOffset(x, y)] = g.at(x, y, 0)
			}
		}
		cw, ch := (w+s-1)/s, (h+s-1)/s
		for cy := range ch {
			for cx := range cw {
				p.Cb[cy*p.CStride+cx] = g.at(cx*s, cy*s, 1)
				p.Cr[cy*p.CStride+cx] = g.at(cx*s, cy*s, 2)
			}
		}
		m = p
	default:
		panic("encoracle: unknown source " + c.Source)
	}
	if c.Sub {
		return m.SubImage(image.Rect(x0, y0, x0+c.W, y0+c.H))
	}
	return m
}

// gen evaluates a pattern on a w×h image.
type gen struct {
	pattern string
	seed    uint64
	w, h    int
}

func newGen(pattern string, w, h int) gen {
	// The seed is the pattern's FNV-1a hash: images of one pattern differ
	// only by size, so a small image looks like a crop of a larger one.
	seed := uint64(14695981039346656037)
	for i := 0; i < len(pattern); i++ {
		seed = (seed ^ uint64(pattern[i])) * 1099511628211
	}
	switch pattern {
	case Flat, Gradient, Noise, Edges, Photo:
	default:
		panic("encoracle: unknown pattern " + pattern)
	}
	return gen{pattern, seed, w, h}
}

// mix is the splitmix64 finalizer, a fixed hash of a 64-bit word.
func mix(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xBF58476D1CE4E5B9
	x ^= x >> 27
	x *= 0x94D049BB133111EB
	x ^= x >> 31
	return x
}

func (g gen) hash(x, y, ch int) uint64 {
	return mix(g.seed ^ uint64(x)<<40 ^ uint64(y)<<16 ^ uint64(ch))
}

// tri is a triangle wave of the given period, 0 at t = 0, 255 at period/2.
func tri(t, period int) int {
	m := t % period
	if m > period/2 {
		m = period - m
	}
	return m * 510 / period
}

func clamp8(v int) uint8 {
	return uint8(min(max(v, 0), 255))
}

// at returns channel ch (0..2: R, G, B or Y, Cb, Cr) of pixel (x, y).
func (g gen) at(x, y, ch int) uint8 {
	switch g.pattern {
	case Flat:
		return [3]uint8{0x9C, 0x5A, 0xC8}[ch]
	case Gradient:
		gx := x * 255 / max(g.w-1, 1)
		gy := y * 255 / max(g.h-1, 1)
		return [3]uint8{uint8((gx + gy) / 2), uint8(gx), uint8(255 - gy)}[ch]
	case Noise:
		return uint8(g.hash(x, y, ch))
	case Edges:
		return g.edges(x, y, ch)
	default: // Photo
		v := tri(x+7*ch, 97+13*ch)*3 + tri(y+5*ch, 71+5*ch)*2 + tri(x+y, 131)*2 + tri(max(x-y, y-x), 53)
		v /= 8
		if g.cell(x, y)>>62 == 0 { // a quarter of the cells is brighter
			v += 40
		}
		v += int(g.hash(x, y, ch)&15) - 8
		return clamp8(v)
	}
}

// cell hashes the 13×11 cell that holds (x, y).
func (g gen) cell(x, y int) uint64 {
	return mix(g.seed ^ uint64(x/13)<<32 ^ uint64(y/11))
}

func (g gen) edges(x, y, ch int) uint8 {
	c := g.cell(x, y)
	switch {
	case (x+2*y)%23 < 3: // diagonal stripes
		return [3]uint8{0x10, 0x20, 0xF0}[ch]
	case y%29 == 0: // 1-pixel lines
		return 0xFF
	case c>>60 == 0: // 1-pixel checkers in a sixteenth of the cells
		if (x^y)&1 == 0 {
			return 0xFF
		}
		return 0
	}
	return uint8(c >> (8 * ch))
}
