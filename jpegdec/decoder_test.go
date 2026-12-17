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
	"context"
	"errors"
	"image"
	"image/color"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegdec"
)

// The API of docs/extended-api.md §4.1 (compile-time).
var (
	_ func(io.Reader, *jpegdec.Options) (*jpegdec.Decoder, error)                            = jpegdec.NewDecoder
	_ func([]byte, *jpegdec.Options) (*jpegdec.Decoder, error)                               = jpegdec.NewDecoderBytes
	_ func(*jpegdec.Decoder, io.Reader) error                                                = (*jpegdec.Decoder).Reset
	_ func(*jpegdec.Decoder, []byte)                                                         = (*jpegdec.Decoder).ResetBytes
	_ func(*jpegdec.Decoder) (jpegdec.Features, error)                                       = (*jpegdec.Decoder).GetFeatures
	_ func(*jpegdec.Decoder) (image.Image, error)                                            = (*jpegdec.Decoder).Decode
	_ func(*jpegdec.Decoder, context.Context) (image.Image, error)                           = (*jpegdec.Decoder).DecodeContext
	_ func(*jpegdec.Decoder, image.Image) (image.Image, error)                               = (*jpegdec.Decoder).DecodeIntoNative
	_ func(*jpegdec.Decoder, context.Context, image.Image) (image.Image, error)              = (*jpegdec.Decoder).DecodeIntoNativeContext
	_ func(*jpegdec.Decoder, *image.NRGBA) (*image.NRGBA, error)                             = (*jpegdec.Decoder).DecodeInto
	_ func(*jpegdec.Decoder, context.Context, *image.NRGBA) (*image.NRGBA, error)            = (*jpegdec.Decoder).DecodeIntoContext
	_ func(*jpegdec.Decoder, *image.RGBA) (*image.RGBA, error)                               = (*jpegdec.Decoder).DecodeIntoRGBA
	_ func(*jpegdec.Decoder, context.Context, *image.RGBA) (*image.RGBA, error)              = (*jpegdec.Decoder).DecodeIntoRGBAContext
	_ func(io.Reader, *jpegdec.Options) (image.Image, error)                                 = jpegdec.Decode
	_ func(context.Context, io.Reader, *jpegdec.Options) (image.Image, error)                = jpegdec.DecodeContext
	_ func(io.Reader, *image.NRGBA, *jpegdec.Options) (*image.NRGBA, error)                  = jpegdec.DecodeInto
	_ func(context.Context, io.Reader, *image.NRGBA, *jpegdec.Options) (*image.NRGBA, error) = jpegdec.DecodeIntoContext
	_ func(io.Reader, image.Image, *jpegdec.Options) (image.Image, error)                    = jpegdec.DecodeIntoNative
	_ func(context.Context, io.Reader, image.Image, *jpegdec.Options) (image.Image, error)   = jpegdec.DecodeIntoNativeContext
	_ func(jpegdec.Features) (image.YCbCrSubsampleRatio, bool)                               = jpegdec.Features.Ratio
	_ error                                                                                  = (*jpegdec.LimitError)(nil)
	_ interface{ Is(error) bool }                                                            = (*jpegdec.LimitError)(nil)
	_ jpeg.FormatError                                                                       = jpegdec.FormatError("")
	_ jpeg.UnsupportedError                                                                  = jpegdec.UnsupportedError("")
	_                                                                                        = jpegdec.Options{UseThreads: true, Upsampling: jpegdec.Nearest, Limits: jpegdec.Limits{MaxPixels: 1, MaxMemory: 1}}
)

// decoderState holds the images of the decodes before, which the next
// decodes take as their destinations.
type decoderState struct {
	native image.Image
	nrgba  *image.NRGBA
	rgba   *image.RGBA
	// The destinations of the package functions.
	pkgNative image.Image
	pkgNRGBA  *image.NRGBA
}

// checkCalls makes every decode of d on its input and checks it against
// want, jpeg.Decode's result: Decode and DecodeContext, DecodeIntoNative
// with no dst and with the previous result of the state's chain (another
// input's image of any type), and DecodeInto and DecodeIntoRGBA into the
// previous results.
func checkCalls(t *testing.T, d *jpegdec.Decoder, name string, want result, s *decoderState) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, c := range []struct {
		call   string
		packed int // 0: native, 1: NRGBA, 2: RGBA
		f      func() result
	}{
		{"Decode", 0, func() result { return call(d.Decode) }},
		{"DecodeContext", 0, func() result { return call(func() (image.Image, error) { return d.DecodeContext(ctx) }) }},
		{"DecodeIntoNative(nil)", 0, func() result { return call(func() (image.Image, error) { return d.DecodeIntoNative(nil) }) }},
		{"DecodeIntoNative(prev)", 0, func() result {
			r := call(func() (image.Image, error) { return d.DecodeIntoNative(s.native) })
			if r.err == nil && r.img != nil {
				s.native = r.img
			}
			return r
		}},
		{"DecodeIntoNativeContext(prev)", 0, func() result {
			return call(func() (image.Image, error) { return d.DecodeIntoNativeContext(ctx, s.native) })
		}},
		{"DecodeInto(prev)", 1, func() result {
			r := call(func() (*image.NRGBA, error) { return d.DecodeInto(s.nrgba) })
			if r.err == nil && r.img != nil {
				s.nrgba = r.img.(*image.NRGBA)
			}
			return r
		}},
		{"DecodeIntoContext(nil)", 1, func() result {
			return call(func() (*image.NRGBA, error) { return d.DecodeIntoContext(ctx, nil) })
		}},
		{"DecodeIntoRGBA(prev)", 2, func() result {
			r := call(func() (*image.RGBA, error) { return d.DecodeIntoRGBA(s.rgba) })
			if r.err == nil && r.img != nil {
				s.rgba = r.img.(*image.RGBA)
			}
			return r
		}},
		{"DecodeIntoRGBAContext(nil)", 2, func() result {
			return call(func() (*image.RGBA, error) { return d.DecodeIntoRGBAContext(ctx, nil) })
		}},
	} {
		got := c.f()
		var msg string
		if c.packed == 0 {
			msg = diff(got, want)
		} else {
			msg = diffPacked(got, want, c.packed == 2)
		}
		if msg != "" {
			t.Errorf("%s: %s: %s", name, c.call, msg)
		}
	}
}

// TestCorpus is C-D1 and the packed comparison of C-D3 through the public
// API, over the corpus, testdata and the benchmark inputs, and their YCCK
// and zero-height variants: one Decoder for all of them (its memory and
// the destinations carried from input to input), with the input set by
// ResetBytes and Reset in turn, a new Decoder per input from NewDecoder
// and NewDecoderBytes, GetFeatures, and the package functions (with
// destinations carried from input to input too). The input of
// NewDecoderBytes must not change.
func TestCorpus(t *testing.T) {
	files := corpusFiles(t)
	if short() {
		var short []string
		for i, f := range files {
			if i%8 == 0 || !strings.Contains(f, "corpus") {
				short = append(short, f)
			}
		}
		files = short
	}
	d, err := jpegdec.NewDecoderBytes(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var s decoderState
	n := 0
	for _, f := range files {
		for _, in := range variants(filepath.Base(f), readFile(t, f)) {
			n++
			orig := slices.Clone(in.data)
			want := oracle(in.data)
			if n%2 == 0 {
				d.ResetBytes(in.data)
			} else if err := d.Reset(bytes.NewReader(in.data)); err != nil {
				t.Fatalf("%s: Reset: %v", in.name, err)
			}
			checkCalls(t, d, in.name, want, &s)
			checkFeatures(t, d, in.name, in.data, want, true)

			fresh, err := jpegdec.NewDecoder(bytes.NewReader(in.data), nil)
			if err != nil {
				t.Fatalf("%s: NewDecoder: %v", in.name, err)
			}
			if msg := diff(call(fresh.Decode), want); msg != "" {
				t.Errorf("%s: NewDecoder, Decode: %s", in.name, msg)
			}
			fresh, err = jpegdec.NewDecoderBytes(in.data, nil)
			if err != nil {
				t.Fatalf("%s: NewDecoderBytes: %v", in.name, err)
			}
			checkFeatures(t, fresh, in.name+" (fresh)", in.data, want, true)
			if msg := diffPacked(call(func() (*image.NRGBA, error) { return fresh.DecodeInto(nil) }), want, false); msg != "" {
				t.Errorf("%s: NewDecoderBytes, DecodeInto(nil): %s", in.name, msg)
			}
			if !bytes.Equal(in.data, orig) {
				t.Fatalf("%s: the input of NewDecoderBytes was written", in.name)
			}

			// The package functions, with pooled Decoders.
			if msg := diff(call(func() (image.Image, error) { return jpegdec.Decode(bytes.NewReader(in.data), nil) }), want); msg != "" {
				t.Errorf("%s: package Decode: %s", in.name, msg)
			}
			got := call(func() (image.Image, error) {
				return jpegdec.DecodeIntoNative(bytes.NewReader(in.data), s.pkgNative, nil)
			})
			if msg := diff(got, want); msg != "" {
				t.Errorf("%s: package DecodeIntoNative: %s", in.name, msg)
			} else if got.err == nil {
				s.pkgNative = got.img
			}
			got = call(func() (*image.NRGBA, error) { return jpegdec.DecodeInto(bytes.NewReader(in.data), s.pkgNRGBA, nil) })
			if msg := diffPacked(got, want, false); msg != "" {
				t.Errorf("%s: package DecodeInto: %s", in.name, msg)
			} else if got.err == nil {
				s.pkgNRGBA = got.img.(*image.NRGBA)
			}
		}
	}
	t.Logf("%d inputs", n)
}

// colorOf returns the colour space of an image of jpeg.Decode's type, as
// GetFeatures predicts it (CMYK for both four-component spaces).
func colorOf(m image.Image) jpegdec.ColorSpace {
	switch m.(type) {
	case *image.Gray:
		return jpegdec.ColorGray
	case *image.YCbCr:
		return jpegdec.ColorYCbCr
	case *image.RGBA:
		return jpegdec.ColorRGB
	case *image.CMYK:
		return jpegdec.ColorCMYK
	}
	return 0
}

// The colour models of jpeg.DecodeConfig.
var (
	grayModel  = image.NewGray(image.Rect(0, 0, 1, 1)).ColorModel()
	yccModel   = image.NewYCbCr(image.Rect(0, 0, 1, 1), image.YCbCrSubsampleRatio444).ColorModel()
	rgbaModel  = image.NewRGBA(image.Rect(0, 0, 1, 1)).ColorModel()
	cmykModel  = image.NewCMYK(image.Rect(0, 0, 1, 1)).ColorModel()
	modelSpace = map[color.Model]jpegdec.ColorSpace{
		grayModel: jpegdec.ColorGray, yccModel: jpegdec.ColorYCbCr,
		rgbaModel: jpegdec.ColorRGB, cmykModel: jpegdec.ColorCMYK,
	}
)

// checkFeatures checks GetFeatures on data against want, jpeg.Decode's
// result: a failure is jpeg.Decode's (C-D1 for GetFeatures, §4.1);
// otherwise the size is jpeg.DecodeConfig's, and, when whole is set (an
// unchanged file, with no APP0 or APP14 segment after the first SOS
// marker), the colour space is that of jpeg.Decode's image and of
// DecodeConfig's colour model, Ratio is the ratio of jpeg.Decode's
// *image.YCbCr, and the frame is what the segments of data say.
func checkFeatures(t *testing.T, d *jpegdec.Decoder, name string, data []byte, want result, whole bool) {
	t.Helper()
	f, err := d.GetFeatures()
	if f2, err2 := d.GetFeatures(); f2 != f || err2 != err {
		t.Errorf("%s: GetFeatures again: %+v, %v; first %+v, %v", name, f2, err2, f, err)
	}
	if want.panic != nil {
		return
	}
	if err != nil {
		if !sameError(err, want.err) {
			t.Errorf("%s: GetFeatures error %v, jpeg.Decode's %v", name, err, want.err)
		}
		if f != (jpegdec.Features{}) {
			t.Errorf("%s: GetFeatures %+v with its error", name, f)
		}
		return
	}
	cfg, cerr := jpeg.DecodeConfig(bytes.NewReader(data))
	if cerr != nil {
		t.Errorf("%s: GetFeatures succeeded, DecodeConfig failed: %v", name, cerr)
		return
	}
	if f.Width != cfg.Width || f.Height != cfg.Height {
		t.Errorf("%s: GetFeatures size %dx%d, DecodeConfig's %dx%d", name, f.Width, f.Height, cfg.Width, cfg.Height)
	}
	if want.err == nil && want.img.Bounds() != image.Rect(0, 0, f.Width, f.Height) && (f.Width != 0 && f.Height != 0) {
		t.Errorf("%s: GetFeatures size %dx%d, jpeg.Decode's bounds %v", name, f.Width, f.Height, want.img.Bounds())
	}
	if !whole {
		return
	}
	cs := f.ColorSpace
	if cs == jpegdec.ColorYCCK {
		cs = jpegdec.ColorCMYK
	}
	if model := modelSpace[cfg.ColorModel]; cs != model {
		t.Errorf("%s: GetFeatures colour space %v, DecodeConfig's model is %v's", name, f.ColorSpace, model)
	}
	r, ok := f.Ratio()
	if want.err == nil {
		if got := colorOf(want.img); cs != got {
			t.Errorf("%s: GetFeatures colour space %v, jpeg.Decode returns %T", name, f.ColorSpace, want.img)
		}
		m, isYCC := want.img.(*image.YCbCr)
		switch {
		case ok != (isYCC && !f.Flex):
			t.Errorf("%s: Ratio ok %v, flex %v, jpeg.Decode returns %T", name, ok, f.Flex, want.img)
		case ok && r != m.SubsampleRatio:
			t.Errorf("%s: Ratio %v, jpeg.Decode's %v", name, r, m.SubsampleRatio)
		case isYCC && f.Flex && m.SubsampleRatio != image.YCbCrSubsampleRatio444:
			t.Errorf("%s: Flex, jpeg.Decode's ratio %v", name, m.SubsampleRatio)
		}
	}
	if !ok && r != 0 {
		t.Errorf("%s: Ratio %v with ok false", name, r)
	}
	fr := findFrame(data)
	if fr == nil {
		t.Errorf("%s: GetFeatures found a frame, the segments none", name)
		return
	}
	if f.Components != fr.n || f.Factors != fr.factors || f.Progressive != (fr.marker == 0xc2) || f.RestartInterval != fr.ri {
		t.Errorf("%s: GetFeatures %+v, the segments say %d components, factors %v, SOF %#x, DRI %d", name, f, fr.n, fr.factors, fr.marker, fr.ri)
	}
}

// TestFeatures checks GetFeatures on inputs that the corpus lacks: every
// truncation of small files (a failure is jpeg.Decode's), a frame without
// SOF, and a late APP14 segment (the colour space at the first SOS).
func TestFeatures(t *testing.T) {
	for _, f := range []string{
		"../testdata/corpus/photo7x5_420_prog.jpeg",
		"../testdata/corpus/photo2x3_grayrst.jpeg",
		"../testdata/corpus/photo17x15_rgb.jpeg",
		"../testdata/video-001.cmyk.jpeg",
	} {
		data := readFile(t, f)
		d := new(jpegdec.Decoder)
		for n := range len(data) + 1 {
			d.ResetBytes(data[:n])
			checkFeatures(t, d, filepath.Base(f)+"/"+string(rune('0'+n%10)), data[:n], oracle(data[:n]), false)
		}
	}

	// Each colour space, YCCK from the variant of a CMYK file.
	for _, c := range []struct {
		file string
		ycck bool
		want jpegdec.ColorSpace
	}{
		{"../testdata/video-005.gray.jpeg", false, jpegdec.ColorGray},
		{"../testdata/video-001.q50.411.jpeg", false, jpegdec.ColorYCbCr},
		{"../testdata/video-001.rgb.jpeg", false, jpegdec.ColorRGB},
		{"../testdata/corpus/photo17x15_rgb.jpeg", false, jpegdec.ColorRGB},
		{"../testdata/video-001.cmyk.jpeg", false, jpegdec.ColorCMYK},
		{"../testdata/video-001.cmyk.jpeg", true, jpegdec.ColorYCCK},
	} {
		ins := variants(filepath.Base(c.file), readFile(t, c.file))
		in := ins[0]
		if c.ycck {
			in = ins[1]
		}
		d, _ := jpegdec.NewDecoderBytes(in.data, nil)
		if f, err := d.GetFeatures(); err != nil || f.ColorSpace != c.want {
			t.Errorf("%s: GetFeatures colour space %v, %v; want %v", in.name, f.ColorSpace, err, c.want)
		}
	}

	// SOI, DHT and SOS without a frame fail as jpeg.Decode does.
	noSOF := []byte("\xff\xd8\xff\xc4\x00\x14\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\xff\xda\x00\x08\x01\x01\x00\x00\x3f\x00")
	d, _ := jpegdec.NewDecoderBytes(noSOF, nil)
	_, err := d.GetFeatures()
	want := oracle(noSOF)
	if !sameError(err, want.err) || err == nil || err.Error() != "invalid JPEG format: missing SOF marker" {
		t.Errorf("no SOF: GetFeatures error %v, jpeg.Decode's %v", err, want.err)
	}

	// An Adobe APP14 segment with transform 0 after the first scan makes
	// a YCbCr frame RGB: GetFeatures says YCbCr, jpeg.Decode returns an
	// *image.RGBA, and so do the decodes.
	ycc := readFile(t, "../testdata/video-001.q50.422.jpeg")
	eoi := len(ycc) - 2
	late := slices.Concat(ycc[:eoi],
		[]byte("\xff\xe0\x00\x07JFXX\x00"),
		[]byte("\xff\xee\x00\x0eAdobe\x00\x64\x00\x00\x00\x00\x00"), ycc[eoi:])
	d, _ = jpegdec.NewDecoderBytes(late, nil)
	f, err := d.GetFeatures()
	if err != nil || f.ColorSpace != jpegdec.ColorYCbCr {
		t.Errorf("late APP14: GetFeatures %v, %v; want YCbCr", f.ColorSpace, err)
	}
	want = oracle(late)
	if _, ok := want.img.(*image.RGBA); !ok {
		t.Fatalf("late APP14: jpeg.Decode returns %v, want an *image.RGBA", want)
	}
	checkCalls(t, d, "late APP14", want, &decoderState{native: dirtyLike(oracle(ycc).img, 4096, 0xa5)})
}

// TestColorSpaceValues checks that ColorSpace has the values of the
// internal decoder's colour spaces, which GetFeatures converts, and
// their names.
func TestColorSpaceValues(t *testing.T) {
	for _, c := range []struct {
		cs   jpegdec.ColorSpace
		x    uint8
		name string
	}{
		{jpegdec.ColorGray, core.XColorGray, "Gray"},
		{jpegdec.ColorYCbCr, core.XColorYCbCr, "YCbCr"},
		{jpegdec.ColorRGB, core.XColorRGB, "RGB"},
		{jpegdec.ColorCMYK, core.XColorCMYK, "CMYK"},
		{jpegdec.ColorYCCK, core.XColorYCCK, "YCCK"},
	} {
		if uint8(c.cs) != c.x {
			t.Errorf("%s = %d, the internal value is %d", c.name, c.cs, c.x)
		}
		if s := c.cs.String(); s != c.name {
			t.Errorf("ColorSpace(%d).String() = %q, want %q", c.cs, s, c.name)
		}
	}
	if s := jpegdec.ColorSpace(0).String(); s != "ColorSpace(0)" {
		t.Errorf("ColorSpace(0).String() = %q", s)
	}
}

// failReader fails the test if it is read.
type failReader struct{ t *testing.T }

func (r failReader) Read([]byte) (int, error) {
	r.t.Error("the reader was read")
	return 0, io.EOF
}

// TestOptions checks the option errors: they match ErrOptions, name the
// field, and come before the input is read.
func TestOptions(t *testing.T) {
	data := readFile(t, "../testdata/video-001.jpeg")
	for _, c := range []struct {
		o    jpegdec.Options
		text string
	}{
		{jpegdec.Options{Limits: jpegdec.Limits{MaxPixels: -1}}, "jpegdec: invalid options: Limits.MaxPixels is negative (-1)"},
		{jpegdec.Options{Limits: jpegdec.Limits{MaxMemory: -5}}, "jpegdec: invalid options: Limits.MaxMemory is negative (-5)"},
		{jpegdec.Options{Upsampling: jpegdec.Fancy}, "jpegdec: invalid options: Upsampling Fancy is not implemented yet"},
		{jpegdec.Options{Upsampling: 7, UseThreads: true}, "jpegdec: invalid options: Upsampling(7) is not a valid value"},
	} {
		check := func(call string, err error) {
			t.Helper()
			if !errors.Is(err, jpegdec.ErrOptions) || err.Error() != c.text {
				t.Errorf("%+v: %s error %v, want %q matching ErrOptions", c.o, call, err, c.text)
			}
		}
		d, err := jpegdec.NewDecoder(failReader{t}, &c.o)
		check("NewDecoder", err)
		if d != nil {
			t.Errorf("NewDecoder returned a Decoder with its error")
		}
		d, err = jpegdec.NewDecoderBytes(data, &c.o)
		check("NewDecoderBytes", err)
		if d != nil {
			t.Errorf("NewDecoderBytes returned a Decoder with its error")
		}
		_, err = jpegdec.Decode(failReader{t}, &c.o)
		check("Decode", err)
		_, err = jpegdec.DecodeContext(context.Background(), failReader{t}, &c.o)
		check("DecodeContext", err)
		_, err = jpegdec.DecodeInto(failReader{t}, nil, &c.o)
		check("DecodeInto", err)
		_, err = jpegdec.DecodeIntoContext(context.Background(), failReader{t}, nil, &c.o)
		check("DecodeIntoContext", err)
		_, err = jpegdec.DecodeIntoNative(failReader{t}, nil, &c.o)
		check("DecodeIntoNative", err)
		_, err = jpegdec.DecodeIntoNativeContext(context.Background(), failReader{t}, nil, &c.o)
		check("DecodeIntoNativeContext", err)
	}
	// Valid options, nil included, change no result.
	want := oracle(data)
	for _, o := range []*jpegdec.Options{nil, {}, {UseThreads: true}, {Limits: jpegdec.Limits{MaxPixels: 1 << 40, MaxMemory: 1 << 40}}} {
		d, err := jpegdec.NewDecoderBytes(data, o)
		if err != nil {
			t.Fatalf("%+v: %v", o, err)
		}
		if msg := diff(call(d.Decode), want); msg != "" {
			t.Errorf("%+v: Decode: %s", o, msg)
		}
	}
}

// TestLimitError checks *LimitError's text, its match of ErrLimit, and
// that it is what the decodes return at a limit.
func TestLimitError(t *testing.T) {
	e := &jpegdec.LimitError{Limit: "MaxPixels", Value: 1200, Max: 1199}
	if got, want := e.Error(), "jpegdec: MaxPixels limit exceeded (1200 > 1199)"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if !errors.Is(e, jpegdec.ErrLimit) || errors.Is(e, jpegdec.ErrOptions) || errors.Is(e, io.EOF) {
		t.Error("errors.Is: *LimitError must match ErrLimit and nothing else")
	}
	if jpegdec.ErrLimit.Error() != "jpegdec: limit exceeded" || jpegdec.ErrOptions.Error() != "jpegdec: invalid options" {
		t.Error("ErrLimit or ErrOptions has another text")
	}
}

// errAfter returns the bytes of data and then err (or err with the last
// bytes when with is set).
type errAfter struct {
	data []byte
	err  error
	with bool
}

func (r *errAfter) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if r.with && len(r.data) == 0 {
		return n, r.err
	}
	return n, nil
}

// panicAfter returns data, then panics.
type panicAfter struct{ data []byte }

func (r *panicAfter) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		panic("panicAfter")
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestInput checks the input of a Decoder: readers of every shape give
// the results of bytes; an error of the reader is returned by NewDecoder
// and Reset, and by every call after Reset until the next input, even
// where jpeg.Decode would not have read it; the zero Decoder; a panic of
// the reader in Reset; Reset keeps the options; and NewDecoderBytes never
// writes its input.
func TestInput(t *testing.T) {
	data := readFile(t, "../testdata/video-001.progressive.jpeg")
	want := oracle(data)
	for _, c := range []struct {
		name string
		r    func() io.Reader
	}{
		{"one byte", func() io.Reader { return iotest.OneByteReader(bytes.NewReader(data)) }},
		{"half", func() io.Reader { return iotest.HalfReader(bytes.NewReader(data)) }},
		{"data and EOF", func() io.Reader { return iotest.DataErrReader(bytes.NewReader(data)) }},
		{"no Len", func() io.Reader { return io.MultiReader(bytes.NewReader(data[:100]), bytes.NewReader(data[100:])) }},
		{"strings", func() io.Reader { return strings.NewReader(string(data)) }},
	} {
		d, err := jpegdec.NewDecoder(c.r(), nil)
		if err != nil {
			t.Fatalf("%s: NewDecoder: %v", c.name, err)
		}
		if msg := diff(call(d.Decode), want); msg != "" {
			t.Errorf("%s: %s", c.name, msg)
		}
		if err := d.Reset(c.r()); err != nil {
			t.Fatalf("%s: Reset: %v", c.name, err)
		}
		if msg := diff(call(d.Decode), want); msg != "" {
			t.Errorf("%s: after Reset: %s", c.name, msg)
		}
	}

	// A read error after the whole file: jpeg.Decode stops at EOI and
	// succeeds, the Decoder cannot know that and fails.
	readErr := errors.New("read error")
	if _, err := jpegdec.NewDecoder(&errAfter{data: data, err: readErr}, nil); err != readErr {
		t.Errorf("NewDecoder: error %v, want %v", err, readErr)
	}
	if _, err := jpegdec.NewDecoder(&errAfter{data: data, err: readErr, with: true}, nil); err != readErr {
		t.Errorf("NewDecoder (error with the last bytes): error %v, want %v", err, readErr)
	}
	if _, err := jpegdec.Decode(&errAfter{data: data, err: readErr}, nil); err != readErr {
		t.Errorf("Decode: error %v, want %v", err, readErr)
	}
	d, err := jpegdec.NewDecoderBytes(data, &jpegdec.Options{Limits: jpegdec.Limits{MaxPixels: 100}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Reset(&errAfter{data: data[:1000], err: readErr}); err != readErr {
		t.Errorf("Reset: error %v, want %v", err, readErr)
	}
	if _, err := d.GetFeatures(); err != readErr {
		t.Errorf("GetFeatures after a failed Reset: %v, want %v", err, readErr)
	}
	for _, r := range []result{
		call(d.Decode),
		call(func() (image.Image, error) { return d.DecodeContext(context.Background()) }),
		call(func() (image.Image, error) { return d.DecodeIntoNative(nil) }),
		call(func() (*image.NRGBA, error) { return d.DecodeInto(nil) }),
		call(func() (*image.RGBA, error) { return d.DecodeIntoRGBA(nil) }),
	} {
		if r.err != readErr || r.img != nil {
			t.Errorf("a decode after a failed Reset: %v, want %v", r, readErr)
		}
	}
	// A done ctx comes first, before Reset's error.
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for _, r := range []result{
		call(func() (image.Image, error) { return d.DecodeContext(done) }),
		call(func() (image.Image, error) { return d.DecodeIntoNativeContext(done, nil) }),
		call(func() (*image.NRGBA, error) { return d.DecodeIntoContext(done, nil) }),
		call(func() (*image.RGBA, error) { return d.DecodeIntoRGBAContext(done, nil) }),
	} {
		if r.err != context.Canceled || r.img != nil {
			t.Errorf("a decode with a done ctx after a failed Reset: %v, want %v", r, context.Canceled)
		}
	}
	// The options stay: MaxPixels 100.
	d.ResetBytes(data)
	if _, err := d.Decode(); !errors.Is(err, jpegdec.ErrLimit) {
		t.Errorf("Decode after ResetBytes: %v, want the limit of the options", err)
	}
	if err := d.Reset(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Decode(); !errors.Is(err, jpegdec.ErrLimit) {
		t.Errorf("Decode after Reset: %v, want the limit of the options", err)
	}

	// The zero Decoder has an empty input, and takes others.
	var z jpegdec.Decoder
	if msg := diff(call(z.Decode), oracle(nil)); msg != "" {
		t.Errorf("zero Decoder: %s", msg)
	}
	if _, err := z.GetFeatures(); !sameError(err, oracle(nil).err) {
		t.Errorf("zero Decoder: GetFeatures error %v, want %v", err, oracle(nil).err)
	}
	var z2 jpegdec.Decoder
	z2.ResetBytes(data)
	if msg := diff(call(z2.Decode), want); msg != "" {
		t.Errorf("zero Decoder after ResetBytes: %s", msg)
	}
	var z3 jpegdec.Decoder
	if err := z3.Reset(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if msg := diff(call(z3.Decode), want); msg != "" {
		t.Errorf("zero Decoder after Reset: %s", msg)
	}

	// A reader that panics after it has returned bytes, which Reset reads
	// into the memory that holds the current input: the Decoder is left
	// with an empty input, not a mix of the two.
	d, _ = jpegdec.NewDecoder(bytes.NewReader(data), nil)
	func() {
		defer func() { recover() }()
		d.Reset(&panicAfter{data: bytes.Repeat([]byte{0xff}, 100)})
		t.Error("Reset: the reader's panic did not reach the caller")
	}()
	if msg := diff(call(d.Decode), oracle(nil)); msg != "" {
		t.Errorf("after a panic in Reset: %s", msg)
	}
	if _, err := d.GetFeatures(); !sameError(err, oracle(nil).err) {
		t.Errorf("after a panic in Reset: GetFeatures error %v, want %v", err, oracle(nil).err)
	}
	if err := d.Reset(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if msg := diff(call(d.Decode), want); msg != "" {
		t.Errorf("Reset after a panic in Reset: %s", msg)
	}

	// GetFeatures follows the input.
	gray := readFile(t, "../testdata/video-005.gray.jpeg")
	d, _ = jpegdec.NewDecoderBytes(data, nil)
	if f, _ := d.GetFeatures(); f.ColorSpace != jpegdec.ColorYCbCr {
		t.Fatalf("GetFeatures: %v", f.ColorSpace)
	}
	d.ResetBytes(gray)
	if f, _ := d.GetFeatures(); f.ColorSpace != jpegdec.ColorGray {
		t.Errorf("GetFeatures after ResetBytes: %v, want Gray", f.ColorSpace)
	}
	if err := d.Reset(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if f, _ := d.GetFeatures(); f.ColorSpace != jpegdec.ColorYCbCr {
		t.Errorf("GetFeatures after Reset: %v, want YCbCr", f.ColorSpace)
	}
}

// TestFeaturesRatio checks Ratio on Features built by hand: every ratio
// of image.YCbCrSubsampleRatio from Y's factors over Cb's, and (0, false)
// for the other colour spaces, flex factors, and factors that no frame
// has.
func TestFeaturesRatio(t *testing.T) {
	ycc := func(y, c [2]uint8) jpegdec.Features {
		return jpegdec.Features{Width: 8, Height: 8, Components: 3, ColorSpace: jpegdec.ColorYCbCr, Factors: [4][2]uint8{y, c, c}}
	}
	flex := ycc([2]uint8{2, 2}, [2]uint8{1, 1})
	flex.Flex = true
	rgb := ycc([2]uint8{2, 2}, [2]uint8{1, 1})
	rgb.ColorSpace = jpegdec.ColorRGB
	for _, c := range []struct {
		f    jpegdec.Features
		want image.YCbCrSubsampleRatio
		ok   bool
	}{
		{ycc([2]uint8{1, 1}, [2]uint8{1, 1}), image.YCbCrSubsampleRatio444, true},
		{ycc([2]uint8{2, 2}, [2]uint8{2, 2}), image.YCbCrSubsampleRatio444, true},
		{ycc([2]uint8{1, 2}, [2]uint8{1, 1}), image.YCbCrSubsampleRatio440, true},
		{ycc([2]uint8{2, 1}, [2]uint8{1, 1}), image.YCbCrSubsampleRatio422, true},
		{ycc([2]uint8{2, 2}, [2]uint8{1, 1}), image.YCbCrSubsampleRatio420, true},
		{ycc([2]uint8{4, 1}, [2]uint8{1, 1}), image.YCbCrSubsampleRatio411, true},
		{ycc([2]uint8{4, 2}, [2]uint8{1, 1}), image.YCbCrSubsampleRatio410, true},
		{ycc([2]uint8{3, 1}, [2]uint8{1, 1}), 0, false},
		{ycc([2]uint8{1, 1}, [2]uint8{0, 0}), 0, false},
		{flex, 0, false},
		{rgb, 0, false},
		{jpegdec.Features{Components: 1, ColorSpace: jpegdec.ColorGray, Factors: [4][2]uint8{{1, 1}}}, 0, false},
		{jpegdec.Features{Components: 4, ColorSpace: jpegdec.ColorCMYK, Factors: [4][2]uint8{{1, 1}, {1, 1}, {1, 1}, {1, 1}}}, 0, false},
		{jpegdec.Features{}, 0, false},
	} {
		if r, ok := c.f.Ratio(); r != c.want || ok != c.ok {
			t.Errorf("%+v: Ratio() = %v, %v; want %v, %v", c.f, r, ok, c.want, c.ok)
		}
	}
}
