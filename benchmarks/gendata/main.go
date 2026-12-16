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

// Command gendata writes the generated 12 MP photo of the benchmarks
// (suite/data.go), made first if it is not in the data directory, in the
// forms that gen.sh feeds to libjpeg-turbo's tools. It is a part of gen.sh:
// a shell cannot convert the pixels or call image/jpeg.
//
//	gendata dir    print the data directory (absolute), where gen.sh caches the 12 MP progressive inputs
//	gendata jpeg   write the 4:2:0 q90 JPEG (420q90_4000x3000) to standard output
//	gendata ppm    write the pixels as a binary PPM, cjpeg's input, to standard output
//	gendata gray   write image/jpeg's encode at q90 of the photo converted to *image.Gray to standard output
package main

import (
	"bufio"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"os"
	"path/filepath"

	"github.com/lEx0/go-jpeg-turbo/benchmarks/suite"
)

// quality is that of the 4:2:0 JPEG of the photo (suite/data.go), so that
// the gray and 4:4:4 encodes made from the same pixels compare with it.
const quality = 90

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: gendata dir|jpeg|ppm|gray")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "gendata:", err)
		os.Exit(1)
	}
}

func run(cmd string) error {
	w := bufio.NewWriterSize(os.Stdout, 1<<20)
	switch cmd {
	case "dir":
		if _, err := suite.Generate(); err != nil {
			return err
		}
		dir, err := filepath.Abs(suite.DataDir())
		if err != nil {
			return err
		}
		fmt.Fprintln(w, dir)
	case "jpeg":
		b, err := suite.Photo12JPEG()
		if err != nil {
			return err
		}
		w.Write(b)
	case "ppm":
		m, err := suite.Photo12RGBA()
		if err != nil {
			return err
		}
		writePPM(w, m)
	case "gray":
		m, err := suite.Photo12RGBA()
		if err != nil {
			return err
		}
		g := image.NewGray(m.Rect)
		draw.Draw(g, g.Rect, m, m.Rect.Min, draw.Src)
		if err := jpeg.Encode(w, g, &jpeg.Options{Quality: quality}); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown command %q (dir, jpeg, ppm or gray)", cmd)
	}
	// A failed write (a closed pipe) is reported here: bufio.Writer keeps
	// the first error.
	return w.Flush()
}

// writePPM writes m as a binary PPM (P6), leaving out the alpha channel,
// which is 255 everywhere: the photo comes from a JPEG.
func writePPM(w *bufio.Writer, m *image.RGBA) {
	r := m.Rect
	fmt.Fprintf(w, "P6\n%d %d\n255\n", r.Dx(), r.Dy())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := m.Pix[m.PixOffset(r.Min.X, y):m.PixOffset(r.Max.X, y)]
		for i := 0; i < len(row); i += 4 {
			w.Write(row[i : i+3])
		}
	}
}
