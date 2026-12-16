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

package jpeg_test

// Tests of this package's own code: the aliases, the wrappers, the
// constant it re-exports from internal/jpeg (where the decoder, the
// encoder and their tests against image/jpeg are) and the registration of
// the "jpeg" format. This test binary links image/jpeg too
// (example_test.go), and both packages register "jpeg", so
// TestRegistered cannot tell which decoder image.Decode used:
// internal/registertest checks the registration in a binary without
// image/jpeg.

import (
	"bufio"
	"bytes"
	"errors"
	"image"
	"image/color"
	"io"
	"os"
	"reflect"
	"testing"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
)

// The API of image/jpeg, with the same signatures (compile-time).
var (
	_ func(io.Reader) (image.Image, error)              = jpeg.Decode
	_ func(io.Reader) (image.Config, error)             = jpeg.DecodeConfig
	_ func(io.Writer, image.Image, *jpeg.Options) error = jpeg.Encode
	_ int                                               = jpeg.DefaultQuality
	_ error                                             = jpeg.FormatError("")
	_ error                                             = jpeg.UnsupportedError("")
	_ string                                            = string(jpeg.FormatError(""))
	_ string                                            = string(jpeg.UnsupportedError(""))
	_ jpeg.Reader                                       = (*bufio.Reader)(nil)
	_                                                   = jpeg.Options{Quality: 1}
)

func facadeReadFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestWrappers checks that Decode, DecodeConfig and Encode give the
// results of the functions they wrap.
func TestWrappers(t *testing.T) {
	for _, f := range []string{
		"video-001.jpeg",
		"video-001.progressive.jpeg",
		"video-001.restart2.jpeg",
		"video-001.q50.422.jpeg",
		"video-005.gray.jpeg",
		"video-001.cmyk.jpeg",
		"video-001.rgb.jpeg",
	} {
		data := facadeReadFile(t, "../testdata/"+f)
		m, err := jpeg.Decode(bytes.NewReader(data))
		want, wantErr := core.Decode(bytes.NewReader(data))
		if err != nil || wantErr != nil {
			t.Fatalf("%s: Decode: %v, internal/jpeg: %v", f, err, wantErr)
		}
		if !reflect.DeepEqual(m, want) {
			t.Errorf("%s: Decode differs from internal/jpeg's", f)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
		wantCfg, wantErr := core.DecodeConfig(bytes.NewReader(data))
		if err != nil || wantErr != nil || cfg != wantCfg {
			t.Errorf("%s: DecodeConfig: %+v, %v; internal/jpeg: %+v, %v", f, cfg, err, wantCfg, wantErr)
		}
		for _, o := range []*jpeg.Options{nil, {Quality: 1}, {Quality: 90}, {Quality: 100}} {
			var got, want bytes.Buffer
			err := jpeg.Encode(&got, m, o)
			wantErr := core.Encode(&want, m, (*core.Options)(o))
			if err != nil || wantErr != nil || !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Errorf("%s: Encode with %+v: %d bytes, %v; internal/jpeg: %d bytes, %v", f, o, got.Len(), err, want.Len(), wantErr)
			}
		}
	}
}

// TestTypes checks where the exported types are declared: Options and
// Reader in this package, as in image/jpeg, so that go doc shows their
// field and methods, and the error types in internal/jpeg, whose errors
// Decode returns (aliases).
func TestTypes(t *testing.T) {
	const facade = "github.com/lEx0/go-jpeg-turbo/jpeg"
	const codec = "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
	for _, c := range []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[jpeg.Options](), facade},
		{reflect.TypeFor[jpeg.Reader](), facade},
		{reflect.TypeFor[jpeg.FormatError](), codec},
		{reflect.TypeFor[jpeg.UnsupportedError](), codec},
	} {
		if got := c.typ.PkgPath(); got != c.want {
			t.Errorf("%v is declared in %s, want %s", c.typ, got, c.want)
		}
	}
}

// TestDefaultQuality checks that DefaultQuality, which this package
// writes out for its documentation, is internal/jpeg's, which Encode
// uses for nil options.
func TestDefaultQuality(t *testing.T) {
	if jpeg.DefaultQuality != core.DefaultQuality {
		t.Fatalf("DefaultQuality %d, internal/jpeg's %d", jpeg.DefaultQuality, core.DefaultQuality)
	}
	m := image.NewGray(image.Rect(0, 0, 33, 17))
	for i := range m.Pix {
		m.Pix[i] = uint8(i * 7)
	}
	var withNil, withDefault bytes.Buffer
	if err := jpeg.Encode(&withNil, m, nil); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&withDefault, m, &jpeg.Options{Quality: jpeg.DefaultQuality}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(withNil.Bytes(), withDefault.Bytes()) {
		t.Error("Encode with nil options differs from Encode with Quality DefaultQuality")
	}
}

// TestRegistered checks that image.Decode and image.DecodeConfig find a
// decoder for JPEG data (this package's, or image/jpeg's when both are
// linked in) and that the results are this package's.
func TestRegistered(t *testing.T) {
	data := facadeReadFile(t, "../testdata/video-001.jpeg")
	m, name, err := image.Decode(bytes.NewReader(data))
	if err != nil || name != "jpeg" {
		t.Fatalf("image.Decode: %v, %q", err, name)
	}
	want, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m, want) {
		t.Error("image.Decode differs from Decode")
	}
	cfg, name, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || name != "jpeg" {
		t.Fatalf("image.DecodeConfig: %v, %q", err, name)
	}
	if wantCfg, _ := jpeg.DecodeConfig(bytes.NewReader(data)); cfg != wantCfg {
		t.Errorf("image.DecodeConfig: %+v, want %+v", cfg, wantCfg)
	}
}

// failWriter fails every Write with err.
type failWriter struct{ err error }

func (w failWriter) Write([]byte) (int, error) { return 0, w.err }

// TestWrapperErrors checks that the errors of Decode, DecodeConfig and
// Encode keep their dynamic types and values through the wrappers: the
// FormatError and UnsupportedError of this package (aliases of
// internal/jpeg's), including the package-level error variables of the
// decoder, io.ErrUnexpectedEOF, and the writer's own error.
func TestWrapperErrors(t *testing.T) {
	photo := facadeReadFile(t, "../testdata/video-001.jpeg")
	for _, c := range []struct {
		name string
		data []byte
		want error // as the error Decode returns: type and value
	}{
		{"not JPEG", []byte("GIF89a"), jpeg.FormatError("missing SOI marker")},
		{"arithmetic coding", facadeReadFile(t, "../testdata/corpus/photo16x16_arith.jpeg"), jpeg.UnsupportedError("unknown marker")},
		{"subsampling", facadeReadFile(t, "../testdata/corpus/photo1x1_311111_opt.jpeg"), jpeg.UnsupportedError("luma/chroma subsampling ratio")},
		{"missing 0xff00", facadeReadFile(t, "../testdata/corpus/photo16x16_412111_prog.jpeg"), jpeg.FormatError("missing 0xff00 sequence")},
		{"cut in the pixels", photo[:len(photo)/2], jpeg.FormatError("short Huffman data")},
		{"cut in the header", photo[:100], io.ErrUnexpectedEOF},
	} {
		_, err := jpeg.Decode(bytes.NewReader(c.data))
		if err != c.want || reflect.TypeOf(err) != reflect.TypeOf(c.want) {
			t.Errorf("%s: Decode error %v (%T), want %v (%T)", c.name, err, err, c.want, c.want)
		}
		_, coreErr := core.Decode(bytes.NewReader(c.data))
		if err != coreErr {
			t.Errorf("%s: Decode error %v (%T), internal/jpeg's %v (%T)", c.name, err, err, coreErr, coreErr)
		}
		var formatErr jpeg.FormatError
		var unsupportedErr jpeg.UnsupportedError
		switch want := c.want.(type) {
		case jpeg.FormatError:
			if !errors.As(err, &formatErr) || formatErr != want {
				t.Errorf("%s: errors.As(%v, *FormatError) = %q", c.name, err, formatErr)
			}
		case jpeg.UnsupportedError:
			if !errors.As(err, &unsupportedErr) || unsupportedErr != want {
				t.Errorf("%s: errors.As(%v, *UnsupportedError) = %q", c.name, err, unsupportedErr)
			}
		}
		_, err = jpeg.DecodeConfig(bytes.NewReader(c.data))
		_, coreErr = core.DecodeConfig(bytes.NewReader(c.data))
		if err != coreErr || reflect.TypeOf(err) != reflect.TypeOf(coreErr) {
			t.Errorf("%s: DecodeConfig error %v (%T), internal/jpeg's %v (%T)", c.name, err, err, coreErr, coreErr)
		}
	}

	// An image too large to encode: image.Uniform's bounds are a billion
	// pixels on each side.
	huge := image.NewUniform(color.Gray{})
	err, coreErr := jpeg.Encode(io.Discard, huge, nil), core.Encode(io.Discard, huge, nil)
	if err == nil || coreErr == nil || err.Error() != coreErr.Error() || reflect.TypeOf(err) != reflect.TypeOf(coreErr) {
		t.Errorf("Encode of a huge image: error %v (%T), internal/jpeg's %v (%T)", err, err, coreErr, coreErr)
	}
	// A failing writer: Encode returns its error.
	werr := errors.New("write failed")
	if err := jpeg.Encode(failWriter{werr}, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != werr {
		t.Errorf("Encode to a failing writer: error %v, want %v", err, werr)
	}
}
