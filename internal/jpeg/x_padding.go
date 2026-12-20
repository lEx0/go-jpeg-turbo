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

import "unsafe"

// Reused memory (docs/extended-api.md §5.1, "Padding"). Decode's planes
// are new, so zero, and the decode leaves zero wherever it does not write:
// in the blocks that a non-interleaved sequential scan skips (outside the
// image, decScanSeq), in the blocks of a progressive frame that the final
// pass skips (by*v >= height or bx*h >= width,
// reconstructProgressiveImage), and in the whole plane of a component that
// no scan names. A decode into reused memory must give the same bytes, so
// it clears that memory first, unless the decode writes all of it (xFull).
// Phase 2 (track 2D) clears only what the decode leaves out.

// xFull reports whether the decode writes every byte of every plane of the
// frame, so that reused planes need no clearing. It is called at the first
// SOS marker, when processSOS has recorded the scan in d.coefBits: an
// interleaved sequential scan that names every component writes every
// block of every MCU, flex expansion included; a one-component frame's
// plane is 8 pixels per block of the frame, with no block outside it to
// skip (processSOF makes its sampling 1x1), and its only component is
// scanned, in a progressive frame too, where the final pass then writes
// every block. Any other first scan may leave a component, or blocks of
// one, unwritten.
func xFull(d *decoder) bool {
	if d.nComp == 1 {
		return true
	}
	if d.progressive {
		return false
	}
	for c := 0; c < d.nComp; c++ {
		if d.coefBits[c][0] == 0 {
			return false
		}
	}
	return true
}

// xFit returns p[:n] if p's memory can take n bytes of a plane: cap(p) >=
// n, and the n bytes overlap neither data, the input (the bytes of p before
// it count; xSpare), nor the bytes of the planes already taken. Otherwise
// it returns nil, and the plane needs new memory. The planes of a dst
// passed by the caller may share memory with each other or with the input
// of ResetBytes; writing one into another would change the image, and the
// input is never written.
func xFit(p []byte, n int, data []byte, taken ...[]byte) []byte {
	if n == 0 || cap(p) < n || xSpare(p, data) < n {
		return nil
	}
	q := p[:n]
	for _, t := range taken {
		if xOverlap(q, t) {
			return nil
		}
	}
	return q
}

// xSpare returns how many bytes at the start of p, up to its capacity, can
// be written without writing to data: cap(p) if they do not share memory.
// It is go-webp v2.1.0's spare (decoder/into.go), the rule its DecodeInto
// applies to the input of NewDecoderBytes.
func xSpare(p, data []byte) int {
	p = p[:cap(p)]
	if len(p) == 0 || len(data) == 0 {
		return len(p)
	}
	p0, p1 := uintptr(unsafe.Pointer(&p[0])), uintptr(unsafe.Pointer(&p[len(p)-1]))
	d0, d1 := uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&data[len(data)-1]))
	switch {
	case d1 < p0 || p1 < d0: // no overlap
		return len(p)
	case p0 < d0: // data starts inside p
		return int(d0 - p0)
	}
	return 0
}

// xOverlap reports whether the bytes of a and b (their lengths, not
// their capacities) share memory.
func xOverlap(a, b []byte) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	a0, b0 := uintptr(unsafe.Pointer(&a[0])), uintptr(unsafe.Pointer(&b[0]))
	return a0 < b0+uintptr(len(b)) && b0 < a0+uintptr(len(a))
}
