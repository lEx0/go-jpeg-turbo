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
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// SplitSOF splits a JPEG file before its frame header: prefix is SOI and
// the segments before the SOF marker, rest runs from the 0xFF of the SOF
// marker to EOI, and sof is the marker (0xC0, 0xC1 or 0xC2). It walks the
// segments rather than searching for the marker bytes, which a DQT segment
// can contain (a quantizer of 0xC2 after one of 0xFF).
func SplitSOF(file []byte) (prefix, rest []byte, sof byte, err error) {
	if len(file) < 4 || file[0] != 0xFF || file[1] != 0xD8 {
		return nil, nil, 0, errors.New("encoracle: missing SOI marker")
	}
	if file[len(file)-2] != 0xFF || file[len(file)-1] != 0xD9 {
		return nil, nil, 0, errors.New("encoracle: missing EOI marker at the end")
	}
	i := 2
	for {
		if i+4 > len(file) || file[i] != 0xFF {
			return nil, nil, 0, fmt.Errorf("encoracle: no segment at offset %d before the SOF marker", i)
		}
		switch m := file[i+1]; m {
		case 0xFF: // a fill byte before a marker
			i++
			continue
		case 0xC0, 0xC1, 0xC2:
			return file[:i], file[i:], m, nil
		case 0xC3, 0xC5, 0xC6, 0xC7, 0xC9, 0xCA, 0xCB, 0xCD, 0xCE, 0xCF:
			return nil, nil, 0, fmt.Errorf("encoracle: unsupported SOF marker %#02x", m)
		case 0xD9, 0xDA:
			return nil, nil, 0, fmt.Errorf("encoracle: marker %#02x before the SOF marker", m)
		}
		n := int(file[i+2])<<8 | int(file[i+3])
		if n < 2 {
			return nil, nil, 0, fmt.Errorf("encoracle: bad segment length at offset %d", i)
		}
		i += 2 + n
	}
}

// Tail returns what C-E2 compares and the manifest hashes: the bytes of a
// progressive file from its SOF2 marker to EOI, both included.
func Tail(file []byte) ([]byte, error) {
	_, rest, sof, err := SplitSOF(file)
	if err != nil {
		return nil, err
	}
	if sof != 0xC2 {
		return nil, fmt.Errorf("encoracle: SOF marker %#02x, not SOF2 (progressive)", sof)
	}
	return rest, nil
}

// Entry is one line of the manifest: a case ID, the SHA-256 of its tail and
// the tail's length.
type Entry struct {
	ID  string
	Sum [sha256.Size]byte
	Len int
}

// NewEntry hashes a tail.
func NewEntry(id string, tail []byte) Entry {
	return Entry{ID: id, Sum: sha256.Sum256(tail), Len: len(tail)}
}

func (e Entry) String() string {
	return e.ID + " " + hex.EncodeToString(e.Sum[:]) + " " + strconv.Itoa(e.Len)
}

// Manifest is testdata/jpegenc/golden.txt.
type Manifest struct {
	// Jpegtran is the first line of `jpegtran -version` of the jpegtran
	// that made the manifest.
	Jpegtran string
	// Entries, one per case, sorted by ID.
	Entries []Entry
}

const versionPrefix = "# jpegtran: "

// Write writes the manifest: a commented header, then one line per entry.
// Equal manifests give equal bytes.
func (m *Manifest) Write(w io.Writer) error {
	var b bytes.Buffer
	b.WriteString("# Golden manifest of the progressive encoder (docs/extended-api.md, C-E2).\n")
	b.WriteString("# Written by go run ./_tools/progoracle; do not edit.\n")
	b.WriteString(versionPrefix + m.Jpegtran + "\n")
	b.WriteString("# Input: the case's sequential encode of internal/encoracle's image (auto: jpeg.Encode; others: jpegenc, equal to internal/encref).\n")
	b.WriteString("# Command: jpegtran " + strings.Join(ProgressiveArgs, " ") + "\n")
	b.WriteString("# Columns: case ID, SHA-256 of the output from the SOF2 marker to EOI, its length.\n")
	for _, e := range m.Entries {
		b.WriteString(e.String() + "\n")
	}
	_, err := w.Write(b.Bytes())
	return err
}

// ReadManifest parses a manifest written by Write. It rejects malformed,
// unsorted and duplicated lines.
func ReadManifest(r io.Reader) (*Manifest, error) {
	m := &Manifest{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			if v, ok := strings.CutPrefix(line, versionPrefix); ok {
				m.Jpegtran = v
			}
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			return nil, fmt.Errorf("encoracle: manifest line %d: want 3 fields, got %d", n, len(f))
		}
		e := Entry{ID: f[0]}
		sum, err := hex.DecodeString(f[1])
		if err != nil || len(sum) != sha256.Size {
			return nil, fmt.Errorf("encoracle: manifest line %d: bad SHA-256 %q", n, f[1])
		}
		copy(e.Sum[:], sum)
		if e.Len, err = strconv.Atoi(f[2]); err != nil || e.Len < 0 || strconv.Itoa(e.Len) != f[2] {
			return nil, fmt.Errorf("encoracle: manifest line %d: bad length %q", n, f[2])
		}
		if k := len(m.Entries); k > 0 && m.Entries[k-1].ID >= e.ID {
			return nil, fmt.Errorf("encoracle: manifest line %d: %s is not after %s", n, e.ID, m.Entries[k-1].ID)
		}
		m.Entries = append(m.Entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if m.Jpegtran == "" {
		return nil, errors.New("encoracle: manifest without a jpegtran version line")
	}
	return m, nil
}

// Lookup returns the entry of a case ID.
func (m *Manifest) Lookup(id string) (Entry, bool) {
	i, ok := slices.BinarySearchFunc(m.Entries, id, func(e Entry, id string) int { return strings.Compare(e.ID, id) })
	if !ok {
		return Entry{}, false
	}
	return m.Entries[i], true
}

// JpegtranEnv names the environment variable that points the live tests at
// a libjpeg-turbo 3.2.x jpegtran; they skip when it is unset, and when the
// jpegtran it names reports another release (ErrJpegtranVersion).
const JpegtranEnv = "JPEGTURBO_JPEGTRAN"

// ErrJpegtranVersion is the error that JpegtranVersion wraps when jpegtran
// runs but reports another release than libjpeg-turbo 3.2.x: the live
// tests skip on it, and fail on any other error (a missing or failing
// jpegtran), while _tools/progoracle refuses every error.
var ErrJpegtranVersion = errors.New("the oracle needs libjpeg-turbo 3.2.x")

// ProgressiveArgs are the jpegtran arguments of the oracle.
var ProgressiveArgs = []string{"-copy", "none", "-progressive"}

var versionRE = regexp.MustCompile(`^libjpeg-turbo version (\d+)\.(\d+)\.(\d+)\b`)

// JpegtranVersion returns the first line of `jpegtran -version`, and an
// error unless it reports libjpeg-turbo 3.2.x (one that wraps
// ErrJpegtranVersion if jpegtran ran). The manifest is pinned to
// 3.2: libjpeg-turbo rewrote its table generator in 3.0 beta2, and another
// rewrite would change the bytes, not the coefficients.
func JpegtranVersion(path string) (string, error) {
	out, err := exec.Command(path, "-version").CombinedOutput()
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	line = strings.TrimSpace(line)
	if err != nil {
		return "", fmt.Errorf("encoracle: %s -version: %v (%q)", path, err, line)
	}
	v := versionRE.FindStringSubmatch(line)
	if v == nil || v[1] != "3" || v[2] != "2" {
		return line, fmt.Errorf("encoracle: %s reports %q: %w", path, line, ErrJpegtranVersion)
	}
	return line, nil
}

// Jpegtran runs jpegtran with args on in (as stdin) and returns its
// output. A non-zero exit status or anything written to stderr (libjpeg's
// warnings, for example about corrupt data) is an error.
func Jpegtran(path string, in []byte, args ...string) ([]byte, error) {
	cmd := exec.Command(path, args...)
	cmd.Stdin = bytes.NewReader(in)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if err == nil && stderr.Len() > 0 {
		err = errors.New("wrote to stderr")
	}
	if err != nil {
		return nil, fmt.Errorf("encoracle: jpegtran %s: %v: %s", strings.Join(args, " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out.Bytes(), nil
}

// EncodeFunc writes the sequential encode of a case's image: for
// SubsamplingAuto, jpeg.Encode(w, m, &jpeg.Options{Quality: c.Quality});
// for the other subsamplings, jpegenc.Encode with that Subsampling.
type EncodeFunc func(w io.Writer, c Case, m image.Image) error

// Run computes the manifest entries of cases with the jpegtran at path, on
// workers goroutines, and returns them sorted by ID. If keep is not nil it
// is called with each case's sequential and progressive file, from several
// goroutines at once. The first error in case order is returned.
func Run(path string, cases []Case, enc EncodeFunc, workers int, keep func(c Case, seq, prog []byte) error) ([]Entry, error) {
	entries := make([]Entry, len(cases))
	errs := make([]error, len(cases))
	var (
		next atomic.Int64
		wg   sync.WaitGroup
	)
	for range max(workers, 1) {
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= len(cases) {
					return
				}
				entries[i], errs[i] = runCase(path, cases[i], enc, keep)
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("%s: %w", cases[i].ID(), err)
		}
	}
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.ID, b.ID) })
	return entries, nil
}

func runCase(path string, c Case, enc EncodeFunc, keep func(Case, []byte, []byte) error) (Entry, error) {
	var seq bytes.Buffer
	if err := enc(&seq, c, c.Image()); err != nil {
		return Entry{}, err
	}
	prog, err := Jpegtran(path, seq.Bytes(), ProgressiveArgs...)
	if err != nil {
		return Entry{}, err
	}
	tail, err := Tail(prog)
	if err != nil {
		return Entry{}, err
	}
	if keep != nil {
		err = keep(c, seq.Bytes(), prog)
	}
	return NewEntry(c.ID(), tail), err
}
