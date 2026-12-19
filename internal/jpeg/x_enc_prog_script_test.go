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
	std "image/jpeg"
	mbits "math/bits"
	"math/rand"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lEx0/go-jpeg-turbo/internal/encoracle"
	"github.com/lEx0/go-jpeg-turbo/internal/ljref"
)

// The scripts of jpeg_simple_progression as jpegtran's -scans reads them:
// the YCbCr one is wizard.txt's example "equivalent to the default script
// used by cjpeg -progressive for YCbCr images", the other the all-purpose
// script of jcparam.c for one component.
const (
	xProgScript3Text = `0,1,2: 0-0, 0, 1;
0: 1-5, 0, 2;
2: 1-63, 0, 1;
1: 1-63, 0, 1;
0: 6-63, 0, 2;
0: 1-63, 2, 1;
0,1,2: 0-0, 1, 0;
2: 1-63, 1, 0;
1: 1-63, 1, 0;
0: 1-63, 1, 0;
`
	xProgScript1Text = `0: 0-0, 0, 1;
0: 1-5, 0, 2;
0: 6-63, 0, 2;
0: 1-63, 2, 1;
0: 0-0, 1, 0;
0: 1-63, 1, 0;
`
)

// xProgScriptText writes script in the syntax of jpegtran's -scans
// (wizard.txt), a scan per line.
func xProgScriptText(script []xProgScan) string {
	var b strings.Builder
	for _, s := range script {
		for i, c := range s.comps[:s.nc] {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprint(&b, c)
		}
		fmt.Fprintf(&b, ": %d-%d, %d, %d;\n", s.ss, s.se, s.ah, s.al)
	}
	return b.String()
}

// xProgCheckScript is C-E4: it reports whether script is a progression
// that the coders can code for a store of nComp components with the
// sampling factors hv (h, v per component) and that every decoder must
// take, with Ah and Al at most maxAl (13 for ITU T.81's Table B.3, 10 for
// libjpeg's MAX_AH_AL). The rules are those of ITU T.81 B.2.3 and G.1.1.1
// and libjpeg's validate_script, and one of the encoder's own:
//
//   - 1 to 100 scans (the encoder's limit, far above the scripts it uses);
//   - a scan has 1 to nComp components, in the frame's order, and in an
//     interleaved scan at most 10 blocks per MCU;
//   - 0 <= Ss <= Se <= 63; a DC scan (Ss = 0) has Se = 0, an AC scan
//     (Ss > 0) one component, whose DC coefficient a scan sent before;
//   - per component and coefficient, the first scan has Ah = 0 (and any
//     Al), each later one Ah = the previous scan's Al and Al = Ah - 1;
//   - the encoder's rule: at the end every coefficient of every component
//     has been sent down to bit 0, so that the file holds the store whole.
func xProgCheckScript(script []xProgScan, nComp int, hv [3][2]int, maxAl int) error {
	if len(script) == 0 || len(script) > 100 {
		return fmt.Errorf("%d scans", len(script))
	}
	// sent[c][k] is the lowest bit of coefficient k of component c that a
	// scan has sent, -1 before its first scan.
	var sent [3][blockSize]int
	for c := range sent {
		for k := range sent[c] {
			sent[c][k] = -1
		}
	}
	for i, s := range script {
		nc := int(s.nc)
		if nc < 1 || nc > nComp {
			return fmt.Errorf("scan %d: %d components", i, nc)
		}
		blocks := 0
		for j, c := range s.comps[:nc] {
			if int(c) >= nComp || j > 0 && c <= s.comps[j-1] {
				return fmt.Errorf("scan %d: components %v", i, s.comps[:nc])
			}
			blocks += hv[c][0] * hv[c][1]
		}
		if nc > 1 && blocks > 10 {
			return fmt.Errorf("scan %d: %d blocks per MCU", i, blocks)
		}
		if s.ss > s.se || s.se >= blockSize {
			return fmt.Errorf("scan %d: band %d-%d", i, s.ss, s.se)
		}
		if int(s.ah) > maxAl || int(s.al) > maxAl {
			return fmt.Errorf("scan %d: Ah %d, Al %d", i, s.ah, s.al)
		}
		if s.ss == 0 && s.se != 0 {
			return fmt.Errorf("scan %d: a DC scan with AC coefficients", i)
		}
		if s.ss != 0 && nc != 1 {
			return fmt.Errorf("scan %d: an AC scan of %d components", i, nc)
		}
		if s.ah != 0 && s.al != s.ah-1 {
			return fmt.Errorf("scan %d: a refinement from bit %d to %d", i, s.ah, s.al)
		}
		for _, c := range s.comps[:nc] {
			if s.ss != 0 && sent[c][0] < 0 {
				return fmt.Errorf("scan %d: AC coefficients of component %d before its DC coefficient", i, c)
			}
			for k := s.ss; k <= s.se; k++ {
				want := -1
				if s.ah != 0 {
					want = int(s.ah)
				}
				if sent[c][k] != want {
					return fmt.Errorf("scan %d: coefficient %d of component %d sent down to bit %d, the scan's Ah is %d", i, k, c, sent[c][k], s.ah)
				}
				sent[c][k] = int(s.al)
			}
		}
	}
	for c := range nComp {
		for k := range blockSize {
			if sent[c][k] != 0 {
				return fmt.Errorf("coefficient %d of component %d sent down to bit %d at the end", k, c, sent[c][k])
			}
		}
	}
	return nil
}

// xProgFactors returns the sampling factors of layout l.
func xProgFactors(l xEncLayout) (hv [3][2]int) {
	f := l.factors()
	for c, f := range f[:l.nComp] {
		hv[c] = [2]int{int(f >> 4), int(f & 15)}
	}
	return hv
}

// Kinds of xProgRandomScript.
const (
	xProgMixed    = iota // random bands and bit positions
	xProgSpectral        // spectral selection only: Al = 0 everywhere
	xProgDeep            // successive approximation from maxAl in every band
	xProgSplitDC         // a DC progression per component, each its own Al
	xProgKinds
)

// xProgRandomScript returns a random script of the given kind for nComp
// components that xProgCheckScript accepts with maxAl (the layouts have
// at most 6 blocks per MCU). Per component, the AC coefficients are cut
// into random bands, each sent first with its Al and then refined a bit at
// a time, in the bands of the first scans or, when the bands share their
// Al, in new random bands per refinement; the DC coefficients are sent in
// stages of an interleaved scan, or of one scan per component, or of a
// random grouping, or (xProgSplitDC) in a progression per component. The
// chains of scans are then merged in a random order that sends each DC
// coefficient before the AC coefficients of its component.
func xProgRandomScript(rng *rand.Rand, nComp, maxAl, kind int) []xProgScan {
	randAl := func() uint8 {
		switch kind {
		case xProgSpectral:
			return 0
		case xProgDeep:
			return uint8(maxAl)
		}
		return uint8(rng.Intn(maxAl + 1))
	}
	// bands cuts 1..63 into n random bands.
	bands := func(n int) [][2]uint8 {
		cuts := rng.Perm(62)[:n-1] // band starts 2..63
		slices.Sort(cuts)
		var b [][2]uint8
		lo := 1
		for _, c := range cuts {
			b = append(b, [2]uint8{uint8(lo), uint8(c + 1)})
			lo = c + 2
		}
		return append(b, [2]uint8{uint8(lo), 63})
	}
	scan := func(comps []uint8, ss, se, ah, al uint8) xProgScan {
		s := xProgScan{nc: uint8(len(comps)), ss: ss, se: se, ah: ah, al: al}
		copy(s.comps[:], comps)
		return s
	}
	for {
		var chains [][]xProgScan
		// The DC progression(s).
		if kind == xProgSplitDC || nComp == 1 {
			for c := range uint8(nComp) {
				var ch []xProgScan
				al := randAl()
				ch = append(ch, scan([]uint8{c}, 0, 0, 0, al))
				for ; al > 0; al-- {
					ch = append(ch, scan([]uint8{c}, 0, 0, al, al-1))
				}
				chains = append(chains, ch)
			}
		} else {
			groupings := [][][]uint8{{{0, 1, 2}}, {{0}, {1}, {2}}, {{0}, {1, 2}}, {{0, 2}, {1}}, {{2}, {0, 1}}}
			mode := rng.Intn(len(groupings) + 1)
			var ch []xProgScan
			stage := func(ah, al uint8) {
				g := mode
				if g == len(groupings) {
					g = rng.Intn(len(groupings)) // a grouping per stage
				}
				for _, comps := range groupings[g] {
					ch = append(ch, scan(comps, 0, 0, ah, al))
				}
			}
			al := randAl()
			stage(0, al)
			for ; al > 0; al-- {
				stage(al, al-1)
			}
			chains = append(chains, ch)
		}
		// The AC progressions.
		for c := range uint8(nComp) {
			n := 1 + rng.Intn(4)
			if kind == xProgSpectral {
				n = 1 + rng.Intn(12)
			}
			if kind == xProgDeep {
				n = 1 + rng.Intn(2)
			}
			if rng.Intn(2) == 0 {
				// One Al for every band, the refinements in new bands.
				var ch []xProgScan
				al := randAl()
				for _, b := range bands(n) {
					ch = append(ch, scan([]uint8{c}, b[0], b[1], 0, al))
				}
				for ; al > 0; al-- {
					for _, b := range bands(1 + rng.Intn(3)) {
						ch = append(ch, scan([]uint8{c}, b[0], b[1], al, al-1))
					}
				}
				chains = append(chains, ch)
				continue
			}
			for _, b := range bands(n) {
				var ch []xProgScan
				al := randAl()
				ch = append(ch, scan([]uint8{c}, b[0], b[1], 0, al))
				for ; al > 0; al-- {
					ch = append(ch, scan([]uint8{c}, b[0], b[1], al, al-1))
				}
				chains = append(chains, ch)
			}
		}
		total := 0
		for _, ch := range chains {
			total += len(ch)
		}
		if total > 100 {
			continue
		}
		// Merge the chains.
		next := make([]int, len(chains))
		var dcSent [3]bool
		var script []xProgScan
		for len(script) < total {
			var ready []int
			for i, ch := range chains {
				if next[i] == len(ch) {
					continue
				}
				if s := ch[next[i]]; s.ss != 0 && !dcSent[s.comps[0]] {
					continue
				}
				ready = append(ready, i)
			}
			i := ready[rng.Intn(len(ready))]
			s := chains[i][next[i]]
			next[i]++
			if s.ss == 0 {
				for _, c := range s.comps[:s.nc] {
					dcSent[c] = true
				}
			}
			script = append(script, s)
		}
		return script
	}
}

// xProgRun is a filled coefficient store, possibly with crafted
// coefficients, in a pooled progressive encoder, for coding with any
// script through xProgCode: the test-only script encoder.
type xProgRun struct {
	name string
	x    *xProgEncoder
	l    xEncLayout
	size image.Point
	// seq is the sequential file of the store: the segments of the
	// sequential encode of the image up to its SOS segment, then the
	// store's blocks coded by seqFromStore, then EOI.
	seq []byte
}

// xProgNewRun fills a store for m with the options o and lets craft (if
// not nil) change its coefficients; the bitmaps are then set again from
// the coefficients.
func xProgNewRun(name string, m image.Image, o *XEncOptions, craft func(st *xEncStore)) (*xProgRun, error) {
	q, l, core, _, err := xEncPrepare(context.Background(), m, o)
	if err != nil {
		return nil, err
	}
	r := &xProgRun{name: name, x: xGetProg(), l: l, size: m.Bounds().Size()}
	st := &r.x.st
	if err := xStoreOpen(st, m.Bounds(), l, 0, nil); err != nil {
		xPutProg(r.x)
		return nil, err
	}
	if err := xStoreFill(&r.x.e, st, nil, m, q, l, core); err != nil {
		r.close()
		return nil, err
	}
	if craft != nil {
		craft(st)
		for ci := range st.comp[:st.nComp] {
			c := &st.comp[ci]
			for k := range c.coefs {
				c.nzs[k] = encNZ(&c.coefs[k])
			}
		}
	}
	seq, err := XAppend(context.Background(), nil, m, o)
	if err != nil {
		r.close()
		return nil, err
	}
	head, err := xProgUpToSOS(seq)
	if err != nil {
		r.close()
		return nil, err
	}
	r.seq = append(append(head, seqFromStore(st)...), 0xff, eoiMarker)
	return r, nil
}

// xProgUpToSOS returns the segments of a sequential file up to the end of
// its SOS segment.
func xProgUpToSOS(b []byte) ([]byte, error) {
	for i := 2; i+4 <= len(b); {
		if b[i] != 0xff {
			return nil, errors.New("no marker")
		}
		n := 2 + (int(b[i+2])<<8 | int(b[i+3]))
		if b[i+1] == sosMarker {
			return slices.Clone(b[:i+n]), nil
		}
		i += n
	}
	return nil, errors.New("no SOS segment")
}

func (r *xProgRun) close() {
	xStoreClose(&r.x.st, nil)
	xPutProg(r.x)
}

// encode codes the store with script.
func (r *xProgRun) encode(script []xProgScan) ([]byte, error) {
	return xProgCode(r.x, nil, nil, r.size, r.l, script)
}

// check checks the progressive file prog of script: the white-box decode
// gives the store (xProgCheckCoefs); image/jpeg and jpeg.Decode decode it
// to the samples of the sequential file r.seq; and internal/ljref, which
// is written from T.81 alone, reads it with the script's scan headers and
// table selectors, finds every scan coded with the optimal tables of its
// own symbols as libjpeg builds them (CheckOptimal), and the coefficients
// of r.seq.
func (r *xProgRun) check(prog []byte, script []xProgScan) (*ljref.File, error) {
	if err := xProgCheckCoefs(prog, &r.x.st); err != nil {
		return nil, err
	}
	for _, dec := range []struct {
		name   string
		decode func([]byte) (image.Image, error)
	}{
		{"image/jpeg", func(b []byte) (image.Image, error) { return std.Decode(bytes.NewReader(b)) }},
		{"jpeg.Decode", func(b []byte) (image.Image, error) { return Decode(bytes.NewReader(b)) }},
	} {
		ms, err := dec.decode(r.seq)
		if err != nil {
			return nil, fmt.Errorf("%s: sequential file: %v", dec.name, err)
		}
		mp, err := dec.decode(prog)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", dec.name, err)
		}
		if err := xSamplesEqual(mp, ms); err != nil {
			return nil, fmt.Errorf("%s: %v", dec.name, err)
		}
	}
	f, err := ljref.Decode(prog)
	if err != nil {
		return nil, err
	}
	if f.SOF != 0xc2 || len(f.Scans) != len(script) {
		return nil, fmt.Errorf("ljref: SOF %#x, %d scans, want 0xc2 and %d", f.SOF, len(f.Scans), len(script))
	}
	for i, s := range script {
		fs := &f.Scans[i]
		if fs.Ss != int(s.ss) || fs.Se != int(s.se) || fs.Ah != int(s.ah) || fs.Al != int(s.al) || len(fs.Comps) != int(s.nc) {
			return nil, fmt.Errorf("ljref: scan %d: %+v, want %+v", i, fs, s)
		}
		for j, c := range s.comps[:s.nc] {
			var td, ta int
			if s.ss == 0 && s.ah == 0 {
				td = int(min(c, 1))
			}
			if s.ss != 0 {
				ta = int(min(c, 1))
			}
			if fs.Comps[j] != int(c) || fs.Td[j] != td || fs.Ta[j] != ta {
				return nil, fmt.Errorf("ljref: scan %d, component %d: %d with tables %d/%d, want %d with %d/%d", i, j, fs.Comps[j], fs.Td[j], fs.Ta[j], c, td, ta)
			}
		}
	}
	if err := ljref.CheckOptimal(f); err != nil {
		return nil, err
	}
	fseq, err := ljref.Decode(r.seq)
	if err != nil {
		return nil, fmt.Errorf("ljref: sequential file: %v", err)
	}
	if err := ljref.SameCoefficients(f, fseq); err != nil {
		return nil, err
	}
	return f, nil
}

// jpegtran checks the tail of prog against jpegtran's transcode of r.seq
// with -progressive (script nil) or with -scans and script's text.
func (r *xProgRun) jpegtran(path, dir string, prog []byte, script []xProgScan) error {
	args := encoracle.ProgressiveArgs
	if script != nil {
		f, err := os.CreateTemp(dir, "scans")
		if err != nil {
			return err
		}
		_, err = f.WriteString(xProgScriptText(script))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		args = []string{"-copy", "none", "-scans", f.Name()}
	}
	jt, err := encoracle.Jpegtran(path, r.seq, args...)
	if err != nil {
		return err
	}
	want, err := encoracle.Tail(jt)
	if err != nil {
		return err
	}
	_, got, _, err := encoracle.SplitSOF(prog)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("jpegtran: %s", xProgFirstDiff(got, want))
	}
	return nil
}

// xJpegtranOpt returns the jpegtran that $JPEGTURBO_JPEGTRAN names if it
// is a 3.2.x release, else "".
func xJpegtranOpt(t *testing.T) string {
	path := os.Getenv(encoracle.JpegtranEnv)
	if path == "" {
		return ""
	}
	if _, err := encoracle.JpegtranVersion(path); err != nil {
		t.Logf("not checking with jpegtran: %v", err)
		return ""
	}
	return path
}

// TestScriptRules is C-E4: the two scripts of the encoder are valid
// progressions (xProgCheckScript, with libjpeg's limit on Al) for every
// layout, are jpeg_simple_progression's (as jpegtran's -scans reads
// them), and the encoder codes the 10-scan script for every layout of
// three components (a *Gray source with a three-component Subsampling
// included) and the 6-scan one for a single component. The checker
// itself rejects each rule's violation, and accepts every random script.
func TestScriptRules(t *testing.T) {
	for _, gray := range []bool{false, true} {
		for _, sub := range xSubsamplings {
			r := image.Rect(0, 0, 21, 19)
			var m image.Image = image.NewRGBA(r)
			if gray {
				m = image.NewGray(r)
			}
			l, _, _ := xEncRoute(m, sub)
			script := xProgScript(int(l.nComp))
			if err := xProgCheckScript(script, int(l.nComp), xProgFactors(l), 10); err != nil {
				t.Errorf("gray %v, %v: %v", gray, sub, err)
			}
			want := map[uint8]int{1: 6, 3: 10}[l.nComp]
			f, err := ljref.Decode(xProg(t, context.Background(), m, &XEncOptions{Subsampling: sub}))
			if err != nil {
				t.Fatal(err)
			}
			if len(script) != want || len(f.Scans) != want || len(f.Comps) != int(l.nComp) {
				t.Errorf("gray %v, %v: %d components, %d scans in the script and %d in the file, want %d", gray, sub, l.nComp, len(script), len(f.Scans), want)
			}
		}
	}
	if got := xProgScriptText(xProgScript(3)); got != xProgScript3Text {
		t.Errorf("three components:\n%s\nwant\n%s", got, xProgScript3Text)
	}
	if got := xProgScriptText(xProgScript(1)); got != xProgScript1Text {
		t.Errorf("one component:\n%s\nwant\n%s", got, xProgScript1Text)
	}

	hv420 := [3][2]int{{2, 2}, {1, 1}, {1, 1}}
	good := xProgScript(3)
	edit := func(f func(s []xProgScan) []xProgScan) []xProgScan { return f(slices.Clone(good)) }
	bad := map[string][]xProgScan{
		"no scans":             {},
		"101 scans":            append(edit(func(s []xProgScan) []xProgScan { return s }), make([]xProgScan, 91)...),
		"components reversed":  edit(func(s []xProgScan) []xProgScan { s[0].comps = [3]uint8{0, 2, 1}; return s }),
		"component 3":          edit(func(s []xProgScan) []xProgScan { s[2].comps[0] = 3; return s }),
		"no components":        edit(func(s []xProgScan) []xProgScan { s[1].nc = 0; return s }),
		"DC with AC":           edit(func(s []xProgScan) []xProgScan { s[0].se = 5; return s }),
		"interleaved AC":       edit(func(s []xProgScan) []xProgScan { s[2].nc, s[2].comps = 2, [3]uint8{1, 2}; return s }),
		"band past 63":         edit(func(s []xProgScan) []xProgScan { s[4].se = 64; return s }),
		"band reversed":        edit(func(s []xProgScan) []xProgScan { s[1].ss, s[1].se = 5, 1; return s }),
		"AC before DC":         edit(func(s []xProgScan) []xProgScan { s[0], s[1] = s[1], s[0]; return s }),
		"refinement first":     edit(func(s []xProgScan) []xProgScan { s[4], s[5] = s[5], s[4]; return s }),
		"two bits at once":     edit(func(s []xProgScan) []xProgScan { s[5].ah, s[5].al = 2, 0; return s[:9] }),
		"Al above the limit":   edit(func(s []xProgScan) []xProgScan { s[1].al = 11; return s }),
		"sent twice":           edit(func(s []xProgScan) []xProgScan { return append(s, s[2]) }),
		"not sent whole":       edit(func(s []xProgScan) []xProgScan { return s[:9] }),
		"a coefficient unsent": edit(func(s []xProgScan) []xProgScan { s[4].ss = 7; return s }),
	}
	for name, s := range bad {
		if err := xProgCheckScript(s, 3, hv420, 10); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := xProgCheckScript(good, 3, [3][2]int{{4, 2}, {1, 1}, {1, 1}}, 10); err != nil {
		t.Errorf("10 blocks per MCU: %v", err)
	}
	if err := xProgCheckScript(good, 3, [3][2]int{{3, 3}, {1, 1}, {1, 1}}, 10); err == nil {
		t.Errorf("11 blocks per MCU: accepted")
	}
	rng := rand.New(rand.NewSource(3))
	for i := range 2000 {
		nComp := []int{1, 3}[i%2]
		maxAl := []int{0, 1, 10, 13}[i/2%4]
		script := xProgRandomScript(rng, nComp, maxAl, i/8%xProgKinds)
		if err := xProgCheckScript(script, nComp, hv420, maxAl); err != nil {
			t.Fatalf("random script %d: %v\n%s", i, err, xProgScriptText(script))
		}
	}
}

// xProgScriptCase is an image, its options, a craft of its store and a
// script.
type xProgScriptCase struct {
	name   string
	m      image.Image
	o      XEncOptions
	craft  func(*xEncStore)
	script []xProgScan // nil: the encoder's
}

// xProgCraftRandom returns a craft that gives every block of a store
// random coefficients over the whole range the sequential encoder codes:
// DC coefficients in [-1023, 1023] (differences of 11 bits at most), AC
// coefficients in [-1023, 1023], each block with a random density, some
// blocks with every coefficient at the extremes.
func xProgCraftRandom(seed int64) func(*xEncStore) {
	return func(st *xEncStore) {
		rng := rand.New(rand.NewSource(seed))
		for ci := range st.comp[:st.nComp] {
			c := &st.comp[ci]
			for k := range c.coefs {
				b := &c.coefs[k]
				*b = [blockSize]int16{}
				switch rng.Intn(8) {
				case 0: // empty
				case 1: // extremes
					for z := range b {
						b[z] = int16(1023 - 2046*rng.Intn(2))
					}
				default:
					density := rng.Intn(64)
					for z := range b {
						if rng.Intn(64) < density {
							v := rng.Intn(1 << uint(1+rng.Intn(10)))
							b[z] = int16(min(v, 1023) * (1 - 2*rng.Intn(2)))
						}
					}
				}
			}
		}
	}
}

// xProgScriptCases returns n random cases of TestProgScripts: random
// images (makers, sizes from 1 to 80, subsamplings, qualities), half of
// them with random crafted stores, each with a random script of Al at most
// maxAl, the four kinds in turn; every eighth case has the encoder's
// script. Images whose sequential encode panics are drawn again.
func xProgScriptCases(seed int64, n, maxAl int) []xProgScriptCase {
	rng := rand.New(rand.NewSource(seed))
	var cs []xProgScriptCase
	for i := range n {
		var (
			name string
			m    image.Image
			o    XEncOptions
		)
		for m == nil || xSeqPanics(m, &o) {
			mk := xMakers[rng.Intn(len(xMakers))]
			f := fills(int64(i))[rng.Intn(4)]
			size := image.Pt(1+rng.Intn(80), 1+rng.Intn(80))
			org := xOrigins[i%len(xOrigins)]
			m = mk.make(image.Rectangle{org, org.Add(size)}, f.f)
			o = XEncOptions{Quality: 1 + rng.Intn(100), Subsampling: xSubsamplings[rng.Intn(len(xSubsamplings))]}
			name = fmt.Sprintf("%d:%s/%s/%v/%v/q%d", i, mk.name, f.name, size, o.Subsampling, o.Quality)
		}
		l, _, _ := xEncRoute(m, o.Subsampling)
		c := xProgScriptCase{name: name, m: m, o: o}
		if i%2 == 1 {
			c.craft = xProgCraftRandom(int64(i))
			c.name += "/crafted"
		}
		if i%8 != 7 {
			c.script = xProgRandomScript(rng, int(l.nComp), maxAl, i%xProgKinds)
		}
		cs = append(cs, c)
	}
	return cs
}

// TestProgScripts runs the test-only script encoder (xProgRun: the store
// of an image, or a crafted store, coded by the encoder's coders with any
// valid script) on random cases with Al up to 13, T.81's limit, and checks
// each file with xProgRun.check: the white-box decode, both decoders, and
// internal/ljref's reading of its scans and tables.
func TestProgScripts(t *testing.T) {
	n := 600
	if testing.Short() {
		n = 120
	}
	cases := xProgScriptCases(1, n, 13)
	var checked atomic.Int64
	xParallel(len(cases), func(i int) {
		c := cases[i]
		r, err := xProgNewRun(c.name, c.m, &c.o, c.craft)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		defer r.close()
		script := c.script
		if script == nil {
			script = xProgScript(r.x.st.nComp)
		}
		if err := xProgCheckScript(script, int(r.l.nComp), xProgFactors(r.l), 13); err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		prog, err := r.encode(script)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		if _, err := r.check(prog, script); err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, xProgScriptText(script))
			return
		}
		checked.Add(1)
	})
	t.Logf("%d cases", checked.Load())
}

// TestJpegtranScripts holds the script encoder against libjpeg-turbo
// 3.2.x's jpegtran -scans (which builds optimal tables per scan as for
// -progressive) on random cases with Al up to 10, libjpeg's limit: the
// same bytes from SOF2 to EOI. Skipped without jpegtran.
func TestJpegtranScripts(t *testing.T) {
	path := xJpegtran(t)
	dir := t.TempDir()
	n := 600
	if testing.Short() {
		n = 100
	}
	cases := xProgScriptCases(2, n, 10)
	var checked atomic.Int64
	xParallel(len(cases), func(i int) {
		c := cases[i]
		r, err := xProgNewRun(c.name, c.m, &c.o, c.craft)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		defer r.close()
		script := c.script
		if script == nil {
			script = xProgScript(r.x.st.nComp)
		}
		prog, err := r.encode(script)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			return
		}
		if err := r.jpegtran(path, dir, prog, c.script); err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, xProgScriptText(script))
			return
		}
		checked.Add(1)
	})
	t.Logf("%d of %d cases equal to jpegtran's files", checked.Load(), len(cases))
}

// xProgBECorr is the number of correction bits of the blocks of the BE
// case in turn: the EOB run's buffered bits reach exactly 938, which
// forces the run out, and 937, which does not.
var xProgBECorr = func() []int {
	var c []int
	for _, last := range []int{56, 55} {
		for range 14 {
			c = append(c, 63)
		}
		c = append(c, last)
	}
	return append(c, 1, 62, 40, 63, 7)
}()

// xProgBERuns returns the counts of the EOB run symbols of a refinement
// scan of n blocks that each join the run with xProgBECorr's correction
// bits in turn, by jcphuff.c's rule: a run goes out once its correction
// bits exceed 937 (or it reaches 0x7fff blocks), and at the end.
func xProgBERuns(n int) map[int]int64 {
	runs := map[int]int64{}
	run, be := 0, 0
	for i := range n {
		run++
		be += xProgBECorr[i%len(xProgBECorr)]
		if be > 937 || run == 0x7fff {
			runs[(mbits.Len(uint(run))-1)<<4]++
			run, be = 0, 0
		}
	}
	if run > 0 {
		runs[(mbits.Len(uint(run))-1)<<4]++
	}
	return runs
}

// xProgCountsEqual compares the AC symbol counts of a scan with want.
func xProgCountsEqual(s *ljref.Scan, t int, want map[int]int64) error {
	for sym, n := range s.Counts[1][t] {
		if n != want[sym] {
			return fmt.Errorf("symbol %#02x: %d, want %d", sym, n, want[sym])
		}
	}
	return nil
}

// TestProgCrafted codes crafted stores that reach the coders' rare paths,
// with the encoder's scripts, and checks each file with xProgRun.check,
// the symbols its scans decode to (internal/ljref's counts) and, with
// $JPEGTURBO_JPEGTRAN, jpegtran's transcode of the sequential file:
//
//   - BE: blocks whose every AC coefficient sends a correction bit in the
//     last refinement scans, so that the EOB run is forced out every 15
//     blocks, when its correction bits exceed 937;
//   - EOBRUN: more than 0x7fff empty blocks in every AC scan;
//   - ZRL: runs of more than 15 zeros before the last new coefficient of a
//     refinement block, past correction bits, which the ZRL codes take;
//   - length limiting: a band whose symbols have the counts of the
//     Fibonacci numbers, so that the Huffman procedure gives codes longer
//     than 16 bits, which the table generator limits.
func TestProgCrafted(t *testing.T) {
	path := xJpegtranOpt(t)
	type check func(f *ljref.File, st *xEncStore) error
	gray := func(w, h int) image.Image { return image.NewGray(image.Rect(0, 0, w, h)) }
	rgba := func(w, h int) image.Image { return image.NewRGBA(image.Rect(0, 0, w, h)) }
	every := func(st *xEncStore, f func(ci int, b *[blockSize]int16, k int)) {
		for ci := range st.comp[:st.nComp] {
			c := &st.comp[ci]
			for k := range c.coefs {
				f(ci, &c.coefs[k], k)
			}
		}
	}
	rng := rand.New(rand.NewSource(9))
	sign := func() int16 { return int16(1 - 2*rng.Intn(2)) }
	// be: the AC coefficients 1..n of block i of a component's grid
	// (row by row) are 2 or 3 in magnitude, with n = xProgBECorr[i] in
	// turn, the others 0: each is new in the refinement to bit 1 and sends
	// a correction bit in the refinement to bit 0, where no coefficient is
	// new.
	be := func(st *xEncStore) {
		for ci := range st.comp[:st.nComp] {
			c := &st.comp[ci]
			for k := range c.coefs {
				b := &c.coefs[k]
				*b = [blockSize]int16{int16(rng.Intn(101) - 50)}
				bx, by := k%c.bw, k/c.bw
				n := 63
				if bx < c.rw && by < c.rh {
					n = xProgBECorr[(by*c.rw+bx)%len(xProgBECorr)]
				}
				for z := 1; z <= n; z++ {
					b[z] = (2 + int16(rng.Intn(2))) * sign()
				}
			}
		}
	}
	// The last scan of each component: the refinement to bit 0.
	lastScans := func(f *ljref.File, st *xEncStore) error {
		last := map[int]int{0: len(f.Scans) - 1}
		if st.nComp == 3 {
			last = map[int]int{2: 7, 1: 8, 0: 9}
		}
		for ci, i := range last {
			c := &st.comp[ci]
			if err := xProgCountsEqual(&f.Scans[i], min(ci, 1), xProgBERuns(c.rw*c.rh)); err != nil {
				return fmt.Errorf("scan %d: %v", i, err)
			}
		}
		return nil
	}
	empty := func(st *xEncStore) {
		every(st, func(_ int, b *[blockSize]int16, _ int) { *b = [blockSize]int16{int16(rng.Intn(21) - 10)} })
	}
	// Every AC scan has an EOB run of 0x7fff blocks and one of the rest
	// (in the gray case, of 1 block).
	runs := func(f *ljref.File, st *xEncStore) error {
		for i := range f.Scans {
			s := &f.Scans[i]
			if s.Ss == 0 {
				continue
			}
			c := &st.comp[s.Comps[0]]
			rest := c.rw*c.rh - 0x7fff
			want := map[int]int64{0xe0: 1, (mbits.Len(uint(rest)) - 1) << 4: 1}
			if err := xProgCountsEqual(s, min(s.Comps[0], 1), want); err != nil {
				return fmt.Errorf("scan %d: %v", i, err)
			}
		}
		return nil
	}
	// zrl: per block one of four patterns (zig-zag positions), each with
	// an old coefficient (magnitude 2 or 3) and a new one (magnitude 1)
	// in the refinement to bit 0, and more than 15 zeros before the new
	// one: 2 at 1, 1 at 19 (one ZRL, with the correction bit); 2 at 1, 1
	// at 35 (two ZRLs, the first with the correction bit); 3 at 11, 1 at
	// 21 (one ZRL past the old coefficient, which counts in neither run);
	// 2 at 20, 1 at 30 (one ZRL before the old coefficient, without its
	// correction bit, which goes with the new one's code).
	zrlPatterns := [][2][2]int{{{1, 2}, {19, 1}}, {{1, 2}, {35, 1}}, {{11, 3}, {21, 1}}, {{20, 2}, {30, 1}}}
	zrlCount := []int64{1, 2, 1, 1}
	zrl := func(st *xEncStore) {
		every(st, func(_ int, b *[blockSize]int16, k int) {
			*b = [blockSize]int16{int16(rng.Intn(21) - 10)}
			for _, p := range zrlPatterns[k%len(zrlPatterns)] {
				b[p[0]] = int16(p[1]) * sign()
			}
		})
	}
	zrlCheck := func(f *ljref.File, st *xEncStore) error {
		var want int64
		c := &st.comp[0]
		for by := range c.rh {
			for bx := range c.rw {
				want += zrlCount[(by*c.bw+bx)%len(zrlCount)]
			}
		}
		if got := f.Scans[len(f.Scans)-1].Counts[1][0][0xf0]; got != want {
			return fmt.Errorf("%d ZRL codes in the last scan, want %d", got, want)
		}
		return nil
	}
	// fib: the band 6..63 of the scan 6-63 0/2 of a gray image codes 18
	// symbols with the Fibonacci numbers 2, 3, 5, ..., 6765 as counts:
	// run r of zeros and size s for r = 0..2 and s = 1..8 (|v|>>2 of s
	// bits), the shortest runs for the largest counts. They are packed
	// into the blocks in a random order so that every block but the last
	// ends with a coefficient at 63; the scan then has one EOB run, of the
	// last block and the empty ones after it. With libjpeg's pseudo-symbol,
	// the counts 1, 1, 2, 3, 5, ... make the Huffman procedure build a
	// single chain, 19 levels deep.
	var fibWant map[int]int64
	fib := func(st *xEncStore) {
		fibWant = map[int]int64{}
		var syms []int
		a, b := 2, 3
		for i := range 18 {
			k := 17 - i
			sym := k/8<<4 | (1 + k%8)
			fibWant[sym] = int64(a)
			for range a {
				syms = append(syms, sym)
			}
			a, b = b, a+b
		}
		rng.Shuffle(len(syms), func(i, j int) { syms[i], syms[j] = syms[j], syms[i] })
		every(st, func(_ int, b *[blockSize]int16, _ int) {
			*b = [blockSize]int16{int16(rng.Intn(21) - 10)}
			for z := 6; z < blockSize && len(syms) > 0; {
				j := 0
				for j < len(syms) && z+syms[j]>>4 >= blockSize {
					j++
				}
				if j == len(syms) {
					panic("fib: no symbol fits")
				}
				syms[0], syms[j] = syms[j], syms[0]
				r, s := syms[0]>>4, syms[0]&15
				b[z+r] = int16(1<<(s-1)<<2) * sign()
				z += r + 1
				syms = syms[1:]
			}
		})
		if len(syms) > 0 {
			panic(fmt.Sprintf("fib: %d symbols left", len(syms)))
		}
	}
	fibCheck := func(f *ljref.File, st *xEncStore) error {
		s := &f.Scans[2]
		if s.Ss != 6 || s.Al != 2 {
			return fmt.Errorf("scan 2: %d-%d, Al %d", s.Ss, s.Se, s.Al)
		}
		freq := s.Freq(1, 0)
		var runs int64
		for sym, n := range freq[:256] {
			if sym&15 == 0 {
				runs += n
			} else if n != fibWant[sym] {
				return fmt.Errorf("symbol %#02x: %d, want %d", sym, n, fibWant[sym])
			}
		}
		if runs != 1 {
			return fmt.Errorf("%d EOB runs, want 1", runs)
		}
		_, stats, err := ljref.GenOptimalTable(freq)
		if err != nil || stats.MaxCodeSize != 19 {
			return fmt.Errorf("the Huffman procedure's longest code: %d bits (%v), want 19", stats.MaxCodeSize, err)
		}
		return nil
	}
	cases := []struct {
		name  string
		m     image.Image
		o     XEncOptions
		craft func(*xEncStore)
		check check
	}{
		{"be/gray", gray(120, 64), XEncOptions{}, be, lastScans},
		{"be/420", rgba(64, 64), XEncOptions{Subsampling: XSubsampling420}, be, lastScans},
		{"be/444", rgba(130, 70), XEncOptions{Subsampling: XSubsampling444}, be, lastScans},
		{"eobrun/gray", gray(2048, 1024), XEncOptions{}, empty, runs},
		{"eobrun/444", rgba(1456, 1456), XEncOptions{Subsampling: XSubsampling444}, empty, runs},
		{"zrl/gray", gray(64, 64), XEncOptions{}, zrl, zrlCheck},
		{"zrl/gray-odd", gray(61, 45), XEncOptions{}, zrl, zrlCheck},
		{"fib/gray", gray(176, 144), XEncOptions{}, fib, fibCheck},
	}
	dir := t.TempDir()
	for _, c := range cases {
		r, err := xProgNewRun(c.name, c.m, &c.o, c.craft)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		script := xProgScript(r.x.st.nComp)
		prog, err := r.encode(script)
		if err == nil {
			var f *ljref.File
			if f, err = r.check(prog, script); err == nil {
				err = c.check(f, &r.x.st)
			}
		}
		if err == nil && path != "" {
			err = r.jpegtran(path, dir, prog, nil)
		}
		r.close()
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// FuzzProgScript is the script encoder under the fuzzer: an image of any
// maker, size up to 70x70, subsampling and quality, its store as filled
// or, with coefs, crafted from the fuzzer's bytes (each coefficient a
// byte's signed value shifted left by 0 to 3 bits), coded with a random
// script of any kind (from seed) with Al up to 13 or with the encoder's
// own, and checked by xProgRun.check.
func FuzzProgScript(f *testing.F) {
	f.Add(int64(1), uint8(0), uint8(17), uint8(9), uint8(75), uint8(0), []byte(nil))
	f.Add(int64(2), uint8(5), uint8(33), uint8(16), uint8(100), uint8(1), []byte{0x7f, 0x80, 0xff, 1, 0, 0, 0})
	f.Add(int64(3), uint8(12), uint8(70), uint8(70), uint8(1), uint8(0x22), []byte{0xe0, 0x1f, 0, 2})
	f.Add(int64(4), uint8(23), uint8(1), uint8(1), uint8(50), uint8(0x13), []byte{0xff})
	f.Fuzz(func(t *testing.T, seed int64, maker, w, h, q, sub uint8, coefs []byte) {
		mk := xMakers[int(maker)%len(xMakers)]
		r := image.Rect(0, 0, 1+int(w)%70, 1+int(h)%70)
		m := mk.make(r, fills(seed)[int(maker>>5)%4].f)
		o := &XEncOptions{Quality: 1 + int(q)%100, Subsampling: xSubsamplings[int(sub)%len(xSubsamplings)]}
		if xSeqPanics(m, o) {
			return
		}
		var craft func(*xEncStore)
		if len(coefs) > 0 {
			craft = func(st *xEncStore) {
				i := 0
				for ci := range st.comp[:st.nComp] {
					c := &st.comp[ci]
					for k := range c.coefs {
						for z := range blockSize {
							b := coefs[i%len(coefs)]
							i++
							c.coefs[k][z] = int16(int8(b)) << (b >> 5 & 3)
						}
					}
				}
			}
		}
		run, err := xProgNewRun(mk.name, m, o, craft)
		if err != nil {
			t.Fatal(err)
		}
		defer run.close()
		script := xProgScript(run.x.st.nComp)
		if sub>>4 != 0 {
			rng := rand.New(rand.NewSource(seed))
			script = xProgRandomScript(rng, run.x.st.nComp, 13, int(sub>>4)%xProgKinds)
		}
		prog, err := run.encode(script)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.check(prog, script); err != nil {
			t.Fatalf("%v\n%s", err, xProgScriptText(script))
		}
	})
}
