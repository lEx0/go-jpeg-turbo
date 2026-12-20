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

// Tests of the progressive encoder (x_enc_prog.go, x_enc_markers.go)
// against libjpeg-turbo 3.2.0's jpegtran (C-E2): the golden manifest of
// internal/encoracle's cases, and jpegtran itself when $JPEGTURBO_JPEGTRAN
// names it.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	std "image/jpeg"
	"io"
	"math"
	"math/rand"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio/ctxiotest"
	"github.com/lEx0/go-jpeg-turbo/internal/encoracle"
)

// xProg returns XAppendProgressive's file of m with the options o and no
// limit, failing the test on error.
func xProg(tb testing.TB, ctx context.Context, m image.Image, o *XEncOptions) []byte {
	tb.Helper()
	out, err := XAppendProgressive(ctx, nil, m, o, nil)
	if err != nil {
		tb.Fatalf("XAppendProgressive: %v", err)
	}
	return out
}

// xSeq returns XAppend's sequential file of m with the options o.
func xSeq(tb testing.TB, ctx context.Context, m image.Image, o *XEncOptions) []byte {
	tb.Helper()
	out, err := XAppend(ctx, nil, m, o)
	if err != nil {
		tb.Fatalf("XAppend: %v", err)
	}
	return out
}

// xProgPair returns the sequential and the progressive file of m with the
// options o; unlike xSeq and xProg, it may run on any goroutine.
func xProgPair(ctx context.Context, m image.Image, o *XEncOptions) (seq, prog []byte, err error) {
	if seq, err = XAppend(ctx, nil, m, o); err != nil {
		return nil, nil, fmt.Errorf("XAppend: %v", err)
	}
	if prog, err = XAppendProgressive(ctx, nil, m, o, nil); err != nil {
		return nil, nil, fmt.Errorf("XAppendProgressive: %v", err)
	}
	return seq, prog, nil
}

// xSeqPanics reports whether the sequential encode of m with the options o
// panics, as image/jpeg's does for the images whose At panics (some
// image.NYCbCrA with a 4:1:0 ratio): the store's tests check that the
// fill panics alike; the progressive tests leave such images out.
func xSeqPanics(m image.Image, o *XEncOptions) (p bool) {
	defer func() { p = recover() != nil }()
	XAppend(context.Background(), nil, m, o)
	return
}

// xProgPrefix checks the segments before the frame header of the
// progressive file prog against those of the sequential file seq of the
// same image and options: the same bytes, and a frame header that differs
// only in its marker (SOF2 for SOF0). It returns prog's tail (from SOF2
// to EOI), or nil after reporting a difference.
func xProgPrefix(tb testing.TB, name string, seq, prog []byte) []byte {
	tb.Helper()
	sp, srest, ssof, err := encoracle.SplitSOF(seq)
	if err != nil {
		tb.Errorf("%s: sequential file: %v", name, err)
		return nil
	}
	pp, prest, psof, err := encoracle.SplitSOF(prog)
	if err != nil {
		tb.Errorf("%s: progressive file: %v", name, err)
		return nil
	}
	if ssof != 0xc0 || psof != 0xc2 {
		tb.Errorf("%s: SOF markers %#x and %#x, want 0xc0 and 0xc2", name, ssof, psof)
		return nil
	}
	if !bytes.Equal(pp, sp) {
		tb.Errorf("%s: the segments before SOF2 differ from the sequential file's", name)
		return nil
	}
	n := 4 + (int(srest[2])<<8 | int(srest[3]))
	if len(prest) < n || !bytes.Equal(prest[2:n], srest[2:n]) {
		tb.Errorf("%s: the SOF2 segment differs from the SOF0 segment beyond its marker", name)
		return nil
	}
	return prest
}

// xProgManifest reads testdata/jpegenc/golden.txt.
func xProgManifest(tb testing.TB) *encoracle.Manifest {
	tb.Helper()
	f, err := os.Open("../../testdata/jpegenc/golden.txt")
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	man, err := encoracle.ReadManifest(f)
	if err != nil {
		tb.Fatal(err)
	}
	return man
}

// xParallel runs f(i) for i in [0, n) on GOMAXPROCS goroutines.
func xParallel(n int, f func(i int)) {
	var (
		next atomic.Int64
		wg   sync.WaitGroup
	)
	for range max(1, min(n, xProgWorkers())) {
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				f(i)
			}
		})
	}
	wg.Wait()
}

// xOracleSubs maps the subsamplings of internal/encoracle's cases to
// XSubsampling.
var xOracleSubs = map[string]XSubsampling{
	encoracle.SubsamplingAuto: XSubsamplingAuto,
	encoracle.Subsampling444:  XSubsampling444,
	encoracle.Subsampling422:  XSubsampling422,
	encoracle.Subsampling440:  XSubsampling440,
	encoracle.SubsamplingGray: XSubsamplingGray,
	encoracle.Subsampling420:  XSubsampling420,
}

// TestJpegtranGolden is C-E2 against the manifest: for every case of
// internal/encoracle, the progressive file of the case's image at its
// quality and subsampling has the sequential file's segments before the
// frame header, the same frame header but for SOF2, and from there to EOI
// the length and SHA-256 that the manifest records for jpegtran 3.2.0's
// -copy none -progressive of the sequential file. jpegtran keeps the
// frame header's fields (size, component IDs, sampling factors and
// quantization table selectors), the quantization tables' values and the
// coefficients; it writes its own segments before the frame header (a
// JFIF APP0 and one DQT segment per table used), which the manifest does
// not hash. Every case runs with a context to poll (the strip pipelines
// of x_enc_strip_gen.go fill the store), and the debug cases also with
// context.Background (no polls).
func TestJpegtranGolden(t *testing.T) {
	man := xProgManifest(t)
	cases := encoracle.Cases()
	if len(man.Entries) != len(cases) {
		t.Fatalf("the manifest has %d entries, encoracle %d cases", len(man.Entries), len(cases))
	}
	debug := make(map[string]bool)
	for _, id := range encoracle.DebugIDs {
		debug[id] = true
	}
	run := cases
	var checked atomic.Int64
	xParallel(len(run), func(i int) {
		c := run[i]
		id := c.ID()
		want, ok := man.Lookup(id)
		if !ok {
			t.Errorf("%s: not in the manifest", id)
			return
		}
		sub, ok := xOracleSubs[c.Subsampling]
		if !ok {
			t.Errorf("%s: unknown subsampling", id)
			return
		}
		m := c.Image()
		o := &XEncOptions{Quality: c.Quality, Subsampling: sub}
		ctxs := []context.Context{xPoll}
		if debug[id] {
			ctxs = append(ctxs, context.Background())
		}
		for _, ctx := range ctxs {
			seq, prog, err := xProgPair(ctx, m, o)
			if err != nil {
				t.Errorf("%s: %v", id, err)
				return
			}
			tail := xProgPrefix(t, id, seq, prog)
			if tail == nil {
				return
			}
			if got := encoracle.NewEntry(id, tail); got != want {
				t.Errorf("%s: tail %d bytes %x, want %d bytes %x", id, got.Len, got.Sum, want.Len, want.Sum)
				if debug[id] {
					xProgDiffDebug(t, id, tail)
				}
				return
			}
		}
		checked.Add(1)
	})
	t.Logf("%d of %d cases equal to the manifest", checked.Load(), len(cases))
}

// xProgDiffDebug reports where tail differs from the tail of the debug
// file testdata/jpegenc/<id>.jpg.
func xProgDiffDebug(t *testing.T, id string, tail []byte) {
	t.Helper()
	b, err := os.ReadFile("../../testdata/jpegenc/" + id + ".jpg")
	if err != nil {
		t.Log(err)
		return
	}
	want, err := encoracle.Tail(b)
	if err != nil {
		t.Log(err)
		return
	}
	i := 0
	for i < len(tail) && i < len(want) && tail[i] == want[i] {
		i++
	}
	lo := max(0, i-16)
	t.Logf("%s: first difference at %d of %d/%d:\n got %s\nwant %s", id, i, len(tail), len(want),
		hex.EncodeToString(tail[lo:min(len(tail), i+16)]), hex.EncodeToString(want[lo:min(len(want), i+16)]))
}

// xProgWorkers is the number of goroutines of the tests that run cases in
// parallel.
func xProgWorkers() int { return max(1, runtime.GOMAXPROCS(0)) }

// xJpegtran returns the jpegtran that $JPEGTURBO_JPEGTRAN names, and
// skips the test without one or with another release than 3.2.x.
func xJpegtran(t *testing.T) string {
	t.Helper()
	path := os.Getenv(encoracle.JpegtranEnv)
	if path == "" {
		t.Skipf("$%s is not set", encoracle.JpegtranEnv)
	}
	if _, err := encoracle.JpegtranVersion(path); errors.Is(err, encoracle.ErrJpegtranVersion) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
	return path
}

// xProgCase is an image and the options of an encode.
type xProgCase struct {
	name string
	mk   func() image.Image
	o    XEncOptions
}

// xProgPhotos returns testdata/photo-960x1280.jpg as RGBA and gray.
var xProgPhotos = sync.OnceValues(func() (*image.RGBA, *image.Gray) {
	f, err := os.ReadFile("../../testdata/photo-960x1280.jpg")
	if err != nil {
		panic(err)
	}
	src, err := std.Decode(bytes.NewReader(f))
	if err != nil {
		panic(err)
	}
	b := src.Bounds()
	rgba, gray := image.NewRGBA(b), image.NewGray(b)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := src.At(x, y)
			rgba.Set(x, y, c)
			gray.Set(x, y, c)
		}
	}
	return rgba, gray
})

// xProgCases returns the cases of TestJpegtranLive and, sampled, of
// TestPixelsInBounds: every width and every height from 1 to 70 (with a
// random other side), the cross product of the sizes around the block and
// MCU edges, 333x211 and 150x103, each twice with a random maker (every
// source type of the drop-in encoder's tests, sub-images included), fill,
// origin, subsampling and quality in 1..100; every maker with every
// subsampling at 150x103 and 33x17; every quality from 1 to 100 at 41x37;
// and crops of the photo, and the photo itself, as RGBA and gray.
func xProgCases() []xProgCase {
	rng := rand.New(rand.NewSource(11))
	var cs []xProgCase
	add := func(mi int, size image.Point, fi int, sub XSubsampling, q int) {
		mk := xMakers[mi]
		org := xOrigins[len(cs)%len(xOrigins)]
		f := fills(int64(len(cs)))[fi]
		r := image.Rectangle{org, org.Add(size)}
		cs = append(cs, xProgCase{
			name: fmt.Sprintf("%s/%s/%dx%d/%v/q%d", mk.name, f.name, size.X, size.Y, sub, q),
			mk:   func() image.Image { return mk.make(r, f.f) },
			o:    XEncOptions{Quality: q, Subsampling: sub},
		})
	}
	random := func(size image.Point) {
		add(rng.Intn(len(xMakers)), size, rng.Intn(4), xSubsamplings[rng.Intn(len(xSubsamplings))], 1+rng.Intn(100))
	}
	var sizes []image.Point
	for s := 1; s <= 70; s++ {
		sizes = append(sizes, image.Pt(s, 1+rng.Intn(70)), image.Pt(1+rng.Intn(70), s))
	}
	edges := []int{1, 2, 7, 8, 9, 15, 16, 17, 23, 24, 25, 31, 32, 33, 63, 64, 65, 70}
	for _, w := range edges {
		for _, h := range edges {
			sizes = append(sizes, image.Pt(w, h))
		}
	}
	sizes = append(sizes, image.Pt(333, 211), image.Pt(150, 103))
	for _, size := range sizes {
		random(size)
		random(size)
	}
	for mi := range xMakers {
		for _, sub := range xSubsamplings {
			add(mi, image.Pt(150, 103), rng.Intn(4), sub, 1+rng.Intn(100))
			add(mi, image.Pt(33, 17), rng.Intn(4), sub, 1+rng.Intn(100))
		}
	}
	for q := 1; q <= 100; q++ {
		add(rng.Intn(len(xMakers)), image.Pt(41, 37), rng.Intn(4), xSubsamplings[rng.Intn(len(xSubsamplings))], q)
	}
	for _, gray := range []bool{false, true} {
		src := "rgba"
		if gray {
			src = "gray"
		}
		crop := func(r image.Rectangle) func() image.Image {
			return func() image.Image {
				rgba, g := xProgPhotos()
				if gray {
					return g.SubImage(r)
				}
				return rgba.SubImage(r)
			}
		}
		for _, r := range []image.Rectangle{image.Rect(17, 29, 350, 240), image.Rect(401, 3, 551, 106)} {
			for _, sub := range xSubsamplings {
				for _, q := range []int{50, 75, 90, 100} {
					cs = append(cs, xProgCase{fmt.Sprintf("photo-%s/%dx%d/%v/q%d", src, r.Dx(), r.Dy(), sub, q), crop(r), XEncOptions{Quality: q, Subsampling: sub}})
				}
			}
		}
		cs = append(cs, xProgCase{fmt.Sprintf("photo-%s/960x1280/Auto/q75", src), crop(image.Rect(0, 0, 960, 1280)), XEncOptions{Quality: 75}})
	}
	return cs
}

// TestJpegtranLive is C-E2 against libjpeg-turbo 3.2.x's jpegtran, named
// by $JPEGTURBO_JPEGTRAN, on the cases of xProgCases (in -short mode,
// every eighth): the progressive file has the prefix of the sequential
// file (XAppend's, with the same options) and, from SOF2 to EOI, the bytes
// of jpegtran -copy none -progressive of that file. Skipped without
// jpegtran and with another release.
func TestJpegtranLive(t *testing.T) {
	path := xJpegtran(t)
	cases := xProgCases()
	if testing.Short() {
		var short []xProgCase
		for i := 0; i < len(cases); i += 8 {
			short = append(short, cases[i])
		}
		cases = short
	}
	var checked, panics atomic.Int64
	xParallel(len(cases), func(i int) {
		c := cases[i]
		m := c.mk()
		if xSeqPanics(m, &c.o) {
			panics.Add(1)
			return
		}
		seq, prog, err := xProgPair(xPoll, m, &c.o)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		tail := xProgPrefix(t, c.name, seq, prog)
		if tail == nil {
			return
		}
		jt, err := encoracle.Jpegtran(path, seq, encoracle.ProgressiveArgs...)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		want, err := encoracle.Tail(jt)
		if err != nil {
			t.Errorf("%s: jpegtran's file: %v", c.name, err)
			return
		}
		if !bytes.Equal(tail, want) {
			t.Errorf("%s: %s", c.name, xProgFirstDiff(tail, want))
			return
		}
		checked.Add(1)
	})
	t.Logf("%d of %d cases equal to jpegtran's files (%d left out: the sequential encode panics)", checked.Load(), len(cases), panics.Load())
}

// xProgFirstDiff describes where got first differs from want.
func xProgFirstDiff(got, want []byte) string {
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	lo := max(0, i-8)
	return fmt.Sprintf("first difference at byte %d of %d (want %d):\n got %s\nwant %s", i, len(got), len(want),
		hex.EncodeToString(got[lo:min(len(got), i+8)]), hex.EncodeToString(want[lo:min(len(want), i+8)]))
}

// xSamplesEqual compares two decoded images inside the bounds: their
// samples, plane by plane, for a *image.YCbCr (the chroma samples that the
// pixels of the bounds use) or a *image.Gray.
func xSamplesEqual(a, b image.Image) error {
	if a.Bounds() != b.Bounds() {
		return fmt.Errorf("bounds %v and %v", a.Bounds(), b.Bounds())
	}
	r := a.Bounds()
	switch a := a.(type) {
	case *image.Gray:
		b, ok := b.(*image.Gray)
		if !ok {
			return fmt.Errorf("%T and %T", a, b)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if a.GrayAt(x, y) != b.GrayAt(x, y) {
					return fmt.Errorf("gray (%d, %d): %d and %d", x, y, a.GrayAt(x, y).Y, b.GrayAt(x, y).Y)
				}
			}
		}
	case *image.YCbCr:
		b, ok := b.(*image.YCbCr)
		if !ok || a.SubsampleRatio != b.SubsampleRatio {
			return fmt.Errorf("%T and %T, or other ratios", a, b)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if a.YCbCrAt(x, y) != b.YCbCrAt(x, y) {
					return fmt.Errorf("YCbCr (%d, %d): %v and %v", x, y, a.YCbCrAt(x, y), b.YCbCrAt(x, y))
				}
			}
		}
	default:
		return fmt.Errorf("decoded %T", a)
	}
	return nil
}

// xProgCheckCoefs is C-E3's white-box decode: it decodes prog without its
// EOI marker, so that the decoder keeps the coefficients of the scans, and
// compares them with the store st on every block of every component's
// grid; every coefficient of every component must have been received down
// to bit 0 (coefBits 1).
func xProgCheckCoefs(prog []byte, st *xEncStore) error {
	d := new(decoder)
	if _, err := d.decode(bytes.NewReader(prog[:len(prog)-2]), false); err != io.ErrUnexpectedEOF {
		return fmt.Errorf("decode without EOI: %v, want io.ErrUnexpectedEOF", err)
	}
	if d.nComp != st.nComp {
		return fmt.Errorf("%d components, the store %d", d.nComp, st.nComp)
	}
	for ci := range st.comp[:st.nComp] {
		c := &st.comp[ci]
		for z := range blockSize {
			if d.coefBits[ci][z] != 1 {
				return fmt.Errorf("component %d, coefficient %d: coefBits %d", ci, z, d.coefBits[ci][z])
			}
		}
		for by := range c.rh {
			for bx := range c.rw {
				got := &d.progCoeffs[ci][by*c.bw+bx]
				want := &c.coefs[by*c.bw+bx]
				for z := range blockSize {
					if got[unzig[z]] != int32(want[z]) {
						return fmt.Errorf("component %d, block (%d, %d), coefficient %d: %d, the store %d", ci, bx, by, z, got[unzig[z]], want[z])
					}
				}
			}
		}
	}
	return nil
}

// TestPixelsInBounds is C-E3 on a sample of xProgCases (every third; in
// -short mode, every twentieth) and the empty images: image/jpeg and
// jpeg.Decode decode the progressive file, and inside the bounds to the
// samples of the sequential file's decode by the same decoder; the
// white-box decode gives the store's coefficients (xProgCheckCoefs).
func TestPixelsInBounds(t *testing.T) {
	cases := xProgCases()
	step := 3
	if testing.Short() {
		step = 20
	}
	var run []xProgCase
	for i := 0; i < len(cases); i += step {
		run = append(run, cases[i])
	}
	var checked, panics atomic.Int64
	xParallel(len(run), func(i int) {
		c := run[i]
		m := c.mk()
		if xSeqPanics(m, &c.o) {
			panics.Add(1)
			return
		}
		seq, prog, err := xProgPair(xPoll, m, &c.o)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		for _, dec := range []struct {
			name   string
			decode func(io.Reader) (image.Image, error)
		}{{"image/jpeg", std.Decode}, {"jpeg.Decode", Decode}} {
			ms, err := dec.decode(bytes.NewReader(seq))
			if err != nil {
				t.Errorf("%s: %s: sequential file: %v", c.name, dec.name, err)
				return
			}
			mp, err := dec.decode(bytes.NewReader(prog))
			if err != nil {
				t.Errorf("%s: %s: %v", c.name, dec.name, err)
				return
			}
			if err := xSamplesEqual(mp, ms); err != nil {
				t.Errorf("%s: %s: %v", c.name, dec.name, err)
				return
			}
		}
		st, err, p := xStoreRun(context.Background(), m, &c.o, 0, nil)
		if err != nil || p != nil {
			t.Errorf("%s: store: %v %v", c.name, err, p)
			return
		}
		defer xStoreClose(st, nil)
		if err := xProgCheckCoefs(prog, st); err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		checked.Add(1)
	})
	t.Logf("%d of %d cases (%d left out: the sequential encode panics)", checked.Load(), len(run), panics.Load())
}

// TestProgEmpty: an image with empty bounds gets the sequential file, for
// every subsampling and from both routes.
func TestProgEmpty(t *testing.T) {
	for _, m := range []image.Image{image.NewRGBA(image.Rect(3, 3, 3, 9)), image.NewGray(image.Rect(0, 0, 0, 0)), image.NewYCbCr(image.Rect(-2, 5, 7, 5), image.YCbCrSubsampleRatio422)} {
		for _, sub := range xSubsamplings {
			for _, ctx := range []context.Context{context.Background(), xPoll} {
				o := &XEncOptions{Quality: 60, Subsampling: sub}
				seq := xSeq(t, ctx, m, o)
				prog := xProg(t, ctx, m, o)
				if !bytes.Equal(prog, seq) {
					t.Errorf("%v %v: %x, want the sequential %x", m.Bounds(), sub, prog, seq)
				}
			}
		}
	}
}

// TestProgContext checks the polls of a progressive encode: with a
// context that is done at its k-th check, XAppendProgressive returns
// context.Canceled and dst, and XEncodeProgressive writes nothing, for
// every k up to the number of checks of a complete encode, which are
// those of the fill (TestStoreContext), one per scan, and one per 64 rows
// of blocks or MCUs after the first in each pass.
func TestProgContext(t *testing.T) {
	ims := map[string]image.Image{
		"rgba":   imageMakers[0].make(image.Rect(0, 0, 100, 75), fills(3)[0].f),
		"gray":   imageMakers[5].make(image.Rect(0, 0, 61, 1030), fills(4)[0].f),
		"ycc422": imageMakers[11].make(image.Rect(0, 0, 70, 1100), fills(4)[0].f),
	}
	for name, m := range ims {
		for _, sub := range xSubsamplings {
			o := &XEncOptions{Quality: 80, Subsampling: sub}
			full := xProg(t, context.Background(), m, o)
			fill := ctxiotest.NewCountdown(math.MaxInt64)
			st, err, _ := xStoreRun(fill, m, o, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := fill.Checks()
			for _, s := range xProgScript(st.nComp) {
				want++
				rows := st.mcuY
				if s.nc == 1 {
					rows = st.comp[s.comps[0]].rh
				}
				passes := int64(2)
				if s.ss == 0 && s.ah != 0 {
					passes = 1
				}
				want += passes * int64((rows-1)/64)
			}
			xStoreClose(st, nil)
			all := ctxiotest.NewCountdown(math.MaxInt64)
			if got := xProg(t, all, m, o); !bytes.Equal(got, full) {
				t.Fatalf("%s/%v: with a context to poll, the file differs", name, sub)
			}
			checks := all.Checks()
			if checks != want {
				t.Errorf("%s/%v: %d checks, want %d", name, sub, checks, want)
			}
			for k := int64(0); k < checks; k++ {
				dst := []byte("prefix")
				out, err := XAppendProgressive(ctxiotest.NewCountdown(k), dst, m, o, nil)
				if err != context.Canceled || string(out) != "prefix" {
					t.Fatalf("%s/%v: cancelled at check %d of %d: %q, %v", name, sub, k, checks, out, err)
				}
				var w encFlushWriter
				w.fail = -1
				if _, err := XEncodeProgressive(ctxiotest.NewCountdown(k), &w, nil, m, o, nil); err != context.Canceled || len(w.calls) != 0 || w.flushes != 0 {
					t.Fatalf("%s/%v: XEncodeProgressive cancelled at check %d: %v, %d writes, %d flushes", name, sub, k, err, len(w.calls), w.flushes)
				}
			}
		}
	}
}

// TestProgWriters: XEncodeProgressive writes the file of
// XAppendProgressive with one Write and flushes a writer with Flush and
// WriteByte once after it; a failed or short Write is its error (a short
// one io.ErrShortWrite), without a flush.
func TestProgWriters(t *testing.T) {
	m := imageMakers[0].make(image.Rect(0, 0, 57, 41), fills(5)[2].f)
	o := &XEncOptions{Quality: 85, Subsampling: XSubsampling422}
	want := xProg(t, context.Background(), m, o)
	var plain encRecWriter
	plain.fail = -1
	buf, err := XEncodeProgressive(context.Background(), &plain, make([]byte, 7, 10), m, o, nil)
	if err != nil || !bytes.Equal(plain.buf.Bytes(), want) || len(plain.calls) != 1 || len(buf) != 0 || cap(buf) < len(want) {
		t.Errorf("plain writer: %v, %d calls, equal %v, buf %d/%d", err, len(plain.calls), bytes.Equal(plain.buf.Bytes(), want), len(buf), cap(buf))
	}
	var fw encFlushWriter
	fw.fail = -1
	if _, err := XEncodeProgressive(xPoll, &fw, nil, m, o, nil); err != nil || !bytes.Equal(fw.buf.Bytes(), want) || len(fw.calls) != 1 || fw.flushes != 1 {
		t.Errorf("flush writer: %v, %d calls, %d flushes", err, len(fw.calls), fw.flushes)
	}
	var bb bytes.Buffer
	bw := bufio.NewWriterSize(&bb, 16)
	if _, err := XEncodeProgressive(xPoll, bw, nil, m, o, nil); err != nil || !bytes.Equal(bb.Bytes(), want) {
		t.Errorf("bufio.Writer: %v, %d bytes (flushed: %v)", err, bb.Len(), bb.Len() == len(want))
	}
	for _, short := range []bool{false, true} {
		var w encFlushWriter
		w.fail, w.short = 100, short
		_, err := XEncodeProgressive(xPoll, &w, nil, m, o, nil)
		wantErr := errTestReader
		if short {
			wantErr = io.ErrShortWrite
		}
		if err != wantErr || len(w.calls) != 1 || w.flushes != 0 {
			t.Errorf("short %v: %v, %d calls, %d flushes", short, err, len(w.calls), w.flushes)
		}
	}
}

// TestProgAppend: XAppendProgressive appends after dst, in place when dst
// has room for the file and xProgReserve bytes more (the coders check the
// room per block), and allocates otherwise.
func TestProgAppend(t *testing.T) {
	m := imageMakers[12].make(image.Rect(1, 2, 90, 70), fills(6)[0].f)
	want := xProg(t, context.Background(), m, nil)
	dst := make([]byte, 3, 3+len(want)+xProgReserve)
	copy(dst, "abc")
	out, err := XAppendProgressive(context.Background(), dst, m, nil, nil)
	if err != nil || string(out[:3]) != "abc" || !bytes.Equal(out[3:], want) || &out[0] != &dst[0] {
		t.Errorf("in place: %v, equal %v, same array %v", err, bytes.Equal(out[3:], want), &out[0] == &dst[0])
	}
	small := []byte("xyz")
	out, err = XAppendProgressive(context.Background(), small[:2], m, nil, nil)
	if err != nil || string(out[:2]) != "xy" || !bytes.Equal(out[2:], want) || string(small) != "xyz" {
		t.Errorf("grown: %v, %q", err, small)
	}
}

// TestProgMaxMemory: a limit equal to the store's size passes, one byte
// less is an *XEncMemoryError before the store is allocated, with dst
// returned and nothing read from the image.
func TestProgMaxMemory(t *testing.T) {
	for _, sub := range xSubsamplings {
		m := &xStoreCountImage{Image: imageMakers[2].make(image.Rect(0, 0, 45, 31), fills(1)[0].f)}
		_, l, _, _, _ := xEncPrepare(context.Background(), m, &XEncOptions{Subsampling: sub})
		size, err := xStoreSize(m.Bounds(), l)
		if err != nil {
			t.Fatal(err)
		}
		var alloc xStoreTestAlloc
		o := &XEncOptions{Subsampling: sub}
		out, err := XAppendProgressive(context.Background(), []byte("d"), m, o, &XProgOptions{MaxMemory: size - 1, Store: &alloc})
		var me *XEncMemoryError
		if !errors.As(err, &me) || me.Size != size || me.Max != size-1 || string(out) != "d" || alloc.gets != 0 || m.n != 0 {
			t.Errorf("%v: limit %d: %v, %q, %d gets, %d reads", sub, size-1, err, out, alloc.gets, m.n)
		}
		// xProgEncode, which XAppendProgressive calls once the limit has
		// passed, refuses the store too.
		q, _, core, _, _ := xEncPrepare(context.Background(), m, o)
		x := xGetProg()
		out, err = xProgEncode(x, nil, []byte("d"), m, q, l, core, size-1, &alloc)
		xPutProg(x)
		if !errors.As(err, &me) || me.Size != size || string(out) != "d" || alloc.gets != 0 || m.n != 0 {
			t.Errorf("%v: xProgEncode with limit %d: %v, %q, %d gets, %d reads", sub, size-1, err, out, alloc.gets, m.n)
		}
		out, err = XAppendProgressive(context.Background(), nil, m, o, &XProgOptions{MaxMemory: size, Store: &alloc})
		if err != nil || alloc.gets != 1 || alloc.puts != 1 || alloc.blocks*xStoreBlockBytes != int(size) {
			t.Errorf("%v: limit %d: %v, %d gets, %d puts", sub, size, err, alloc.gets, alloc.puts)
		}
		if want := xProg(t, context.Background(), m, o); !bytes.Equal(out, want) {
			t.Errorf("%v: with a store from the allocator, the file differs", sub)
		}
	}
}

// TestProgAllocs: a warm progressive encode into a dst with room and with
// a store allocator that reuses its buffers allocates nothing.
func TestProgAllocs(t *testing.T) {
	if encRaceEnabled {
		t.Skip("allocation counts under the race detector")
	}
	for _, m := range []image.Image{
		imageMakers[0].make(image.Rect(0, 0, 300, 200), fills(1)[0].f),
		imageMakers[5].make(image.Rect(0, 0, 123, 77), fills(1)[2].f),
		imageMakers[12].make(image.Rect(0, 0, 64, 64), fills(1)[3].f),
	} {
		for _, ctx := range []context.Context{context.Background(), xPoll} {
			var alloc xStoreReuse
			p := &XProgOptions{Store: &alloc}
			dst := make([]byte, 0, 1<<20)
			if _, err := XAppendProgressive(ctx, dst, m, nil, p); err != nil {
				t.Fatal(err)
			}
			n := testing.AllocsPerRun(20, func() {
				if _, err := XAppendProgressive(ctx, dst, m, nil, p); err != nil {
					t.Fatal(err)
				}
			})
			if n != 0 {
				t.Errorf("%T %v: %v allocations", m, m.Bounds(), n)
			}
		}
	}
}

// TestProgRace encodes the same images from several goroutines: the
// pooled encoders share nothing (run with -race).
func TestProgRace(t *testing.T) {
	ms := []image.Image{
		imageMakers[0].make(image.Rect(0, 0, 77, 66), fills(1)[0].f),
		imageMakers[5].make(image.Rect(0, 0, 31, 45), fills(2)[2].f),
	}
	var want [][]byte
	for _, m := range ms {
		want = append(want, xProg(t, context.Background(), m, nil))
	}
	xParallel(64, func(i int) {
		out, err := XAppendProgressive(xPoll, nil, ms[i%2], nil, nil)
		if err != nil || !bytes.Equal(out, want[i%2]) {
			t.Errorf("goroutine %d: %v", i, err)
		}
	})
}

// BenchmarkProgEncode measures the progressive encode of
// testdata/photo-960x1280.jpg as RGBA (and gray) at quality 75 against
// jpeg.Encode of the same image (impl=seq), whole (impl=prog: into a dst
// with room, with a store allocator that keeps its buffers) and by stage:
// the fill of the store, the statistics passes of the scans, their tables
// (the generator and the DHT segments) and the emit passes (with each
// scan's tables set as the encode sets them).
func BenchmarkProgEncode(b *testing.B) {
	rgba, gray := xProgPhotos()
	for _, in := range []struct {
		name string
		m    image.Image
	}{{"RGBA", rgba}, {"Gray", gray}} {
		m := in.m
		px := int64(m.Bounds().Dx() * m.Bounds().Dy())
		o := &XEncOptions{Quality: 75}
		b.Run("img="+in.name+"/impl=seq", func(b *testing.B) {
			b.SetBytes(px)
			b.ReportAllocs()
			var buf bytes.Buffer
			for b.Loop() {
				buf.Reset()
				if err := Encode(&buf, m, &Options{Quality: 75}); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("img="+in.name+"/impl=prog", func(b *testing.B) {
			b.SetBytes(px)
			b.ReportAllocs()
			p := &XProgOptions{Store: new(xStoreReuse)}
			dst := make([]byte, 0, 4<<20)
			for b.Loop() {
				if _, err := XAppendProgressive(context.Background(), dst, m, o, p); err != nil {
					b.Fatal(err)
				}
			}
		})

		// The stages, on one store.
		q, l, core, _, err := xEncPrepare(context.Background(), m, o)
		if err != nil {
			b.Fatal(err)
		}
		x := xGetProg()
		st := &x.st
		if err := xStoreOpen(st, m.Bounds(), l, 0, nil); err != nil {
			b.Fatal(err)
		}
		if err := xStoreFill(&x.e, st, nil, m, q, l, core); err != nil {
			b.Fatal(err)
		}
		script := xProgScript(st.nComp)
		c := &x.c
		c.st, c.ctx, c.err = st, nil, nil
		type scanState struct {
			dcFreq [2][16]int64
			acFreq [256]int64
			dc     [2][16]uint64
			ac     [256]uint64
		}
		saved := make([]scanState, len(script))
		header := func() {
			x.app.buf = make([]byte, 0, 4<<20)
			xProgHeader(x, m.Bounds().Size(), l)
		}
		header()
		for i := range script {
			s := &script[i]
			if s.ss == 0 && s.ah != 0 {
				continue
			}
			c.startScan()
			c.statPass(s)
			xProgTables(x, s)
			saved[i] = scanState{c.dcFreq, c.acFreq, c.dc, c.ac}
		}
		b.Run("img="+in.name+"/stage=fill", func(b *testing.B) {
			b.SetBytes(px)
			for b.Loop() {
				if err := xStoreFill(&x.e, st, nil, m, q, l, core); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("img="+in.name+"/stage=stat", func(b *testing.B) {
			b.SetBytes(px)
			for b.Loop() {
				for i := range script {
					if s := &script[i]; s.ss != 0 || s.ah == 0 {
						c.startScan()
						c.statPass(s)
					}
				}
			}
		})
		b.Run("img="+in.name+"/stage=tables", func(b *testing.B) {
			b.SetBytes(px)
			for b.Loop() {
				x.app.buf = x.app.buf[:0]
				for i := range script {
					if s := &script[i]; s.ss != 0 || s.ah == 0 {
						c.dcFreq, c.acFreq = saved[i].dcFreq, saved[i].acFreq
						xProgTables(x, s)
					}
				}
			}
		})
		b.Run("img="+in.name+"/stage=emit", func(b *testing.B) {
			b.SetBytes(px)
			for b.Loop() {
				buf := x.app.buf[:0]
				for i := range script {
					s := &script[i]
					c.dc, c.ac = saved[i].dc, saved[i].ac
					c.startScan()
					c.startEmit(buf)
					c.emitPass(s)
					buf = c.finishEmit()
				}
				x.app.buf = buf
			}
		})
		xStoreClose(st, nil)
		xPutProg(x)
	}
}
