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
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unsafe"

	"github.com/lEx0/go-jpeg-turbo/internal/ctxio"
)

// xInput is a named test input.
type xInput struct {
	name string
	data []byte
}

// xCall runs one call of x in mode on its input, catching a panic as
// decodeOurs does: Decode (xModeNew), DecodeIntoNative(dst), or DecodeInto
// or DecodeIntoRGBA by dst's type (xModePacked: a nil dst is DecodeInto's,
// a typed nil *image.RGBA DecodeIntoRGBA's), with no ctx.
func xCall(x *XDecoder, mode xMode, dst image.Image) (res decodeResult) {
	return xCallCtx(nil, x, mode, dst)
}

// xReset is package jpegdec's Reset: the input of r, read to EOF by
// ctxio.ReadAll under ctx.
func xReset(x *XDecoder, ctx context.Context, r io.Reader) error {
	return x.Reset(func(buf []byte) ([]byte, error) { return ctxio.ReadAll(ctx, r, buf) })
}

// xCallCtx is xCall under ctx.
func xCallCtx(ctx context.Context, x *XDecoder, mode xMode, dst image.Image) (res decodeResult) {
	defer catchPanic(&res)
	switch mode {
	case xModeNew:
		res.img, res.err = x.Decode(ctx)
	case xModeNative:
		res.img, res.err = x.DecodeIntoNative(ctx, dst)
	case xModePacked:
		var m image.Image
		switch d := dst.(type) {
		case *image.RGBA:
			var p *image.RGBA
			if p, res.err = x.DecodeIntoRGBA(ctx, d); p != nil {
				m = p
			}
		case *image.NRGBA:
			var p *image.NRGBA
			if p, res.err = x.DecodeInto(ctx, d); p != nil {
				m = p
			}
		case nil:
			var p *image.NRGBA
			if p, res.err = x.DecodeInto(ctx, nil); p != nil {
				m = p
			}
		default:
			panic(fmt.Sprintf("xCall: packed dst %T", dst))
		}
		if (m == nil) == (res.err == nil) {
			panic(fmt.Sprintf("xCall: image %v with error %v", m, res.err))
		}
		res.img = m
	case xModeFeatures:
		panic("xCall: use Features")
	}
	return res
}

// xModeName names a call for messages.
func xModeName(mode xMode, dst image.Image) string {
	switch mode {
	case xModeNew:
		return "Decode"
	case xModeNative:
		return fmt.Sprintf("DecodeIntoNative(%T)", dst)
	}
	if _, ok := dst.(*image.RGBA); ok {
		return "DecodeIntoRGBA"
	}
	return "DecodeInto"
}

// xCheckCall reports any difference between the call's result and what
// it must be given want, Decode's result: want itself (C-D1), or for a
// packed call draw.Draw's bytes (xDiffPacked). It returns the result.
func xCheckCall(t *testing.T, x *XDecoder, name string, mode xMode, dst image.Image, want decodeResult) decodeResult {
	t.Helper()
	_, rgba := dst.(*image.RGBA)
	got := xCall(x, mode, dst)
	var d string
	if mode == xModePacked {
		d = xDiffPacked(got, want, rgba)
	} else {
		d = diffDecode(got, want)
	}
	if d != "" {
		t.Errorf("%s: %s: %s", name, xModeName(mode, dst), d)
	}
	return got
}

// TestXDecoderCorpus is C-D1 over the corpus, testdata and the bench
// files, with one XDecoder: Decode, DecodeIntoNative with no dst and with
// the result of the file before as dst (another file's image, of any
// type), and DecodeInto and DecodeIntoRGBA into the outputs of the file
// before, against Decode and draw.Draw. The input alternates between
// ResetBytes and Reset.
func TestXDecoderCorpus(t *testing.T) {
	x := NewXDecoder()
	var native image.Image
	var nrgba *image.NRGBA
	var rgba *image.RGBA
	for i, f := range corpusFiles(t) {
		data := readFile(t, f)
		name := filepath.Base(f)
		want := decodeOurs(bytes.NewReader(data))
		if i%2 == 0 {
			x.ResetBytes(data)
		} else if err := xReset(x, nil, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		xCheckCall(t, x, name, xModeNew, nil, want)
		xCheckCall(t, x, name, xModeNative, nil, want)
		if got := xCheckCall(t, x, name, xModeNative, native, want); got.err == nil {
			native = got.img
		}
		if got := xCheckCall(t, x, name, xModePacked, nrgba, want); got.err == nil {
			nrgba = got.img.(*image.NRGBA)
		}
		if got := xCheckCall(t, x, name, xModePacked, rgba, want); got.err == nil {
			rgba = got.img.(*image.RGBA)
		}
		xCheckFeatures(t, x, name, data, want, true)
	}
}

// xSweepFiles returns the small files whose every truncation and 1-byte
// corruption TestXDecoderSweep decodes: progressive ones (C-D1), and a few
// sequential ones of each kind.
func xSweepFiles(tb testing.TB) []string {
	if testing.Short() {
		return []string{
			"../../testdata/corpus/photo7x5_420_prog.jpeg",
			"../../testdata/corpus/photo2x3_grayprog.jpeg",
			"../../testdata/corpus/photo9x17_412111_progrst.jpeg",
			"../../testdata/corpus/photo8x8_rgbprog.jpeg",
			"../../testdata/corpus/photo7x5_410_base.jpeg",
			"../../testdata/corpus/photo17x15_gray.jpeg",
		}
	}
	var files []string
	for _, f := range corpusFiles(tb) {
		fi, err := os.Stat(f)
		if err != nil {
			tb.Fatal(err)
		}
		base := filepath.Base(f)
		small := fi.Size() <= 1024
		if small && (strings.Contains(base, "prog") || strings.HasPrefix(base, "photo7x5_")) {
			files = append(files, f)
		}
	}
	return files
}

// TestXDecoderSweep decodes every truncation and every 1-byte corruption
// (three values per byte) of small files, and pgRandomJPEG streams, with
// one XDecoder whose memory each input dirties for the next: every call
// must give Decode's result (C-D1, C-D3), and dst keeps its fields when it
// fails.
func TestXDecoderSweep(t *testing.T) {
	x := NewXDecoder()
	var s xSweep
	files := xSweepFiles(t)
	for _, f := range files {
		data := readFile(t, f)
		name := filepath.Base(f)
		for n := 0; n <= len(data); n++ {
			s.check(t, x, fmt.Sprintf("%s[:%d]", name, n), data[:n])
		}
		b := slices.Clone(data)
		for i := range data {
			for _, v := range [...]byte{data[i] ^ 0xff, data[i] ^ 0x01, 0x00} {
				b[i] = v
				s.check(t, x, fmt.Sprintf("%s[%d]=%#02x", name, i, v), b)
			}
			b[i] = data[i]
		}
	}
	streams := 400
	if testing.Short() {
		streams = 40
	}
	rng := rand.New(rand.NewSource(7))
	for i := range streams {
		s.check(t, x, fmt.Sprintf("pgRandomJPEG#%d", i), pgRandomJPEG(rng, 40, i%2 == 0, i%5 == 0))
	}
	t.Logf("%d files, %d inputs, %d decoded", len(files), s.inputs, s.ok)
}

// xSweep is the state that TestXDecoderSweep carries from input to input:
// the destinations, which the results replace.
type xSweep struct {
	native        image.Image
	nrgba         *image.NRGBA
	inputs, ok    int
	nativeHeaders string
}

func (s *xSweep) check(t *testing.T, x *XDecoder, name string, data []byte) {
	t.Helper()
	s.inputs++
	want := decodeOurs(bytes.NewReader(data))
	if want.err == nil {
		s.ok++
	}
	x.ResetBytes(data)
	xCheckCall(t, x, name, xModeNew, nil, want)

	before := xHeaders(s.native)
	if got := xCheckCall(t, x, name, xModeNative, s.native, want); got.err == nil {
		s.native = got.img
	} else if after := xHeaders(s.native); after != before {
		t.Errorf("%s: DecodeIntoNative failed and changed dst: %s, was %s", name, after, before)
	}

	before = xHeaders(s.nrgba)
	if got := xCheckCall(t, x, name, xModePacked, s.nrgba, want); got.err == nil {
		s.nrgba = got.img.(*image.NRGBA)
	} else if after := xHeaders(s.nrgba); after != before {
		t.Errorf("%s: DecodeInto failed and changed dst: %s, was %s", name, after, before)
	}
	xCheckFeatures(t, x, name, data, want, false)
}

// xHeaders describes m's fields, with each slice as its address, length
// and capacity: what a failed call must leave as it was.
func xHeaders(m any) string {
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

// xColorOf returns the colour space that an image of Decode's type has.
func xColorOf(m image.Image) uint8 {
	switch m.(type) {
	case *image.Gray:
		return XColorGray
	case *image.YCbCr:
		return XColorYCbCr
	case *image.RGBA:
		return XColorRGB
	case *image.CMYK:
		return XColorCMYK
	}
	return 0
}

// xCheckFeatures checks Features on data against want, Decode's result:
// an error is Decode's; otherwise the size is DecodeConfig's, and, when
// whole is set (data is an unchanged corpus file, with no APP0 or APP14
// segment after the first SOS marker), the colour space and ratio are
// those of Decode's image and DecodeConfig's colour model, and the frame
// is what the segments of data say.
func xCheckFeatures(t *testing.T, x *XDecoder, name string, data []byte, want decodeResult, whole bool) {
	t.Helper()
	f, err := x.Features()
	if want.panic != nil {
		return
	}
	if err != nil {
		if !sameError(err, want.err) {
			t.Errorf("%s: Features error %v, Decode's %v", name, err, want.err)
		}
		return
	}
	cfg, cerr := DecodeConfig(bytes.NewReader(data))
	if cerr != nil {
		t.Errorf("%s: Features succeeded, DecodeConfig failed: %v", name, cerr)
		return
	}
	if f.Width != cfg.Width || f.Height != cfg.Height {
		t.Errorf("%s: Features size %dx%d, DecodeConfig's %dx%d", name, f.Width, f.Height, cfg.Width, cfg.Height)
	}
	if !whole {
		return
	}
	var model uint8
	switch cfg.ColorModel {
	case colorGrayModel:
		model = XColorGray
	case colorYCbCrModel:
		model = XColorYCbCr
	case colorRGBAModel:
		model = XColorRGB
	case colorCMYKModel:
		model = XColorCMYK
	}
	cs := f.ColorSpace
	if cs == XColorYCCK {
		cs = XColorCMYK
	}
	if cs != model {
		t.Errorf("%s: Features colour space %d, DecodeConfig's model is %d", name, f.ColorSpace, model)
	}
	if want.err == nil {
		if got := xColorOf(want.img); cs != got {
			t.Errorf("%s: Features colour space %d, Decode returns %T", name, f.ColorSpace, want.img)
		}
		if m, ok := want.img.(*image.YCbCr); ok {
			ratio := f.Ratio
			if f.Flex {
				ratio = image.YCbCrSubsampleRatio444
			}
			if m.SubsampleRatio != ratio {
				t.Errorf("%s: Features ratio %v flex %v, Decode's ratio %v", name, f.Ratio, f.Flex, m.SubsampleRatio)
			}
		}
	}
	sof := xFindSOF(t, data)
	if sof == nil {
		t.Errorf("%s: Features found a frame, the segments none", name)
		return
	}
	var factors [maxComponents][2]uint8
	for i := range sof.ids {
		factors[i] = [2]uint8{sof.hv[i] >> 4, sof.hv[i] & 15}
	}
	if f.Components != len(sof.ids) || f.Factors != factors || f.Progressive != (sof.marker == sof2Marker) || f.RestartInterval != sof.ri {
		t.Errorf("%s: Features %+v, the segments say %d components, factors %v, SOF %#x, DRI %d", name, f, len(sof.ids), factors, sof.marker, sof.ri)
	}
}

// The colour models of DecodeConfig.
var (
	colorGrayModel  = image.NewGray(image.Rect(0, 0, 1, 1)).ColorModel()
	colorYCbCrModel = image.NewYCbCr(image.Rect(0, 0, 1, 1), image.YCbCrSubsampleRatio444).ColorModel()
	colorRGBAModel  = image.NewRGBA(image.Rect(0, 0, 1, 1)).ColorModel()
	colorCMYKModel  = image.NewCMYK(image.Rect(0, 0, 1, 1)).ColorModel()
)

// xSeg is a segment of a well-formed JPEG file: data[start:end] holds its
// marker, its payload and, after an SOS marker, the entropy-coded data up
// to the next marker that is not RST.
type xSeg struct {
	marker     byte
	start, end int
}

// xSegments splits data into segments, as far as it can.
func xSegments(data []byte) []xSeg {
	if len(data) < 2 || data[0] != 0xff || data[1] != soiMarker {
		return nil
	}
	segs := []xSeg{{soiMarker, 0, 2}}
	for i := 2; i+1 < len(data); {
		if data[i] != 0xff {
			return segs
		}
		m := data[i+1]
		switch {
		case m == 0xff: // fill
			i++
			continue
		case m == eoiMarker || rst0Marker <= m && m <= rst7Marker:
			segs = append(segs, xSeg{m, i, i + 2})
			i += 2
			continue
		}
		if i+3 >= len(data) {
			return segs
		}
		end := i + 2 + (int(data[i+2])<<8 | int(data[i+3]))
		if end > len(data) {
			return segs
		}
		if m == sosMarker {
			for end+1 < len(data) && (data[end] != 0xff || data[end+1] == 0 || rst0Marker <= data[end+1] && data[end+1] <= rst7Marker) {
				end++
			}
			if end+1 >= len(data) {
				end = len(data)
			}
		}
		segs = append(segs, xSeg{m, i, end})
		i = end
	}
	return segs
}

// xSOF is the frame of a file as its segments give it.
type xSOF struct {
	marker byte
	w, h   int
	ids    []byte // component identifiers
	hv     []byte // sampling factors as declared
	ri     int    // the restart interval at the first SOS marker
	sosEnd int    // the offset just past the length of the first SOS segment
}

// xFindSOF returns the frame of data, or nil if it has none before its
// first SOS marker.
func xFindSOF(tb testing.TB, data []byte) *xSOF {
	var sof *xSOF
	ri := 0
	for _, s := range xSegments(data) {
		p := data[s.start:s.end]
		switch s.marker {
		case sof0Marker, sof1Marker, sof2Marker:
			if sof != nil || len(p) < 10 {
				return nil
			}
			n := int(p[9])
			if len(p) < 10+3*n {
				return nil
			}
			sof = &xSOF{marker: s.marker, h: int(p[5])<<8 | int(p[6]), w: int(p[7])<<8 | int(p[8])}
			for i := range n {
				sof.ids = append(sof.ids, p[10+3*i])
				sof.hv = append(sof.hv, p[11+3*i])
			}
		case driMarker:
			if len(p) >= 6 {
				ri = int(p[4])<<8 | int(p[5])
			}
		case sosMarker:
			if sof != nil {
				sof.ri, sof.sosEnd = ri, s.start+4
			}
			return sof
		}
	}
	return nil
}

// xDropScans returns data without the SOS segments (and their
// entropy-coded data) that name only component id, or nil if there are
// none, or no other.
func xDropScans(tb testing.TB, data []byte, id byte) []byte {
	var out []byte
	dropped, kept := 0, 0
	segs := xSegments(data)
	if len(segs) == 0 {
		return nil
	}
	for _, s := range segs {
		p := data[s.start:s.end]
		if s.marker == sosMarker && len(p) >= 5 {
			n := int(p[4])
			only := len(p) >= 5+2*n
			for i := range n {
				only = only && p[5+2*i] == id
			}
			if only {
				dropped++
				continue
			}
			kept++
		}
		out = append(out, p...)
	}
	out = append(out, data[segs[len(segs)-1].end:]...)
	if dropped == 0 || kept == 0 {
		return nil
	}
	return out
}

// TestXFeatures checks Features beyond the corpus: truncations (Decode's
// error before the first SOS marker, the whole file's features from just
// past its length on), the inputs without a frame or a scan, flex frames,
// and the limits, which do not apply to it.
func TestXFeatures(t *testing.T) {
	x := NewXDecoder()
	for _, f := range []string{
		"../../testdata/video-001.q50.420.progressive.jpeg",
		"../../testdata/video-001.q50.221122.jpeg",
		"../../testdata/video-001.q50.410.jpeg",
		"../../testdata/video-001.cmyk.jpeg",
		"../../testdata/video-001.restart2.jpeg",
		"../../testdata/video-005.gray.q50.2x2.jpeg",
		"../../testdata/corpus/photo17x15_rgb.jpeg",
		"../../testdata/corpus/video150x103_412111_progrst.jpeg",
		"../../testdata/corpus/photo9x17_141211_base.jpeg",
	} {
		data := readFile(t, f)
		name := filepath.Base(f)
		sof := xFindSOF(t, data)
		if sof == nil {
			t.Fatalf("%s: no frame", name)
		}
		x.ResetBytes(data)
		whole, err := x.Features()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for n := 0; n <= len(data) && n <= sof.sosEnd+64; n++ {
			x.ResetBytes(data[:n])
			got, err := x.Features()
			if n < sof.sosEnd {
				if _, derr := Decode(bytes.NewReader(data[:n])); err == nil || !sameError(err, derr) {
					t.Errorf("%s[:%d]: Features %+v, %v; Decode's error %v", name, n, got, err, derr)
				}
			} else if err != nil || got != whole {
				t.Errorf("%s[:%d]: Features %+v, %v; want %+v", name, n, got, err, whole)
			}
		}
	}

	// Flex frames: Cb and Cr sampled differently, Y below the maximum.
	for _, tc := range []struct {
		file string
		flex bool
	}{
		{"../../testdata/corpus/photo17x15_412111_base.jpeg", true},
		{"../../testdata/corpus/photo17x15_121121_base.jpeg", true},
		{"../../testdata/corpus/photo17x15_420_base.jpeg", false},
		{"../../testdata/corpus/photo17x15_411_base.jpeg", false},
	} {
		x.ResetBytes(readFile(t, tc.file))
		f, err := x.Features()
		if err != nil {
			t.Fatalf("%s: %v", tc.file, err)
		}
		if f.Flex != tc.flex {
			t.Errorf("%s: Flex %v, want %v", filepath.Base(tc.file), f.Flex, tc.flex)
		}
	}

	// Four components: YCCK for an Adobe transform other than 0 at the
	// first SOS marker, CMYK otherwise (with no APP14 segment, Decode
	// fails, unless one comes later).
	cmyk := readFile(t, "../../testdata/video-001.cmyk.jpeg")
	adobe := bytes.Index(cmyk, []byte("Adobe")) + 11
	for _, tc := range []struct {
		transform int // -1: no APP14 segment
		want      uint8
	}{{0, XColorCMYK}, {1, XColorYCCK}, {2, XColorYCCK}, {-1, XColorCMYK}} {
		data := slices.Clone(cmyk)
		if tc.transform < 0 {
			data = xWithout(data, app14Marker)
		} else {
			data[adobe] = byte(tc.transform)
		}
		x.ResetBytes(data)
		if f, err := x.Features(); err != nil || f.ColorSpace != tc.want {
			t.Errorf("transform %d: colour space %d, %v; want %d", tc.transform, f.ColorSpace, err, tc.want)
		}
	}

	// No frame before the scan: "missing SOF marker", as Decode and
	// DecodeConfig; no scan: Decode's error.
	sos := []byte{0xff, 0xda, 0x00, 0x08, 0x01, 0x01, 0x00, 0x00, 0x3f, 0x00}
	dht := append([]byte{0xff, 0xc4, 0x00, 0x14, 0x00, 0x01}, make([]byte, 16)...)
	sof := []byte{0xff, 0xc0, 0x00, 0x0b, 0x08, 0x00, 0x10, 0x00, 0x10, 0x01, 0x01, 0x11, 0x00}
	soi, eoi := []byte{0xff, 0xd8}, []byte{0xff, 0xd9}
	for _, in := range []xInput{
		{"SOS before SOF", slices.Concat(soi, sos, eoi)},
		{"DHT SOS before SOF", slices.Concat(soi, dht, sos, eoi)},
		{"SOF EOI", slices.Concat(soi, sof, eoi)},
		{"SOF", slices.Concat(soi, sof)},
		{"empty", nil},
	} {
		x.ResetBytes(in.data)
		_, err := x.Features()
		_, derr := Decode(bytes.NewReader(in.data))
		if err == nil || !sameError(err, derr) {
			t.Errorf("%s: Features error %v, Decode's %v", in.name, err, derr)
		}
	}
	x.ResetBytes(slices.Concat(soi, sos, eoi))
	if _, err := x.Features(); err != FormatError("missing SOF marker") {
		t.Errorf("SOS before SOF: Features error %v", err)
	}

	// The limits bound allocations, and Features allocates none.
	data := readFile(t, "../../testdata/video-001.q50.420.progressive.jpeg")
	x.ResetBytes(data)
	x.SetLimits(XLimits{MaxPixels: 1, MaxMemory: 1})
	if _, err := x.Features(); err != nil {
		t.Errorf("Features with limits: %v", err)
	}
	if _, err := x.Decode(nil); !errors.As(err, new(*XLimitError)) {
		t.Errorf("Decode with limits: %v", err)
	}
}

// xTestEstimate returns what MaxPixels and MaxMemory count for data, as
// the frame's segments give it (see XLimits), for an image predicted to
// be pred, as four bytes per pixel if packed.
func xTestEstimate(tb testing.TB, data []byte, pred uint8, packed bool) (pixels, memory int64) {
	tb.Helper()
	sof := xFindSOF(tb, data)
	if sof == nil {
		tb.Fatal("no frame")
	}
	w, h, n := int64(sof.w), int64(sof.h), len(sof.ids)
	hs, vs := make([]int64, n), make([]int64, n)
	var maxH, maxV int64 = 1, 1
	for i := range n {
		hs[i], vs[i] = int64(sof.hv[i]>>4), int64(sof.hv[i]&15)
		if n == 1 {
			hs[i], vs[i] = 1, 1
		}
		maxH, maxV = max(maxH, hs[i]), max(maxV, vs[i])
	}
	mxx, myy := (w+8*maxH-1)/(8*maxH), (h+8*maxV-1)/(8*maxV)
	if w == 0 || h == 0 {
		// The image has no planes.
	} else if n == 1 {
		memory = 64 * mxx * myy
	} else {
		yw, yh := 8*maxH*mxx, 8*maxV*myy
		cw, ch := yw, yh // flex: 4:4:4
		hr, vr := maxH/hs[1], maxV/vs[1]
		standard := hs[1] == hs[2] && vs[1] == vs[2] && hs[0] == maxH && vs[0] == maxV &&
			slices.Contains([]int64{0x11, 0x12, 0x21, 0x22, 0x41, 0x42}, hr<<4|vr)
		if standard {
			cw, ch = (yw+hr-1)/hr, (yh+vr-1)/vr
		}
		memory = yw*yh + 2*cw*ch
	}
	if n == 4 {
		memory += 64 * hs[3] * mxx * vs[3] * myy
	}
	if sof.marker == sof2Marker {
		for i := range n {
			memory += 264 * mxx * myy * hs[i] * vs[i]
		}
	}
	if packed || pred == XColorRGB || pred == XColorCMYK || pred == XColorYCCK {
		memory += 4 * w * h
	}
	return w * h, memory
}

// xLimitFiles are frames of every kind for the limits.
var xLimitFiles = []string{
	"../../testdata/video-001.q50.420.progressive.jpeg",
	"../../testdata/video-001.q50.444.jpeg",
	"../../testdata/video-001.q50.411.progressive.jpeg",
	"../../testdata/video-001.q50.410.jpeg",
	"../../testdata/video-001.q50.440.progressive.jpeg",
	"../../testdata/video-001.q50.221122.jpeg",
	"../../testdata/video-001.cmyk.jpeg",
	"../../testdata/corpus/video001cmyk_scans21.jpeg",
	"../../testdata/video-005.gray.q50.2x2.progressive.jpeg",
	"../../testdata/video-005.gray.jpeg",
	"../../testdata/corpus/photo17x15_rgbprog.jpeg",
	"../../testdata/corpus/photo17x15_rgb420.jpeg",
	"../../testdata/corpus/video150x103_412111_prog.jpeg",
	"../../testdata/corpus/photo1x1_420_prog.jpeg",
	"../../testdata/bench/photo-960x1280-q92-422-rst.jpg",
}

// TestXLimits is C-D4: below a limit, *XLimitError with the count; at the
// limit and above it, Decode's result; in every mode. The inputs are
// xLimitFiles (the corpus without -short) and a YCbCr frame that an APP0
// and an APP14 segment after its first scan make RGB, whose *image.RGBA
// the limit counts at the end (lateRGBCheck).
func TestXLimits(t *testing.T) {
	files := xLimitFiles
	if !testing.Short() {
		files = corpusFiles(t)
	}
	type input struct {
		name string
		data []byte
	}
	var ins []input
	for _, f := range files {
		ins = append(ins, input{filepath.Base(f), readFile(t, f)})
	}
	prog := readFile(t, "../../testdata/video-001.q50.420.progressive.jpeg")
	sos := bytes.Index(prog, []byte{0xff, sosMarker})
	sos2 := sos + 2 + bytes.Index(prog[sos+2:], []byte{0xff, sosMarker})
	ins = append(ins, input{"late APP14", slices.Concat(prog[:sos2],
		[]byte("\xff\xe0\x00\x07JFXX\x00"),
		[]byte("\xff\xee\x00\x0eAdobe\x00\x64\x00\x00\x00\x00\x00"), prog[sos2:])})
	x := NewXDecoder()
	var checked int
	for _, in := range ins {
		data, name := in.data, in.name
		want := decodeOurs(bytes.NewReader(data))
		if want.err != nil {
			if testing.Short() {
				t.Errorf("%s: %v", name, want.err)
			}
			continue
		}
		x.ResetBytes(data)
		feat, err := x.Features()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		checked++
		for _, call := range []struct {
			mode xMode
			dst  image.Image
		}{
			{xModeNew, nil},
			{xModeNative, nil},
			{xModePacked, nil},
			{xModePacked, (*image.RGBA)(nil)},
		} {
			pred := feat.ColorSpace
			if _, ok := want.img.(*image.RGBA); ok {
				pred = XColorRGB // a late APP0 or APP14 segment
			}
			pixels, memory := xTestEstimate(t, data, pred, call.mode == xModePacked)
			what := fmt.Sprintf("%s: %s", name, xModeName(call.mode, call.dst))
			check := func(l XLimits, wantErr *XLimitError) {
				t.Helper()
				x.SetLimits(l)
				defer x.SetLimits(XLimits{})
				got := xCall(x, call.mode, call.dst)
				if wantErr == nil {
					var d string
					if call.mode == xModePacked {
						_, rgba := call.dst.(*image.RGBA)
						d = xDiffPacked(got, want, rgba)
					} else {
						d = diffDecode(got, want)
					}
					if d != "" {
						t.Errorf("%s with %+v: %s", what, l, d)
					}
					return
				}
				var le *XLimitError
				if !errors.As(got.err, &le) || !reflect.DeepEqual(le, wantErr) || got.img != nil {
					t.Errorf("%s with %+v: %v, %v; want %v", what, l, got.img, got.err, wantErr)
				}
			}
			if memory > 1 {
				check(XLimits{MaxMemory: memory - 1}, &XLimitError{"MaxMemory", memory, memory - 1})
			}
			check(XLimits{MaxMemory: memory}, nil)
			check(XLimits{MaxMemory: memory + 1}, nil)
			if pixels > 1 {
				check(XLimits{MaxPixels: pixels - 1}, &XLimitError{"MaxPixels", pixels, pixels - 1})
				check(XLimits{MaxPixels: pixels - 1, MaxMemory: memory - 1}, &XLimitError{"MaxPixels", pixels, pixels - 1})
			}
			check(XLimits{MaxPixels: pixels, MaxMemory: memory}, nil)
			check(XLimits{MaxPixels: pixels + 1, MaxMemory: memory + 1}, nil)
		}
	}
	if checked < len(xLimitFiles)+1 {
		t.Errorf("only %d files checked", checked)
	}
	// The late input tests what it should: YCbCr at the first SOS
	// marker, an *image.RGBA in the end.
	late := ins[len(ins)-1]
	x.ResetBytes(late.data)
	f, err := x.Features()
	m := decodeOurs(bytes.NewReader(late.data)).img
	if _, ok := m.(*image.RGBA); err != nil || f.ColorSpace != XColorYCbCr || !ok {
		t.Errorf("%s: Features %v, %v; Decode returns %T; want YCbCr and an *image.RGBA", late.name, f.ColorSpace, err, m)
	}

	// The limits come after the checks of the segments that Decode makes
	// first: a bad SOF (MaxPixels) and a bad first SOS header (MaxMemory)
	// give Decode's errors.
	data := readFile(t, "../../testdata/video-001.q50.420.progressive.jpeg")
	sof := xFindSOF(t, data)
	for _, tc := range []struct {
		name   string
		at     int
		v      byte
		limits XLimits
	}{
		{"SOF precision", bytes.Index(data, []byte{0xff, sof2Marker}) + 4, 12, XLimits{MaxPixels: 1, MaxMemory: 1}},
		{"SOS component", sof.sosEnd + 1, 9, XLimits{MaxMemory: 1}},
		{"SOS Ah/Al", sof.sosEnd + 2*int(data[sof.sosEnd]) + 3, 0x0e, XLimits{MaxMemory: 1}},
	} {
		bad := slices.Clone(data)
		bad[tc.at] = tc.v
		_, derr := Decode(bytes.NewReader(bad))
		if derr == nil {
			t.Fatalf("%s: Decode succeeded", tc.name)
		}
		x.ResetBytes(bad)
		x.SetLimits(tc.limits)
		if _, err := x.Decode(nil); !sameError(err, derr) {
			t.Errorf("%s: error %v, Decode's %v", tc.name, err, derr)
		}
	}
	x.SetLimits(XLimits{})
}

// xHugeHeader returns the segments of a 65535x65535 4:2:0 frame up to its
// first scan's header: sof is SOF0 or SOF2.
func xHugeHeader(sof byte) []byte {
	b := []byte{0xff, soiMarker}
	b = append(b, 0xff, sof, 0x00, 0x11, 0x08, 0xff, 0xff, 0xff, 0xff, 0x03,
		0x01, 0x22, 0x00, 0x02, 0x11, 0x00, 0x03, 0x11, 0x00)
	se := byte(0x3f)
	if sof == sof2Marker {
		se = 0
	}
	return append(b, 0xff, sosMarker, 0x00, 0x0c, 0x03, 0x01, 0x00, 0x02, 0x11, 0x03, 0x11, 0x00, se, 0x00)
}

// TestXHugeHeader checks that a frame over a limit allocates less than
// 1 KB: MaxPixels stops it at the SOF segment, MaxMemory at the first
// SOS marker, before the planes or coefficients.
func TestXHugeHeader(t *testing.T) {
	if encRaceEnabled {
		t.Skip("the race detector changes the allocations")
	}
	x := NewXDecoder()
	for _, tc := range []struct {
		name   string
		sof    byte
		limits XLimits
		want   string
	}{
		{"baseline MaxPixels", sof0Marker, XLimits{MaxPixels: 1 << 28}, "MaxPixels"},
		{"baseline MaxMemory", sof0Marker, XLimits{MaxMemory: 2 << 30}, "MaxMemory"},
		{"progressive MaxPixels", sof2Marker, XLimits{MaxPixels: 1 << 28}, "MaxPixels"},
		{"progressive MaxMemory", sof2Marker, XLimits{MaxMemory: 2 << 30}, "MaxMemory"},
	} {
		data := xHugeHeader(tc.sof)
		x.SetLimits(tc.limits)
		decode := func() {
			x.ResetBytes(data)
			_, err := x.Decode(nil)
			var le *XLimitError
			if !errors.As(err, &le) || le.Limit != tc.want {
				t.Fatalf("%s: %v", tc.name, err)
			}
		}
		decode()
		const runs = 100
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		for range runs {
			decode()
		}
		runtime.ReadMemStats(&m1)
		if per := (m1.TotalAlloc - m0.TotalAlloc) / runs; per >= 1024 {
			t.Errorf("%s: %d bytes allocated per decode", tc.name, per)
		} else {
			t.Logf("%s: %d bytes, %d objects per decode", tc.name, per, (m1.Mallocs-m0.Mallocs)/runs)
		}
	}
}

// xErrCountdown is the error of an xCountdownCtx once done.
var xErrCountdown = errors.New("countdown context done")

// xCountdownCtx is a context that is done from its Err call left+1 on;
// calls counts the calls.
type xCountdownCtx struct {
	context.Context
	left, calls int
	done        chan struct{}
}

func xCountdown(left int) *xCountdownCtx {
	return &xCountdownCtx{Context: context.Background(), left: left, done: make(chan struct{})}
}

func (c *xCountdownCtx) Done() <-chan struct{} { return c.done }

func (c *xCountdownCtx) Err() error {
	c.calls++
	if c.left > 0 {
		c.left--
		return nil
	}
	return xErrCountdown
}

// TestXCancel is C-D5: a ctx done at any of the calls's polls gives its
// error itself, no image, and dst's fields as they were; one that stays
// live, Decode's result.
func TestXCancel(t *testing.T) {
	x := NewXDecoder()
	for _, f := range []string{
		"../../testdata/bench/photo-960x1280-q75-420.jpg",
		"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
		"../../testdata/bench/photo-960x1280-q92-422-rst.jpg",
		"../../testdata/video-001.cmyk.jpeg",
		"../../testdata/corpus/photo17x15_rgbprog.jpeg",
		"../../testdata/video-001.progressive.truncated.jpeg",
	} {
		data := readFile(t, f)
		name := filepath.Base(f)
		want := decodeOurs(bytes.NewReader(data))
		x.ResetBytes(data)
		var native image.Image
		if want.err == nil {
			native = xDirtyDst(want.img, 4096, 0xA5)
		}
		for _, call := range []struct {
			mode xMode
			dst  image.Image
		}{
			{xModeNew, nil},
			{xModeNative, native},
			{xModePacked, &image.NRGBA{Pix: make([]byte, 0, 1<<16), Stride: 3}},
		} {
			what := fmt.Sprintf("%s: %s", name, xModeName(call.mode, call.dst))
			c := xCountdown(1 << 30)
			xCallCtx(c, x, call.mode, call.dst)
			polls := c.calls
			if min := 1 + len(data)/4096; polls < min {
				t.Errorf("%s: %d polls for %d bytes", what, polls, len(data))
			}
			before := xHeaders(call.dst)
			for k := 0; k <= polls; k++ {
				c := xCountdown(k)
				got := xCallCtx(c, x, call.mode, call.dst)
				if k == polls {
					var d string
					if call.mode == xModePacked {
						d = xDiffPacked(got, want, false)
					} else {
						d = diffDecode(got, want)
					}
					if d != "" {
						t.Errorf("%s: live ctx: %s", what, d)
					}
					continue
				}
				if got.err != xErrCountdown || got.img != nil || got.panic != nil {
					t.Errorf("%s: done at poll %d of %d: %v", what, k+1, polls, got)
				}
				// Done on entry, the call returns before it starts the
				// decoder at all (the previous call left its frame there):
				// not every later stage reads the input through
				// xSliceReader.
				if k == 0 && (c.calls != 1 || x.d.width == 0) {
					t.Errorf("%s: done on entry, but polled %d times, width %d", what, c.calls, x.d.width)
				}
				if after := xHeaders(call.dst); after != before {
					t.Errorf("%s: done at poll %d changed dst: %s, was %s", what, k+1, after, before)
				}
			}
		}
	}

	// A ctx that cannot be done is never polled.
	x.ResetBytes(readFile(t, "../../testdata/video-001.jpeg"))
	if _, err := x.Decode(xNeverCtx{}); err != nil {
		t.Error(err)
	}

	// Reset polls ctx before every Read: done at any of them, it returns
	// ctx's error, and so does every decode until the input changes.
	data := readFile(t, "../../testdata/corpus/photo7x5_420_prog.jpeg")
	c := xCountdown(1 << 30)
	if err := xReset(x, c, iotest.OneByteReader(bytes.NewReader(data))); err != nil {
		t.Fatal(err)
	}
	polls := c.calls
	for k := range polls {
		if err := xReset(x, xCountdown(k), iotest.OneByteReader(bytes.NewReader(data))); err != xErrCountdown {
			t.Fatalf("Reset done at poll %d of %d: %v", k+1, polls, err)
		}
	}
	if _, err := x.Decode(nil); err != xErrCountdown {
		t.Errorf("Decode after a failed Reset: %v", err)
	}
	// A ctx done on entry wins over Reset's error.
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := x.Decode(done); err != context.Canceled {
		t.Errorf("Decode after a failed Reset, ctx done: %v, want %v", err, context.Canceled)
	}
	if _, err := x.Features(); err != xErrCountdown {
		t.Errorf("Features after a failed Reset: %v", err)
	}
	x.ResetBytes(data)
	if _, err := x.Decode(nil); err != nil {
		t.Errorf("Decode after ResetBytes: %v", err)
	}
}

// xNeverCtx is a context that cannot be done, whose Err must not be
// called.
type xNeverCtx struct{ context.Context }

func (xNeverCtx) Done() <-chan struct{} { return nil }
func (xNeverCtx) Err() error            { panic("Err called on a context that cannot be done") }

// TestXInput checks Reset and ResetBytes: a read error is returned and
// stays until the input changes; Reset reuses its memory; the decodes
// never write to the input of ResetBytes.
func TestXInput(t *testing.T) {
	x := NewXDecoder()
	data := readFile(t, "../../testdata/video-001.q50.420.progressive.jpeg")
	want := decodeOurs(bytes.NewReader(data))

	for _, n := range []int{0, 1, 100, len(data) - 1, len(data)} {
		err := xReset(x, nil, &errAfterReader{data: data, n: n})
		if err != errTestReader {
			t.Fatalf("Reset after %d bytes: %v", n, err)
		}
		if _, err := x.Decode(nil); err != errTestReader {
			t.Errorf("Decode after a failed Reset: %v", err)
		}
		if _, err := x.DecodeInto(nil, nil); err != errTestReader {
			t.Errorf("DecodeInto after a failed Reset: %v", err)
		}
		if _, err := x.Features(); err != errTestReader {
			t.Errorf("Features after a failed Reset: %v", err)
		}
	}
	if err := xReset(x, nil, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if d := diffDecode(xCall(x, xModeNew, nil), want); d != "" {
		t.Errorf("after Reset: %s", d)
	}
	// A reader of unknown size, and one byte at a time.
	if err := xReset(x, nil, iotest.HalfReader(bytes.NewReader(data))); err != nil {
		t.Fatal(err)
	}
	if d := diffDecode(xCall(x, xModeNew, nil), want); d != "" {
		t.Errorf("after Reset from a HalfReader: %s", d)
	}

	if !encRaceEnabled {
		r := bytes.NewReader(nil)
		small := readFile(t, "../../testdata/video-001.jpeg")
		if a := testing.AllocsPerRun(10, func() {
			r.Reset(small)
			if err := xReset(x, nil, r); err != nil {
				t.Fatal(err)
			}
		}); a != 0 {
			t.Errorf("Reset with a smaller input: %v allocations", a)
		}
	}

	// The input of ResetBytes, with every call and destination of
	// TestXOverlap's memory: never written.
	buf := make([]byte, 4<<20)
	xFill(buf, 0x5a)
	in := buf[1<<20 : 1<<20+len(data)]
	copy(in, data)
	x.ResetBytes(in)
	for _, dst := range []image.Image{
		&image.YCbCr{Y: buf[:0], Cb: buf[:0], Cr: buf[:0]},
		&image.YCbCr{Y: buf[1<<20+10:][:0], Cb: buf[3<<20:][:0], Cr: buf[1<<20-5:][:0]},
		&image.Gray{Pix: buf[:0]},
	} {
		if d := diffDecode(xCall(x, xModeNative, dst), want); d != "" {
			t.Errorf("DecodeIntoNative(%T): %s", dst, d)
		}
	}
	for _, dst := range []image.Image{&image.NRGBA{Pix: buf[:0]}, &image.RGBA{Pix: buf[1<<20+1:][:0]}, &image.NRGBA{Pix: buf[1<<20-1:][:0]}} {
		_, rgba := dst.(*image.RGBA)
		if d := xDiffPacked(xCall(x, xModePacked, dst), want, rgba); d != "" {
			t.Errorf("DecodeInto(%T): %s", dst, d)
		}
	}
	if !bytes.Equal(in, data) {
		t.Error("a decode wrote to the input of ResetBytes")
	}
}

// TestXAllocsWarm checks D1: once warm, Reset (or ResetBytes) and a
// DecodeIntoNative or DecodeInto call into the previous result allocate
// nothing, for baseline, progressive and RST frames of every type.
func TestXAllocsWarm(t *testing.T) {
	if encRaceEnabled {
		t.Skip("the race detector changes the allocations")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	x := NewXDecoder()
	r := bytes.NewReader(nil)
	for _, f := range []string{
		"../../testdata/bench/photo-960x1280-q75-420.jpg",
		"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
		"../../testdata/bench/photo-960x1280-q92-422-rst.jpg",
		"../../testdata/bench/photo-1920x2560-q85-gray.jpg",
		"../../testdata/video-005.gray.q50.progressive.jpeg",
		"../../testdata/video-001.cmyk.jpeg",
		"../../testdata/corpus/video001cmyk_scans21.jpeg",
		"../../testdata/corpus/photo257x131_rgb.jpeg",
		"../../testdata/corpus/photo33x31_rgbprog.jpeg",
		"../../testdata/video-001.q50.410.progressive.jpeg",
		"../../testdata/corpus/video150x103_412111_prog.jpeg",
	} {
		data := readFile(t, f)
		name := filepath.Base(f)
		for _, c := range []context.Context{nil, ctx} {
			var native image.Image
			var nrgba *image.NRGBA
			decode := func() {
				r.Reset(data)
				if err := xReset(x, c, r); err != nil {
					t.Fatal(err)
				}
				m, err := x.DecodeIntoNative(c, native)
				if err != nil {
					t.Fatalf("%s: DecodeIntoNative: %v", name, err)
				}
				native = m
				x.ResetBytes(data)
				p, err := x.DecodeInto(c, nrgba)
				if err != nil {
					t.Fatalf("%s: DecodeInto: %v", name, err)
				}
				nrgba = p
			}
			decode()
			if a := testing.AllocsPerRun(5, decode); a != 0 {
				t.Errorf("%s (ctx %v): %v allocations per Reset and decodes", name, c != nil, a)
			}
		}
	}
}

// TestXZeroThresholdsForTest checks that XZeroThresholdsForTest, the
// thresholds switch of packages jpegdec and jpegenc, zeroes every
// threshold that xThresholds names (TestXZeroThresholds checks those
// against x_knobs.go), and that its restore function puts them back.
func TestXZeroThresholdsForTest(t *testing.T) {
	ints, durations := xThresholds()
	oldInts, oldDurations := map[string]int{}, map[string]time.Duration{}
	for n, p := range ints {
		oldInts[n] = *p
	}
	for n, p := range durations {
		oldDurations[n] = *p
	}
	restore := XZeroThresholdsForTest()
	for n, p := range ints {
		if *p != 0 {
			t.Errorf("%s = %d after XZeroThresholdsForTest", n, *p)
		}
	}
	for n, p := range durations {
		if *p != 0 {
			t.Errorf("%s = %v after XZeroThresholdsForTest", n, *p)
		}
	}
	restore()
	for n, p := range ints {
		if *p != oldInts[n] {
			t.Errorf("%s = %d after restore, want %d", n, *p, oldInts[n])
		}
	}
	for n, p := range durations {
		if *p != oldDurations[n] {
			t.Errorf("%s = %v after restore, want %v", n, *p, oldDurations[n])
		}
	}
}

// TestXRetained checks Retained against the memory that an XDecoder
// holds after decodes of each kind: its own size, the copy of Reset's
// input, the kept planes, coefficients and masks, and the fast Huffman
// tables.
func TestXRetained(t *testing.T) {
	x := NewXDecoder()
	if got, want := x.Retained(), int64(unsafe.Sizeof(XDecoder{})); got != want {
		t.Fatalf("new XDecoder: Retained = %d, want %d", got, want)
	}
	var nrgba *image.NRGBA
	prev := x.Retained()
	for _, f := range []string{
		"../../testdata/video-001.q50.420.jpeg",
		"../../testdata/video-001.q50.420.progressive.jpeg",
		"../../testdata/video-001.cmyk.jpeg",
		"../../testdata/bench/photo-960x1280-q85-420-prog.jpg",
	} {
		data := readFile(t, f)
		if err := xReset(x, nil, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		var err error
		if nrgba, err = x.DecodeInto(nil, nrgba); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		s := &x.ext
		want := int64(unsafe.Sizeof(XDecoder{})) + int64(cap(s.own))
		for i := range s.pl {
			want += int64(cap(s.pl[i])) + 256*int64(cap(s.coef[i])) + 8*int64(cap(s.nz[i]))
		}
		for tc := range x.d.huff {
			for th := range x.d.huff[tc] {
				if x.d.huff[tc][th].decLUT != nil {
					want += int64(unsafe.Sizeof(decLUT{}))
				}
			}
		}
		got := x.Retained()
		if got != want {
			t.Errorf("%s: Retained = %d, want %d", f, got, want)
		}
		if got < prev {
			t.Errorf("%s: Retained = %d, less than the %d before: memory was dropped", f, got, prev)
		}
		prev = got
	}
}
