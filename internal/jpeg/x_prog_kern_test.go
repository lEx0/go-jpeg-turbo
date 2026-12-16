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

// The C-D2 tests of the serial kernels (x_prog_kern.go; docs/extended-api.md
// §7.1, §13): each fork against its original. xBlockACRefine against
// decBlockACRefine block by block (same result, bits consumed, block,
// mask and EOB run, and the block restored when it gives up), xSelectZero
// against the loop it unrolls, and xScanProg against decScanProg after
// every scan of the progressive files, truncations and mutations of them,
// and generated streams: coefficients, masks, the reader's state, the EOB
// run and the error.

import (
	"bytes"
	"fmt"
	"io"
	mathbits "math/bits"
	"math/rand"
	"path/filepath"
	"slices"
	"testing"
)

// xSelectZeroRef is the loop that xSelectZero replaces (decBlockACRefine).
func xSelectZeroRef(zeros uint64, r uint) uint64 {
	for ; r > 0 && zeros != 0; r-- {
		zeros &= zeros - 1
	}
	return zeros
}

// TestSelectZero compares xSelectZero with its loop on every mask with at
// most three bits set or at most three bits clear, for every r up to 64
// (the decoder's r is at most 15), and on random pairs: 10^8 of them, 10^6
// with -short. Where r is at least the number of zeros, both give 0.
func TestSelectZero(t *testing.T) {
	check := func(z uint64, r uint) {
		got, want := xSelectZero(z, r), xSelectZeroRef(z, r)
		if got != want {
			t.Fatalf("xSelectZero(%#x, %d) = %#x, want %#x", z, r, got, want)
		}
		if r >= uint(mathbits.OnesCount64(z)) && got != 0 {
			t.Fatalf("xSelectZero(%#x, %d) = %#x, want 0: r is at least the %d zeros", z, r, got, mathbits.OnesCount64(z))
		}
	}
	masks := 0
	for i := -1; i < 64; i++ {
		for j := i; j < 64; j++ {
			for k := j; k < 64; k++ {
				// Positions -1 add no bit, and repeated positions add none
				// either: each mask comes up once with i <= j <= k and
				// distinct set positions, and the others repeat it.
				if (j == i && i >= 0) || (k == j && j > i) {
					continue
				}
				var z uint64
				for _, p := range []int{i, j, k} {
					if p >= 0 {
						z |= 1 << p
					}
				}
				masks++
				for r := uint(0); r <= 64; r++ {
					check(z, r)
					check(^z, r)
				}
			}
		}
	}
	// 1 + 64 + 2016 + 41664 masks of at most three bits.
	if masks != 43745 {
		t.Fatalf("%d masks with at most three bits set, want 43745", masks)
	}

	n := 100_000_000
	if testing.Short() {
		n = 1_000_000
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < n; i++ {
		// Masks of every density: the AND of up to 5 random words, or the
		// complement of one.
		z := rng.Uint64()
		for k := i % 6; k > 1; k-- {
			z &= rng.Uint64()
		}
		if i%7 == 6 {
			z = ^z
		}
		r := uint(i>>3) & 15
		if i%11 == 10 {
			r = uint(rng.Intn(65))
		}
		check(z, r)
	}
}

// xRefineStats counts the blocks that xRefineCase compared: those decoded
// and given up, those that start with symbols, and those inside an EOB
// run whose correction bits the reader held on entry or did not (then the
// correction loop loads more).
type xRefineStats struct {
	blocks, accepted, declined int
	symbols                    int
	inRunHeld, inRunLoad       int
}

// xRefineCase runs xBlockACRefine and decBlockACRefine side by side on one
// random AC refinement scan: a random table (mostly with sizes 0 and 1, as
// refinement tables have), random entropy-coded bytes with stuffing and
// markers, a random initial reader state and EOB run, and up to 64 blocks
// of random previous coefficients (of every density, so that runs reach
// past the last zero), each with its mask or without. After every block,
// both must have given the same result, consumed the same bits, made the
// same block, mask and EOB run, and a block that one gives up must be
// back to what it was. A block given up goes through the exact path, as
// in the scan loop, so that the next blocks start in step. Dense blocks
// (up to all 63 coefficients non-zero), short streams and readers that
// hold few bits make the correction loops load, and fail.
func xRefineCase(tb testing.TB, rng *rand.Rand, st *xRefineStats) {
	tb.Helper()
	zigStart := uint(1 + rng.Intn(63))
	zigEnd := zigStart + uint(rng.Intn(int(64-zigStart)))
	if rng.Intn(3) == 0 {
		zigStart, zigEnd = 1, 63
	}
	al := uint32(rng.Intn(15))
	delta := int32(1) << al
	counts, vals := decRandomTable(rng, acTable)
	if rng.Intn(4) != 0 {
		for i := range vals {
			vals[i] &= 0xf1
		}
	}
	acH := decTestTable(acTable, counts, vals)
	if acH == nil {
		return
	}
	acH.decBuildLUT(acTable)

	stream := decTestStream(rng, 1+rng.Intn(300), rng.Intn(2) == 0)
	dO, dX := new(decoder), new(decoder)
	copy(dO.bytes.buf[:], stream)
	dO.bytes.j = len(stream)
	n0 := int32(rng.Intn(8))
	dO.bits = bits{a: rng.Uint32(), n: n0}
	if n0 > 0 {
		dO.bits.m = 1 << (n0 - 1)
	}
	switch rng.Intn(6) {
	case 0:
		dO.eobRun = uint16(rng.Intn(4))
	case 1:
		dO.eobRun = uint16(rng.Intn(1 << 15))
	}
	dX.bytes, dX.bits, dX.eobRun = dO.bytes, dO.bits, dO.eobRun
	rO, rX := &decCountingReader{}, &decCountingReader{}
	dO.r, dX.r = rO, rX
	// Neither may depend on what the undo buffer held before.
	for k := range dX.decUndo {
		dO.decUndo[k] = int32(rng.Uint32())
		dX.decUndo[k] = int32(rng.Uint32())
	}

	var brO, brX decBitReader
	if !brO.load(dO) || !brX.load(dX) {
		tb.Fatal("load failed on a canonical state")
	}
	density := []int{0, 1, 3, 5, 7, 8}[rng.Intn(6)] // Out of 8.
	large := rng.Intn(5) == 0
	for blk := 0; blk < 64; blk++ {
		var orig block
		for k := range orig {
			if rng.Intn(8) < density {
				v := int32(1 + rng.Intn(4))
				if large {
					v = 1 + rng.Int31n(1<<(14-al))
				}
				if rng.Intn(2) == 0 {
					v = -v
				}
				orig[k] = v * delta * 2
			}
		}
		bO, bX := orig, orig
		nzO, nzX := decNonZero(&orig), decNonZero(&orig)
		var pO, pX *uint64
		if rng.Intn(2) == 0 {
			pO, pX = &nzO, &nzX
		}
		if st != nil {
			band := (^uint64(0) >> (63 - zigEnd)) &^ (1<<zigStart - 1)
			switch {
			case dO.eobRun == 0:
				st.symbols++
			case uint(mathbits.OnesCount64(nzO&band)) <= brO.nbits:
				st.inRunHeld++
			default:
				st.inRunLoad++
			}
		}
		okO := dO.decBlockACRefine(&brO, &bO, acH, zigStart, zigEnd, delta, pO)
		okX := xBlockACRefine(dX, &brX, &bX, acH, zigStart, zigEnd, delta, pX)
		where := func() string {
			return fmt.Sprintf("block %d (ss %d se %d al %d, mask %v)\ntable %v %v\nstream % x",
				blk, zigStart, zigEnd, al, pO != nil, counts, vals, stream)
		}
		switch {
		case okX != okO:
			tb.Fatalf("xBlockACRefine returned %v, decBlockACRefine %v: %s", okX, okO, where())
		case brX != brO:
			tb.Fatalf("reader %+v, want %+v: %s", brX, brO, where())
		case bX != bO:
			tb.Fatalf("block\n %v\nwant\n %v: %s", bX, bO, where())
		case nzX != nzO:
			tb.Fatalf("mask %#x, want %#x: %s", nzX, nzO, where())
		case dX.eobRun != dO.eobRun:
			tb.Fatalf("EOB run %d, want %d: %s", dX.eobRun, dO.eobRun, where())
		case !okX && bX != orig:
			tb.Fatalf("block given up but changed:\n %v\nwas\n %v: %s", bX, orig, where())
		}
		if st != nil {
			st.blocks++
			if okX {
				st.accepted++
			} else {
				st.declined++
			}
		}
		if okX {
			// The EOB runs of the random tables are long; end some, as a
			// new scan would, so that more blocks start with symbols.
			if dO.eobRun != 0 && rng.Intn(3) == 0 {
				dO.eobRun, dX.eobRun = 0, 0
			}
			continue
		}
		// The scan loop's hand-over to the exact path; the same code on
		// the same state, so only the stream's end can stop it.
		brO.store(dO)
		brX.store(dX)
		var dc int32
		errO := dO.decBlockExact(&bO, nil, acH, &dc, int32(zigStart), int32(zigEnd), al+1, al)
		errX := dX.decBlockExact(&bX, nil, acH, &dc, int32(zigStart), int32(zigEnd), al+1, al)
		if !sameError(errX, errO) || bX != bO || dX.eobRun != dO.eobRun {
			tb.Fatalf("exact path: error %v, want %v: %s", errX, errO, where())
		}
		if errO != nil || rO.calls != 0 || !brO.load(dO) || !brX.load(dX) {
			return
		}
	}
}

// TestXBlockACRefine is C-D2 at block level for xBlockACRefine (D3a).
func TestXBlockACRefine(t *testing.T) {
	n := 60000
	if testing.Short() {
		n = 6000
	}
	rng := rand.New(rand.NewSource(5))
	var st xRefineStats
	for i := 0; i < n; i++ {
		xRefineCase(t, rng, &st)
	}
	t.Logf("%d blocks compared: %d decoded, %d given up; %d start with symbols; in an EOB run, %d with their bits held, %d without",
		st.blocks, st.accepted, st.declined, st.symbols, st.inRunHeld, st.inRunLoad)
	if st.accepted < st.blocks/4 || st.declined < st.blocks/100 || st.symbols < st.blocks/4 ||
		st.inRunHeld < st.blocks/20 || st.inRunLoad < st.blocks/200 {
		t.Errorf("%d of %d blocks decoded, %d given up, %d start with symbols, %d and %d in an EOB run: the cases miss one of the paths",
			st.accepted, st.blocks, st.declined, st.symbols, st.inRunHeld, st.inRunLoad)
	}
}

// FuzzXProgKernel is xRefineCase (C-D2 at block level) on the fuzzer's
// bytes, which drive the random choices one by one (pgByteSource).
func FuzzXProgKernel(f *testing.F) {
	for i := 0; i < 32; i++ {
		b := make([]byte, 8+i%24)
		rand.New(rand.NewSource(int64(i))).Read(b)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, seed []byte) {
		xRefineCase(t, rand.New(&pgByteSource{b: seed}), nil)
	})
}

// xStep is what a decode in lockstep reports: the decoder and the error
// after a scan, or, at the end (done), the decode's result.
type xStep struct {
	d    *decoder
	err  error
	done bool
	res  decodeResult
}

// xLockstep is the extended decoder with its scan hook (H6) replaced: it
// decodes a progressive scan with the serial kernels (fork) or with
// decScanProg, then reports the decoder's state and waits until it is
// resumed. The other hooks are extState's.
type xLockstep struct {
	*extState
	fork   bool
	steps  chan xStep
	resume chan struct{}
}

func (s *xLockstep) scan(d *decoder, sc xScan) error {
	var err error
	switch {
	case !d.progressive:
		err = d.decScanSeq(sc.nComp, &sc.comps, sc.mxx, sc.myy)
	case s.fork:
		err = xScanProg(d, sc.nComp, &sc.comps, sc.mxx, sc.myy, sc.zigStart, sc.zigEnd, sc.ah, sc.al)
	default:
		err = d.decScanProg(sc.nComp, &sc.comps, sc.mxx, sc.myy, sc.zigStart, sc.zigEnd, sc.ah, sc.al)
	}
	s.steps <- xStep{d: d, err: err}
	<-s.resume
	return err
}

// xStartLockstep starts a decode of r in lockstep on a new goroutine and
// returns its first step.
func xStartLockstep(fork bool, r io.Reader) (*xLockstep, xStep) {
	s := &xLockstep{extState: new(extState), fork: fork, steps: make(chan xStep), resume: make(chan struct{})}
	go func() {
		var res decodeResult
		func() {
			defer catchPanic(&res)
			d := new(decoder)
			d.ext = s
			res.img, res.err = d.decode(r, false)
		}()
		s.steps <- xStep{done: true, res: res}
	}()
	return s, <-s.steps
}

// next resumes the decode and returns its next step.
func (s *xLockstep) next() xStep {
	s.resume <- struct{}{}
	return <-s.steps
}

// xDiffScan describes the first difference between the states of two
// decoders after a scan, or returns "".
func xDiffScan(f, c *decoder) string {
	switch {
	case f.bits != c.bits:
		return fmt.Sprintf("bits %+v, want %+v", f.bits, c.bits)
	case f.bytes != c.bytes:
		return fmt.Sprintf("bytes at %d of %d (%d unreadable), want %d of %d (%d)",
			f.bytes.i, f.bytes.j, f.bytes.nUnreadable, c.bytes.i, c.bytes.j, c.bytes.nUnreadable)
	case f.eobRun != c.eobRun:
		return fmt.Sprintf("EOB run %d, want %d", f.eobRun, c.eobRun)
	}
	for ci := range c.progCoeffs {
		pf, pc := f.progCoeffs[ci], c.progCoeffs[ci]
		if len(pf) != len(pc) {
			return fmt.Sprintf("component %d: %d blocks, want %d", ci, len(pf), len(pc))
		}
		for k := range pc {
			if pf[k] != pc[k] {
				return fmt.Sprintf("component %d block %d:\n %v\nwant\n %v", ci, k, pf[k], pc[k])
			}
		}
		if f.decNZValid[ci] != c.decNZValid[ci] || (f.decNZ[ci] == nil) != (c.decNZ[ci] == nil) {
			return fmt.Sprintf("component %d: masks valid %v (allocated %v), want %v (%v)",
				ci, f.decNZValid[ci], f.decNZ[ci] != nil, c.decNZValid[ci], c.decNZ[ci] != nil)
		}
		if i := slices.Compare(f.decNZ[ci], c.decNZ[ci]); i != 0 {
			for k := range c.decNZ[ci] {
				if f.decNZ[ci][k] != c.decNZ[ci][k] {
					return fmt.Sprintf("component %d block %d: mask %#x, want %#x", ci, k, f.decNZ[ci][k], c.decNZ[ci][k])
				}
			}
		}
	}
	return ""
}

// xCompareScans decodes data with the serial kernels and with decScanProg
// in lockstep, one at a time, and reports the first difference after a
// scan (xDiffScan, and the scan's error) or in the result. It returns the
// number of progressive scans compared.
func xCompareScans(t testing.TB, name string, data []byte, mk func([]byte) io.Reader) (scans int) {
	t.Helper()
	f, sf := xStartLockstep(true, mk(data))
	c, sc := xStartLockstep(false, mk(data))
	failed := false
	for n := 1; ; n++ {
		if sf.done || sc.done {
			switch {
			case sf.done != sc.done:
				t.Errorf("%s: after %d scans, one decode ended (%v), the other did not", name, n-1, sf.res)
			case !failed:
				if d := diffDecode(sf.res, sc.res); d != "" {
					t.Errorf("%s: result: %s", name, d)
				}
			}
			// Let the other decode end.
			for !sf.done {
				sf = f.next()
			}
			for !sc.done {
				sc = c.next()
			}
			return scans
		}
		if !failed {
			if !sameError(sf.err, sc.err) {
				t.Errorf("%s: scan %d: error %v, want %v", name, n, sf.err, sc.err)
				failed = true
			} else if d := xDiffScan(sf.d, sc.d); d != "" {
				t.Errorf("%s: scan %d: %s", name, n, d)
				failed = true
			}
			if sc.d.progressive {
				scans++
			}
		}
		sf = f.next()
		sc = c.next()
	}
}

// xIsProgressive reports whether data's frame header, if any, is SOF2.
func xIsProgressive(data []byte) bool {
	for i := 2; i+4 <= len(data) && data[i] == 0xff; {
		switch m := data[i+1]; {
		case m == sof2Marker:
			return true
		case m == 0xff:
			i++
			continue
		case m >= sof0Marker && m <= 0xcf && m != dhtMarker && m != 0xc8 && m != 0xcc, m == sosMarker:
			return false
		}
		i += 2 + (int(data[i+2])<<8 | int(data[i+3]))
	}
	return false
}

// xProgCheck compares data's scans (xCompareScans) with the fast path at
// its usual threshold and forced on small scans.
func xProgCheck(t *testing.T, name string, data []byte, mk func([]byte) io.Reader) (scans int) {
	t.Helper()
	old := decMinFastBlocks
	defer func() { decMinFastBlocks = old }()
	for _, min := range []int{64, 0} {
		decMinFastBlocks = min
		scans += xCompareScans(t, fmt.Sprintf("%s/min%d", name, min), data, mk)
	}
	return scans
}

// xProgFiles returns the progressive files of the corpus and of the
// benchmarks (benchmarks/data/prog).
func xProgFiles(t *testing.T) []string {
	files := corpusFiles(t)
	bench, err := filepath.Glob("../../benchmarks/data/prog/*.jpg")
	if err != nil || len(bench) == 0 {
		t.Fatalf("no progressive benchmark inputs (%v)", err)
	}
	var prog []string
	for _, f := range append(files, bench...) {
		if xIsProgressive(readFile(t, f)) {
			prog = append(prog, f)
		}
	}
	return prog
}

// TestXScanProgEqual is C-D2 at scan level for xScanProg (D3b, and
// xBlockACRefine within it): after every scan, the serial kernels leave
// the decoder as decScanProg does (xCompareScans), on the progressive
// files of the corpus and the benchmarks, truncations and mutations of
// them, generated streams, and the streams whose masks become invalid.
func TestXScanProgEqual(t *testing.T) {
	files := xProgFiles(t)
	if len(files) < 300 {
		t.Fatalf("only %d progressive files", len(files))
	}
	short := testing.Short()
	t.Run("files", func(t *testing.T) {
		scans := 0
		for _, f := range files {
			data := readFile(t, f)
			name := filepath.Base(f)
			scans += xProgCheck(t, name, data, readers[0].mk)
			if !short || len(data) < 4096 {
				scans += xCompareScans(t, name+"/onebyte", data, readers[1].mk)
				scans += xCompareScans(t, name+"/half", data, readers[2].mk)
			}
		}
		t.Logf("%d files, %d scans compared", len(files), scans)
	})

	// Every truncation from the first scan on of the small files (every
	// 7th with -short), and those of the larger ones at 64 points.
	t.Run("truncated", func(t *testing.T) {
		n, scans := 0, 0
		for i, f := range files {
			data := readFile(t, f)
			name := filepath.Base(f)
			es := entropyStart(data)
			step := 1
			switch {
			case len(data) > 4096:
				step = max(1, (len(data)-es)/64)
			case short:
				step = 7 + i%3
			}
			for k := max(0, es-4); k < len(data); k += step {
				scans += xProgCheck(t, fmt.Sprintf("%s[:%d]", name, k), data[:k], readers[0].mk)
				n++
			}
			if t.Failed() {
				return
			}
		}
		t.Logf("%d truncations, %d scans compared", n, scans)
	})

	// Random edits (mutate), and every one-byte change of the entropy-coded
	// data of the smallest files to 0x00, 0xFF and the byte with its low
	// or high bit flipped.
	t.Run("mutated", func(t *testing.T) {
		mutations := 40
		if short {
			mutations = 6
		}
		rng := rand.New(rand.NewSource(7))
		n, scans := 0, 0
		for _, f := range files {
			data := readFile(t, f)
			name := filepath.Base(f)
			for i := range mutations {
				scans += xProgCheck(t, fmt.Sprintf("%s/mut%d", name, i), mutate(rng, data), readers[0].mk)
				n++
			}
			if len(data) > 700 || (short && len(data) > 400) {
				continue
			}
			for k := entropyStart(data); k < len(data); k++ {
				for _, v := range []byte{0x00, 0xff, data[k] ^ 1, data[k] ^ 0x80} {
					if v == data[k] {
						continue
					}
					m := slices.Clone(data)
					m[k] = v
					scans += xProgCheck(t, fmt.Sprintf("%s/[%d]=%#x", name, k, v), m, readers[0].mk)
					n++
				}
			}
			if t.Failed() {
				return
			}
		}
		t.Logf("%d mutations, %d scans compared", n, scans)
	})

	t.Run("generated", func(t *testing.T) {
		n := 3000
		if short {
			n = 300
		}
		rng := rand.New(rand.NewSource(8))
		scans := 0
		for i := 0; i < n; i++ {
			data := pgRandomJPEG(rng, []int{16, 40, 100, 200}[rng.Intn(4)], i%3 == 2, i%5 == 4)
			mk := readers[0].mk
			switch {
			case i%3 == 1:
				mk = readers[1].mk
			case i%7 == 0:
				mk = func(b []byte) io.Reader { return &decChunkReader{bytes.NewReader(b), 1 + i%13} }
			}
			scans += xProgCheck(t, fmt.Sprintf("gen%d", i), data, mk)
			if t.Failed() {
				t.Logf("gen%d: % x", i, data)
				return
			}
		}
		t.Logf("%d streams, %d scans compared", n, scans)
	})

	// The streams of TestDecProgNZInvalid: the exact path decodes the
	// third scan (pgSlowScanReader), which leaves the masks invalid, and
	// the next scans run the fast path without them.
	t.Run("nzinvalid", func(t *testing.T) {
		for _, withNew := range []bool{false, true} {
			for _, sz := range [][2]int{{128, 128}, {64, 72}, {200, 40}} {
				name := fmt.Sprintf("new=%v/%dx%d", withNew, sz[0], sz[1])
				data, slowEnd := pgNZInvalidStream(withNew, sz[0], sz[1])
				slow := func(b []byte) io.Reader { return &pgSlowScanReader{b: b, end: slowEnd} }
				xProgCheck(t, name, data, readers[0].mk)
				xProgCheck(t, name+"/slow", data, slow)
				xProgCheck(t, name+"/slow/noEOI", data[:len(data)-2], slow)
			}
		}
	})
}

// FuzzXProgGen compares the serial kernels with decScanProg after every
// scan (xCompareScans) of a progressive stream generated from the
// fuzzer's bytes (pgRandomJPEG, pgByteSource), and an XDecoder's result
// with Decode's.
func FuzzXProgGen(f *testing.F) {
	for i := 0; i < 32; i++ {
		b := make([]byte, 8+i%24)
		rand.New(rand.NewSource(int64(i))).Read(b)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, seed []byte) {
		rng := rand.New(&pgByteSource{b: seed})
		data := pgRandomJPEG(rng, []int{16, 40, 100, 160}[rng.Intn(4)], len(seed)%3 == 2, len(seed)%5 == 4)
		xProgCheck(t, "gen", data, readers[0].mk)
		xCheckDecode(t, NewXDecoder(), "gen", data)
	})
}
