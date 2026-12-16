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

package ljref

import (
	"errors"
	"fmt"
)

// File is an 8-bit Huffman-coded JPEG file (sequential or progressive, no
// restart intervals) as Decode reads it: the frame, the quantized
// coefficients of every component and, per scan, its header, the tables
// defined for it and the symbols it decoded with them.
//
// Decode is written from ITU-T T.81 (Annex F and G), independently of the
// codec in this repository and of libjpeg, so that tests can hold either
// against it. It is strict where an encoder could go wrong silently: each
// scan must end on a byte boundary padded with 1-bits, right before the next
// marker.
type File struct {
	SOF        byte // 0xC0, 0xC1 or 0xC2
	Width      int
	Height     int
	HMax, VMax int // largest sampling factors
	MCUX, MCUY int // MCUs per row and per column of an interleaved scan
	Comps      []Comp
	Scans      []Scan
}

// Comp is a frame component and its coefficients.
type Comp struct {
	ID, H, V, Tq int
	// BW×BH is the component's block grid, ⌈⌈Width·H/HMax⌉/8⌉ by
	// ⌈⌈Height·V/VMax⌉/8⌉ (libjpeg's width_in_blocks and height_in_blocks):
	// the blocks a non-interleaved scan codes.
	BW, BH int
	// Stride×(MCUY·V) blocks on the MCU grid, Stride = MCUX·H, row by row,
	// each with its quantized coefficients in zig-zag order. Interleaved
	// scans code the blocks outside BW×BH too: real padding blocks in
	// sequential files, libjpeg's dummy blocks in progressive DC scans.
	Stride int
	Blocks [][64]int32
}

// Block returns the coefficients of block (bx, by) of the MCU grid.
func (c *Comp) Block(bx, by int) *[64]int32 { return &c.Blocks[by*c.Stride+bx] }

// Scan is one SOS segment and its entropy-coded data.
type Scan struct {
	Comps          []int // indexes into File.Comps, in scan order
	Td, Ta         []int // DC and AC table selectors, per scan component
	Ss, Se, Ah, Al int
	// Tables lists the Huffman tables that DHT segments defined after the
	// previous SOS (or since the start of the file), in file order.
	Tables []TableDef
	// Used[c][id] reports whether the scan decoded symbols with table id
	// of class c (0 DC, 1 AC), and Counts[c][id] counts them by symbol.
	Used   [2][4]bool
	Counts [2][4][256]int64
	// Bytes is the length of the entropy-coded data, stuffing included.
	Bytes int
}

// Freq returns Counts[class][id] in the shape GenOptimalTable takes.
func (s *Scan) Freq(class, id int) (f [257]int64) {
	copy(f[:], s.Counts[class][id][:])
	return f
}

// TableDef is one table of a DHT segment.
type TableDef struct {
	Class, ID int // Tc (0 DC, 1 AC) and Th
	Table     Table
}

// Decode reads b. It returns an error for anything outside its scope
// (arithmetic coding, lossless, 12-bit, restart intervals, more than four
// components) and for any stream that T.81 does not allow.
func Decode(b []byte) (*File, error) {
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xD8 {
		return nil, errors.New("ljref: missing SOI marker")
	}
	f := &File{}
	var (
		tables  [2][4]*huffDec
		pending []TableDef
	)
	i := 2
	for {
		if i >= len(b) || b[i] != 0xFF {
			return nil, fmt.Errorf("ljref: expected a marker at offset %d", i)
		}
		for i < len(b) && b[i] == 0xFF { // fill bytes
			i++
		}
		if i >= len(b) {
			return nil, errors.New("ljref: missing EOI marker")
		}
		m := b[i]
		i++
		switch {
		case m == 0xD9:
			if f.SOF == 0 || len(f.Scans) == 0 {
				return nil, errors.New("ljref: EOI before any scan")
			}
			if i != len(b) {
				return nil, fmt.Errorf("ljref: %d bytes after EOI", len(b)-i)
			}
			return f, nil
		case m == 0x00 || m == 0x01 || m >= 0xD0 && m <= 0xD8:
			return nil, fmt.Errorf("ljref: unexpected marker %#02x at offset %d", m, i-2)
		}
		if i+2 > len(b) {
			return nil, errors.New("ljref: truncated segment length")
		}
		n := int(b[i])<<8 | int(b[i+1])
		if n < 2 || i+n > len(b) {
			return nil, fmt.Errorf("ljref: bad length of segment %#02x", m)
		}
		p := b[i+2 : i+n]
		i += n
		switch m {
		case 0xC0, 0xC1, 0xC2:
			if f.SOF != 0 {
				return nil, errors.New("ljref: second SOF marker")
			}
			if err := f.parseSOF(m, p); err != nil {
				return nil, err
			}
		case 0xC3, 0xC5, 0xC6, 0xC7, 0xC9, 0xCA, 0xCB, 0xCD, 0xCE, 0xCF:
			return nil, fmt.Errorf("ljref: unsupported SOF marker %#02x", m)
		case 0xC4:
			defs, err := parseDHT(p)
			if err != nil {
				return nil, err
			}
			for _, d := range defs {
				h, err := newHuffDec(&d.Table)
				if err != nil {
					return nil, err
				}
				tables[d.Class][d.ID] = h
			}
			pending = append(pending, defs...)
		case 0xDD:
			if len(p) != 2 {
				return nil, errors.New("ljref: bad DRI segment")
			}
			if p[0] != 0 || p[1] != 0 {
				return nil, errors.New("ljref: restart intervals are not supported")
			}
		case 0xDA:
			if f.SOF == 0 {
				return nil, errors.New("ljref: SOS before SOF")
			}
			s, err := f.parseSOS(p)
			if err != nil {
				return nil, err
			}
			s.Tables, pending = pending, nil
			end := entropyEnd(b, i)
			if err := f.decodeScan(s, &tables, unstuff(b[i:end])); err != nil {
				return nil, fmt.Errorf("ljref: scan %d: %w", len(f.Scans), err)
			}
			s.Bytes = end - i
			f.Scans = append(f.Scans, *s)
			i = end
		}
		// DQT, APPn, COM and the rest carry nothing Decode needs.
	}
}

func (f *File) parseSOF(m byte, p []byte) error {
	if len(p) < 6 {
		return errors.New("ljref: short SOF segment")
	}
	if p[0] != 8 {
		return fmt.Errorf("ljref: %d-bit samples are not supported", p[0])
	}
	f.SOF = m
	f.Height = int(p[1])<<8 | int(p[2])
	f.Width = int(p[3])<<8 | int(p[4])
	nc := int(p[5])
	if f.Width == 0 || f.Height == 0 {
		return errors.New("ljref: empty or DNL-sized frame")
	}
	if nc < 1 || nc > 4 || len(p) != 6+3*nc {
		return errors.New("ljref: bad SOF component count")
	}
	for k := range nc {
		c := Comp{ID: int(p[6+3*k]), H: int(p[7+3*k] >> 4), V: int(p[7+3*k] & 15), Tq: int(p[8+3*k])}
		if c.H < 1 || c.H > 4 || c.V < 1 || c.V > 4 {
			return errors.New("ljref: bad sampling factor")
		}
		f.HMax, f.VMax = max(f.HMax, c.H), max(f.VMax, c.V)
		f.Comps = append(f.Comps, c)
	}
	f.MCUX = ceilDiv(f.Width, 8*f.HMax)
	f.MCUY = ceilDiv(f.Height, 8*f.VMax)
	for k := range f.Comps {
		c := &f.Comps[k]
		c.BW = ceilDiv(ceilDiv(f.Width*c.H, f.HMax), 8)
		c.BH = ceilDiv(ceilDiv(f.Height*c.V, f.VMax), 8)
		c.Stride = f.MCUX * c.H
		c.Blocks = make([][64]int32, c.Stride*f.MCUY*c.V)
	}
	return nil
}

func parseDHT(p []byte) ([]TableDef, error) {
	var defs []TableDef
	for len(p) > 0 {
		if len(p) < 17 {
			return nil, errors.New("ljref: short DHT segment")
		}
		d := TableDef{Class: int(p[0] >> 4), ID: int(p[0] & 15)}
		if d.Class > 1 || d.ID > 3 {
			return nil, errors.New("ljref: bad DHT table class or id")
		}
		copy(d.Table.Bits[1:], p[1:17])
		n := d.Table.Len()
		if n > 256 || len(p) < 17+n {
			return nil, errors.New("ljref: bad DHT table length")
		}
		copy(d.Table.Huffval[:], p[17:17+n])
		defs = append(defs, d)
		p = p[17+n:]
	}
	return defs, nil
}

func (f *File) parseSOS(p []byte) (*Scan, error) {
	if len(p) < 1 {
		return nil, errors.New("ljref: short SOS segment")
	}
	ns := int(p[0])
	if ns < 1 || ns > 4 || len(p) != 4+2*ns {
		return nil, errors.New("ljref: bad SOS component count")
	}
	s := &Scan{}
	for k := range ns {
		ci := -1
		for j := range f.Comps {
			if f.Comps[j].ID == int(p[1+2*k]) {
				ci = j
			}
		}
		if ci < 0 {
			return nil, errors.New("ljref: SOS names an unknown component")
		}
		s.Comps = append(s.Comps, ci)
		s.Td = append(s.Td, int(p[2+2*k]>>4))
		s.Ta = append(s.Ta, int(p[2+2*k]&15))
		if s.Td[k] > 3 || s.Ta[k] > 3 {
			return nil, errors.New("ljref: bad table selector")
		}
	}
	q := p[1+2*ns:]
	s.Ss, s.Se, s.Ah, s.Al = int(q[0]), int(q[1]), int(q[2]>>4), int(q[2]&15)
	if f.SOF != 0xC2 {
		if s.Ss != 0 || s.Se != 63 || s.Ah != 0 || s.Al != 0 {
			return nil, errors.New("ljref: bad sequential scan parameters")
		}
		return s, nil
	}
	switch {
	case s.Ss > s.Se || s.Se > 63 || s.Al > 13 || s.Ah > 13:
		return nil, errors.New("ljref: bad progressive scan parameters")
	case s.Ss == 0 && s.Se != 0:
		return nil, errors.New("ljref: progressive DC scan with AC coefficients")
	case s.Ss > 0 && ns != 1:
		return nil, errors.New("ljref: progressive AC scan with several components")
	case s.Ah != 0 && s.Ah != s.Al+1:
		return nil, errors.New("ljref: refinement scan with Ah != Al+1")
	}
	return s, nil
}

// entropyEnd returns the offset of the marker that ends the entropy-coded
// data starting at i: the first 0xFF not followed by a stuffed 0x00 (fill
// bytes 0xFF 0xFF belong to that marker).
func entropyEnd(b []byte, i int) int {
	for ; i+1 < len(b); i++ {
		if b[i] == 0xFF && b[i+1] != 0x00 {
			return i
		}
	}
	return len(b)
}

// unstuff removes the 0x00 after each 0xFF of entropy-coded data.
func unstuff(d []byte) []byte {
	out := make([]byte, 0, len(d))
	for k := 0; k < len(d); k++ {
		out = append(out, d[k])
		if d[k] == 0xFF {
			k++
		}
	}
	return out
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// huffDec decodes one Huffman table, Annex F.2.2.3 style.
type huffDec struct {
	maxcode [17]int32 // largest code of each length, -1 if none
	mincode [17]int32
	valptr  [17]int
	vals    []uint8
	id      [2]int // class, table id: where Counts goes
}

func newHuffDec(t *Table) (*huffDec, error) {
	// The checks a decoder must make are those libjpeg makes before it
	// codes with a table; jdhuff.c repeats them for decoding.
	if _, err := MakeCDerivedTbl(t, false); err != nil {
		return nil, err
	}
	h := &huffDec{vals: append([]uint8(nil), t.Symbols()...)}
	code, k := int32(0), 0
	for l := 1; l <= 16; l++ {
		h.valptr[l] = k
		h.mincode[l] = code
		code += int32(t.Bits[l])
		k += int(t.Bits[l])
		h.maxcode[l] = -1
		if t.Bits[l] > 0 {
			h.maxcode[l] = code - 1
		}
		code <<= 1
	}
	return h, nil
}

var errUnderrun = errors.New("entropy-coded data ends inside a code")

type bitReader struct {
	d   []byte
	pos int
	cur byte
	n   int // bits of cur not yet read
}

func (r *bitReader) bit() (int32, error) {
	if r.n == 0 {
		if r.pos >= len(r.d) {
			return 0, errUnderrun
		}
		r.cur = r.d[r.pos]
		r.pos++
		r.n = 8
	}
	r.n--
	return int32(r.cur>>r.n) & 1, nil
}

func (r *bitReader) bits(k int) (int32, error) {
	v := int32(0)
	for range k {
		b, err := r.bit()
		if err != nil {
			return 0, err
		}
		v = v<<1 | b
	}
	return v, nil
}

// end checks that the scan consumed all its bytes and that the bits left in
// the last byte are the 1-bits of the padding (T.81 F.1.2.3).
func (r *bitReader) end() error {
	if r.pos != len(r.d) {
		return fmt.Errorf("%d unread bytes", len(r.d)-r.pos)
	}
	if mask := byte(1)<<r.n - 1; r.cur&mask != mask {
		return errors.New("padding bits are not all 1")
	}
	return nil
}

// symbol decodes one symbol with h and counts it in s.
func (r *bitReader) symbol(h *huffDec, s *Scan) (int, error) {
	code := int32(0)
	for l := 1; l <= 16; l++ {
		b, err := r.bit()
		if err != nil {
			return 0, err
		}
		code = code<<1 | b
		if code <= h.maxcode[l] {
			v := h.vals[h.valptr[l]+int(code-h.mincode[l])]
			s.Used[h.id[0]][h.id[1]] = true
			s.Counts[h.id[0]][h.id[1]][v]++
			return int(v), nil
		}
	}
	return 0, errors.New("bad Huffman code")
}

// receive reads s extra bits and extends them to a signed value (F.2.2.1).
func (r *bitReader) receive(s int) (int32, error) {
	v, err := r.bits(s)
	if err != nil || s == 0 {
		return 0, err
	}
	if v < 1<<(s-1) {
		v += -1<<s + 1
	}
	return v, nil
}

func (f *File) decodeScan(s *Scan, tables *[2][4]*huffDec, data []byte) error {
	ns := len(s.Comps)
	progressive := f.SOF == 0xC2
	dcFirst := s.Ss == 0 && s.Ah == 0
	var dc, ac [4]*huffDec
	for k := range ns {
		if !progressive || dcFirst {
			if dc[k] = tables[0][s.Td[k]]; dc[k] == nil {
				return errors.New("undefined DC table")
			}
			dc[k].id = [2]int{0, s.Td[k]}
		}
		if s.Se > 0 {
			if ac[k] = tables[1][s.Ta[k]]; ac[k] == nil {
				return errors.New("undefined AC table")
			}
			ac[k].id = [2]int{1, s.Ta[k]}
		}
	}
	r := &bitReader{d: data}
	var pred [4]int32
	eobrun := 0
	block := func(k int, b *[64]int32) error {
		switch {
		case !progressive:
			return r.sequential(s, dc[k], ac[k], &pred[k], b)
		case s.Ss == 0 && s.Ah == 0:
			return r.dcFirst(s, dc[k], &pred[k], b)
		case s.Ss == 0:
			bit, err := r.bit()
			b[0] |= bit << s.Al
			return err
		case s.Ah == 0:
			return r.acFirst(s, ac[k], &eobrun, b)
		default:
			return r.acRefine(s, ac[k], &eobrun, b)
		}
	}
	if ns == 1 {
		c := &f.Comps[s.Comps[0]]
		for by := range c.BH {
			for bx := range c.BW {
				if err := block(0, c.Block(bx, by)); err != nil {
					return err
				}
			}
		}
	} else {
		if blocks := mcuBlocks(f, s); blocks > 10 {
			return fmt.Errorf("%d blocks per MCU", blocks)
		}
		for my := range f.MCUY {
			for mx := range f.MCUX {
				for k, ci := range s.Comps {
					c := &f.Comps[ci]
					for y := range c.V {
						for x := range c.H {
							if err := block(k, c.Block(mx*c.H+x, my*c.V+y)); err != nil {
								return err
							}
						}
					}
				}
			}
		}
	}
	return r.end()
}

func mcuBlocks(f *File, s *Scan) int {
	n := 0
	for _, ci := range s.Comps {
		n += f.Comps[ci].H * f.Comps[ci].V
	}
	return n
}

func (r *bitReader) sequential(s *Scan, dc, ac *huffDec, pred *int32, b *[64]int32) error {
	t, err := r.symbol(dc, s)
	if err != nil {
		return err
	}
	if t > 11 {
		return fmt.Errorf("DC category %d", t)
	}
	d, err := r.receive(t)
	if err != nil {
		return err
	}
	*pred += d
	b[0] = *pred
	for k := 1; k < 64; k++ {
		rs, err := r.symbol(ac, s)
		if err != nil {
			return err
		}
		run, size := rs>>4, rs&15
		if size == 0 {
			if run == 15 {
				k += 15
				continue
			}
			if run != 0 {
				return fmt.Errorf("sequential AC symbol %#02x", rs)
			}
			break
		}
		if size > 10 {
			return fmt.Errorf("AC category %d", size)
		}
		k += run
		if k > 63 {
			return errors.New("AC run past the end of the block")
		}
		if b[k], err = r.receive(size); err != nil {
			return err
		}
	}
	return nil
}

func (r *bitReader) dcFirst(s *Scan, dc *huffDec, pred *int32, b *[64]int32) error {
	t, err := r.symbol(dc, s)
	if err != nil {
		return err
	}
	if t > 11 {
		return fmt.Errorf("DC category %d", t)
	}
	d, err := r.receive(t)
	if err != nil {
		return err
	}
	*pred += d
	b[0] = *pred << s.Al
	return nil
}

// acFirst is G.1.2.2: the first scan of a spectral band, with end-of-band
// runs (EOBn) that span blocks.
func (r *bitReader) acFirst(s *Scan, ac *huffDec, eobrun *int, b *[64]int32) error {
	if *eobrun > 0 {
		*eobrun--
		return nil
	}
	for k := s.Ss; k <= s.Se; k++ {
		rs, err := r.symbol(ac, s)
		if err != nil {
			return err
		}
		run, size := rs>>4, rs&15
		if size == 0 {
			if run == 15 { // ZRL
				k += 15
				continue
			}
			extra, err := r.bits(run)
			if err != nil {
				return err
			}
			*eobrun = 1<<run + int(extra) - 1
			return nil
		}
		if size > 10 {
			return fmt.Errorf("AC category %d", size)
		}
		k += run
		if k > s.Se {
			return errors.New("AC run past the end of the band")
		}
		v, err := r.receive(size)
		if err != nil {
			return err
		}
		b[k] = v << s.Al
	}
	return nil
}

// acRefine is G.1.2.3, written like libjpeg's decode_mcu_AC_refine: new
// coefficients of magnitude 1 (relative to Al) with their sign bit, and a
// correction bit for every coefficient that an earlier scan made nonzero.
func (r *bitReader) acRefine(s *Scan, ac *huffDec, eobrun *int, b *[64]int32) error {
	p1 := int32(1) << s.Al
	m1 := int32(-1) << s.Al
	correct := func(k int) error {
		bit, err := r.bit()
		if err != nil {
			return err
		}
		if bit != 0 && b[k]&p1 == 0 {
			if b[k] >= 0 {
				b[k] += p1
			} else {
				b[k] += m1
			}
		}
		return nil
	}
	k := s.Ss
	if *eobrun == 0 {
		for ; k <= s.Se; k++ {
			rs, err := r.symbol(ac, s)
			if err != nil {
				return err
			}
			run, size := rs>>4, rs&15
			var v int32
			switch {
			case size == 1:
				sign, err := r.bit()
				if err != nil {
					return err
				}
				v = m1
				if sign != 0 {
					v = p1
				}
			case size != 0:
				return fmt.Errorf("refinement AC symbol %#02x", rs)
			case run != 15:
				extra, err := r.bits(run)
				if err != nil {
					return err
				}
				*eobrun = 1<<run + int(extra)
			}
			if *eobrun > 0 {
				break
			}
			// Skip run zero-history coefficients (16 for ZRL), refining
			// the nonzero ones on the way, and land on the new one.
			for ; k <= s.Se; k++ {
				if b[k] != 0 {
					if err := correct(k); err != nil {
						return err
					}
				} else {
					if run == 0 {
						break
					}
					run--
				}
			}
			if v != 0 {
				if k > s.Se {
					return errors.New("refinement past the end of the band")
				}
				b[k] = v
			}
		}
	}
	if *eobrun > 0 {
		// The band ends in an EOB run: only correction bits remain.
		for ; k <= s.Se; k++ {
			if b[k] != 0 {
				if err := correct(k); err != nil {
					return err
				}
			}
		}
		*eobrun--
	}
	return nil
}

// CheckOptimal reports whether every scan of f is coded with tables that
// GenOptimalTable makes from that scan's own symbol counts, defined by DHT
// segments right before the scan: the rule libjpeg follows when it
// optimizes (jpegtran -optimize, and every progressive scan). Each table
// the scan uses must be defined for it exactly once, and each table defined
// for it must be used.
func CheckOptimal(f *File) error {
	for n := range f.Scans {
		s := &f.Scans[n]
		var defined [2][4]bool
		for _, d := range s.Tables {
			if defined[d.Class][d.ID] {
				return fmt.Errorf("ljref: scan %d: table %d/%d defined twice", n, d.Class, d.ID)
			}
			defined[d.Class][d.ID] = true
			if !s.Used[d.Class][d.ID] {
				return fmt.Errorf("ljref: scan %d: table %d/%d defined but not used", n, d.Class, d.ID)
			}
			want, st, err := GenOptimalTable(s.Freq(d.Class, d.ID))
			if err != nil || !st.Complete() {
				return fmt.Errorf("ljref: scan %d: table %d/%d: no libjpeg table for its counts (%v, %+v)", n, d.Class, d.ID, err, st)
			}
			if want.Bits != d.Table.Bits || string(want.Symbols()) != string(d.Table.Symbols()) {
				return fmt.Errorf("ljref: scan %d: table %d/%d is not the optimal table of its counts:\n got bits %v vals %x\nwant bits %v vals %x",
					n, d.Class, d.ID, d.Table.Bits[1:], d.Table.Symbols(), want.Bits[1:], want.Symbols())
			}
		}
		for c := range 2 {
			for id := range 4 {
				if s.Used[c][id] && !defined[c][id] {
					return fmt.Errorf("ljref: scan %d: table %d/%d used but not defined for the scan", n, c, id)
				}
			}
		}
	}
	return nil
}

// SameCoefficients reports whether a and b have the same frame (size and
// components with their sampling factors and quantization table numbers)
// and the same coefficients in every block of every component's BW×BH
// grid. Blocks outside the grids are ignored: they are never displayed, and
// libjpeg replaces them with dummy blocks when it transcodes.
func SameCoefficients(a, b *File) error {
	if a.Width != b.Width || a.Height != b.Height || len(a.Comps) != len(b.Comps) {
		return fmt.Errorf("ljref: frames differ: %dx%d with %d components, %dx%d with %d",
			a.Width, a.Height, len(a.Comps), b.Width, b.Height, len(b.Comps))
	}
	for k := range a.Comps {
		ca, cb := &a.Comps[k], &b.Comps[k]
		if ca.ID != cb.ID || ca.H != cb.H || ca.V != cb.V || ca.Tq != cb.Tq {
			return fmt.Errorf("ljref: component %d differs", k)
		}
		for by := range ca.BH {
			for bx := range ca.BW {
				if *ca.Block(bx, by) != *cb.Block(bx, by) {
					return fmt.Errorf("ljref: component %d, block (%d, %d): %v != %v", k, bx, by, *ca.Block(bx, by), *cb.Block(bx, by))
				}
			}
		}
	}
	return nil
}
