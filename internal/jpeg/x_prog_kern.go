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

import mathbits "math/bits"

// The serial kernels of the extended decoder's progressive scans (track
// PD1, D3 of docs/extended-api.md §8.2-8.3): forks of the core's scan loop
// and AC refinement decoder that do the same work with less overhead.
// Each fork reads the same bits, writes the same coefficients, masks and
// EOB runs, takes the exact path for the same blocks and fails with the
// same errors as its original, so a decode with them is jpeg.Decode's.
// Everything else is the core's, called unchanged. The G6 sentinel
// (TestXForkSentinel, x_prog_fork_test.go) fails when an original
// changes, and the C-D2 tests (x_prog_kern_test.go) compare each fork
// with its original, block by block and scan by scan.
//
// The forks are functions of the decoder rather than its methods: the
// type descriptor of *decoder, which every drop-in binary links, lists
// the names of all its methods, reachable or not (G5).

// scanProg decodes a progressive scan on the caller with the forked
// kernels.
func (x *extState) scanProg(d *decoder, s *xScan) error {
	x.counts.add(xCntProgKern)
	return xScanProg(d, s.nComp, &s.comps, s.mxx, s.myy, s.zigStart, s.zigEnd, s.ah, s.al)
}

// xScanComp is a component of a progressive scan, as decScanProg keeps it.
type xScanComp struct {
	compIndex int
	hi, vi    int
	dcH, acH  *huffman
	coeffs    []block
	nz        []uint64 // Non-zero masks (decoder.decNZ), if valid.
}

// xScanProg is decScanProg (decode_scan.go) with D3b: it visits the same
// blocks in the same order and decodes each as decScanProg does, but
//
//   - it steps the block position (bx, by) instead of dividing a block
//     count, as decScanSeq does;
//   - a scan of one component without restart intervals, where nothing
//     observes the MCU count, runs xScanProgRows instead of the MCU loop;
//   - it decodes the bit of a DC refinement in place when the reader holds
//     one, the common case of decBlockDCRefine;
//   - AC refinement blocks go to xBlockACRefine (D3a).
//
// The set-up (kinds, tables, the fast path's conditions, the masks) and
// the restart handling are decScanProg's, line for line.
func xScanProg(d *decoder, nComp int, scan *[maxComponents]decScanComp, mxx, myy int, zigStart, zigEnd int32, ah, al uint32) error {
	kind := decDCFirst
	switch {
	case zigStart == 0 && ah != 0:
		kind = decDCRefine
	case zigStart != 0 && ah == 0:
		kind = decACFirst
	case zigStart != 0:
		kind = decACRefine
	}
	var comps [maxComponents]xScanComp
	fast := true
	nBlocks := 0
	for i := 0; i < nComp; i++ {
		ci := int(scan[i].compIndex)
		c := &comps[i]
		c.compIndex = ci
		c.hi, c.vi = d.comp[ci].h, d.comp[ci].v
		c.dcH = &d.huff[dcTable][scan[i].td]
		c.acH = &d.huff[acTable][scan[i].ta]
		c.coeffs = d.progCoeffs[ci]
		switch kind {
		case decDCFirst:
			if c.dcH.nCodes == 0 {
				fast = false
			}
		case decACFirst, decACRefine:
			if c.acH.nCodes == 0 {
				fast = false
			}
		}
		nBlocks += c.hi * c.vi
	}
	if nBlocks*mxx*myy < decMinFastBlocks {
		fast = false
	}
	if fast {
		for i := 0; i < nComp; i++ {
			c := &comps[i]
			if kind == decDCFirst && !c.dcH.decLUTValid {
				c.dcH.decBuildLUT(dcTable)
			}
			if (kind == decACFirst || kind == decACRefine) && !c.acH.decLUTValid {
				c.acH.decBuildLUT(acTable)
			}
		}
	}
	var br decBitReader
	if fast && !br.load(d) {
		fast = false
	}
	if kind == decACFirst || kind == decACRefine {
		// AC scans have one component. Its AC coefficients are all zero
		// before its first AC scan, and so are the masks.
		c := &comps[0]
		ci := c.compIndex
		if d.decNZ[ci] == nil {
			d.decNZ[ci] = make([]uint64, len(c.coeffs))
			d.decNZValid[ci] = true
		}
		if !fast {
			d.decNZValid[ci] = false
		}
		if d.decNZValid[ci] {
			c.nz = d.decNZ[ci]
		}
	}

	if nComp == 1 && d.ri == 0 {
		return xScanProgRows(d, &comps[0], kind, fast, &br, mxx, myy, zigStart, zigEnd, ah, al)
	}

	zs, ze, sal := uint(zigStart), uint(zigEnd), uint(al)
	delta := int32(1) << al
	var (
		dc [maxComponents]int32
		// nbx and nby are the location of the next block of a
		// non-interleaved scan (decScanProg's blockCount%q and
		// blockCount/q).
		nbx, nby int
	)
	mcu, expectedRST := 0, uint8(rst0Marker)
	for my := 0; my < myy; my++ {
		for mx := 0; mx < mxx; mx++ {
			for i := 0; i < nComp; i++ {
				c := &comps[i]
				hi, vi := c.hi, c.vi
				// The blocks of an MCU in decScanProg's order (j = v*hi + h).
				for v := 0; v < vi; v++ {
					for h := 0; h < hi; h++ {
						bx, by := hi*mx+h, vi*my+v
						if nComp == 1 {
							bx, by = nbx, nby
							if nbx++; nbx == mxx*hi {
								nbx, nby = 0, nby+1
							}
							if bx*8 >= d.width || by*8 >= d.height {
								continue
							}
						}
						k := by*mxx*hi + bx
						b := &c.coeffs[k]
						var nz *uint64
						if c.nz != nil {
							nz = &c.nz[k]
						}

						ok := false
						if fast {
							switch kind {
							case decDCFirst:
								ok = d.decBlockDCFirst(&br, b, c.dcH, &dc[c.compIndex], sal)
							case decDCRefine:
								if br.nbits != 0 {
									// decBlockDCRefine without the refill.
									b[0] |= delta & -int32(br.acc>>63)
									br.acc <<= 1
									br.nbits--
									ok = true
								} else {
									ok = d.decBlockDCRefine(&br, b, delta)
								}
							case decACFirst:
								if d.eobRun > 0 {
									d.eobRun--
									ok = true
								} else {
									ok = d.decBlockACFirst(&br, b, c.acH, zs, ze, sal, nz)
								}
							case decACRefine:
								ok = xBlockACRefine(d, &br, b, c.acH, zs, ze, delta, nz)
							}
						}
						if !ok {
							if fast {
								br.store(d)
							}
							if err := d.decBlockExact(b, c.dcH, c.acH, &dc[c.compIndex], zigStart, zigEnd, ah, al); err != nil {
								return err
							}
							if nz != nil {
								*nz = decNonZero(b)
							}
							if fast && !br.load(d) {
								fast = false
								if c.nz != nil {
									d.decNZValid[c.compIndex] = false
									c.nz = nil
								}
							}
						}
					} // for h
				} // for v
			} // for i
			mcu++
			if d.ri > 0 && mcu%d.ri == 0 && mcu < mxx*myy {
				if fast {
					br.store(d)
				}
				if err := d.decProcessRST(&expectedRST); err != nil {
					return err
				}
				// Reset the DC components, as per section F.2.1.3.1.
				dc = [maxComponents]int32{}
				if fast && !br.load(d) {
					fast = false
				}
			}
		} // for mx
	} // for my
	if fast {
		br.store(d)
	}
	return nil
}

// xScanProgRows is xScanProg's loop for a scan of one component c without
// restart intervals: decScanProg's blocks, row by row. A non-interleaved
// scan visits the blocks of the component's grid of mxx*hi by myy*vi
// blocks in raster order and skips those that start at or past the image's
// width or height (in pixels, of the frame, not of the component: so does
// image/jpeg). With no restart intervals, nothing observes where the MCUs
// end, so the visited blocks are the first ceil(width/8) of each of the
// first ceil(height/8) rows, in that order.
//
// In an AC first scan with the fast path, a block inside an EOB run is
// left as it is (decBlockExact returns at once, and so does decScanProg's
// fast path), so xScanProgRows skips as many blocks as the run has left
// in the row at once. A refinement scan still visits each block of a run,
// which gets correction bits.
func xScanProgRows(d *decoder, c *xScanComp, kind int, fast bool, br *decBitReader, mxx, myy int, zigStart, zigEnd int32, ah, al uint32) error {
	zs, ze, sal := uint(zigStart), uint(zigEnd), uint(al)
	delta := int32(1) << al
	q := mxx * c.hi
	nbx := min(q, (d.width+7)/8)
	nby := min(myy*c.vi, (d.height+7)/8)
	nzs := c.nz
	var dc int32
	for by := 0; by < nby; by++ {
		row := c.coeffs[by*q : by*q+nbx]
		for bx := 0; bx < len(row); bx++ {
			b := &row[bx]
			var nz *uint64
			if nzs != nil {
				nz = &nzs[by*q+bx]
			}

			ok := false
			if fast {
				switch kind {
				case decDCFirst:
					ok = d.decBlockDCFirst(br, b, c.dcH, &dc, sal)
				case decDCRefine:
					if br.nbits != 0 {
						// decBlockDCRefine without the refill.
						b[0] |= delta & -int32(br.acc>>63)
						br.acc <<= 1
						br.nbits--
						ok = true
					} else {
						ok = d.decBlockDCRefine(br, b, delta)
					}
				case decACFirst:
					if d.eobRun > 0 {
						// This block and the next n-1 are in the run.
						n := min(int(d.eobRun), len(row)-bx)
						d.eobRun -= uint16(n)
						bx += n - 1
						continue
					}
					ok = d.decBlockACFirst(br, b, c.acH, zs, ze, sal, nz)
				case decACRefine:
					ok = xBlockACRefine(d, br, b, c.acH, zs, ze, delta, nz)
				}
			}
			if !ok {
				if fast {
					br.store(d)
				}
				if err := d.decBlockExact(b, c.dcH, c.acH, &dc, zigStart, zigEnd, ah, al); err != nil {
					return err
				}
				if nz != nil {
					*nz = decNonZero(b)
				}
				if fast && !br.load(d) {
					fast = false
					if nzs != nil {
						d.decNZValid[c.compIndex] = false
						nzs = nil
					}
				}
			}
		}
	}
	if fast {
		br.store(d)
	}
	return nil
}

// xSelectZero returns zeros without its r lowest set bits: the loop of
// decBlockACRefine that finds where refineNonZeroes stops,
//
//	for ; r > 0 && zeros != 0; r-- {
//		zeros &= zeros - 1
//	}
//
// with the first three steps unrolled and selected by r (D3a). Clearing
// the lowest set bit of 0 gives 0, so the result is 0 if zeros has r set
// bits or fewer, as the loop's. Runs of 0-3 zeros cover most refinement
// symbols, and the loop's exit branch on r mispredicts on them.
func xSelectZero(zeros uint64, r uint) uint64 {
	z1 := zeros & (zeros - 1)
	z2 := z1 & (z1 - 1)
	z3 := z2 & (z2 - 1)
	if r < 4 {
		return [4]uint64{zeros, z1, z2, z3}[r]
	}
	for r -= 3; r > 0 && z3 != 0; r-- {
		z3 &= z3 - 1
	}
	return z3
}

// xBlockACRefine is decBlockACRefine (decode_progressive.go) with D3a: it
// finds where refineNonZeroes stops with xSelectZero. It reads the same
// bits, makes the same changes to b, the mask and d.eobRun, and gives up
// in the same cases, restoring b from d.decUndo.
//
// D3c (docs/extended-api.md §8.2) was measured and left out: it falls well
// short of the 3% that §8.3 asks of it on top of D3a and D3b, and it makes
// small files slower. D3c leaves b alone until it has read all of the
// block's bits, takes the correction bits of a symbol with one shift
// (there are stop-zig-r of them), and at the end applies them to the
// coefficients that were non-zero on entry and writes the new ones; it
// needs no undo. Its reads and loads were at decBlockACRefine's points,
// and it passed the C-D2 tests (with -short). In one binary, seven
// variants of it (the bit count from a popcount or a running sum, the
// apply loop in either direction, an early return or a direct apply for
// blocks inside an EOB run) were from 1.9% faster to 2.7% slower than this
// function (geomean) on the 13 larger inputs of BenchmarkXProgDecode. On
// all 16 (M5 Pro, 10 rotated rounds, with a background load), D3c with the
// direct apply, built on its own, was +0.61% against this function, whose
// builds that differ only in code placement spread by 5.04%; in one binary
// the kernels took 10.49% less time than decScanProg with it and 10.80%
// less without it. Two of the three 150x103 inputs were 14% and 16% slower
// with it (p <= 0.007), one of them 6.2% slower than Decode.
func xBlockACRefine(d *decoder, br *decBitReader, b *block, acH *huffman, zigStart, zigEnd uint, delta int32, nz *uint64) bool {
	buf := d.bytes.buf[:d.bytes.j]
	acc, nbits, pos := br.acc, br.nbits, br.pos
	acT := acH.decLUT
	_ = acT[0]
	undo := &d.decUndo
	var touched uint64 // Bit k: b[k] changed, its original value is undo[k].
	eobRun := d.eobRun
	zigStart &= 63
	zigEnd &= 63

	// band has the bits zigStart..zigEnd, and nzm the non-zero
	// coefficients in the band.
	band := (^uint64(0) >> (63 - zigEnd)) &^ (1<<zigStart - 1)
	var nzm uint64
	if nz != nil {
		nzm = *nz & band
	} else {
		for zig := zigStart; zig <= zigEnd; zig++ {
			v := b[decUnzig[zig]&63]
			nzm |= uint64(uint32(v|-v)>>31) << zig
		}
	}

	zig := zigStart
	if eobRun == 0 {
	loop:
		for zig <= zigEnd {
			if nbits < 32 {
				var ok bool
				if acc, nbits, pos, ok = decLoad8(buf, acc, nbits, pos); !ok {
					acc, nbits, pos = decRefill(buf, acc, nbits, pos)
					if nbits < 8 {
						goto fail
					}
				}
			}
			// decodeHuffman, and for a new coefficient its sign bit (which
			// the table entries of size 1 include as the value ±1).
			e := acT[acc>>(64-decLUTBits)]
			z := int32(0)
			var r uint
			if v := int32(e) >> 16; v != 0 {
				nb := uint(e) & 63
				if uint(e>>8)&15 != 1 || nb > nbits {
					goto fail // "unexpected Huffman code", or too few bits.
				}
				acc <<= nb
				nbits -= nb
				z = v * delta
				r = uint(e>>12) & 15
			} else {
				if e&0xff == 0 {
					if e = decSlowSym(acH, acc, nbits); e == 0 {
						goto fail
					}
				}
				nb := uint(e) & 63
				if nb > nbits {
					goto fail
				}
				acc <<= nb
				nbits -= nb
				r = uint(e>>12) & 15
				switch uint(e>>8) & 15 {
				case 0:
					if r != 0x0f {
						eobRun = uint16(1) << r
						if r != 0 {
							if r > nbits {
								goto fail
							}
							eobRun |= uint16(acc >> ((64 - r) & 63))
							acc <<= r
							nbits -= r
						}
						break loop
					}
				case 1:
					if nbits == 0 {
						goto fail
					}
					z = delta
					if acc>>63 == 0 {
						z = -z
					}
					acc <<= 1
					nbits--
				default:
					goto fail // "unexpected Huffman code".
				}
			}

			// refineNonZeroes(b, zig, zigEnd, r, delta) stops at the
			// (r+1)th zero coefficient from zig on.
			zeros := xSelectZero(^nzm&band&^(1<<zig-1), r)
			if zeros == 0 {
				goto fail // "too many coefficients".
			}
			stop := uint(mathbits.TrailingZeros64(zeros))
			for m := nzm &^ (1<<zig - 1) & (1<<stop - 1); m != 0; m &= m - 1 {
				if nbits == 0 {
					var ok bool
					if acc, nbits, pos, ok = decLoad8(buf, acc, nbits, pos); !ok {
						if acc, nbits, pos = decRefill(buf, acc, nbits, pos); nbits == 0 {
							goto fail
						}
					}
				}
				bit := uint32(acc >> 63)
				acc <<= 1
				nbits--
				u := decUnzig[mathbits.TrailingZeros64(m)&63] & 63
				v := b[u]
				undo[u] = v
				touched |= uint64(bit) << u
				sign := v >> 31
				b[u] = v + ((delta^sign)-sign)&-int32(bit)
			}
			zig = stop
			if z != 0 {
				u := decUnzig[zig&63] & 63
				undo[u] = b[u]
				touched |= 1 << u
				b[u] = z
				nzm |= 1 << zig
			}
			zig++
		}
	}
	if eobRun > 0 {
		eobRun--
		// refineNonZeroes(b, zig, zigEnd, -1, delta).
		for m := nzm &^ (1<<zig - 1); m != 0; m &= m - 1 {
			if nbits == 0 {
				var ok bool
				if acc, nbits, pos, ok = decLoad8(buf, acc, nbits, pos); !ok {
					if acc, nbits, pos = decRefill(buf, acc, nbits, pos); nbits == 0 {
						goto fail
					}
				}
			}
			bit := uint32(acc >> 63)
			acc <<= 1
			nbits--
			u := decUnzig[mathbits.TrailingZeros64(m)&63] & 63
			v := b[u]
			undo[u] = v
			touched |= uint64(bit) << u
			sign := v >> 31
			b[u] = v + ((delta^sign)-sign)&-int32(bit)
		}
	}
	br.acc, br.nbits, br.pos = acc, nbits, pos
	d.eobRun = eobRun
	if nz != nil {
		*nz |= nzm // Corrections keep coefficients non-zero.
	}
	return true

fail:
	for touched != 0 {
		k := mathbits.TrailingZeros64(touched)
		b[k&63] = undo[k&63]
		touched &= touched - 1
	}
	return false
}
