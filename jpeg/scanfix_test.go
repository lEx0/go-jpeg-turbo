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

// The fix for CVE-2026-142766 (golang.org/issue/83603), due in Go 1.27.6:
// image/jpeg caps the scans of an image at maxScans, limits Ah and
// Al to 13, rejects scans that do not follow the progression of Annex G
// (and sequential scans of a component already scanned), and starts every
// scan without an EOB run. This package applies the fix whatever the Go
// release, so with an older one some files decode differently than with
// its image/jpeg; scanFixTolerated is where the differential tests allow
// that, and only that.

import (
	"bytes"
	"fmt"
	std "image/jpeg"
	"io"
	"math"
	"math/rand"
	"sync"
	"testing"
)

// sfScan is a scan of sfBuild's streams: its spectral selection and
// successive approximation, and its entropy-coded data (nil means a single
// 0x00 byte).
type sfScan struct {
	ss, se, ah, al byte
	data           []byte
}

// sfBuild builds a JPEG stream of an 8x8 gray image with the given scans,
// the stream of image/jpeg's TestDecodeScans (byte for byte).
func sfBuild(progressive bool, scans []sfScan) []byte {
	return sfBuildSized(8, 0x00, progressive, scans)
}

// sfBuildSized builds a side x side gray stream with the scans, whose
// table selectors are sel. Its tables are those of image/jpeg's
// TestDecodeScans: DC table 0 has the code 0 for size 0, AC table 0 the
// codes 0 for EOB and 10 for EOB1; for side != 8, AC table 1 has the code
// 0 for EOB14.
func sfBuildSized(side int, sel byte, progressive bool, scans []sfScan) []byte {
	var out bytes.Buffer
	seg := func(m byte, p ...byte) {
		out.Write([]byte{0xff, m, byte((len(p) + 2) >> 8), byte(len(p) + 2)})
		out.Write(p)
	}
	out.Write([]byte{0xff, 0xd8}) // SOI
	// DQT: table 0, all 1s.
	seg(0xdb, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...)...)
	sof := byte(0xc0)
	if progressive {
		sof = 0xc2
	}
	seg(sof, 8, byte(side>>8), byte(side), byte(side>>8), byte(side), 1, 1, 0x11, 0)
	seg(0xc4, append([]byte{0x00, 1}, append(make([]byte, 15), 0x00)...)...)
	dhtAC := append([]byte{0x10, 1, 1}, make([]byte, 14)...)
	dhtAC = append(dhtAC, 0x00, 0x10)
	seg(0xc4, dhtAC...)
	if side != 8 {
		seg(0xc4, append([]byte{0x11, 1}, append(make([]byte, 15), 0xe0)...)...)
	}
	for _, s := range scans {
		seg(0xda, 1, 1, sel, s.ss, s.se, (s.ah<<4)|s.al)
		if s.data == nil {
			out.WriteByte(0x00)
		} else {
			out.Write(s.data)
		}
	}
	out.Write([]byte{0xff, 0xd9}) // EOI
	return out.Bytes()
}

// sfManyValidScans returns n scans (at most 127) of a valid progression:
// the DC, then every AC coefficient on its own with Al = 1, then their
// refinements.
func sfManyValidScans(n int) []sfScan {
	scans := make([]sfScan, 0, n)
	scans = append(scans, sfScan{0, 0, 0, 0, nil})
	for k := byte(1); k <= 63 && len(scans) < n; k++ {
		scans = append(scans, sfScan{k, k, 0, 1, nil})
	}
	for k := byte(1); k <= 63 && len(scans) < n; k++ {
		scans = append(scans, sfScan{k, k, 1, 0, nil})
	}
	return scans
}

// sfStdFixed reports whether the toolchain's image/jpeg has the fix: it
// rejects a valid progression of maxScans+1 scans.
var sfStdFixed = sync.OnceValue(func() bool {
	_, err := std.Decode(bytes.NewReader(sfBuild(true, sfManyValidScans(maxScans+1))))
	return err == std.UnsupportedError("too many scans")
})

// sfViolation returns the error with which a decoder with the fix stops at
// the scan headers of data, for a rule that the fix adds: more than
// maxScans scans (UnsupportedError "too many scans"), Ah or Al above 13
// (FormatError "bad successive approximation values", where image/jpeg's
// older check passes), a progressive scan that does not continue the
// successive approximation of each of its coefficients (FormatError
// "inconsistent progressive scan"), or a sequential scan of a component
// already scanned (FormatError "duplicate component scan"). It returns
// nil if there is none, or if an older check of a scan header fails first.
//
// It is written apart from processSOS, from the ITU-T T.81 rules and
// image/jpeg's segment loop, which skips anything between the
// entropy-coded data and the next marker other than 0xff00, fill bytes and
// RST markers. It does not decode the entropy-coded data, and it does not
// check the other segments; a decoder that fails there never reaches the
// next scan header.
func sfViolation(data []byte) error {
	if len(data) < 2 || data[0] != 0xff || data[1] != soiMarker {
		return nil
	}
	type comp struct {
		id   byte
		h, v int
	}
	var (
		comps                 []comp
		baseline, progressive bool
		nScans                int
		coefBits              [maxComponents][blockSize]uint8
	)
	for i := 2; ; {
		for i+1 < len(data) && (data[i] != 0xff || data[i+1] == 0x00 || data[i+1] == 0xff ||
			(rst0Marker <= data[i+1] && data[i+1] <= rst7Marker)) {
			i++
		}
		if i+1 >= len(data) || data[i+1] == eoiMarker || i+3 >= len(data) {
			return nil
		}
		marker := data[i+1]
		n := int(data[i+2])<<8 + int(data[i+3]) - 2
		i += 4
		if n < 0 || i+n > len(data) {
			return nil
		}
		p := data[i : i+n]
		i += n
		switch marker {
		case sof0Marker, sof1Marker, sof2Marker:
			if comps != nil || (n != 6+3*1 && n != 6+3*3 && n != 6+3*4) || int(p[5]) != (n-6)/3 {
				return nil
			}
			baseline, progressive = marker == sof0Marker, marker == sof2Marker
			for k := 0; k < int(p[5]); k++ {
				comps = append(comps, comp{p[6+3*k], int(p[7+3*k] >> 4), int(p[7+3*k] & 15)})
			}
		case sosMarker:
			if comps == nil {
				return nil
			}
			if nScans++; nScans > maxScans {
				return UnsupportedError("too many scans")
			}
			if n < 6 || 4+2*len(comps) < n || n%2 != 0 || n != 4+2*int(p[0]) {
				return nil
			}
			ns := int(p[0])
			idx := make([]int, ns)
			totalHV := 0
			for j := range ns {
				idx[j] = -1
				for k, c := range comps {
					if c.id == p[1+2*j] {
						idx[j] = k
					}
				}
				if idx[j] < 0 {
					return nil
				}
				for k := 0; k < j; k++ {
					if idx[k] == idx[j] {
						return nil
					}
				}
				totalHV += comps[idx[j]].h * comps[idx[j]].v
				td, ta := p[2+2*j]>>4, p[2+2*j]&15
				if td > maxTh || ta > maxTh || (baseline && (td > 1 || ta > 1)) {
					return nil
				}
			}
			if len(comps) > 1 && totalHV > 10 {
				return nil
			}
			ss, se, ah, al := 0, blockSize-1, 0, 0
			if progressive {
				ss, se = int(p[1+2*ns]), int(p[2+2*ns])
				ah, al = int(p[3+2*ns]>>4), int(p[3+2*ns]&15)
				if (ss == 0 && se != 0) || ss > se || se >= blockSize || (ss != 0 && ns != 1) {
					return nil
				}
				if ah != 0 && ah != al+1 {
					return nil // image/jpeg's own check, with the same error.
				}
				if ah > 13 || al > 13 {
					return FormatError("bad successive approximation values")
				}
			}
			// Each coefficient is first sent with Ah = 0, then refined one
			// bit at a time: Ah is the Al of its previous scan.
			for _, c := range idx {
				for z := ss; z <= se; z++ {
					if prev := int(coefBits[c][z]) - 1; (ah == 0 && prev >= 0) || (ah != 0 && prev != ah) {
						if progressive {
							return FormatError("inconsistent progressive scan")
						}
						return FormatError("duplicate component scan")
					}
					coefBits[c][z] = uint8(al + 1)
				}
			}
		}
	}
}

// decodeOldEOBRun is decodeOurs with an EOB run that carries over from a
// scan to the next one, as in image/jpeg before the fix. kept reports that
// a scan did start with a run left over (decKeptEOBRun).
func decodeOldEOBRun(r io.Reader) (res decodeResult, kept bool) {
	d := &decoder{decKeepEOBRun: true}
	defer func() { kept = d.decKeptEOBRun }()
	defer catchPanic(&res)
	res.img, res.err = d.decode(r, false)
	return
}

// sfExactPath runs f with the fast paths of decScanSeq and decScanProg off.
func sfExactPath[T any](f func() T) T {
	old := decMinFastBlocks
	decMinFastBlocks = math.MaxInt
	defer func() { decMinFastBlocks = old }()
	return f()
}

// sfRedo decodes again, for scanFixTolerated, the stream that its caller
// compared, from the caller's readers, and compares the results as the
// caller does.
type sfRedo struct {
	// oldEOBRun decodes with decKeepEOBRun (decodeOldEOBRun): its error,
	// whether a scan started with a run left over, and whether its result
	// is image/jpeg's.
	oldEOBRun func() (err error, kept, same bool)
	// exact decodes with the fast paths off (sfExactPath) and reports
	// whether its result is Decode's.
	exact func() bool
}

// scanFixTolerated reports whether a difference between Decode, which
// returned the error got or panicked, and the toolchain's image/jpeg on
// the stream data comes from the fix for CVE-2026-142766
// (golang.org/issue/83603), which this package applies whatever the Go
// release. It is false whenever the toolchain's image/jpeg has the fix, so
// that every comparison is strict there, and whenever Decode panicked.
// Otherwise the difference is allowed only if
//
//   - got is the error of a rule that the fix adds, and data does break
//     that rule (sfViolation, which does not use processSOS); or
//   - the EOB run that every scan now starts without explains it: Decode
//     with an EOB run that carries over from a scan to the next
//     (decKeepEOBRun) does carry one over, and gives exactly image/jpeg's
//     result or stops at the scan that breaks a rule of the fix, which
//     image/jpeg does not check (sfViolation's error); and Decode gives
//     the same result with its fast paths off, the code that mirrors
//     image/jpeg's. The image/jpeg of the toolchain cannot check that
//     result, so that is the only check it gets.
//
// It can go, with decKeepEOBRun, once CI's Go 1.27 is go1.27.6 or later.
func scanFixTolerated(data []byte, got error, gotPanic bool, redo sfRedo) bool {
	if sfStdFixed() || gotPanic {
		return false
	}
	v := sfViolation(data)
	if v != nil && sameError(got, v) {
		return true
	}
	err, kept, same := redo.oldEOBRun()
	if !kept || !(same || v != nil && sameError(err, v)) {
		return false
	}
	return redo.exact()
}

// sfTolerated is scanFixTolerated for compareDecode's results: got of
// Decode and want of image/jpeg, from readers made by mk.
func sfTolerated(data []byte, got, want decodeResult, mk func() io.Reader) bool {
	return scanFixTolerated(data, got.err, got.panic != nil, sfRedo{
		oldEOBRun: func() (error, bool, bool) {
			old, kept := decodeOldEOBRun(mk())
			return old.err, kept, diffDecode(old, want) == ""
		},
		exact: func() bool {
			return diffDecode(sfExactPath(func() decodeResult { return decodeOurs(mk()) }), got) == ""
		},
	})
}

// sfCases are the cases of image/jpeg's TestDecodeScans (reader_test.go
// has the test itself).
var sfCases = []struct {
	name        string
	progressive bool
	scans       []sfScan
	wantErr     error
}{
	{
		name:        "valid split then merged refinement",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 1, nil},
			{0, 0, 1, 0, nil},
			{1, 5, 0, 1, nil},
			{6, 63, 0, 1, nil},
			{1, 63, 1, 0, nil},
		},
	},
	{
		name:        "valid merged then split refinement",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 0, nil},
			{1, 63, 0, 1, nil},
			{1, 5, 1, 0, nil},
			{6, 63, 1, 0, nil},
		},
	},
	{
		name:        "valid at max scans",
		progressive: true,
		scans:       sfManyValidScans(100),
	},
	{
		name:        "too many valid scans",
		progressive: true,
		scans:       sfManyValidScans(101),
		wantErr:     UnsupportedError("too many scans"),
	},
	{
		name:        "repeated AC initial scan",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 0, nil},
			{1, 63, 0, 0, nil},
			{1, 63, 0, 0, nil},
		},
		wantErr: FormatError("inconsistent progressive scan"),
	},
	{
		name:        "repeated AC refinement scan",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 0, nil},
			{1, 63, 0, 1, nil},
			{1, 63, 1, 0, nil},
			{1, 63, 1, 0, nil},
		},
		wantErr: FormatError("inconsistent progressive scan"),
	},
	{
		name:        "refinement without initial scan",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 0, nil},
			{1, 63, 1, 0, nil},
		},
		wantErr: FormatError("inconsistent progressive scan"),
	},
	{
		name:        "overlapping spectral band",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 0, nil},
			{1, 10, 0, 0, nil},
			{5, 63, 0, 0, nil},
		},
		wantErr: FormatError("inconsistent progressive scan"),
	},
	{
		name:        "refinement skipping bit plane",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 0, nil},
			{1, 63, 0, 2, nil},
			{1, 63, 1, 0, nil},
		},
		wantErr: FormatError("inconsistent progressive scan"),
	},
	{
		name:        "Al out of range",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 14, nil},
		},
		wantErr: FormatError("bad successive approximation values"),
	},
	{
		name:        "Ah out of range",
		progressive: true,
		scans: []sfScan{
			{0, 0, 14, 13, nil},
		},
		wantErr: FormatError("bad successive approximation values"),
	},
	{
		name:        "eobRun reset between scans",
		progressive: true,
		scans: []sfScan{
			{0, 0, 0, 0, nil},
			{1, 5, 0, 0, []byte{0x80}}, // EOB run of 2 blocks on 1-block image
			{6, 63, 0, 0, []byte{}},    // empty scan data must fail, not inherit eobRun
		},
		wantErr: FormatError("missing 0xff00 sequence"),
	},
	{
		name:        "duplicate sequential scan",
		progressive: false,
		scans: []sfScan{
			{0, 63, 0, 0, nil},
			{0, 63, 0, 0, nil},
		},
		wantErr: FormatError("duplicate component scan"),
	},
}

// TestScanFixCases runs the cases of image/jpeg's TestDecodeScans through
// every reader, with the fast path forced on and not, and compares them
// with image/jpeg (compareDecode: strictly if it has the fix). It also
// checks sfViolation on them.
func TestScanFixCases(t *testing.T) {
	t.Logf("image/jpeg has the fix: %v", sfStdFixed())
	for _, tc := range sfCases {
		data := sfBuild(tc.progressive, tc.scans)
		wantV := tc.wantErr
		if tc.name == "eobRun reset between scans" {
			wantV = nil // An error of the entropy-coded data.
		}
		if v := sfViolation(data); !sameError(v, wantV) {
			t.Errorf("%s: sfViolation: %v, want %v", tc.name, v, wantV)
		}
		for _, min := range []int{0, math.MaxInt} {
			old := decMinFastBlocks
			decMinFastBlocks = min
			for _, r := range readers {
				name := fmt.Sprintf("%s/min%d/%s", tc.name, min, r.name)
				if _, err := Decode(r.mk(data)); !sameError(err, tc.wantErr) {
					t.Errorf("%s: Decode: got err %v, want %v", name, err, tc.wantErr)
				}
				compareDecode(t, name, data, r.mk)
			}
			decMinFastBlocks = old
		}
		if sfStdFixed() {
			if _, err := std.Decode(bytes.NewReader(data)); !sameError(err, tc.wantErr) {
				t.Errorf("%s: image/jpeg: got err %v, want %v", tc.name, err, tc.wantErr)
			}
		}
	}
}

// TestScanFixOldEOBRun checks decKeepEOBRun, the old behaviour that the
// tests compare with an image/jpeg without the fix: the EOB run left over
// by the second scan of the "eobRun reset between scans" case covers the
// third scan, which then needs no data.
func TestScanFixOldEOBRun(t *testing.T) {
	data := sfBuild(true, sfCases[11].scans)
	if sfCases[11].name != "eobRun reset between scans" {
		t.Fatalf("sfCases[11] is %q", sfCases[11].name)
	}
	for _, min := range []int{0, math.MaxInt} {
		old := decMinFastBlocks
		decMinFastBlocks = min
		got, kept := decodeOldEOBRun(bytes.NewReader(data))
		decMinFastBlocks = old
		if got.err != nil || got.panic != nil || !kept {
			t.Fatalf("min%d: %v (kept a run: %v), want an image from a kept run", min, got, kept)
		}
		if !sfStdFixed() {
			if d := diffDecode(got, decodeStd(bytes.NewReader(data))); d != "" {
				t.Errorf("min%d: image/jpeg without the fix: %s", min, d)
			}
		}
	}
}

// TestScanFixEOBRunReset checks, whatever the toolchain, that every scan
// starts without an EOB run on streams where a run of more than one block
// is left over (sfCases has a run of one): the next scan must then read
// its own data, which is missing or too short, while with the run kept
// (decodeOldEOBRun, image/jpeg before the fix) the stream decodes.
func TestScanFixEOBRunReset(t *testing.T) {
	missing := FormatError("missing 0xff00 sequence")
	for _, c := range []struct {
		name string
		data []byte
	}{
		// EOB1 with the extra bit 1, a run of 3 on a 1-block image.
		{"1 block, 2 left", sfBuild(true, []sfScan{{0, 0, 0, 0, nil}, {1, 5, 0, 0, []byte{0xa0}}, {6, 63, 0, 0, []byte{}}})},
		// EOB, EOB, EOB, then a run of 3 at the last of 4 blocks: the run
		// left covers half of the next scan, whose data has two EOBs.
		{"4 blocks, 2 left", sfBuildSized(16, 0x00, true, []sfScan{{0, 0, 0, 0, nil}, {1, 5, 0, 0, []byte{0x14}}, {6, 63, 0, 0, []byte{0x3f}}})},
		// EOB14 with the extra bits all 1, a run of 32767 on 4 blocks.
		{"4 blocks, 32763 left", sfBuildSized(16, 0x01, true, []sfScan{{0, 0, 0, 0, nil}, {1, 5, 0, 0, []byte{0x7f, 0xfe}}, {6, 63, 0, 0, []byte{}}})},
	} {
		if v := sfViolation(c.data); v != nil {
			t.Errorf("%s: sfViolation: %v, want nil", c.name, v)
		}
		for _, min := range []int{0, math.MaxInt} {
			old := decMinFastBlocks
			decMinFastBlocks = min
			for _, r := range readers {
				name := fmt.Sprintf("%s/min%d/%s", c.name, min, r.name)
				if _, err := Decode(r.mk(c.data)); !sameError(err, missing) {
					t.Errorf("%s: Decode: got err %v, want %v", name, err, missing)
				}
				if got, kept := decodeOldEOBRun(r.mk(c.data)); got.err != nil || got.panic != nil || !kept {
					t.Errorf("%s: with the run kept: %v (kept a run: %v), want an image from a kept run", name, got, kept)
				}
				compareDecode(t, name, c.data, r.mk)
			}
			decMinFastBlocks = old
		}
		if sfStdFixed() {
			if _, err := std.Decode(bytes.NewReader(c.data)); !sameError(err, missing) {
				t.Errorf("%s: image/jpeg: got err %v, want %v", c.name, err, missing)
			}
		}
	}
}

// sfCountReader counts the bytes read.
type sfCountReader struct {
	r io.Reader
	n int
}

func (r *sfCountReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.n += n
	return n, err
}

// sfEOBRunJPEG builds the stream of the denial of service fixed by
// golang.org/issue/83603: a side x side progressive gray image (side a
// multiple of 8) with a DC scan and then the AC scans of the script, each
// of them a few EOB14 symbols (runs of 32767 blocks) that cover the image.
// Every scan costs a pass over all the blocks; image/jpeg without the fix
// took 28.9 s for 10000 such scans of a 4096x4096 image.
func sfEOBRunJPEG(side int, script []sfScan) []byte {
	blocks := (side / 8) * (side / 8)
	dc := &decJPEGBuilder{}
	for i := 0; i < blocks; i++ {
		dc.bits(0, 1)
	}
	dc.flush()
	ac := &decJPEGBuilder{}
	for left := blocks; left > 0; left -= 32767 {
		ac.bits(0, 1)
		ac.bits(1<<14-1, 14)
	}
	ac.flush()
	scans := []sfScan{{0, 0, 0, 0, dc.b}}
	for _, s := range script {
		s.data = ac.b
		scans = append(scans, s)
	}
	return sfBuildSized(side, 0x01, true, scans)
}

// sfSOSEnd returns the offset just past the header of the k-th (from 1)
// SOS segment of data.
func sfSOSEnd(data []byte, k int) int {
	for i := 0; i+3 < len(data); i++ {
		if data[i] == 0xff && data[i+1] == sosMarker {
			if k--; k == 0 {
				return i + 2 + (int(data[i+2])<<8 | int(data[i+3]))
			}
		}
	}
	return -1
}

// TestScanFixEOBRunScans decodes streams of many AC scans of EOB runs over
// a large image, the denial of service of golang.org/issue/83603: the
// scans of the proof of concept (the same AC scan, over and over), and a
// valid progression longer than maxScans (sfManyValidScans). Decode must
// stop at the first scan that breaks a rule, with its error, having read
// at most one buffer past that scan's header; and image/jpeg, if it has
// the fix, must return the same error.
func TestScanFixEOBRunScans(t *testing.T) {
	side, n := 4096, 10000
	if testing.Short() {
		side, n = 512, 1000
	}
	repeated := make([]sfScan, n)
	for i := range repeated {
		repeated[i] = sfScan{1, 63, 0, 0, nil}
	}
	for _, c := range []struct {
		name    string
		script  []sfScan
		stop    int // The scan (from 1) at which Decode stops.
		wantErr error
	}{
		{"repeated", repeated, 3, FormatError("inconsistent progressive scan")},
		{"progression", sfManyValidScans(127)[1:], maxScans + 1, UnsupportedError("too many scans")},
	} {
		data := sfEOBRunJPEG(side, c.script)
		if v := sfViolation(data); !sameError(v, c.wantErr) {
			t.Errorf("%s: sfViolation: %v, want %v", c.name, v, c.wantErr)
		}
		for _, min := range []int{0, math.MaxInt} {
			old := decMinFastBlocks
			decMinFastBlocks = min
			r := &sfCountReader{r: bytes.NewReader(data)}
			_, err := Decode(r)
			decMinFastBlocks = old
			if !sameError(err, c.wantErr) {
				t.Errorf("%s/min%d: Decode: got err %v, want %v", c.name, min, err, c.wantErr)
			}
			if limit := sfSOSEnd(data, c.stop) + 4096; r.n > limit {
				t.Errorf("%s/min%d: Decode read %d of %d bytes, want at most %d", c.name, min, r.n, len(data), limit)
			}
		}
		if sfStdFixed() {
			if _, err := std.Decode(bytes.NewReader(data)); !sameError(err, c.wantErr) {
				t.Errorf("%s: image/jpeg: got err %v, want %v", c.name, err, c.wantErr)
			}
		}
	}
	// The longest progression that decodes: maxScans scans, the image
	// read maxScans times.
	data := sfEOBRunJPEG(side, sfManyValidScans(maxScans)[1:])
	if m, err := Decode(bytes.NewReader(data)); err != nil {
		t.Errorf("%d valid scans: Decode: %v", maxScans, err)
	} else if m.Bounds().Dx() != side {
		t.Errorf("%d valid scans: Decode: bounds %v", maxScans, m.Bounds())
	}
}

// TestScanFixViolationAgrees checks sfViolation against Decode on
// generated progressive and sequential streams and on mutated corpus
// files: Decode returns an error of the fix's rules only where
// sfViolation finds that one, and never decodes a stream in which
// sfViolation finds one.
func TestScanFixViolationAgrees(t *testing.T) {
	newErr := func(err error) bool {
		switch err {
		case UnsupportedError("too many scans"), FormatError("inconsistent progressive scan"), FormatError("duplicate component scan"):
			return true
		}
		return false
	}
	n := 2000
	if testing.Short() {
		n = 300
	}
	rng := rand.New(rand.NewSource(83603))
	var inputs [][]byte
	for i := 0; i < n; i++ {
		inputs = append(inputs, pgRandomJPEG(rng, 40, false, i%5 == 4), decRandomJPEG(rng, 40))
	}
	for i, f := range corpusFiles(t) {
		if testing.Short() && i%4 != 0 {
			continue
		}
		data := readFile(t, f)
		inputs = append(inputs, mutate(rng, data), mutate(rng, data))
	}
	found := map[string]int{}
	for i, data := range inputs {
		_, err := Decode(bytes.NewReader(data))
		v := sfViolation(data)
		if v != nil {
			found[v.Error()]++
		}
		switch {
		case v != nil && err == nil:
			t.Errorf("input %d: Decode succeeds, but sfViolation finds %v", i, v)
		case newErr(err) && !sameError(err, v):
			t.Errorf("input %d: Decode: %v, but sfViolation finds %v", i, err, v)
		}
	}
	t.Logf("violations found in %d inputs: %v", len(inputs), found)
	if len(found) < 2 {
		t.Errorf("violations found: %v, want at least two kinds", found)
	}
}
