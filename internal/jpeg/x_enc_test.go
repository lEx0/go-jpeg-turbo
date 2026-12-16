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

// Tests of the extended encoder (x_enc*.go): the layouts of jpeg.Encode
// give its bytes, errors and panics, through jpeg.Encode and through the
// generated strip pipeline; the other layouts give the bytes of the
// reference encoder (package encref, C-E0); the header helpers, the
// routing, the context, Append and allocations.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	std "image/jpeg"
	"io"
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
)

// xPollCtx is a context that is never done but has a Done channel, so
// that the encoder polls it: with it, the layouts of jpeg.Encode run the
// generated strip pipeline (x_enc_strip_gen.go) instead of jpeg.Encode.
type xPollCtx struct{ context.Context }

func (xPollCtx) Done() <-chan struct{} { return xNever }

var xNever = make(chan struct{})

var xPoll = xPollCtx{context.Background()}

// xEnc encodes m with XEncode to a bytes.Buffer, recovering a panic.
func xEnc(ctx context.Context, m image.Image, o *XEncOptions) (res encodeResult) {
	defer func() {
		if p := recover(); p != nil {
			res.panic = p
		}
	}()
	var buf bytes.Buffer
	res.err = XEncode(ctx, &buf, m, o)
	res.out = buf.Bytes()
	return res
}

// xDiff describes how got differs from want: panicking or not, the error
// text, the bytes. Panic values are not compared, nor the bytes written
// before a panic.
func xDiff(got, want encodeResult) string {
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

var xSubsamplings = []XSubsampling{
	XSubsamplingAuto, XSubsampling444, XSubsampling422, XSubsampling420,
	XSubsampling440, XSubsamplingGray, XSubsamplingSource,
}

func (s XSubsampling) String() string {
	return [...]string{"Auto", "444", "422", "420", "440", "Gray", "Source"}[s]
}

var xQualities = []int{1, 10, 50, 75, 90, 100}

// xMakers are the images of the matrices: every maker of the drop-in
// encoder's tests, and sub-images whose rows do not start at Pix[0] and
// whose origin is odd.
var xMakers = func() []imageMaker {
	ms := append(imageMakers[:len(imageMakers):len(imageMakers)], encExtraMakers...)
	sub := func(name string, i int) imageMaker {
		mk := ms[i]
		return imageMaker{name, func(r image.Rectangle, f func(x, y int) color.NRGBA64) image.Image {
			big := mk.make(image.Rect(r.Min.X-3, r.Min.Y-5, r.Max.X+4, r.Max.Y+2), f)
			return big.(interface {
				SubImage(image.Rectangle) image.Image
			}).SubImage(r)
		}}
	}
	return append(ms, sub("RGBASub", 0), sub("GraySub", 5), sub("YCbCr422Sub", 11), sub("YCbCr420Sub", 12), sub("YCbCr440Sub", 13))
}()

// xSizePairs are the sizes of the matrices: every width from 1 to 70 with
// two heights (the same, and a random one), and the cross product of the
// sizes around the MCU edges (with -short, a sample of both).
func xSizePairs(short bool) []image.Point {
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

// xOrigins are the origins of the rectangles, used in turn.
var xOrigins = []image.Point{{0, 0}, {1, 3}, {0, 0}, {-3, -5}, {2, 2}, {7, -1}, {0, 0}, {-8, 6}}

// TestXEncRefIsStd checks the reference encoder on the layouts of
// image/jpeg: it must give image/jpeg's bytes (or panic where image/jpeg
// does), so that its generalisation to the other layouts is image/jpeg's
// writer and not a copy of the code under test.
//
// It also checks C-E0's first half directly: XEncode with zero options
// (nil, or the zero XEncOptions) gives the bytes of jpeg.Encode(nil),
// through jpeg.Encode and through the generated pipeline.
func TestXEncRefIsStd(t *testing.T) {
	pairs := xSizePairs(testing.Short())
	for mi, mk := range xMakers {
		t.Run(mk.name, func(t *testing.T) {
			t.Parallel()
			for i, sz := range pairs {
				o := xOrigins[(i+mi)%len(xOrigins)]
				q := xQualities[(i+mi)%len(xQualities)]
				m := mk.make(image.Rectangle{o, o.Add(sz)}, encNoise(int64(i), i%3 == 0))
				want := encStd(m, encQ(q))
				got := xRefRun(m, q, xRefLayoutOf(m, XSubsamplingAuto))
				if d := xDiff(got, want); d != "" {
					t.Fatalf("%v q%d: %s", m.Bounds(), q, d)
				}
				want = encStd(m, nil)
				for k, ctx := range []context.Context{context.Background(), xPoll} {
					for _, o := range []*XEncOptions{nil, {}} {
						if d := xDiff(xEnc(ctx, m, o), want); d != "" {
							t.Fatalf("%v zero options %v poll=%v: %s", m.Bounds(), o, k == 1, d)
						}
					}
				}
			}
		})
	}
}

// TestXEncRef is C-E0: every subsampling of XEncode against the reference
// encoder, on every kind of image, sizes 1 to 70, odd and negative
// origins, and qualities from 1 to 100. The layouts of jpeg.Encode are
// in the matrix too (through jpeg.Encode, and through the generated
// pipeline with a context to poll).
func TestXEncRef(t *testing.T) {
	short := testing.Short()
	pairs := xSizePairs(short)
	nq := 2
	if short {
		nq = 1
	}
	for mi, mk := range xMakers {
		t.Run(mk.name, func(t *testing.T) {
			t.Parallel()
			cases, panics := 0, 0
			for i, sz := range pairs {
				o := xOrigins[(i+mi)%len(xOrigins)]
				m := mk.make(image.Rectangle{o, o.Add(sz)}, encNoise(int64(i*7+mi), i%3 == 0))
				for si, sub := range xSubsamplings {
					for k := 0; k < nq; k++ {
						q := xQualities[(i+si+k*3+mi)%len(xQualities)]
						var ctx context.Context = context.Background()
						if (i+si+k)%2 == 1 {
							ctx = xPoll
						}
						l := xRefLayoutOf(m, sub)
						want := xRefRun(m, q, l)
						got := xEnc(ctx, m, &XEncOptions{Quality: q, Subsampling: sub})
						if d := xDiff(got, want); d != "" {
							t.Fatalf("%v %v (%v) q%d poll=%v: %s", m.Bounds(), sub, l, q, ctx == xPoll, d)
						}
						cases++
						if want.panic != nil {
							panics++
						}
					}
				}
			}
			if panics == cases && mk.name != "PalettedShort" {
				t.Errorf("all %d cases panic", cases)
			}
			t.Logf("%d cases, %d panic", cases, panics)
		})
	}
}

// TestXEncAuto checks that the layouts of jpeg.Encode give its bytes,
// errors and panics at every quality option, through jpeg.Encode and
// through the generated pipeline, with every subsampling that resolves to
// them.
func TestXEncAuto(t *testing.T) {
	sizes := encodeSizes
	if testing.Short() {
		sizes = sizes[:8]
	}
	for _, mk := range xMakers {
		t.Run(mk.name, func(t *testing.T) {
			t.Parallel()
			for i, sz := range sizes {
				m := mk.make(image.Rectangle{Max: sz}, fills(int64(i))[i%4].f)
				_, gray := m.(*image.Gray)
				for _, opt := range encodeOptions {
					want := encStd(m, opt)
					var xo XEncOptions
					if opt != nil {
						xo.Quality = opt.Quality
						if xo.Quality == 0 {
							// 0 is DefaultQuality in XEncOptions, 1 in Options.
							xo.Quality = -1
						}
					}
					for _, sub := range xSubsamplings {
						if _, core, _ := xEncRoute(m, sub); !core {
							continue
						}
						if sub == XSubsamplingGray && !gray || sub == XSubsampling420 && gray {
							t.Fatalf("%v resolves to jpeg.Encode's layout for %T", sub, m)
						}
						xo.Subsampling = sub
						for _, ctx := range []context.Context{context.Background(), xPoll} {
							got := xEnc(ctx, m, &xo)
							if d := xDiff(got, want); d != "" {
								t.Fatalf("%v q=%s %v poll=%v: %s", sz, encName(opt), sub, ctx == xPoll, d)
							}
						}
					}
				}
			}
		})
	}
}

// TestXEncGenStrict runs the generated pipeline on malformed and
// panicking images, and on rectangles near the int limits (where it runs
// the generated copy of encScanStd), against jpeg.Encode: the panic
// values, the errors and the bytes written must all be the same.
func TestXEncGenStrict(t *testing.T) {
	n := 3000
	if testing.Short() {
		n = 600
	}
	rng := rand.New(rand.NewSource(12))
	for i := 0; i < n; i++ {
		name, mk := encMalformed(rng)
		q := 1 + rng.Intn(100)
		xEncStrictCompare(t, fmt.Sprintf("%d/%s", i, name), mk, q)
	}
	for name, mk := range encOverflowCases() {
		xEncStrictCompare(t, name, mk, DefaultQuality)
	}
}

func xEncStrictCompare(t *testing.T, name string, mk func() image.Image, q int) {
	t.Helper()
	got := encStrictRun(func(w io.Writer) error { return XEncode(xPoll, w, mk(), &XEncOptions{Quality: q}) })
	want := encStrictRun(func(w io.Writer) error { return Encode(w, mk(), encQ(q)) })
	if got.panic != want.panic || got.err != want.err || !bytes.Equal(got.out, want.out) {
		t.Errorf("%s: got %v, want %v", name, got, want)
	}
}

// TestXEncMalformed encodes malformed and panicking images (and images
// near the int limits) in every layout: XEncode must panic where the
// reference encoder panics, and give its bytes otherwise. The pixels are
// read in another order than the reference's, so the panic values are not
// compared.
func TestXEncMalformed(t *testing.T) {
	n := 3000
	if testing.Short() {
		n = 500
	}
	rng := rand.New(rand.NewSource(13))
	panics := 0
	for i := 0; i < n; i++ {
		name, mk := encMalformed(rng)
		q := 1 + rng.Intn(100)
		sub := xSubsamplings[i%len(xSubsamplings)]
		m := mk()
		want := xRefRun(m, q, xRefLayoutOf(m, sub))
		got := xEnc(context.Background(), mk(), &XEncOptions{Quality: q, Subsampling: sub})
		if d := xDiff(got, want); d != "" {
			t.Fatalf("%d/%s/%v q%d: %s", i, name, sub, q, d)
		}
		if want.panic != nil {
			panics++
		}
	}
	if panics < n/4 {
		t.Errorf("only %d of %d images panic", panics, n)
	}
	t.Logf("%d of %d images panic", panics, n)
}

// TestXEncGenWriters checks that the generated pipeline makes the very
// calls of jpeg.Encode on every kind of writer, failing or not.
func TestXEncGenWriters(t *testing.T) {
	ims := map[string]image.Image{
		"rgba100x75":  imageMakers[0].make(image.Rect(0, 0, 100, 75), fills(3)[0].f),
		"gray300x200": imageMakers[5].make(image.Rect(0, 0, 300, 200), fills(4)[0].f),
		"ycc1x1":      imageMakers[12].make(image.Rect(0, 0, 1, 1), fills(4)[0].f),
		"empty":       image.NewRGBA(image.Rect(0, 0, 0, 0)),
		// Read on after a write error: with At, and from a Pix that is
		// too short (a panic at the last row).
		"nrgba-at": wrapped{imageMakers[2].make(image.Rect(0, 0, 90, 40), fills(4)[0].f)},
		"gray-short": func() image.Image {
			g := imageMakers[5].make(image.Rect(0, 0, 64, 100), fills(4)[0].f).(*image.Gray)
			g.Pix = g.Pix[:len(g.Pix)-1]
			return g
		}(),
		// encScanStd's loops (x+16 overflows), through yCbCrToYCbCr.
		"xmax-ycc": func() image.Image {
			// image.NewYCbCr rejects the rectangle.
			m := &image.YCbCr{Y: make([]byte, 800), Cb: make([]byte, 800), Cr: make([]byte, 800), YStride: 40, CStride: 40,
				SubsampleRatio: image.YCbCrSubsampleRatio444, Rect: image.Rect(math.MaxInt-40, 0, math.MaxInt, 20)}
			for i := range m.Y {
				m.Y[i], m.Cb[i], m.Cr[i] = uint8(i*7), uint8(i*13), uint8(i>>2)
			}
			return m
		}(),
	}
	for name, m := range ims {
		full := encStd(m, encQ(100)).out
		step := 97
		if testing.Short() {
			step = 499
		}
		for _, kind := range append(encWriterKinds[:len(encWriterKinds):len(encWriterKinds)], encMoreWriterKinds...) {
			run := encRunWriter
			if !bytesContain(encWriterKinds, kind) {
				run = encRunMoreWriter
			}
			for fail := -1; fail <= len(full)+1; fail += step {
				for _, short := range []bool{false, true} {
					if short && kind != "raw" && kind != "bufio4096" {
						continue // as in TestEncWriterErrors
					}
					got := run(func(w io.Writer) error { return XEncode(xPoll, w, m, &XEncOptions{Quality: 100}) }, kind, fail, short)
					want := run(func(w io.Writer) error { return Encode(w, m, encQ(100)) }, kind, fail, short)
					if !encSameRun(got, want, true) {
						t.Fatalf("%s/%s/fail=%d/short=%v: got %v, want %v", name, kind, fail, short, got, want)
					}
				}
			}
		}
	}
}

func bytesContain(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// TestXEncWriters encodes the other layouts to every kind of writer: the
// writer must receive the bytes of a bytes.Buffer, flushed, or a prefix of
// them and the error of a failing writer.
func TestXEncWriters(t *testing.T) {
	pure := imageMakers[2].make(image.Rect(0, 0, 150, 97), fills(5)[0].f)
	for i, sub := range []XSubsampling{XSubsampling444, XSubsampling422, XSubsampling440, XSubsamplingGray, XSubsampling420} {
		m := pure
		if i%2 == 1 {
			// Read with At, which goes on after a write error.
			m = wrapped{pure}
		}
		o := &XEncOptions{Quality: 95, Subsampling: sub}
		full := xEnc(context.Background(), m, o)
		if full.err != nil || full.panic != nil {
			t.Fatalf("%v: %v %v", sub, full.err, full.panic)
		}
		for _, kind := range encWriterKinds {
			var prefix []byte
			var size, pre int
			if _, err := fmt.Sscanf(kind, "bufio%dp%d", &size, &pre); err == nil {
				prefix = bytes.Repeat([]byte{0xab}, pre)
			}
			want := append(prefix, full.out...)
			for _, fail := range []int{-1, 0, 1, 100, 4095, 4096, 4097, len(want) / 2, len(want) - 1, len(want)} {
				for _, ctx := range []context.Context{context.Background(), xPoll} {
					r := encRunWriter(func(w io.Writer) error { return XEncode(ctx, w, m, o) }, kind, fail, false)
					if r.panic != nil {
						t.Fatalf("%v/%s/fail=%d: panic %v", sub, kind, fail, r.panic)
					}
					if fail < 0 || fail >= len(want) {
						if r.err != nil || !bytes.Equal(r.out, want) || r.buffed != 0 {
							t.Errorf("%v/%s/fail=%d: %v, want %d bytes", sub, kind, fail, r, len(want))
						}
						continue
					}
					if !errors.Is(r.err, errTestReader) || !bytes.HasPrefix(want, r.out) {
						t.Errorf("%v/%s/fail=%d: %v, want the writer's error and a prefix", sub, kind, fail, r)
					}
				}
			}
		}
	}
}

// TestXEncRoute checks the layouts that the subsamplings resolve to.
func TestXEncRoute(t *testing.T) {
	r := image.Rect(0, 0, 4, 4)
	ims := map[string]image.Image{
		"RGBA":       image.NewRGBA(r),
		"Gray":       image.NewGray(r),
		"Gray16":     image.NewGray16(r),
		"YCbCr444":   image.NewYCbCr(r, image.YCbCrSubsampleRatio444),
		"YCbCr422":   image.NewYCbCr(r, image.YCbCrSubsampleRatio422),
		"YCbCr420":   image.NewYCbCr(r, image.YCbCrSubsampleRatio420),
		"YCbCr440":   image.NewYCbCr(r, image.YCbCrSubsampleRatio440),
		"YCbCr411":   image.NewYCbCr(r, image.YCbCrSubsampleRatio411),
		"NYCbCrA444": image.NewNYCbCrA(r, image.YCbCrSubsampleRatio444),
	}
	for name, m := range ims {
		for _, sub := range xSubsamplings {
			l, core, ok := xEncRoute(m, sub)
			want := xRefLayoutOf(m, sub)
			auto := xRefLayoutOf(m, XSubsamplingAuto)
			if !ok || (xRefLayout{N: int(l.nComp), H: int(l.h), V: int(l.v)}) != want || core != (want == auto) {
				t.Errorf("%s/%v: %v core=%v ok=%v, want %v core=%v", name, sub, l, core, ok, want, want == auto)
			}
		}
		if _, _, ok := xEncRoute(m, XSubsamplingSource+1); ok {
			t.Errorf("%s: subsampling %d accepted", name, XSubsamplingSource+1)
		}
	}
}

// xRecEncoder is an encoder writing to an encFlushWriter, which records
// the calls.
func xRecEncoder() (*encoder, *encFlushWriter) {
	w := &encFlushWriter{encRecWriter: encRecWriter{fail: -1}}
	e := new(encoder)
	e.encStart(w)
	return e, w
}

// TestXWriteHeaders checks the header helpers: xWriteSOF and xWriteSOS
// against writeSOF0 and the SOS headers of jpeg.Encode (bytes and Write
// calls), against the progressive SOF and SOS segments of libjpeg-turbo
// 3.2.0 (cjpeg -progressive, jpeg_simple_progression), and xWriteDHT
// against writeDHT.
func TestXWriteHeaders(t *testing.T) {
	for _, n := range []int{1, 3} {
		for _, size := range []image.Point{{1, 1}, {33, 17}, {65535, 258}, {-2, -2}} {
			e1, w1 := xRecEncoder()
			e1.writeSOF0(size, n)
			e2, w2 := xRecEncoder()
			f := [3]uint8{0x22, 0x11, 0x11}
			if n == 1 {
				f[0] = 0x11
			}
			xWriteSOF(e2, sof0Marker, size, f[:n])
			if !bytes.Equal(w1.buf.Bytes(), w2.buf.Bytes()) || fmt.Sprint(w1.calls) != fmt.Sprint(w2.calls) {
				t.Errorf("SOF n=%d %v: % x %v, want % x %v", n, size, w2.buf.Bytes(), w2.calls, w1.buf.Bytes(), w1.calls)
			}
		}
		e, w := xRecEncoder()
		xWriteSOS(e, &xEncSOS{comps: xSOSComps[:n], se: 63})
		want := sosHeaderYCbCr
		if n == 1 {
			want = sosHeaderY
		}
		if !bytes.Equal(w.buf.Bytes(), want) || len(w.calls) != 1 {
			t.Errorf("SOS n=%d: % x in %d writes, want % x in 1", n, w.buf.Bytes(), len(w.calls), want)
		}
	}

	// cjpeg -sample HxV -progressive (and -grayscale) of a 33x17 image.
	hexb := func(s string) []byte {
		var b []byte
		fmt.Sscanf(s, "%x", &b)
		return b
	}
	for _, c := range []struct {
		factors []uint8
		sof     string
	}{
		{[]uint8{0x11}, "ffc2000b080011002101011100"},
		{[]uint8{0x11, 0x11, 0x11}, "ffc20011080011002103011100021101031101"},
		{[]uint8{0x12, 0x11, 0x11}, "ffc20011080011002103011200021101031101"},
		{[]uint8{0x21, 0x11, 0x11}, "ffc20011080011002103012100021101031101"},
		{[]uint8{0x22, 0x11, 0x11}, "ffc20011080011002103012200021101031101"},
	} {
		e, w := xRecEncoder()
		xWriteSOF(e, sof2Marker, image.Pt(33, 17), c.factors)
		if want := hexb(c.sof); !bytes.Equal(w.buf.Bytes(), want) {
			t.Errorf("SOF2 %x: % x, want % x", c.factors, w.buf.Bytes(), want)
		}
	}
	scripts := []struct {
		scans []xEncSOS
		sos   []string
	}{
		{[]xEncSOS{
			{[]uint8{0}, 0, 0, 0, 1}, {[]uint8{0}, 1, 5, 0, 2}, {[]uint8{0}, 6, 63, 0, 2},
			{[]uint8{0}, 1, 63, 2, 1}, {[]uint8{0}, 0, 0, 1, 0}, {[]uint8{0}, 1, 63, 1, 0},
		}, []string{
			"ffda0008010100000001", "ffda0008010100010502", "ffda0008010100063f02",
			"ffda0008010100013f21", "ffda0008010100000010", "ffda0008010100013f10",
		}},
		{[]xEncSOS{
			{[]uint8{0, 1, 2}, 0, 0, 0, 1}, {[]uint8{0}, 1, 5, 0, 2}, {[]uint8{2}, 1, 63, 0, 1},
			{[]uint8{1}, 1, 63, 0, 1}, {[]uint8{0}, 6, 63, 0, 2}, {[]uint8{0}, 1, 63, 2, 1},
			{[]uint8{0, 1, 2}, 0, 0, 1, 0}, {[]uint8{2}, 1, 63, 1, 0}, {[]uint8{1}, 1, 63, 1, 0},
			{[]uint8{0}, 1, 63, 1, 0},
		}, []string{
			"ffda000c03010002100310000001", "ffda0008010100010502", "ffda0008010301013f01",
			"ffda0008010201013f01", "ffda0008010100063f02", "ffda0008010100013f21",
			"ffda000c03010002000300000010", "ffda0008010301013f10", "ffda0008010201013f10",
			"ffda0008010100013f10",
		}},
	}
	for _, s := range scripts {
		for i, sc := range s.scans {
			e, w := xRecEncoder()
			xWriteSOS(e, &sc)
			if want := hexb(s.sos[i]); !bytes.Equal(w.buf.Bytes(), want) {
				t.Errorf("SOS %+v: % x, want % x", sc, w.buf.Bytes(), want)
			}
		}
	}

	// xWriteDHT of each table: the segments of writeDHT, one table each.
	e1, w1 := xRecEncoder()
	e1.writeDHT(3)
	var tables []byte
	for i := range theHuffmanSpec {
		e2, w2 := xRecEncoder()
		xWriteDHT(e2, uint8(i&1), uint8(i>>1), &theHuffmanSpec[i])
		seg := w2.buf.Bytes()
		if n := int(seg[2])<<8 | int(seg[3]); seg[0] != 0xff || seg[1] != dhtMarker || n != len(seg)-2 {
			t.Errorf("DHT %d: bad segment % x", i, seg[:4])
		}
		tables = append(tables, seg[4:]...)
	}
	if !bytes.Equal(tables, w1.buf.Bytes()[4:]) {
		t.Errorf("xWriteDHT tables differ from writeDHT's")
	}
}

// TestXEncContext cancels encodes at each of their context checks in
// turn: an encode returns ctx.Err() and has written a prefix of the file
// (nothing when cancelled at the first check), or the whole file once it
// has passed all the checks.
func TestXEncContext(t *testing.T) {
	ims := map[string]image.Image{
		"rgba":     imageMakers[0].make(image.Rect(0, 0, 100, 75), fills(3)[0].f),
		"gray":     imageMakers[5].make(image.Rect(0, 0, 61, 50), fills(4)[0].f),
		"nrgba-at": wrapped{imageMakers[2].make(image.Rect(0, 0, 40, 33), fills(4)[0].f)},
		"ycc422":   imageMakers[11].make(image.Rect(0, 0, 70, 40), fills(4)[0].f),
		"empty":    image.NewRGBA(image.Rect(0, 0, 0, 0)),
		// Near the int limits: encScanStd's loops, generated, which poll
		// per row of MCUs and per MCU.
		"std-rgba": imageMakers[0].make(image.Rect(math.MaxInt-50, 0, math.MaxInt-10, 40), fills(4)[0].f),
		"std-gray": imageMakers[5].make(image.Rect(math.MaxInt-50, 0, math.MaxInt-10, 20), fills(4)[0].f),
	}
	for name, m := range ims {
		std := strings.HasPrefix(name, "std-")
		for _, sub := range xSubsamplings {
			if std && sub != XSubsamplingAuto {
				continue
			}
			o := &XEncOptions{Quality: 80, Subsampling: sub}
			full := xEnc(context.Background(), m, o)
			all := ctxiotest.NewCountdown(math.MaxInt64)
			if got := xEnc(all, m, o); xDiff(got, full) != "" {
				t.Fatalf("%s/%v: with a context: %s", name, sub, xDiff(got, full))
			}
			checks := all.Checks()
			l, _, _ := xEncRoute(m, sub)
			if b := m.Bounds(); !b.Empty() {
				mh, mw := 8*int(l.v), 8*int(l.h)
				if _, core, _ := xEncRoute(m, sub); core && l.nComp == 3 {
					mh, mw = 16, 16
				}
				rows, cols := (b.Dy()+mh-1)/mh, (b.Dx()+mw-1)/mw
				want := int64(1 + rows)
				if std {
					want += int64(rows * cols)
				}
				if checks != want {
					t.Errorf("%s/%v: %d checks, want %d (one before the scan, one per strip and, near the int limits, one per MCU)", name, sub, checks, want)
				}
			}
			for k := int64(0); k <= checks; k++ {
				c := ctxiotest.NewCountdown(k)
				got := xEnc(c, m, o)
				if k == checks {
					if d := xDiff(got, full); d != "" {
						t.Errorf("%s/%v: cancelled after the last check: %s", name, sub, d)
					}
					continue
				}
				if got.panic != nil || got.err != context.Canceled || !bytes.HasPrefix(full.out, got.out) || k == 0 && len(got.out) > 0 {
					t.Fatalf("%s/%v: cancelled at check %d of %d: err %v, panic %v, %d bytes (of %d)", name, sub, k, checks, got.err, got.panic, len(got.out), len(full.out))
				}
				dst := []byte("prefix")
				out, err := XAppend(ctxiotest.NewCountdown(k), dst, m, o)
				if err != context.Canceled || string(out) != "prefix" {
					t.Fatalf("%s/%v: XAppend cancelled at check %d: %q, %v", name, sub, k, out, err)
				}
			}
		}
	}
	// A done context is reported before any write.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var buf bytes.Buffer
	if err := XEncode(ctx, &buf, ims["rgba"], nil); err != context.Canceled || buf.Len() != 0 {
		t.Errorf("done context: %v, %d bytes", err, buf.Len())
	}
}

// TestXAppend checks that XAppend appends XEncode's bytes, in place when
// dst has room, and returns dst on error.
func TestXAppend(t *testing.T) {
	m := imageMakers[0].make(image.Rect(0, 0, 50, 37), fills(6)[0].f)
	for _, sub := range xSubsamplings {
		for _, ctx := range []context.Context{context.Background(), xPoll} {
			o := &XEncOptions{Quality: 60, Subsampling: sub}
			full := xEnc(ctx, m, o).out
			out, err := XAppend(ctx, nil, m, o)
			if err != nil || !bytes.Equal(out, full) {
				t.Fatalf("%v: XAppend(nil): %v, %d bytes, want %d", sub, err, len(out), len(full))
			}
			dst := make([]byte, 5, 5+len(full))
			copy(dst, "head:")
			out, err = XAppend(ctx, dst, m, o)
			if err != nil || string(out[:5]) != "head:" || !bytes.Equal(out[5:], full) || &out[0] != &dst[0] {
				t.Fatalf("%v: XAppend(dst): %v, %d bytes, in place %v", sub, err, len(out), &out[0] == &dst[0])
			}
		}
	}
	big := image.NewRGBA(image.Rect(0, 0, 1<<16, 1))
	dst := []byte("x")
	if out, err := XAppend(context.Background(), dst, big, nil); err == nil || len(out) != 1 {
		t.Errorf("too large: %q, %v", out, err)
	}
	if out, err := XAppend(context.Background(), dst, m, &XEncOptions{Subsampling: 99}); err == nil || len(out) != 1 {
		t.Errorf("bad subsampling: %q, %v", out, err)
	}
}

// TestXEncErrors checks the errors of XEncode: those of jpeg.Encode, an
// invalid subsampling, and rectangles whose Dx or Dy overflows in the
// other layouts.
func TestXEncErrors(t *testing.T) {
	big := image.NewGray(image.Rect(0, 0, 1, 1<<16))
	want := Encode(io.Discard, big, nil)
	for _, sub := range xSubsamplings {
		for _, ctx := range []context.Context{context.Background(), xPoll} {
			if err := XEncode(ctx, io.Discard, big, &XEncOptions{Subsampling: sub}); !sameError(err, want) {
				t.Errorf("%v: %v, want %v", sub, err, want)
			}
		}
	}
	if err := XEncode(context.Background(), io.Discard, big, &XEncOptions{Subsampling: XSubsamplingSource + 1}); err == nil {
		t.Errorf("invalid subsampling accepted")
	}
	neg := &image.Gray{Pix: make([]byte, 8), Stride: 8, Rect: image.Rectangle{image.Pt(math.MinInt, 0), image.Pt(math.MaxInt, 1)}}
	for _, sub := range []XSubsampling{XSubsampling444, XSubsampling420} {
		if err := XEncode(context.Background(), io.Discard, neg, &XEncOptions{Subsampling: sub}); err == nil || err.Error() != "jpeg: image is too large to encode" {
			t.Errorf("%v: Dx overflows: %v", sub, err)
		}
	}
	// Empty rectangles: the header with the size jpeg.Encode writes.
	for _, r := range []image.Rectangle{image.Rect(0, 0, 0, 0), image.Rect(5, 5, 3, 3), image.Rect(0, 0, 9, 0)} {
		m := image.NewRGBA(r)
		for _, sub := range xSubsamplings {
			got := xEnc(context.Background(), m, &XEncOptions{Quality: 75, Subsampling: sub})
			if d := xDiff(got, xRefRun(m, 75, xRefLayoutOf(m, sub))); d != "" {
				t.Errorf("%v %v: %s", r, sub, d)
			}
		}
	}
}

// TestXEncDecode decodes the other layouts with image/jpeg and with
// jpeg.Decode: the images must decode to the size encoded, and a flat
// color to nearly that color.
func TestXEncDecode(t *testing.T) {
	flat := func(x, y int) color.NRGBA64 { return color.NRGBA64{0x4000, 0x8000, 0xc000, 0xffff} }
	for _, mk := range []imageMaker{imageMakers[0], imageMakers[5], imageMakers[12], imageMakers[11]} {
		for _, sz := range []image.Point{{1, 1}, {17, 9}, {64, 48}, {70, 33}} {
			m := mk.make(image.Rectangle{Max: sz}, flat)
			r0, g0, b0, _ := m.At(0, 0).RGBA()
			for _, sub := range xSubsamplings {
				res := xEnc(context.Background(), m, &XEncOptions{Quality: 90, Subsampling: sub})
				if res.err != nil {
					t.Fatal(res.err)
				}
				for name, dec := range map[string]func(io.Reader) (image.Image, error){"std": std.Decode, "ours": Decode} {
					d, err := dec(bytes.NewReader(res.out))
					if err != nil || d.Bounds() != m.Bounds() {
						t.Fatalf("%s %v %v: %s decode: %v", mk.name, sz, sub, name, err)
					}
					r, g, b, _ := d.At(sz.X-1, sz.Y-1).RGBA()
					if sub == XSubsamplingGray {
						continue
					}
					if xAbsDiff(r, r0) > 0x900 || xAbsDiff(g, g0) > 0x900 || xAbsDiff(b, b0) > 0x900 {
						t.Errorf("%s %v %v: %s decodes to %x %x %x, want about %x %x %x", mk.name, sz, sub, name, r, g, b, r0, g0, b0)
					}
				}
			}
		}
	}
}

func xAbsDiff(a, b uint32) uint32 {
	if a > b {
		return a - b
	}
	return b - a
}

// TestXEncAllocs checks that warm encodes allocate nothing: through
// jpeg.Encode, through the generated pipeline, in every other layout, and
// XAppend into a buffer with room.
func TestXEncAllocs(t *testing.T) {
	if encRaceEnabled {
		t.Skip("sync.Pool drops items under the race detector")
	}
	ims := []image.Image{
		imageMakers[0].make(image.Rect(0, 0, 200, 100), fills(1)[0].f),
		imageMakers[5].make(image.Rect(0, 0, 200, 100), fills(1)[0].f),
		imageMakers[11].make(image.Rect(0, 0, 200, 100), fills(1)[0].f),
		imageMakers[8].make(image.Rect(0, 0, 200, 100), fills(1)[0].f),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dst := make([]byte, 0, 1<<20)
	for i, m := range ims {
		for _, sub := range xSubsamplings {
			o := &XEncOptions{Subsampling: sub}
			for _, c := range []context.Context{context.Background(), ctx} {
				for _, w := range []io.Writer{io.Discard, bufio.NewWriter(io.Discard)} {
					if n := testing.AllocsPerRun(10, func() {
						if err := XEncode(c, w, m, o); err != nil {
							t.Fatal(err)
						}
					}); n > 0 {
						t.Errorf("%d/%v/%T: %v allocations per XEncode", i, sub, w, n)
					}
				}
				if n := testing.AllocsPerRun(10, func() {
					if _, err := XAppend(c, dst, m, o); err != nil {
						t.Fatal(err)
					}
				}); n > 0 {
					t.Errorf("%d/%v: %v allocations per XAppend", i, sub, n)
				}
			}
		}
	}
}
