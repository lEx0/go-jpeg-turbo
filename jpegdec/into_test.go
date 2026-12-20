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

import (
	"bytes"
	"fmt"
	"image"
	"path/filepath"
	"reflect"
	"testing"
	"unsafe"

	"github.com/lEx0/go-jpeg-turbo/jpegdec"
)

// nativeFiles are frames of every type, ratio and kind: gray, YCbCr at
// every ratio jpeg.Decode has and flex factors (which it decodes as
// 4:4:4), RGB, CMYK (and YCCK, a variant), progressive, restart
// intervals, separate scans, and a truncated file.
var nativeFiles = []string{
	"../testdata/video-005.gray.q50.jpeg",
	"../testdata/video-005.gray.q50.2x2.progressive.jpeg",
	"../testdata/corpus/photo9x17_grayprog.jpeg",
	"../testdata/corpus/photo2x3_grayrst.jpeg",
	"../testdata/video-001.q50.444.jpeg",
	"../testdata/video-001.q50.422.progressive.jpeg",
	"../testdata/video-001.q50.420.jpeg",
	"../testdata/video-001.q50.440.progressive.jpeg",
	"../testdata/video-001.q50.411.jpeg",
	"../testdata/video-001.q50.410.progressive.jpeg",
	"../testdata/video-001.q50.221122.jpeg",
	"../testdata/corpus/photo17x15_412111_progrst.jpeg",
	"../testdata/corpus/photo7x5_121121_prog.jpeg",
	"../testdata/corpus/photo1x1_420_prog.jpeg",
	"../testdata/corpus/photo1x64_422_progrst.jpeg",
	"../testdata/corpus/photo33x31_420_seqscans3.jpeg",
	"../testdata/corpus/photo17x15_rgb.jpeg",
	"../testdata/corpus/photo17x15_rgbprog.jpeg",
	"../testdata/corpus/photo33x31_rgb420.jpeg",
	"../testdata/video-001.cmyk.jpeg",
	"../testdata/corpus/video001cmyk_scans43.jpeg",
	"../testdata/video-001.separate.dc.progression.progressive.jpeg",
	"../testdata/video-001.progressive.truncated.jpeg",
}

// nativeInputs returns nativeFiles and their variants.
func nativeInputs(tb testing.TB) []input {
	var ins []input
	for _, f := range nativeFiles {
		ins = append(ins, variants(filepath.Base(f), readFile(tb, f))...)
	}
	return ins
}

// sameMem reports whether a and b start at the same byte.
func sameMem(a, b []byte) bool {
	return cap(a) > 0 && cap(b) > 0 && unsafe.SliceData(a) == unsafe.SliceData(b)
}

// overlap reports whether the bytes of a and b (their lengths) share
// memory.
func overlap(a, b []byte) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	a0, b0 := uintptr(unsafe.Pointer(&a[0])), uintptr(unsafe.Pointer(&b[0]))
	return a0 < b0+uintptr(len(b)) && b0 < a0+uintptr(len(a))
}

// spare returns the bytes of cap(p) that a decode may write with data as
// its input (go-webp's rule): those before data if data starts inside p,
// none if p starts inside data, all of them otherwise.
func spare(p, data []byte) int {
	p = p[:cap(p)]
	if len(p) == 0 || len(data) == 0 {
		return len(p)
	}
	p0, p1 := uintptr(unsafe.Pointer(&p[0])), uintptr(unsafe.Pointer(&p[len(p)-1]))
	d0, d1 := uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&data[len(data)-1]))
	switch {
	case d1 < p0 || p1 < d0:
		return len(p)
	case p0 < d0:
		return int(d0 - p0)
	}
	return 0
}

// planeMem is the address and capacity of a plane.
type planeMem struct {
	ptr unsafe.Pointer
	cap int
}

// memOf returns the address and capacity of each plane of m.
func memOf(m image.Image) []planeMem {
	if v := reflect.ValueOf(m); !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	_, bufs, _ := planes(m)
	var out []planeMem
	for _, b := range bufs {
		out = append(out, planeMem{unsafe.Pointer(unsafe.SliceData(b)), cap(b)})
	}
	return out
}

// TestIntoNative checks DecodeIntoNative against jpeg.Decode with every
// destination of dirtyDsts, filled with two patterns, and with the image
// of the call before (another type, or the same with planes of other
// sizes): every result is jpeg.Decode's; a dst of the image's type is
// returned, each of its planes used where its capacity reaches the
// plane's length; a dst of another type is neither changed nor returned;
// on error, dst's fields are unchanged and no image is returned.
func TestIntoNative(t *testing.T) {
	d := new(jpegdec.Decoder)
	var prev image.Image
	for _, in := range nativeInputs(t) {
		want := oracle(in.data)
		d.ResetBytes(in.data)
		for _, v := range []byte{0xa5, 0x5a} {
			for _, dst := range append(dirtyDsts(want.img, v), prev) {
				before, mem := header(dst), memOf(dst)
				got := call(func() (image.Image, error) { return d.DecodeIntoNative(dst) })
				name := fmt.Sprintf("%s: DecodeIntoNative(%s)", in.name, before)
				if msg := diff(got, want); msg != "" {
					t.Errorf("%s: %s", name, msg)
					continue
				}
				if got.err != nil {
					if after := header(dst); after != before {
						t.Errorf("%s: failed and changed dst to %s", name, after)
					}
					continue
				}
				checkReuse(t, name, dst, got.img, before, mem)
				prev = got.img
			}
		}
	}
}

// checkReuse checks what DecodeIntoNative did with dst, given got, its
// image, of a type that the input does not change after its first SOS
// marker: dst of that type is returned, each of its planes used if its
// capacity reaches the plane's length; any other dst is unchanged and not
// returned.
func checkReuse(t *testing.T, name string, dst, got image.Image, before string, mem []planeMem) {
	t.Helper()
	if v := reflect.ValueOf(dst); !v.IsValid() || v.IsNil() || reflect.TypeOf(dst) != reflect.TypeOf(got) {
		if dst != nil && got == dst {
			t.Errorf("%s: %T dst of another type returned", name, dst)
		}
		if after := header(dst); after != before {
			t.Errorf("%s: %T dst of another type changed: %s, was %s", name, dst, after, before)
		}
		return
	}
	if got != dst {
		t.Errorf("%s: %T dst not returned", name, dst)
	}
	_, bufs, _ := planes(got)
	for i, p := range bufs {
		if len(p) == 0 {
			continue
		}
		if reused := unsafe.Pointer(unsafe.SliceData(p)) == mem[i].ptr; reused != (mem[i].cap >= len(p)) {
			t.Errorf("%s: plane %d of %d bytes: reused %v, capacity %d", name, i, len(p), reused, mem[i].cap)
		}
	}
}

// TestIntoPacked is go-webp's dirty() checks for DecodeInto and
// DecodeIntoRGBA: dst is raw memory whose Rect and Stride are ignored;
// with a capacity of 4*width*height or more, Pix is written in place
// (without being cleared: the pattern beyond the image stays) and keeps
// its capacity, otherwise a new Pix is allocated; dst is returned with
// the Rect, Stride and pixels of draw.Draw's image; on error dst's fields
// are unchanged and no image is returned.
func TestIntoPacked(t *testing.T) {
	d := new(jpegdec.Decoder)
	for _, in := range nativeInputs(t) {
		want := oracle(in.data)
		d.ResetBytes(in.data)
		n := 0
		if want.err == nil {
			n = 4 * want.img.Bounds().Dx() * want.img.Bounds().Dy()
		}
		for _, c := range []int{0, n - 1, n, n + 1, n + 4096, 3 * n} {
			if c < 0 {
				continue
			}
			for _, rgba := range []bool{false, true} {
				var dst image.Image
				var pix []byte
				if rgba {
					m := dirtyRGBA(c)
					dst, pix = m, m.Pix
				} else {
					m := dirtyNRGBA(c)
					dst, pix = m, m.Pix
				}
				before := header(dst)
				var got result
				if rgba {
					got = call(func() (*image.RGBA, error) { return d.DecodeIntoRGBA(dst.(*image.RGBA)) })
				} else {
					got = call(func() (*image.NRGBA, error) { return d.DecodeInto(dst.(*image.NRGBA)) })
				}
				name := fmt.Sprintf("%s: rgba %v: dirty(%d)", in.name, rgba, c)
				if msg := diffPacked(got, want, rgba); msg != "" {
					t.Errorf("%s: %s", name, msg)
					continue
				}
				if got.err != nil {
					if after := header(dst); after != before {
						t.Errorf("%s: failed and changed dst to %s", name, after)
					}
					continue
				}
				if got.img != dst {
					t.Errorf("%s: dst not returned", name)
				}
				_, bufs, _ := planes(got.img)
				p := bufs[0]
				if n > 0 && sameMem(p, pix) != (c >= n) {
					t.Errorf("%s: Pix reused %v with capacity %d for %d bytes", name, sameMem(p, pix), c, n)
				}
				if c >= n && cap(p) != c {
					t.Errorf("%s: Pix capacity %d, dst's was %d", name, cap(p), c)
				}
				if c > n {
					// The bytes past the image are not cleared.
					tail := p[n:c]
					want := make([]byte, c)
					fill(want, 0x5a)
					if !bytes.Equal(tail, want[n:c]) {
						t.Errorf("%s: the bytes past the image were written", name)
					}
				}
			}
		}
		for _, dst := range []image.Image{nil, (*image.NRGBA)(nil), (*image.RGBA)(nil), &image.NRGBA{}, &image.RGBA{}} {
			var got result
			_, rgba := dst.(*image.RGBA)
			if rgba {
				got = call(func() (*image.RGBA, error) { return d.DecodeIntoRGBA(dst.(*image.RGBA)) })
			} else {
				m, _ := dst.(*image.NRGBA)
				got = call(func() (*image.NRGBA, error) { return d.DecodeInto(m) })
			}
			if msg := diffPacked(got, want, rgba); msg != "" {
				t.Errorf("%s: %s: %s", in.name, header(dst), msg)
			}
		}
	}
}

// TestOverlap checks go-webp's rule for the input of NewDecoderBytes and
// ResetBytes: a destination's memory is used only up to where the input
// begins; the planes of one dst that share memory are not written over
// each other; the input is never written.
func TestOverlap(t *testing.T) {
	for _, f := range []string{
		"../testdata/video-001.q50.420.progressive.jpeg",
		"../testdata/video-005.gray.q50.jpeg",
		"../testdata/corpus/photo17x15_rgb.jpeg",
		"../testdata/video-001.cmyk.jpeg",
	} {
		data := readFile(t, f)
		name := filepath.Base(f)
		want := oracle(data)
		if want.err != nil {
			t.Fatal(want.err)
		}
		_, ps, _ := planes(want.img)
		need := 0
		for _, p := range ps {
			need = max(need, len(p))
		}
		n4 := 4 * want.img.Bounds().Dx() * want.img.Bounds().Dy()
		for _, off := range []int{0, 1, need - 1, need, n4 - 1, n4, n4 + 7} {
			buf := make([]byte, off+len(data)+need+n4+4096)
			fill(buf, 0xa5)
			in := buf[off : off+len(data) : off+len(data)]
			copy(in, data)
			d, err := jpegdec.NewDecoderBytes(in, &jpegdec.Options{UseThreads: off%2 == 0})
			if err != nil {
				t.Fatal(err)
			}
			for _, pix := range [][]byte{buf[:0], buf[off+len(data):][:0], buf[off+len(data)/2:][:0]} {
				at := cap(buf) - cap(pix)
				for _, rgba := range []bool{false, true} {
					var got result
					if rgba {
						got = call(func() (*image.RGBA, error) { return d.DecodeIntoRGBA(&image.RGBA{Pix: pix}) })
					} else {
						got = call(func() (*image.NRGBA, error) { return d.DecodeInto(&image.NRGBA{Pix: pix}) })
					}
					if msg := diffPacked(got, want, rgba); msg != "" {
						t.Errorf("%s: input at %d, Pix at %d, rgba %v: %s", name, off, at, rgba, msg)
						continue
					}
					_, bufs, _ := planes(got.img)
					if reused, fits := sameMem(bufs[0], pix), spare(pix, in) >= n4; reused != fits {
						t.Errorf("%s: input at %d, Pix at %d: reused %v, room %d for %d", name, off, at, reused, spare(pix, in), n4)
					}
				}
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
				got := call(func() (image.Image, error) { return d.DecodeIntoNative(dst) })
				if msg := diff(got, want); msg != "" {
					t.Errorf("%s: input at %d, planes at %d: DecodeIntoNative: %s", name, off, at, msg)
					continue
				}
				_, gp, _ := planes(got.img)
				for i, p := range gp {
					if overlap(p, in) {
						t.Errorf("%s: input at %d, planes at %d: plane %d overlaps the input", name, off, at, i)
					}
					for _, q := range gp[:i] {
						if overlap(p, q) {
							t.Errorf("%s: input at %d, planes at %d: plane %d overlaps another", name, off, at, i)
						}
					}
				}
				if p := gp[0]; sameMem(p, pix) != (spare(pix, in) >= len(p)) {
					t.Errorf("%s: input at %d, planes at %d: first plane reused %v, room %d for %d", name, off, at, sameMem(p, pix), spare(pix, in), len(p))
				}
			}
			if !bytes.Equal(in, data) {
				t.Fatalf("%s: input at %d written", name, off)
			}
		}
	}
}

// TestShuffle decodes inputs of every kind in turn, each into the images
// of the ones before it, with one Decoder, whose memory every decode
// leaves dirty for the next: the results must be jpeg.Decode's and
// draw.Draw's.
func TestShuffle(t *testing.T) {
	ins := nativeInputs(t)
	wants := make([]result, len(ins))
	for i, in := range ins {
		wants[i] = oracle(in.data)
	}
	d := new(jpegdec.Decoder)
	var native image.Image
	var nrgba *image.NRGBA
	var rgba *image.RGBA
	rounds := 3
	if short() {
		rounds = 1
	}
	for r := range rounds {
		for k := range ins {
			// A fixed walk through the inputs that differs per round.
			i := (k*(2*r+5) + r) % len(ins)
			in, want := ins[i], wants[i]
			if err := d.Reset(bytes.NewReader(in.data)); err != nil {
				t.Fatal(err)
			}
			got := call(func() (image.Image, error) { return d.DecodeIntoNative(native) })
			if msg := diff(got, want); msg != "" {
				t.Errorf("round %d: %s: DecodeIntoNative: %s", r, in.name, msg)
			} else if got.err == nil {
				native = got.img
			}
			got = call(func() (*image.NRGBA, error) { return d.DecodeInto(nrgba) })
			if msg := diffPacked(got, want, false); msg != "" {
				t.Errorf("round %d: %s: DecodeInto: %s", r, in.name, msg)
			} else if got.err == nil {
				nrgba = got.img.(*image.NRGBA)
			}
			got = call(func() (*image.RGBA, error) { return d.DecodeIntoRGBA(rgba) })
			if msg := diffPacked(got, want, true); msg != "" {
				t.Errorf("round %d: %s: DecodeIntoRGBA: %s", r, in.name, msg)
			} else if got.err == nil {
				rgba = got.img.(*image.RGBA)
			}
		}
	}
}
