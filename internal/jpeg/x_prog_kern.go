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

// The serial kernel of the extended decoder's progressive scans (track
// PD1, D3b of docs/extended-api.md §8.2-8.3): a fork of the core's scan
// loop that does the same work with less overhead. It reads the same
// bits, writes the same coefficients, masks and EOB runs, takes the exact
// path for the same blocks and fails with the same errors as decScanProg,
// so a decode with it is jpeg.Decode's. Everything else is the core's,
// called unchanged, the block decoders included. The G6 sentinel
// (TestXForkSentinel, x_prog_fork_test.go) fails when an original
// changes, and the C-D2 tests (x_prog_kern_test.go) compare the fork with
// decScanProg after every scan.
//
// The fork is a function of the decoder rather than its method: the type
// descriptor of *decoder, which every drop-in binary links, lists the
// names of all its methods, reachable or not (G5).
//
// The two forks of decBlockACRefine that §8.2 planned did not meet §8.3's
// kill criterion, 3% geomean over the progressive bench set on M5, and
// were dropped. D3a, which unrolled the search for the stop of
// refineNonZeroes in three branch-free steps selected by the run length,
// gained 2.2-2.9% over the nine files of that set at four code placements
// (10 rotated rounds each, M5 Pro; 2.6-2.8% in an earlier run), against
// 10.8-11.3% for D3a and D3b together; D3b alone gains 8.5-8.9%. D3c,
// which deferred the corrections of a block to its end and took each
// symbol's correction bits with one shift, was +0.61% on top of D3a and
// D3b, within the 5.04% spread of the code placements, and made two of
// the three 150x103 inputs 14% and 16% slower.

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
//     one, the common case of decBlockDCRefine.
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
								ok = d.decBlockACRefine(&br, b, c.acH, zs, ze, delta, nz)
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
					ok = d.decBlockACRefine(br, b, c.acH, zs, ze, delta, nz)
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
