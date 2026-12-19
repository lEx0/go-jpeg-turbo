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

// Command progoracle regenerates testdata/jpegenc, the byte oracle of the
// progressive encoder (docs/extended-api.md, C-E2): golden.txt, the SHA-256
// and length of the bytes from the SOF2 marker to EOI of
//
//	jpegtran -copy none -progressive
//
// applied to the sequential encode of every case of internal/encoracle
// (jpeg.Encode's output for SubsamplingAuto, jpegenc's for the other
// subsamplings), and
// the whole jpegtran output of the few cases in encoracle.DebugIDs
// (<id>.jpg), and tables.txt, the Huffman tables of the golden files that
// needed length limiting with the symbol counts they were made from. It
// needs libjpeg-turbo 3.2.x's jpegtran and refuses any other version; CI
// never runs it.
//
// It also checks, for every case: that jpeg.Encode's output equals
// image/jpeg's, and jpegenc's output internal/encref's (image/jpeg's writer
// generalised to the other sampling factors), so the manifest does not
// depend on this repository's encoder; that jpegtran kept the coefficients
// (internal/ljref decodes both
// files); and that every table jpegtran wrote is what internal/ljref's port
// of jpeg_gen_optimal_table makes from the scan's symbol counts (C-E6).
//
// Run from the repository root:
//
//	go run ./_tools/progoracle -jpegtran /opt/homebrew/bin/jpegtran
//
// Without -jpegtran it uses $JPEGTURBO_JPEGTRAN, then jpegtran from PATH.
// The output is deterministic: two runs with the same jpegtran write the
// same bytes. -dump writes every case's sequential and progressive file to
// a directory, for checking other implementations against jpegtran.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"image"
	stdjpeg "image/jpeg"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lEx0/go-jpeg-turbo/internal/encoracle"
	"github.com/lEx0/go-jpeg-turbo/internal/encref"
	"github.com/lEx0/go-jpeg-turbo/internal/ljref"
	"github.com/lEx0/go-jpeg-turbo/jpeg"
	"github.com/lEx0/go-jpeg-turbo/jpegenc"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("progoracle: ")
	jpegtran := flag.String("jpegtran", "", "jpegtran of libjpeg-turbo 3.2.x (default $"+encoracle.JpegtranEnv+", then PATH)")
	dir := flag.String("dir", filepath.Join("testdata", "jpegenc"), "output directory")
	dump := flag.String("dump", "", "also write <id>.seq.jpg and <id>.prog.jpg of every case to this directory")
	workers := flag.Int("j", runtime.GOMAXPROCS(0), "parallel jpegtran runs")
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}

	path := *jpegtran
	if path == "" {
		path = os.Getenv(encoracle.JpegtranEnv)
	}
	if path == "" {
		p, err := exec.LookPath("jpegtran")
		if err != nil {
			log.Fatalf("no jpegtran: pass -jpegtran or set %s", encoracle.JpegtranEnv)
		}
		path = p
	}
	version, err := encoracle.JpegtranVersion(path)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		log.Fatal(err)
	}
	if *dump != "" {
		if err := os.MkdirAll(*dump, 0o755); err != nil {
			log.Fatal(err)
		}
	}

	start := time.Now()
	cases := encoracle.Cases()
	var (
		mu     sync.Mutex
		debug  = map[string][]byte{}
		tables []ljref.TableCase
	)
	keep := func(c encoracle.Case, seq, prog []byte) error {
		tcs, err := check(c, seq, prog)
		if err != nil {
			return err
		}
		mu.Lock()
		tables = append(tables, tcs...)
		if slices.Contains(encoracle.DebugIDs, c.ID()) {
			debug[c.ID()] = prog
		}
		mu.Unlock()
		if *dump == "" {
			return nil
		}
		if err := os.WriteFile(filepath.Join(*dump, c.ID()+".seq.jpg"), seq, 0o644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(*dump, c.ID()+".prog.jpg"), prog, 0o644)
	}
	entries, err := encoracle.Run(path, cases, encode, *workers, keep)
	if err != nil {
		log.Fatal(err)
	}

	m := &encoracle.Manifest{Jpegtran: version, Entries: entries}
	var b bytes.Buffer
	if err := m.Write(&b); err != nil {
		log.Fatal(err)
	}
	if err := writeFile(filepath.Join(*dir, "golden.txt"), b.Bytes()); err != nil {
		log.Fatal(err)
	}
	b.Reset()
	b.WriteString("# Huffman tables that jpegtran wrote into the golden files (testdata/jpegenc/golden.txt)\n")
	b.WriteString("# and that needed Annex K.2 length limiting, with the symbol counts of their scans.\n")
	b.WriteString("# Written by go run ./_tools/progoracle; do not edit. Read by internal/ljref's tests.\n")
	b.WriteString("# jpegtran: " + version + "\n")
	b.WriteString("# Columns: case/scan/table, class (0 DC, 1 AC), symbol:count (hex:decimal), BITS[1..16], HUFFVAL.\n")
	if err := ljref.WriteTableCases(&b, tables); err != nil {
		log.Fatal(err)
	}
	if err := writeFile(filepath.Join(*dir, "tables.txt"), b.Bytes()); err != nil {
		log.Fatal(err)
	}
	for _, id := range encoracle.DebugIDs {
		prog, ok := debug[id]
		if !ok {
			log.Fatalf("debug case %s is not a case", id)
		}
		if err := writeFile(filepath.Join(*dir, id+".jpg"), prog); err != nil {
			log.Fatal(err)
		}
	}
	// The directory holds only what this run wrote: remove JPEG files of
	// debug cases that no longer exist.
	old, err := filepath.Glob(filepath.Join(*dir, "*.jpg"))
	if err != nil {
		log.Fatal(err)
	}
	for _, f := range old {
		if !slices.Contains(encoracle.DebugIDs, strings.TrimSuffix(filepath.Base(f), ".jpg")) {
			if err := os.Remove(f); err != nil {
				log.Fatal(err)
			}
			fmt.Println("removed", f)
		}
	}
	total := 0
	for _, e := range entries {
		total += e.Len
	}
	fmt.Printf("%s: %d cases, %d tail bytes, %d debug files, %d length-limited tables, %s (%s)\n",
		filepath.Join(*dir, "golden.txt"), len(entries), total, len(encoracle.DebugIDs), len(tables), time.Since(start).Round(time.Millisecond), version)
}

// check verifies jpegtran's output for a case against the sequential input
// and the table generator port, and returns the tables that needed length
// limiting.
func check(c encoracle.Case, seq, prog []byte) ([]ljref.TableCase, error) {
	fs, err := ljref.Decode(seq)
	if err != nil {
		return nil, fmt.Errorf("sequential file: %w", err)
	}
	fp, err := ljref.Decode(prog)
	if err != nil {
		return nil, fmt.Errorf("jpegtran's file: %w", err)
	}
	if fp.SOF != 0xC2 {
		return nil, fmt.Errorf("jpegtran's file is not progressive")
	}
	if err := ljref.SameCoefficients(fs, fp); err != nil {
		return nil, fmt.Errorf("jpegtran changed the coefficients: %w", err)
	}
	if err := ljref.CheckOptimal(fp); err != nil {
		return nil, fmt.Errorf("jpegtran's tables: %w", err)
	}
	var tcs []ljref.TableCase
	for n := range fp.Scans {
		s := &fp.Scans[n]
		for _, d := range s.Tables {
			freq := s.Freq(d.Class, d.ID)
			if _, st, _ := ljref.GenOptimalTable(freq); st.MaxCodeSize > 16 {
				name := fmt.Sprintf("%s/scan%d/%s%d", c.ID(), n+1, [2]string{"dc", "ac"}[d.Class], d.ID)
				tcs = append(tcs, ljref.TableCase{Name: name, Class: d.Class, Freq: freq, Table: d.Table})
			}
		}
	}
	return tcs, nil
}

// subsamplings maps the subsamplings of the cases to jpegenc's. encref's
// Sub constants have jpegenc's values, which are internal/jpeg's (its
// tests and jpegenc's check them).
var subsamplings = map[string]jpegenc.Subsampling{
	encoracle.Subsampling444:  jpegenc.Subsampling444,
	encoracle.Subsampling422:  jpegenc.Subsampling422,
	encoracle.Subsampling440:  jpegenc.Subsampling440,
	encoracle.SubsamplingGray: jpegenc.SubsamplingGray,
	encoracle.Subsampling420:  jpegenc.Subsampling420,
}

// encode writes the sequential file of a case: jpeg.Encode's output for
// SubsamplingAuto, after checking that image/jpeg writes the same bytes,
// and jpegenc's for the other subsamplings, after checking that
// internal/encref writes the same bytes.
func encode(w io.Writer, c encoracle.Case, m image.Image) error {
	var ours, ref bytes.Buffer
	if c.Subsampling == encoracle.SubsamplingAuto {
		if err := jpeg.Encode(&ours, m, &jpeg.Options{Quality: c.Quality}); err != nil {
			return err
		}
		if err := stdjpeg.Encode(&ref, m, &stdjpeg.Options{Quality: c.Quality}); err != nil {
			return err
		}
		if !bytes.Equal(ours.Bytes(), ref.Bytes()) {
			return fmt.Errorf("jpeg.Encode and image/jpeg.Encode differ")
		}
	} else {
		sub, ok := subsamplings[c.Subsampling]
		if !ok {
			return fmt.Errorf("unknown subsampling %q", c.Subsampling)
		}
		if err := jpegenc.Encode(&ours, m, &jpegenc.Options{Quality: c.Quality, Subsampling: sub}); err != nil {
			return err
		}
		l, ok := encref.LayoutOf(m, int(sub))
		if !ok {
			return fmt.Errorf("encref has no layout for subsampling %q", c.Subsampling)
		}
		ref.Write(encref.Encode(m, c.Quality, l))
		if !bytes.Equal(ours.Bytes(), ref.Bytes()) {
			return fmt.Errorf("jpegenc and internal/encref differ")
		}
	}
	_, err := w.Write(ours.Bytes())
	return err
}

// writeFile replaces name only if its content changes, through a rename so
// that an interrupted run leaves the old file whole.
func writeFile(name string, data []byte) error {
	if old, err := os.ReadFile(name); err == nil && bytes.Equal(old, data) {
		return nil
	}
	tmp := name + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}
