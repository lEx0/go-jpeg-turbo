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

// The scan headers below are those that libjpeg-turbo 3.2.0's jcmarker.c
// writes (write_scan_header, emit_dht, emit_sos), written with this
// package's segment writers (writer.go, x_enc.go). libjpeg-turbo is based
// in part on the work of the Independent JPEG Group; README.ijg is in the
// root of this repository, and NOTICE reproduces the IJG license.
// jcmarker.c carries:
//
//	This file was part of the Independent JPEG Group's software:
//	Copyright (C) 1991-1998, Thomas G. Lane.
//	Modified 2003-2010 by Guido Vollbeding.
//	Lossless JPEG Modifications:
//	Copyright (C) 1999, Ken Murchison.
//	libjpeg-turbo Modifications:
//	Copyright (C) 2010, 2022, D. R. Commander.
//	For conditions of distribution and use, see the accompanying README.ijg
//	file.

package jpeg

import "image"

// The marker segments of the progressive encoder (docs/extended-api.md
// §6.3, "Markers"). The segments before the first scan are the sequential
// encode's, with SOF2 for SOF0: SOI, the DQT segment of jpeg.Encode (both
// tables, in one segment) and the frame header with the same fields. Each
// scan has the DHT segments of its tables and its SOS segment, as
// libjpeg-turbo 3.2.0's jcmarker.c writes them (write_scan_header,
// emit_dht, emit_sos); then EOI. There is no DRI segment: the scans have
// no restart interval.

// xProgHeader writes SOI, DQT and the SOF2 segment of an image of the
// given size in layout l into x.app, through x.e, whose quantization
// tables the fill has set.
func xProgHeader(x *xProgEncoder, size image.Point, l xEncLayout) {
	e := &x.e
	// The encOutWriter mode with nothing in e.out: every write goes
	// straight to x.app (encode_out.go).
	e.mode, e.w, e.bw, e.raw, e.err = encOutWriter, &x.app, nil, nil, nil
	e.out = e.out[:0]
	e.buf[0] = 0xff
	e.buf[1] = soiMarker
	e.write(e.buf[:2])
	e.writeDQT()
	f := l.factors()
	xWriteSOF(e, sof2Marker, size, f[:l.nComp])
}

// xProgTables builds the Huffman tables of scan s from the counts of its
// statistics pass and writes a DHT segment for each, in jcmarker.c's
// order: per component of the scan, its DC table in a DC first scan, its
// AC table in an AC scan, each table once (in a DC first scan, Cb and Cr
// share table 1, whose counts are theirs together). The tables' codes go
// to x.c for the emit pass. A DC refinement scan has no table.
func xProgTables(x *xProgEncoder, s *xProgScan) {
	c := &x.c
	if s.ss == 0 {
		var done [2]bool
		for _, ci := range s.comps[:s.nc] {
			t := min(ci, 1)
			if done[t] {
				continue
			}
			done[t] = true
			c.tbl.gen(c.dcFreq[t][:])
			xProgDHT(x, 0, t)
			c.tbl.encEntries(c.dc[t][:])
		}
		return
	}
	t := min(s.comps[0], 1)
	c.tbl.gen(c.acFreq[:])
	xProgDHT(x, 1, t)
	c.tbl.encEntries(c.ac[:])
}

// xProgDHT writes the DHT segment of x.c.tbl, of class 0 (DC) or 1 (AC)
// and destination t.
func xProgDHT(x *xProgEncoder, class, t uint8) {
	x.spec = x.c.tbl.spec()
	xWriteDHT(&x.e, class, t, &x.spec)
	x.spec = huffmanSpec{}
}

// xProgSOS writes the SOS segment of scan s: its components, which use
// the tables 0 (Y) and 1 (chroma), the DC table only in a DC first scan
// and the AC table only in an AC scan (see xWriteSOS), and its band and
// bit positions.
func xProgSOS(x *xProgEncoder, s *xProgScan) {
	x.sos = xEncSOS{comps: s.comps[:s.nc], ss: s.ss, se: s.se, ah: s.ah, al: s.al}
	xWriteSOS(&x.e, &x.sos)
	x.sos.comps = nil
}

// xProgTrailer appends EOI to the file and returns it.
func xProgTrailer(x *xProgEncoder) []byte {
	return append(x.app.buf, 0xff, eoiMarker)
}

// xProgSequential appends to dst the sequential file of m that XAppend
// writes with the same quality and layout: the progressive encoder's file
// for an image with empty bounds, whose frame jpegtran rejects (a
// progressive frame needs a scan with blocks). On error it returns dst.
func xProgSequential(ctx XContext, dst []byte, m image.Image, q int, l xEncLayout, core bool) ([]byte, error) {
	x := xGetEncoder()
	x.app.buf = dst
	var err error
	if core && ctx == nil {
		err = Encode(&x.app, m, &Options{Quality: q})
	} else {
		err = xEncode(x, ctx, &x.app, m, q, l, core)
	}
	out := x.app.buf
	xPutEncoder(x)
	if err != nil {
		return dst, err
	}
	return out, nil
}
