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

package encoracle

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

const dir = "../../testdata/jpegenc"

// jpegencSubs maps the subsamplings of the cases to jpegenc's.
var jpegencSubs = map[string]jpegenc.Subsampling{
	SubsamplingAuto: jpegenc.SubsamplingAuto,
	Subsampling444:  jpegenc.Subsampling444,
	Subsampling422:  jpegenc.Subsampling422,
	Subsampling440:  jpegenc.Subsampling440,
	SubsamplingGray: jpegenc.SubsamplingGray,
	Subsampling420:  jpegenc.Subsampling420,
}

// encode is the EncodeFunc of the manifest: jpeg.Encode for
// SubsamplingAuto, jpegenc's encode for the other subsamplings.
func encode(w io.Writer, c Case, m image.Image) error {
	if c.Subsampling == SubsamplingAuto {
		return jpeg.Encode(w, m, &jpeg.Options{Quality: c.Quality})
	}
	sub, ok := jpegencSubs[c.Subsampling]
	if !ok {
		return fmt.Errorf("unknown subsampling %q", c.Subsampling)
	}
	return jpegenc.Encode(w, m, &jpegenc.Options{Quality: c.Quality, Subsampling: sub})
}

// TestCases checks the case list: its size, order, lookup, and that it
// covers what the manifest is for: every source, pattern, quality and
// subsampling, odd sizes, and for 4:2:2 and 4:4:0 luma block counts that
// are odd across or down, which give their interleaved DC scans dummy
// blocks.
func TestCases(t *testing.T) {
	cs := Cases()
	if len(cs) != 717 {
		t.Errorf("%d cases, want 717 (update this test and regenerate the manifest together)", len(cs))
	}
	subs := []string{SubsamplingAuto, Subsampling444, Subsampling422, Subsampling440, SubsamplingGray, Subsampling420}
	seen := map[string]bool{}
	for i, c := range cs {
		id := c.ID()
		if i > 0 && cs[i-1].ID() >= id {
			t.Fatalf("cases not sorted at %s", id)
		}
		if got, ok := Lookup(id); !ok || got != c {
			t.Fatalf("Lookup(%s) = %v, %v", id, got, ok)
		}
		if !slices.Contains(qualities, c.Quality) || !slices.Contains(subs, c.Subsampling) || c.W < 1 || c.H < 1 {
			t.Errorf("%s: bad case", id)
		}
		// Gray from a gray source and 4:2:0 from a colour one would
		// repeat SubsamplingAuto's file.
		if (c.Subsampling == SubsamplingGray) == (c.Source == Gray) && (c.Subsampling == SubsamplingGray || c.Subsampling == Subsampling420) {
			t.Errorf("%s: SubsamplingAuto's file", id)
		}
		seen[c.Subsampling+"/"+c.Source] = true
		seen[fmt.Sprintf("%s:%dx%d", c.Subsampling, c.W, c.H)] = true
		seen[fmt.Sprintf("%s:blocks%%2:%d%d", c.Subsampling, (c.W+7)/8%2, (c.H+7)/8%2)] = true
		seen[c.Source] = true
		seen[c.Pattern] = true
		seen[fmt.Sprint("q", c.Quality)] = true
		seen[fmt.Sprintf("%dx%d", c.W, c.H)] = true
		seen[fmt.Sprint("sub", c.Sub)] = true
		seen[fmt.Sprintf("%s%%2:%d%d", c.Source, c.W%2, c.H%2)] = true
	}
	if _, ok := Lookup("rgba-photo-1x1-q0-auto"); ok {
		t.Error("Lookup found a case that does not exist")
	}
	for _, k := range []string{
		RGBA, Gray, YCbCr420, YCbCr444, Flat, Gradient, Noise, Edges, Photo,
		"q1", "q10", "q50", "q75", "q90", "q100", "subtrue", "subfalse",
		"1x1", "150x103", "333x211", "257x131", "960x1280", "2048x1032",
		"ycc420%2:11", "ycc420%2:10", "ycc420%2:01", "rgba%2:11", "gray%2:11",
		"444/rgba", "444/gray", "444/ycc420", "444/ycc444", "422/rgba", "422/gray", "422/ycc420", "422/ycc444",
		"440/rgba", "440/gray", "440/ycc420", "440/ycc444", "gray/rgba", "gray/ycc420", "gray/ycc444", "420/gray",
		"422:blocks%2:10", "422:blocks%2:11", "422:blocks%2:00", "440:blocks%2:01", "440:blocks%2:11", "440:blocks%2:00",
		"444:960x1280", "422:960x1280", "440:960x1280", "gray:960x1280", "420:960x1280",
		"444:2048x1032", "422:2048x1032", "440:2048x1032", "444:1x1", "422:1x1", "440:1x1",
	} {
		if !seen[k] {
			t.Errorf("no case with %s", k)
		}
	}
	if !slices.IsSorted(DebugIDs) {
		t.Error("DebugIDs not sorted")
	}
	for _, id := range DebugIDs {
		if _, ok := Lookup(id); !ok {
			t.Errorf("debug case %s does not exist", id)
		}
	}
}

// pixels returns the samples of m inside its bounds, row by row and plane
// by plane.
func pixels(m image.Image) []byte {
	r := m.Bounds()
	var out []byte
	switch p := m.(type) {
	case *image.RGBA:
		for y := r.Min.Y; y < r.Max.Y; y++ {
			out = append(out, p.Pix[p.PixOffset(r.Min.X, y):p.PixOffset(r.Max.X, y)]...)
		}
	case *image.Gray:
		for y := r.Min.Y; y < r.Max.Y; y++ {
			out = append(out, p.Pix[p.PixOffset(r.Min.X, y):p.PixOffset(r.Max.X, y)]...)
		}
	case *image.YCbCr:
		for y := r.Min.Y; y < r.Max.Y; y++ {
			out = append(out, p.Y[p.YOffset(r.Min.X, y):p.YOffset(r.Max.X, y)]...)
		}
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				out = append(out, p.Cb[p.COffset(x, y)], p.Cr[p.COffset(x, y)])
			}
		}
	default:
		panic(fmt.Sprintf("unexpected image %T", m))
	}
	return out
}

// imagesSum pins the generated images: the manifest is only valid for
// these exact pixels. The generators use integer arithmetic only, so every
// architecture gives the same images. If this changes on purpose,
// regenerate testdata/jpegenc with _tools/progoracle and update it.
const imagesSum = "f7b720fb37cee016d6cb30badd4b9adc0f45ad345fb6bd74b6a0395a7233cb41"

func TestImages(t *testing.T) {
	h := sha256.New()
	for _, c := range Cases() {
		m := c.Image()
		want := image.Rect(0, 0, c.W, c.H)
		if c.Sub {
			want = want.Add(image.Pt(subX, subY))
		}
		if m.Bounds() != want {
			t.Fatalf("%s: bounds %v, want %v", c.ID(), m.Bounds(), want)
		}
		fmt.Fprintf(h, "%s %T\n", c.ID(), m)
		h.Write(pixels(m))
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != imagesSum {
		t.Errorf("images changed: sum %s, want %s", got, imagesSum)
	}
	// Equal images for cases that differ only in quality; a sub-image
	// holds the same pixels as its parent region.
	a := Case{Source: YCbCr420, Pattern: Photo, W: 33, H: 31, Quality: 1, Subsampling: SubsamplingAuto}
	b := a
	b.Quality = 100
	if !bytes.Equal(pixels(a.Image()), pixels(b.Image())) {
		t.Error("the image depends on the quality")
	}
}

func readManifest(t *testing.T) (*Manifest, []byte) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "golden.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifest(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return m, data
}

// TestManifest checks that golden.txt has one entry per case, comes from
// libjpeg-turbo 3.2, and is exactly what Write produces.
func TestManifest(t *testing.T) {
	m, data := readManifest(t)
	if !strings.HasPrefix(m.Jpegtran, "libjpeg-turbo version 3.2.") {
		t.Errorf("manifest made by %q", m.Jpegtran)
	}
	cs := Cases()
	if len(m.Entries) != len(cs) {
		t.Fatalf("%d entries for %d cases", len(m.Entries), len(cs))
	}
	for i, e := range m.Entries {
		if e.ID != cs[i].ID() {
			t.Fatalf("entry %d is %s, case %s", i, e.ID, cs[i].ID())
		}
		if got, ok := m.Lookup(e.ID); !ok || got != e {
			t.Fatalf("Lookup(%s) = %v, %v", e.ID, got, ok)
		}
	}
	if _, ok := m.Lookup("nope"); ok {
		t.Error("Lookup found nope")
	}
	var b bytes.Buffer
	if err := m.Write(&b); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b.Bytes(), data) {
		t.Error("Write(ReadManifest(golden.txt)) differs from golden.txt")
	}
}

// TestDebugFiles checks the committed jpegtran outputs against the
// manifest: exactly the files of DebugIDs, each with the manifest's tail,
// and with the frame header of the case's sequential file (the part of
// the tail jpegenc copies from the sequential prefix's frame).
func TestDebugFiles(t *testing.T) {
	m, _ := readManifest(t)
	paths, err := filepath.Glob(filepath.Join(dir, "*.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range paths {
		ids = append(ids, strings.TrimSuffix(filepath.Base(p), ".jpg"))
	}
	if !slices.Equal(ids, DebugIDs) {
		t.Fatalf("testdata/jpegenc has %v, want %v", ids, DebugIDs)
	}
	for _, id := range ids {
		prog, err := os.ReadFile(filepath.Join(dir, id+".jpg"))
		if err != nil {
			t.Fatal(err)
		}
		tail, err := Tail(prog)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if want, _ := m.Lookup(id); NewEntry(id, tail) != want {
			t.Errorf("%s: tail %v, manifest %v", id, NewEntry(id, tail), want)
		}
		if _, err := jpeg.Decode(bytes.NewReader(prog)); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		c, _ := Lookup(id)
		var seq bytes.Buffer
		if err := encode(&seq, c, c.Image()); err != nil {
			t.Fatal(err)
		}
		_, rest, sof, err := SplitSOF(seq.Bytes())
		if err != nil || sof != 0xC0 {
			t.Fatalf("%s: sequential: %v, SOF %#02x", id, err, sof)
		}
		n := int(rest[2])<<8 | int(rest[3])
		if !bytes.Equal(rest[2:2+n], tail[2:2+n]) {
			t.Errorf("%s: frame header %x, sequential %x", id, tail[2:2+n], rest[2:2+n])
		}
	}
}

// TestSplitSOF covers the segment walk on crafted files.
func TestSplitSOF(t *testing.T) {
	seg := func(m byte, p ...byte) []byte {
		return append([]byte{0xFF, m, byte((len(p) + 2) >> 8), byte(len(p) + 2)}, p...)
	}
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	soi, eoi := []byte{0xFF, 0xD8}, []byte{0xFF, 0xD9}
	// A DQT segment with the bytes of an SOF2 marker inside.
	dqt := seg(0xDB, 0x00, 0xFF, 0xC2, 0x00, 0x11)
	sof2 := seg(0xC2, 8, 0, 1, 0, 1, 1, 1, 0x11, 0)
	sos := seg(0xDA, 1, 1, 0, 0, 0, 0)
	file := join(soi, dqt, []byte{0xFF, 0xFF}, sof2, sos, []byte{0x12, 0x34}, eoi)
	prefix, rest, sof, err := SplitSOF(file)
	if err != nil || sof != 0xC2 || !bytes.Equal(prefix, join(soi, dqt, []byte{0xFF, 0xFF})) || !bytes.Equal(rest, join(sof2, sos, []byte{0x12, 0x34}, eoi)) {
		t.Errorf("SplitSOF: %x %x %#02x %v", prefix, rest, sof, err)
	}
	if tail, err := Tail(file); err != nil || !bytes.Equal(tail, rest) {
		t.Errorf("Tail: %x %v", tail, err)
	}
	for name, f := range map[string][]byte{
		"empty":          nil,
		"no SOI":         file[2:],
		"no EOI":         file[:len(file)-2],
		"no SOF":         join(soi, dqt, sos, eoi),
		"SOF3":           join(soi, seg(0xC3, 8), eoi),
		"EOI first":      join(soi, eoi, eoi),
		"zero length":    join(soi, []byte{0xFF, 0xDB, 0, 0}, sof2, eoi),
		"truncated":      join(soi, seg(0xDB, 1, 2, 3)[:5], eoi),
		"garbage":        join(soi, []byte{0x00}, sof2, eoi),
		"long segment":   join(soi, []byte{0xFF, 0xDB, 0x10, 0x00}, eoi),
		"segment at end": join(soi, dqt, eoi),
	} {
		if _, _, _, err := SplitSOF(f); err == nil {
			t.Errorf("%s: SplitSOF succeeded", name)
		}
	}
	if _, err := Tail(join(soi, seg(0xC0, 8), eoi)); err == nil {
		t.Error("Tail of a sequential file succeeded")
	}
	if _, err := Tail(nil); err == nil {
		t.Error("Tail of nothing succeeded")
	}
}

// TestReadManifestErrors feeds ReadManifest broken manifests.
func TestReadManifestErrors(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	head := versionPrefix + "libjpeg-turbo version 3.2.0\n"
	for name, s := range map[string]string{
		"no version":  "a " + sum + " 1\n",
		"two fields":  head + "a " + sum + "\n",
		"bad sum":     head + "a " + sum[:62] + " 1\n",
		"hex sum":     head + "a " + strings.Repeat("zz", 32) + " 1\n",
		"bad length":  head + "a " + sum + " x\n",
		"neg length":  head + "a " + sum + " -1\n",
		"plus length": head + "a " + sum + " +1\n",
		"unsorted":    head + "b " + sum + " 1\na " + sum + " 1\n",
		"duplicate":   head + "a " + sum + " 1\na " + sum + " 1\n",
		"long line":   head + strings.Repeat("a", 70000) + " " + sum + " 1\n",
	} {
		if _, err := ReadManifest(strings.NewReader(s)); err == nil {
			t.Errorf("%s: ReadManifest succeeded", name)
		}
	}
	m, err := ReadManifest(strings.NewReader(head + "a " + sum + " 0\nb " + sum + " 12\n"))
	if err != nil || len(m.Entries) != 2 || m.Entries[1].Len != 12 || m.Jpegtran != "libjpeg-turbo version 3.2.0" {
		t.Errorf("ReadManifest: %+v %v", m, err)
	}
	if err := m.Write(failWriter{}); err == nil {
		t.Error("Write to a failing writer succeeded")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// fakeJpegtran returns a shell script that stands in for jpegtran: it
// evaluates version for -version, and otherwise body with the input on
// stdin. The script reads both from the environment, so that one file
// serves a whole test (macOS scans every new executable on its first run,
// which costs a fraction of a second).
func fakeJpegtran(t *testing.T) func(version, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	path := filepath.Join(t.TempDir(), "jpegtran")
	script := "#!/bin/sh\nif [ \"$1\" = -version ]; then\n\teval \"$FAKE_JPEGTRAN_VERSION\"\n\texit\nfi\neval \"$FAKE_JPEGTRAN_BODY\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(version, body string) string {
		t.Setenv("FAKE_JPEGTRAN_VERSION", version)
		t.Setenv("FAKE_JPEGTRAN_BODY", body)
		return path
	}
}

// TestJpegtranVersion checks that only libjpeg-turbo 3.2.x is accepted,
// and that only a jpegtran that runs and reports another release gives
// ErrJpegtranVersion (on which the live tests skip).
func TestJpegtranVersion(t *testing.T) {
	fake := fakeJpegtran(t)
	for v, ok := range map[string]bool{
		"libjpeg-turbo version 3.2.0 (build 20260630)": true,
		"libjpeg-turbo version 3.2.7":                  true,
		"libjpeg-turbo version 3.1.2 (build 20250901)": false,
		"libjpeg-turbo version 3.20.0":                 false,
		"libjpeg-turbo version 4.2.0":                  false,
		"libjpeg version 9f":                           false,
		"":                                             false,
	} {
		path := fake(fmt.Sprintf("echo '%s' >&2", v), "cat")
		got, err := JpegtranVersion(path)
		if (err == nil) != ok || ok && got != v || !ok && !errors.Is(err, ErrJpegtranVersion) {
			t.Errorf("%q: %q, %v", v, got, err)
		}
	}
	if _, err := JpegtranVersion(fake("echo 'libjpeg-turbo version 3.2.0'; exit 1", "")); err == nil || errors.Is(err, ErrJpegtranVersion) {
		t.Errorf("failing -version: %v", err)
	}
	if _, err := JpegtranVersion(filepath.Join(t.TempDir(), "none")); err == nil || errors.Is(err, ErrJpegtranVersion) {
		t.Errorf("missing jpegtran: %v", err)
	}
}

// TestJpegtranRun drives Jpegtran and Run with fake jpegtrans: one that
// copies a committed progressive file, one that echoes its input (not
// progressive), one that warns on stderr and one that fails.
func TestJpegtranRun(t *testing.T) {
	const v = "echo 'libjpeg-turbo version 3.2.0' >&2"
	prog := filepath.Join(dir, DebugIDs[0]+".jpg")
	abs, err := filepath.Abs(prog)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	enc := encode
	cs := Cases()[:20]
	fake := fakeJpegtran(t)

	copyProg := fake(v, "cat >/dev/null; cat '"+abs+"'")
	out, err := Jpegtran(copyProg, []byte("in"), ProgressiveArgs...)
	if err != nil || !bytes.Equal(out, want) {
		t.Fatalf("Jpegtran: %d bytes, %v", len(out), err)
	}
	var kept atomic.Int64
	entries, err := Run(copyProg, cs, enc, 3, func(c Case, seq, p []byte) error {
		if !bytes.Equal(p, want) || len(seq) == 0 {
			return fmt.Errorf("keep got the wrong files")
		}
		kept.Add(1)
		return nil
	})
	if err != nil || len(entries) != len(cs) || kept.Load() != int64(len(cs)) {
		t.Fatalf("Run: %d entries, %d kept, %v", len(entries), kept.Load(), err)
	}
	tail, _ := Tail(want)
	for i, e := range entries {
		if e != NewEntry(cs[i].ID(), tail) {
			t.Errorf("entry %d: %v", i, e)
		}
	}
	if _, err := Run(copyProg, cs, enc, 2, func(c Case, _, _ []byte) error {
		if c == cs[7] {
			return io.ErrUnexpectedEOF
		}
		return nil
	}); err == nil || !strings.HasPrefix(err.Error(), cs[7].ID()+": ") {
		t.Errorf("Run with a failing keep: %v", err)
	}
	if _, err := Run(copyProg, cs, func(io.Writer, Case, image.Image) error { return io.ErrShortWrite }, 0, nil); err == nil {
		t.Error("Run with a failing encoder succeeded")
	}
	if _, err := Run(fake(v, "cat"), cs[:2], enc, 1, nil); err == nil || !strings.Contains(err.Error(), "not SOF2") {
		t.Errorf("Run with a sequential output: %v", err)
	}
	if _, err := Jpegtran(fake(v, "cat; echo 'Corrupt JPEG data' >&2"), nil); err == nil || !strings.Contains(err.Error(), "Corrupt JPEG data") {
		t.Errorf("Jpegtran with a warning: %v", err)
	}
	if _, err := Run(fake(v, "exit 2"), cs[:2], enc, 1, nil); err == nil {
		t.Error("Run with a failing jpegtran succeeded")
	}
}

// TestJpegtranLive regenerates the whole manifest with the jpegtran of
// $JPEGTURBO_JPEGTRAN (libjpeg-turbo 3.2.x) and compares it with
// golden.txt, as _tools/progoracle would write it but with golden.txt's
// version line: another build of 3.2.x reports another line (the build
// date) and must give the same entries. Skipped without jpegtran, with
// another release than 3.2.x, and in -short mode.
func TestJpegtranLive(t *testing.T) {
	path := os.Getenv(JpegtranEnv)
	if path == "" {
		t.Skipf("$%s is not set", JpegtranEnv)
	}
	if testing.Short() {
		t.Skip("-short")
	}
	version, err := JpegtranVersion(path)
	if errors.Is(err, ErrJpegtranVersion) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	m, data := readManifest(t)
	entries, err := Run(path, Cases(), encode, runtime.GOMAXPROCS(0), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range entries {
		if e != m.Entries[i] {
			t.Errorf("%s: %v, manifest %v", e.ID, e, m.Entries[i])
		}
	}
	if version != m.Jpegtran {
		t.Logf("jpegtran reports %q, golden.txt was made by %q", version, m.Jpegtran)
	}
	var b bytes.Buffer
	if err := (&Manifest{Jpegtran: m.Jpegtran, Entries: entries}).Write(&b); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b.Bytes(), data) {
		t.Errorf("the manifest of %q differs from golden.txt (made by %q)", version, m.Jpegtran)
	}
}
