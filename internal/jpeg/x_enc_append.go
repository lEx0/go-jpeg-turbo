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

import "image"

// xAppendWriter appends what is written to buf. It has the methods of
// writer (Flush, Write, WriteByte) and is no bufio.Writer, so encStart
// puts the encoder in the encOutWriter mode: the header segments arrive
// in the Writes of jpeg.Encode, the scan in a Write per drain of e.out
// (encode_out.go), and nothing is copied twice.
type xAppendWriter struct {
	buf []byte
}

func (a *xAppendWriter) Write(p []byte) (int, error) {
	a.buf = append(a.buf, p...)
	return len(p), nil
}

func (a *xAppendWriter) WriteByte(c byte) error {
	a.buf = append(a.buf, c)
	return nil
}

func (a *xAppendWriter) Flush() error { return nil }

// XAppend appends to dst the bytes that XEncode writes for m, ctx and o,
// and returns the extended slice. It allocates only when cap(dst) is too
// short (append's growth). On error, including a cancelled ctx, it returns
// dst and the error: the bytes of dst past len(dst) may have been written.
func XAppend(ctx XContext, dst []byte, m image.Image, o *XEncOptions) ([]byte, error) {
	q, l, core, ctx, err := xEncPrepare(ctx, m, o)
	if err != nil {
		return dst, err
	}
	// The writer is in the pooled xEncoder, so that converting it to
	// io.Writer does not allocate.
	x := xGetEncoder()
	x.app.buf = dst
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
