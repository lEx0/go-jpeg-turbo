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

package jpegdec_test

// The helpers of the black-box tests of package jpegdec. The oracle is
// package jpeg (the drop-in, whose results are image/jpeg's): every image
// that jpegdec returns must be reflect.DeepEqual to jpeg.Decode's, every
// error of the same type and text, and the packed pixels of DecodeInto
// and DecodeIntoRGBA must be the bytes that draw.Draw writes for
// jpeg.Decode's image (docs/extended-api.md §5.2, §7.1).

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/jpeg"
)

// input is a named test input.
type input struct {
	name string
	data []byte
}

// result is the outcome of a call: an image and an error, or a panic.
type result struct {
	img   image.Image
	err   error
	panic any
}

func (r result) String() string {
	switch {
	case r.panic != nil:
		return fmt.Sprintf("panic(%v)", r.panic)
	case r.err != nil:
		return fmt.Sprintf("error %T %q", r.err, r.err)
	case r.img == nil:
		return "no image and no error"
	}
	return fmt.Sprintf("%T %v", r.img, r.img.Bounds())
}

// catch records a panic of the call in r.
func catch(r *result) {
	if p := recover(); p != nil {
		r.panic = p
	}
}

// oracle returns jpeg.Decode's result for data.
func oracle(data []byte) (res result) {
	defer catch(&res)
	res.img, res.err = jpeg.Decode(bytes.NewReader(data))
	return res
}

// call runs f, catching a panic. f returns a typed image pointer (or an
// image.Image), which call turns into an image.Image that is nil if f's
// was nil.
func call[M any](f func() (M, error)) (res result) {
	defer catch(&res)
	m, err := f()
	res.err = err
	if v := reflect.ValueOf(m); v.IsValid() && !(v.Kind() == reflect.Pointer && v.IsNil()) {
		res.img = any(m).(image.Image)
	}
	return res
}

func readFile(tb testing.TB, name string) []byte {
	tb.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

// corpusFiles lists the JPEG files of the differential tests: those of
// testdata, its corpus and its benchmark inputs, as internal/jpeg's tests
// do.
func corpusFiles(tb testing.TB) []string {
	tb.Helper()
	var files []string
	for _, pat := range []string{"../testdata/*.jpeg", "../testdata/*.jpg", "../testdata/corpus/*.jpeg", "../testdata/bench/*.jpg"} {
		m, err := filepath.Glob(pat)
		if err != nil {
			tb.Fatal(err)
		}
		files = append(files, m...)
	}
	sort.Strings(files)
	if len(files) < 100 {
		tb.Fatalf("only %d corpus files found", len(files))
	}
	return files
}

// sameError reports whether a and b are both nil, or have the same type
// and text.
func sameError(a, b error) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return reflect.TypeOf(a) == reflect.TypeOf(b) && a.Error() == b.Error()
}

// planes returns the pixel slices of m, and a description of its layout.
func planes(m image.Image) (names []string, bufs [][]byte, layout string) {
	switch m := m.(type) {
	case *image.YCbCr:
		return []string{"Y", "Cb", "Cr"}, [][]byte{m.Y, m.Cb, m.Cr}, fmt.Sprintf("YStride=%d CStride=%d ratio=%v", m.YStride, m.CStride, m.SubsampleRatio)
	case *image.Gray:
		return []string{"Pix"}, [][]byte{m.Pix}, fmt.Sprintf("Stride=%d", m.Stride)
	case *image.RGBA:
		return []string{"Pix"}, [][]byte{m.Pix}, fmt.Sprintf("Stride=%d", m.Stride)
	case *image.NRGBA:
		return []string{"Pix"}, [][]byte{m.Pix}, fmt.Sprintf("Stride=%d", m.Stride)
	case *image.CMYK:
		return []string{"Pix"}, [][]byte{m.Pix}, fmt.Sprintf("Stride=%d", m.Stride)
	}
	return nil, nil, fmt.Sprintf("%#v", m)
}

// diffImage describes the first difference between got and want, or
// returns "" if they are reflect.DeepEqual.
func diffImage(got, want image.Image) string {
	if reflect.DeepEqual(got, want) {
		return ""
	}
	if reflect.TypeOf(got) != reflect.TypeOf(want) {
		return fmt.Sprintf("type %T, want %T", got, want)
	}
	if got.Bounds() != want.Bounds() {
		return fmt.Sprintf("bounds %v, want %v", got.Bounds(), want.Bounds())
	}
	names, gb, gl := planes(got)
	_, wb, wl := planes(want)
	if gl != wl {
		return fmt.Sprintf("layout %s, want %s", gl, wl)
	}
	for i := range gb {
		if (gb[i] == nil) != (wb[i] == nil) || len(gb[i]) != len(wb[i]) {
			return fmt.Sprintf("%s: nil %v, len %d; want nil %v, len %d", names[i], gb[i] == nil, len(gb[i]), wb[i] == nil, len(wb[i]))
		}
		if j := firstDiff(gb[i], wb[i]); j >= 0 {
			return fmt.Sprintf("%s[%d] = %d, want %d (%s)", names[i], j, gb[i][j], wb[i][j], gl)
		}
	}
	return "images differ"
}

// firstDiff returns the first index at which a and b differ, or -1.
func firstDiff(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) != len(b) {
		return min(len(a), len(b))
	}
	return -1
}

// diff describes the difference between got and want, jpeg.Decode's
// result, or returns "": the same panic state, the same error, or a
// reflect.DeepEqual image (C-D1).
func diff(got, want result) string {
	if got.panic != nil || want.panic != nil {
		if (got.panic == nil) != (want.panic == nil) {
			return fmt.Sprintf("got %v, want %v", got, want)
		}
		return ""
	}
	if !sameError(got.err, want.err) {
		return fmt.Sprintf("got %v, want %v", got, want)
	}
	if want.err != nil {
		if got.img != nil {
			return fmt.Sprintf("an image (%T) with the error", got.img)
		}
		return ""
	}
	return diffImage(got.img, want.img)
}

// drawn returns the image that DecodeInto (or, with rgba, DecodeIntoRGBA)
// must give for m, jpeg.Decode's image: draw.Draw's pixels in a new image
// of m's bounds.
func drawn(m image.Image, rgba bool) image.Image {
	b := m.Bounds()
	var dst draw.Image
	if rgba {
		dst = image.NewRGBA(b)
	} else {
		dst = image.NewNRGBA(b)
	}
	draw.Draw(dst, b, m, b.Min, draw.Src)
	return dst
}

// diffPacked is diff for DecodeInto (or, with rgba, DecodeIntoRGBA): the
// same error as jpeg.Decode's, or the pixels, bounds and stride of
// drawn(want.img). The capacity of Pix is not compared.
func diffPacked(got, want result, rgba bool) string {
	if got.panic != nil || want.panic != nil || want.err != nil || got.err != nil {
		return diff(got, want)
	}
	return diffImage(got.img, drawn(want.img, rgba))
}

// header describes m's fields, with each slice as its address, length and
// capacity: what a failed call must leave as it was.
func header(m any) string {
	v := reflect.ValueOf(m)
	if !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
		return fmt.Sprintf("%T(nil)", m)
	}
	v = v.Elem()
	var b strings.Builder
	fmt.Fprintf(&b, "%T{", m)
	for i := range v.NumField() {
		f := v.Field(i)
		fmt.Fprintf(&b, "%s:", v.Type().Field(i).Name)
		if f.Kind() == reflect.Slice {
			fmt.Fprintf(&b, "%#x/%d/%d ", f.Pointer(), f.Len(), f.Cap())
		} else {
			fmt.Fprintf(&b, "%v ", f.Interface())
		}
	}
	b.WriteString("}")
	return b.String()
}

// fill fills b with a pattern of v, so that bytes a decode left alone
// show.
func fill(b []byte, v byte) {
	for i := range b {
		b[i] = v ^ byte(i*7)
	}
}

// dirtyNRGBA is go-webp's dirty(): an *image.NRGBA whose Pix has capacity
// c, filled with a pattern, with a header that does not describe it.
func dirtyNRGBA(c int) *image.NRGBA {
	pix := make([]byte, c)
	fill(pix, 0x5a)
	return &image.NRGBA{Pix: pix[:c/3], Stride: 12, Rect: image.Rect(1, 2, 4, 5)}
}

// dirtyRGBA is dirtyNRGBA for an *image.RGBA.
func dirtyRGBA(c int) *image.RGBA {
	m := dirtyNRGBA(c)
	return &image.RGBA{Pix: m.Pix, Stride: m.Stride, Rect: m.Rect}
}

// bogusRect is a Rect that no decode gives.
var bogusRect = image.Rect(-3, -5, 1000, 2)

// dirtyPlane returns memory for a plane of n bytes plus extra, filled with
// a pattern of v, of length 3 or less: DecodeIntoNative looks only at the
// capacity.
func dirtyPlane(n, extra int, v byte) []byte {
	c := max(0, n+extra)
	b := make([]byte, c)
	fill(b, v)
	return b[:min(3, c)]
}

// dirtyLike returns a destination of m's type whose planes have extra
// bytes more capacity than m's, filled with a pattern of v, with its other
// fields bogus.
func dirtyLike(m image.Image, extra int, v byte) image.Image {
	switch m := m.(type) {
	case *image.Gray:
		return &image.Gray{Pix: dirtyPlane(len(m.Pix), extra, v), Stride: 12345, Rect: bogusRect}
	case *image.YCbCr:
		return &image.YCbCr{
			Y:              dirtyPlane(len(m.Y), extra, v),
			Cb:             dirtyPlane(len(m.Cb), extra, v),
			Cr:             dirtyPlane(len(m.Cr), extra, v),
			SubsampleRatio: image.YCbCrSubsampleRatio(99),
			YStride:        7, CStride: 3,
			Rect: bogusRect,
		}
	case *image.RGBA:
		return &image.RGBA{Pix: dirtyPlane(len(m.Pix), extra, v), Stride: 5, Rect: bogusRect}
	case *image.CMYK:
		return &image.CMYK{Pix: dirtyPlane(len(m.Pix), extra, v), Stride: 5, Rect: bogusRect}
	}
	panic(fmt.Sprintf("dirtyLike: %T", m))
}

// dirtyDsts returns the destinations of DecodeIntoNative's matrix for an
// image like m (jpeg.Decode's, or nil): none; m's type with the planes'
// capacities one byte short, exact and 4096 bytes over; the other types,
// with plenty of capacity; typed nil pointers and a type that no decode
// returns.
func dirtyDsts(m image.Image, v byte) []image.Image {
	dsts := []image.Image{nil}
	big := 1 << 16
	if m != nil {
		for _, extra := range []int{-1, 0, 4096} {
			dsts = append(dsts, dirtyLike(m, extra, v))
		}
		big = 4*m.Bounds().Dx()*m.Bounds().Dy() + 4096
	}
	for _, o := range []image.Image{
		&image.Gray{Pix: make([]byte, big)},
		&image.YCbCr{Y: make([]byte, big), Cb: make([]byte, big), Cr: make([]byte, big)},
		&image.RGBA{Pix: make([]byte, big)},
		&image.CMYK{Pix: make([]byte, big)},
	} {
		if reflect.TypeOf(o) != reflect.TypeOf(m) {
			_, bufs, _ := planes(o)
			for _, b := range bufs {
				fill(b, v)
			}
			dsts = append(dsts, o)
		}
	}
	return append(dsts, (*image.YCbCr)(nil), (*image.Gray)(nil), image.NewPaletted(image.Rect(0, 0, 4, 4), nil))
}

// segment is a marker segment of a well-formed JPEG file: data[start:end]
// holds the marker and its payload.
type segment struct {
	marker     byte
	start, end int
}

// segments returns the marker segments of data up to its first SOS
// marker (included), as far as it can split them.
func segments(data []byte) []segment {
	if len(data) < 2 || data[0] != 0xff || data[1] != 0xd8 {
		return nil
	}
	segs := []segment{{0xd8, 0, 2}}
	for i := 2; i+3 < len(data); {
		if data[i] != 0xff {
			return segs
		}
		m := data[i+1]
		if m == 0xff {
			i++
			continue
		}
		end := i + 2 + (int(data[i+2])<<8 | int(data[i+3]))
		if end > len(data) {
			return segs
		}
		segs = append(segs, segment{m, i, end})
		if m == 0xda {
			return segs
		}
		i = end
	}
	return segs
}

// frame is the frame of a file as its segments describe it, up to its
// first SOS marker, in the terms of jpegdec.Features.
type frame struct {
	marker  byte
	w, h    int
	n       int
	factors [4][2]uint8
	ri      int
}

// findFrame returns the frame of data, or nil if it has none before its
// first SOS marker.
func findFrame(data []byte) *frame {
	var f *frame
	ri := 0
	for _, s := range segments(data) {
		p := data[s.start:s.end]
		switch s.marker {
		case 0xc0, 0xc1, 0xc2:
			if f != nil || len(p) < 10 || int(p[9]) > 4 || len(p) < 10+3*int(p[9]) {
				return nil
			}
			f = &frame{marker: s.marker, h: int(p[5])<<8 | int(p[6]), w: int(p[7])<<8 | int(p[8]), n: int(p[9])}
			for i := range f.n {
				hv := p[11+3*i]
				f.factors[i] = [2]uint8{hv >> 4, hv & 15}
			}
		case 0xdd:
			if len(p) >= 6 {
				ri = int(p[4])<<8 | int(p[5])
			}
		case 0xda:
			if f != nil {
				f.ri = ri
			}
			return f
		}
	}
	return nil
}

// variants returns data and the inputs derived from it that the tests
// add: a YCCK frame from a CMYK one (Adobe transform 2), and a frame of
// zero height.
func variants(name string, data []byte) []input {
	ins := []input{{name, data}}
	if i := bytes.Index(data, []byte("Adobe")); i > 0 && len(data) > i+11 && strings.Contains(name, "cmyk") {
		ycck := slices.Clone(data)
		ycck[i+11] = 2
		ins = append(ins, input{name + "/ycck", ycck})
	}
	for _, s := range segments(data) {
		if s.marker == 0xc0 || s.marker == 0xc1 || s.marker == 0xc2 {
			empty := slices.Clone(data)
			empty[s.start+5], empty[s.start+6] = 0, 0
			ins = append(ins, input{name + "/height0", empty})
			break
		}
	}
	return ins
}

// short reports whether the input sweeps run at their -short sizes: with
// -short, and under the race detector (as in internal/jpeg, whose
// raceShort explains why), so that make race needs no -short.
func short() bool { return testing.Short() || raceEnabled }
