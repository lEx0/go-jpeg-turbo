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
	"fmt"
	"image"
	"image/draw"
	"math/rand"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"unsafe"
)

// xDiffPacked reports any difference between got, a packed call's result,
// and what it must be given want, Decode's result (§5.2): Decode's error,
// or the bytes, stride and bounds of draw.Draw(o, b, m, b.Min, draw.Src)
// for Decode's image m and o a new *image.RGBA (rgba) or *image.NRGBA of
// m's bounds b.
func xDiffPacked(got, want decodeResult, rgba bool) string {
	if got.panic != nil || want.panic != nil || !sameError(got.err, want.err) {
		if d := diffDecode(got, want); d != "" {
			return d
		}
		return fmt.Sprintf("got %v, want %v", got, want)
	}
	if want.err != nil {
		return ""
	}
	b := want.img.Bounds()
	var o image.Image
	var opix []byte
	if rgba {
		m := image.NewRGBA(b)
		draw.Draw(m, b, want.img, b.Min, draw.Src)
		o, opix = m, m.Pix
	} else {
		m := image.NewNRGBA(b)
		draw.Draw(m, b, want.img, b.Min, draw.Src)
		o, opix = m, m.Pix
	}
	if reflect.DeepEqual(got.img, o) {
		return ""
	}
	if reflect.TypeOf(got.img) != reflect.TypeOf(o) {
		return fmt.Sprintf("type %T, want %T", got.img, o)
	}
	var gpix []byte
	var stride int
	switch m := got.img.(type) {
	case *image.RGBA:
		gpix, stride = m.Pix, m.Stride
	case *image.NRGBA:
		gpix, stride = m.Pix, m.Stride
	}
	if got.img.Bounds() != b || stride != 4*b.Dx() || len(gpix) != len(opix) {
		return fmt.Sprintf("bounds %v, stride %d, %d bytes; want %v, %d, %d", got.img.Bounds(), stride, len(gpix), b, 4*b.Dx(), len(opix))
	}
	if (gpix == nil) != (opix == nil) {
		return fmt.Sprintf("Pix nil %v, want nil %v", gpix == nil, opix == nil)
	}
	for i := range gpix {
		if gpix[i] != opix[i] {
			return fmt.Sprintf("Pix[%d] = %d, want %d (pixel %d of %T)", i, gpix[i], opix[i], i/4, want.img)
		}
	}
	return "images differ"
}

// xDirtyPlane returns memory for a plane of p's length plus extra,
// filled with v, of length 3 (or less): DecodeIntoNative looks only at
// the capacity.
func xDirtyPlane(p []byte, extra int, v byte) []byte {
	n := max(0, len(p)+extra)
	b := make([]byte, n)
	xFill(b, v)
	return b[:min(3, n)]
}

// xBogusRect is a Rect that no decode gives.
var xBogusRect = image.Rect(-3, -5, 1000, 2)

// xDirtyDst returns a destination of m's type with the capacity of each
// plane extra bytes more than m's, filled with v, and its other fields
// bogus.
func xDirtyDst(m image.Image, extra int, v byte) image.Image {
	return xDirtyDst3(m, [3]int{extra, extra, extra}, v)
}

// xDirtyDst3 is xDirtyDst with a capacity per plane of an *image.YCbCr.
func xDirtyDst3(m image.Image, extra [3]int, v byte) image.Image {
	switch m := m.(type) {
	case *image.Gray:
		return &image.Gray{Pix: xDirtyPlane(m.Pix, extra[0], v), Stride: 12345, Rect: xBogusRect}
	case *image.YCbCr:
		return &image.YCbCr{
			Y:  xDirtyPlane(m.Y, extra[0], v),
			Cb: xDirtyPlane(m.Cb, extra[1], v),
			Cr: xDirtyPlane(m.Cr, extra[2], v),
			// A ratio that no decode gives, as m's is any of them.
			SubsampleRatio: image.YCbCrSubsampleRatio(99),
			YStride:        7, CStride: 3,
			Rect: xBogusRect,
		}
	case *image.RGBA:
		return &image.RGBA{Pix: xDirtyPlane(m.Pix, extra[0], v), Stride: 5, Rect: xBogusRect}
	case *image.CMYK:
		return &image.CMYK{Pix: xDirtyPlane(m.Pix, extra[0], v), Stride: 5, Rect: xBogusRect}
	case *image.NRGBA:
		return &image.NRGBA{Pix: xDirtyPlane(m.Pix, extra[0], v), Stride: 5, Rect: xBogusRect}
	}
	panic(fmt.Sprintf("xDirtyDst: %T", m))
}

// xDirtyDsts returns the destinations of the C-D3 matrix for an image
// like m (Decode's, or nil): none; m's type with the planes' capacities
// one byte short, exact and 4096 bytes over, alone and mixed; and the
// other types, with plenty of capacity, and typed nil pointers.
func xDirtyDsts(m image.Image, v byte) []image.Image {
	dsts := []image.Image{nil}
	if m != nil {
		for _, e := range [][3]int{
			{-1, -1, -1}, {0, 0, 0}, {4096, 4096, 4096},
			{0, -1, 4096}, {4096, 0, -1}, {-1, 4096, 0},
		} {
			if _, ok := m.(*image.YCbCr); !ok && (e[1] != e[0] || e[2] != e[0]) {
				continue
			}
			dsts = append(dsts, xDirtyDst3(m, e, v))
		}
	}
	big := 1 << 16
	if m != nil {
		big = 4*m.Bounds().Dx()*m.Bounds().Dy() + 4096
	}
	for _, o := range []image.Image{
		&image.Gray{Pix: make([]byte, big)},
		&image.YCbCr{Y: make([]byte, big), Cb: make([]byte, big), Cr: make([]byte, big)},
		&image.RGBA{Pix: make([]byte, big)},
		&image.CMYK{Pix: make([]byte, big)},
		&image.NRGBA{Pix: make([]byte, big)},
	} {
		if reflect.TypeOf(o) != reflect.TypeOf(m) {
			dsts = append(dsts, xDirtyDst(o, 0, v))
		}
	}
	return append(dsts, (*image.YCbCr)(nil), (*image.Gray)(nil), image.NewPaletted(image.Rect(0, 0, 4, 4), nil))
}

// xImagePlanes returns the planes of m, a decoded image or a destination.
func xImagePlanes(m image.Image) [][]byte {
	switch m := m.(type) {
	case *image.Gray:
		if m != nil {
			return [][]byte{m.Pix}
		}
	case *image.YCbCr:
		if m != nil {
			return [][]byte{m.Y, m.Cb, m.Cr}
		}
	case *image.RGBA:
		if m != nil {
			return [][]byte{m.Pix}
		}
	case *image.CMYK:
		if m != nil {
			return [][]byte{m.Pix}
		}
	case *image.NRGBA:
		if m != nil {
			return [][]byte{m.Pix}
		}
	}
	return nil
}

// xSameMem reports whether a and b start at the same byte.
func xSameMem(a, b []byte) bool {
	return cap(a) > 0 && cap(b) > 0 && unsafe.SliceData(a) == unsafe.SliceData(b)
}

// xCheckReuse checks what DecodeIntoNative did with dst, given got, its
// successful result, and its result type, unchanged since the first SOS
// marker: dst of that type is returned, and each of its planes is used if
// its capacity reaches the plane's length; any other dst is unchanged and
// not returned.
func xCheckReuse(t *testing.T, name string, dst, got image.Image, before string) {
	t.Helper()
	if dst == nil || reflect.ValueOf(dst).IsNil() || reflect.TypeOf(dst) != reflect.TypeOf(got) {
		if dst != nil && got == dst {
			t.Errorf("%s: %T dst of another type returned", name, dst)
		}
		if after := xHeaders(dst); after != before {
			t.Errorf("%s: %T dst of another type changed: %s, was %s", name, dst, after, before)
		}
		return
	}
	if got != dst {
		t.Errorf("%s: %T dst not returned", name, dst)
	}
	// dst's planes are now got's; compare with the memory they had.
	old := xPlanesOf(before)
	for i, p := range xImagePlanes(got) {
		if len(p) == 0 {
			continue
		}
		if reused := uintptr(unsafe.Pointer(unsafe.SliceData(p))) == old[i].ptr; reused != (old[i].cap >= len(p)) {
			t.Errorf("%s: plane %d of %d bytes: reused %v, capacity %d", name, i, len(p), reused, old[i].cap)
		}
	}
}

// xPlaneMem is the address and capacity of a plane, as xHeaders gives it.
type xPlaneMem struct {
	ptr uintptr
	cap int
}

// xPlanesOf parses the slices of xHeaders's description.
func xPlanesOf(h string) []xPlaneMem {
	var out []xPlaneMem
	for f := range bytes.FieldsSeq([]byte(h)) {
		var ptr uintptr
		var n, c int
		i := bytes.IndexByte(f, ':')
		if i < 0 {
			continue
		}
		if k, _ := fmt.Sscanf(string(f[i+1:]), "%v/%d/%d", &ptr, &n, &c); k == 3 {
			out = append(out, xPlaneMem{ptr, c})
		}
	}
	return out
}

// xNativeFiles are frames of every type, ratio and kind for the
// destination matrix.
var xNativeFiles = []string{
	"../../testdata/video-005.gray.q50.jpeg",
	"../../testdata/video-005.gray.q50.2x2.progressive.jpeg",
	"../../testdata/corpus/photo9x17_grayprog.jpeg",
	"../../testdata/corpus/photo2x3_grayrst.jpeg",
	"../../testdata/video-001.q50.444.jpeg",
	"../../testdata/video-001.q50.422.progressive.jpeg",
	"../../testdata/video-001.q50.420.jpeg",
	"../../testdata/video-001.q50.440.progressive.jpeg",
	"../../testdata/video-001.q50.411.jpeg",
	"../../testdata/video-001.q50.410.progressive.jpeg",
	"../../testdata/video-001.q50.221122.jpeg",
	"../../testdata/corpus/photo17x15_412111_progrst.jpeg",
	"../../testdata/corpus/video150x103_412111_prog.jpeg",
	"../../testdata/corpus/photo7x5_121121_prog.jpeg",
	"../../testdata/corpus/photo1x1_420_prog.jpeg",
	"../../testdata/corpus/photo1x64_422_progrst.jpeg",
	"../../testdata/corpus/photo33x31_420_seqscans3.jpeg",
	"../../testdata/corpus/photo17x15_rgb.jpeg",
	"../../testdata/corpus/photo17x15_rgbprog.jpeg",
	"../../testdata/corpus/photo33x31_rgb420.jpeg",
	"../../testdata/video-001.cmyk.jpeg",
	"../../testdata/corpus/video001cmyk_scans43.jpeg",
	"../../testdata/video-001.separate.dc.progression.progressive.jpeg",
	"../../testdata/video-001.progressive.truncated.jpeg",
}

// xNativeInputs returns xNativeFiles and variants of them: YCCK (the
// Adobe transform of the CMYK files set to 2), never-scanned components
// (xDropVariants), and frames of zero height (Decode returns images with
// no planes).
func xNativeInputs(tb testing.TB) []xInput {
	var ins []xInput
	for _, f := range xNativeFiles {
		data := readFile(tb, f)
		name := filepath.Base(f)
		ins = append(ins, xInput{name, data})
		if i := bytes.Index(data, []byte("Adobe")); i > 0 && len(data) > i+11 && bytes.Contains([]byte(name), []byte("cmyk")) {
			ycck := slices.Clone(data)
			ycck[i+11] = 2
			ins = append(ins, xInput{name + "/ycck", ycck})
		}
		for _, v := range xDropVariants(tb, data) {
			ins = append(ins, xInput{name + "/" + v.name, v.data})
		}
		if sof := xFindSOF(tb, data); sof != nil {
			i := bytes.Index(data, []byte{0xff, sof.marker})
			empty := slices.Clone(data)
			empty[i+5], empty[i+6] = 0, 0
			ins = append(ins, xInput{name + "/height0", empty})
		}
	}
	return ins
}

// TestXNativeDirty is C-D3 for DecodeIntoNative: each input into every
// destination of xDirtyDsts, filled with 0xA5 and then 0x5A, and into the
// result of the call before (another type, or the same with planes of
// other sizes): every result must be Decode's; a dst of the type of the
// image is returned, with each plane that has the capacity used; a dst of
// another type is not touched; on error, dst's fields are unchanged.
func TestXNativeDirty(t *testing.T) {
	x := NewXDecoder()
	var prev image.Image
	for _, in := range xNativeInputs(t) {
		want := decodeOurs(bytes.NewReader(in.data))
		x.ResetBytes(in.data)
		for _, v := range []byte{0xA5, 0x5A} {
			for _, dst := range append(xDirtyDsts(want.img, v), prev) {
				before := xHeaders(dst)
				got := xCall(x, xModeNative, dst)
				name := fmt.Sprintf("%s: DecodeIntoNative(%s)", in.name, before)
				if d := diffDecode(got, want); d != "" {
					t.Errorf("%s: %s", name, d)
					continue
				}
				if got.err != nil {
					if after := xHeaders(dst); after != before {
						t.Errorf("%s: failed and changed dst to %s", name, after)
					}
					continue
				}
				xCheckReuse(t, name, dst, got.img, before)
				prev = got.img
			}
		}
	}
}

// TestXPackedDirty is C-D3 for DecodeInto and DecodeIntoRGBA (go-webp's
// dirty() checks): dst is raw memory, its Rect and Stride are ignored;
// Pix is used in place when its capacity reaches 4*width*height, and
// keeps its capacity; a nil dst gets a new image; on error dst's fields
// are unchanged.
func TestXPackedDirty(t *testing.T) {
	x := NewXDecoder()
	for _, in := range xNativeInputs(t) {
		want := decodeOurs(bytes.NewReader(in.data))
		x.ResetBytes(in.data)
		n := 0
		if want.err == nil {
			n = 4 * want.img.Bounds().Dx() * want.img.Bounds().Dy()
		}
		for _, extra := range []int{-1, 0, 1, 4096} {
			for _, rgba := range []bool{false, true} {
				c := max(0, n+extra)
				pix := make([]byte, c)
				xFill(pix, 0xA5)
				var dst image.Image = &image.NRGBA{Pix: pix[:min(c, 5)], Stride: 3, Rect: xBogusRect}
				if rgba {
					dst = &image.RGBA{Pix: pix[:0], Stride: 1 << 20, Rect: xBogusRect}
				}
				before := xHeaders(dst)
				got := xCall(x, xModePacked, dst)
				name := fmt.Sprintf("%s: %s(%s)", in.name, xModeName(xModePacked, dst), before)
				if d := xDiffPacked(got, want, rgba); d != "" {
					t.Errorf("%s: %s", name, d)
					continue
				}
				if got.err != nil {
					if after := xHeaders(dst); after != before {
						t.Errorf("%s: failed and changed dst to %s", name, after)
					}
					continue
				}
				if got.img != dst {
					t.Errorf("%s: dst not returned", name)
				}
				p := xImagePlanes(got.img)[0]
				if n > 0 && xSameMem(p, pix) != (c >= n) {
					t.Errorf("%s: Pix reused %v with capacity %d for %d bytes", name, xSameMem(p, pix), c, n)
				}
				if c >= n && cap(p) != c {
					t.Errorf("%s: Pix capacity %d, dst's was %d", name, cap(p), c)
				}
			}
		}
		for _, dst := range []image.Image{nil, (*image.RGBA)(nil)} {
			_, rgba := dst.(*image.RGBA)
			if d := xDiffPacked(xCall(x, xModePacked, dst), want, rgba); d != "" {
				t.Errorf("%s: %s(nil): %s", in.name, xModeName(xModePacked, dst), d)
			}
		}
	}
}

// TestXShuffle decodes inputs of every kind in shuffled orders, each into
// a destination drawn from the results before (A, then B into A's image,
// then A into B's, and so on) or a dirty one, with one XDecoder, whose
// kept memory each decode leaves dirty for the next: every result must be
// Decode's (C-D3).
func TestXShuffle(t *testing.T) {
	ins := xNativeInputs(t)
	for _, l := range xLateInputs(t) {
		ins = append(ins, l.xInput)
	}
	rounds := 6
	if testing.Short() {
		rounds = 2
	}
	wants := make([]decodeResult, len(ins))
	for i, in := range ins {
		wants[i] = decodeOurs(bytes.NewReader(in.data))
	}
	rng := rand.New(rand.NewSource(3))
	x := NewXDecoder()
	var natives, packed []image.Image
	pick := func(pool []image.Image) image.Image {
		if len(pool) == 0 || rng.Intn(5) == 0 {
			return nil
		}
		return pool[rng.Intn(len(pool))]
	}
	order := make([]int, len(ins))
	for i := range order {
		order[i] = i
	}
	for range rounds {
		rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		for k, i := range order {
			// A, B, A: every other step decodes the input before again.
			if k%2 == 1 && rng.Intn(2) == 0 {
				i = order[k-1]
			}
			in, want := ins[i], wants[i]
			x.ResetBytes(in.data)
			dst := pick(natives)
			if want.err == nil && rng.Intn(4) == 0 {
				dst = xDirtyDst(want.img, rng.Intn(3)*2048-1, byte(rng.Intn(256)))
			}
			if got := xCheckCall(t, x, in.name, xModeNative, dst, want); got.err == nil && got.img != nil {
				natives = append(natives, got.img)
				if len(natives) > 8 {
					natives = natives[1:]
				}
			}
			pdst := pick(packed)
			if got := xCheckCall(t, x, in.name, xModePacked, pdst, want); got.err == nil {
				packed = append(packed, got.img)
				if len(packed) > 4 {
					packed = packed[1:]
				}
			}
			if rng.Intn(3) == 0 {
				xCheckCall(t, x, in.name, xModeNew, nil, want)
			}
		}
	}
}

// xApp0 returns an APP0 segment with payload.
func xApp0(payload string) []byte {
	return append([]byte{0xff, app0Marker, 0, byte(2 + len(payload))}, payload...)
}

// xAdobe returns an APP14 Adobe segment with the transform.
func xAdobe(transform byte) []byte {
	return []byte{0xff, app14Marker, 0, 14, 'A', 'd', 'o', 'b', 'e', 0, 100, 0, 0, 0, 0, transform}
}

// xBeforeEOI returns data with segs inserted before its EOI marker (at
// its end if it has none), so after the first SOS marker.
func xBeforeEOI(data []byte, segs ...[]byte) []byte {
	i := len(data)
	if bytes.HasSuffix(data, []byte{0xff, eoiMarker}) {
		i -= 2
	}
	return slices.Concat(data[:i:i], slices.Concat(segs...), data[i:])
}

// xWithout returns data without its segments with marker m.
func xWithout(data []byte, m byte) []byte {
	var out []byte
	segs := xSegments(data)
	for _, s := range segs {
		if s.marker != m {
			out = append(out, data[s.start:s.end]...)
		}
	}
	return append(out, data[segs[len(segs)-1].end:]...)
}

// xLate is a frame whose colour space changes after the first SOS
// marker: pred is what Features (and DecodeIntoNative's prediction) says,
// final the colour space of Decode's image (0: Decode fails).
type xLate struct {
	xInput
	pred, final uint8
}

// xLateInputs returns the frames of TestXLateColor.
func xLateInputs(tb testing.TB) []xLate {
	ycc := readFile(tb, "../../testdata/corpus/photo17x15_420_prog.jpeg")
	yccSeq := readFile(tb, "../../testdata/video-001.q50.422.jpeg")
	rgb := readFile(tb, "../../testdata/corpus/photo17x15_rgb.jpeg")
	rgbProg := readFile(tb, "../../testdata/corpus/photo17x15_rgbprog.jpeg")
	cmyk := readFile(tb, "../../testdata/video-001.cmyk.jpeg")
	cmykProg := readFile(tb, "../../testdata/corpus/video001cmyk_scans21.jpeg")
	notJFIF := xApp0("JFXX\x00")
	return []xLate{
		// YCbCr at the first SOS, RGB at the end: an APP0 that is not
		// JFIF, and Adobe transform 0.
		{xInput{"ycc→rgb prog", xBeforeEOI(ycc, notJFIF, xAdobe(0))}, XColorYCbCr, XColorRGB},
		{xInput{"ycc→rgb seq", xBeforeEOI(yccSeq, notJFIF, xAdobe(0))}, XColorYCbCr, XColorRGB},
		// RGB, then YCbCr: a JFIF APP0.
		{xInput{"rgb→ycc seq", xBeforeEOI(rgb, xApp0("JFIF\x00"))}, XColorRGB, XColorYCbCr},
		{xInput{"rgb→ycc prog", xBeforeEOI(rgbProg, xApp0("JFIF\x00"))}, XColorRGB, XColorYCbCr},
		// An APP0 that is no JFIF and changes nothing.
		{xInput{"rgb→rgb", xBeforeEOI(rgb, notJFIF)}, XColorRGB, XColorRGB},
		// Four components without APP14 at the first SOS: a late one
		// makes them CMYK or YCCK; without one, Decode fails.
		{xInput{"cmyk late", xBeforeEOI(xWithout(cmyk, app14Marker), xAdobe(0))}, XColorCMYK, XColorCMYK},
		{xInput{"ycck late", xBeforeEOI(xWithout(cmyk, app14Marker), xAdobe(1))}, XColorCMYK, XColorCMYK},
		{xInput{"cmyk prog late", xBeforeEOI(xWithout(cmykProg, app14Marker), xAdobe(0))}, XColorCMYK, XColorCMYK},
		{xInput{"cmyk→ycck prog", xBeforeEOI(cmykProg, xAdobe(2))}, XColorCMYK, XColorCMYK},
		{xInput{"cmyk none", xWithout(cmyk, app14Marker)}, XColorCMYK, 0},
	}
}

// TestXLateColor decodes frames whose type changes after the first SOS
// marker (xLateInputs) in every mode, into dsts of both types: the image
// and the error are Decode's, and a dst that did not get the result keeps
// its fields.
func TestXLateColor(t *testing.T) {
	x := NewXDecoder()
	for _, in := range xLateInputs(t) {
		want := decodeOurs(bytes.NewReader(in.data))
		x.ResetBytes(in.data)
		f, err := x.Features()
		if err != nil {
			t.Fatalf("%s: %v", in.name, err)
		}
		pred := f.ColorSpace
		if pred == XColorYCCK {
			pred = XColorCMYK
		}
		final := uint8(0)
		if want.err == nil {
			final = xColorOf(want.img)
		}
		if pred != in.pred || final != in.final {
			t.Fatalf("%s: predicted %d, final %d (%v); want %d, %d", in.name, pred, final, want.err, in.pred, in.final)
		}
		fake := image.NewYCbCr(image.Rect(0, 0, 17, 15), image.YCbCrSubsampleRatio444)
		var dsts []image.Image
		for _, m := range []image.Image{fake, image.NewRGBA(image.Rect(0, 0, 400, 400)), image.NewCMYK(image.Rect(0, 0, 400, 400))} {
			dsts = append(dsts, xDirtyDst(m, 1<<20, 0xA5))
		}
		for _, dst := range append(dsts, nil) {
			before := xHeaders(dst)
			got := xCheckCall(t, x, in.name, xModeNative, dst, want)
			if got.err == nil && got.img == dst {
				// Only a dst of the type predicted and returned.
				if xColorOf(dst) != pred || pred != final {
					t.Errorf("%s: DecodeIntoNative(%T) returned dst", in.name, dst)
				}
				continue
			}
			if after := xHeaders(dst); dst != nil && after != before {
				t.Errorf("%s: DecodeIntoNative(%T) changed dst without returning it: %s, was %s", in.name, dst, after, before)
			}
		}
		xCheckCall(t, x, in.name, xModeNew, nil, want)
		xCheckCall(t, x, in.name, xModePacked, nil, want)
		xCheckCall(t, x, in.name, xModePacked, (*image.RGBA)(nil), want)
	}
}

// TestXOverlap checks go-webp's rule for the input of ResetBytes
// (NewDecoderBytes): a destination's memory is used only up to where the
// input begins; the planes of one dst that share memory are not written
// over each other; the input is never written.
func TestXOverlap(t *testing.T) {
	x := NewXDecoder()
	for _, f := range []string{
		"../../testdata/video-001.q50.420.progressive.jpeg",
		"../../testdata/video-005.gray.q50.jpeg",
		"../../testdata/corpus/photo17x15_rgb.jpeg",
		"../../testdata/video-001.cmyk.jpeg",
	} {
		data := readFile(t, f)
		name := filepath.Base(f)
		want := decodeOurs(bytes.NewReader(data))
		if want.err != nil {
			t.Fatal(want.err)
		}
		planes := xImagePlanes(want.img)
		need := 0
		for _, p := range planes {
			need = max(need, len(p))
		}
		n4 := 4 * want.img.Bounds().Dx() * want.img.Bounds().Dy()
		for _, off := range []int{0, 1, need - 1, need, n4 - 1, n4, n4 + 7} {
			if off < 0 {
				continue
			}
			buf := make([]byte, off+len(data)+need+n4+4096)
			xFill(buf, 0xA5)
			in := buf[off : off+len(data) : off+len(data)]
			copy(in, data)
			x.ResetBytes(in)
			for _, pix := range [][]byte{buf[:0], buf[off+len(data):][:0], buf[off+len(data)/2:][:0]} {
				// Packed: Pix before the input holds off bytes.
				for _, rgba := range []bool{false, true} {
					var dst image.Image = &image.NRGBA{Pix: pix}
					if rgba {
						dst = &image.RGBA{Pix: pix}
					}
					got := xCall(x, xModePacked, dst)
					if d := xDiffPacked(got, want, rgba); d != "" {
						t.Errorf("%s: input at %d: %s: %s", name, off, xModeName(xModePacked, dst), d)
						continue
					}
					p := xImagePlanes(got.img)[0]
					if reused, fits := xSameMem(p, pix), xSpare(pix, in) >= n4; reused != fits {
						t.Errorf("%s: input at %d: Pix at %d reused %v, room %d for %d", name, off, cap(buf)-cap(pix), reused, xSpare(pix, in), n4)
					}
				}
				// Native: every plane in the same memory.
				var dst image.Image
				switch want.img.(type) {
				case *image.YCbCr:
					dst = &image.YCbCr{Y: pix, Cb: pix, Cr: pix}
				case *image.Gray:
					dst = &image.Gray{Pix: pix}
				case *image.RGBA:
					dst = &image.RGBA{Pix: pix}
				case *image.CMYK:
					dst = &image.CMYK{Pix: pix}
				}
				got := xCall(x, xModeNative, dst)
				if d := diffDecode(got, want); d != "" {
					t.Errorf("%s: input at %d: DecodeIntoNative(%T): %s", name, off, dst, d)
					continue
				}
				gp := xImagePlanes(got.img)
				for i, p := range gp {
					if xOverlap(p, in) {
						t.Errorf("%s: input at %d: plane %d overlaps the input", name, off, i)
					}
					for _, q := range gp[:i] {
						if xOverlap(p, q) {
							t.Errorf("%s: input at %d: plane %d overlaps another", name, off, i)
						}
					}
				}
				if p := gp[0]; xSameMem(p, pix) != (xSpare(pix, in) >= len(p)) {
					t.Errorf("%s: input at %d: first plane reused %v, room %d for %d", name, off, xSameMem(p, pix), xSpare(pix, in), len(p))
				}
			}
			if !bytes.Equal(in, data) {
				t.Fatalf("%s: input at %d written", name, off)
			}
		}
	}
}

// xForkOutput lists the functions of the core that x_output.go and
// placeImage copy, with their sums (xFuncSum): a change to one fails
// TestXForkSums until the copy follows it.
var xForkOutput = []struct{ file, name, copy, sum string }{
	{"reader.go", "convertToRGB", "xRGBCheck and xRGBRows", "dff8f5834c7f40b970c0cfe4c91853fb8085d96fca83852738ffe9c00b9be3fa"},
	{"reader.go", "applyBlack", "xBlackCheck and xBlackRows", "ceb7bd4fc9d585e590c48c135ff82ce162c15153c55e67b9bcc0b2de041e0c24"},
	{"scan.go", "makeImg", "extState.placeImage", "d4a142161e710fdc45532ffd429becd576b6151ec192516e3cc871479c2c181e"},
}

func TestXForkSums(t *testing.T) {
	for _, o := range xForkOutput {
		if got := xFuncSum(t, o.file, o.name); got != o.sum {
			t.Errorf("%s (%s) has changed: sha256 %s, recorded %s.\n"+
				"%s copies it: port the change, or check that it does not apply, then record the new sum in x_output_test.go.",
				o.name, o.file, got, o.sum, o.copy)
		}
	}
}
