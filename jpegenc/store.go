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

package jpegenc

import "github.com/lEx0/go-jpeg-turbo/internal/bufpool"

// The coefficient stores of progressive encodes (136 bytes per block of
// the image's MCU grid: 3.2 bytes per pixel at 4:2:0, about 38 MB for 12
// megapixels) come from these pools of internal/bufpool, through
// storeAlloc: a fresh store costs a page fault for every page of memory
// that the fill first touches, a pooled one does not. The pools share the
// process-wide budget of internal/bufpool with jpegdec's pooled Decoders
// (256 MiB by default, an eighth of the Go memory limit when that is
// lower): Put drops a store that would exceed it, and a store unused for
// 15 s is dropped at the next garbage collection. A store taken and
// never put back (an encode that panicked) is left to the garbage
// collector.
var (
	storeCoefs bufpool.Pool[[64]int16]
	storeNZs   bufpool.Pool[uint64]
)

// storeAlloc is the core.XStoreAlloc of the encodes: it takes the buffers
// of a store from storeCoefs and storeNZs and gives them back there.
type storeAlloc struct{}

func (storeAlloc) GetStore(n int) ([][64]int16, []uint64) {
	return storeCoefs.Get(n), storeNZs.Get(n)
}

func (storeAlloc) PutStore(coefs [][64]int16, nzs []uint64) {
	storeCoefs.Put(coefs)
	storeNZs.Put(nzs)
}

// fileBufs holds the buffers in which progressive encodes build their
// files (XEncodeProgressive and XAppendProgressive write the whole file
// into one buffer before it goes to w or dst), under the same budget as
// the stores. Get returns the buffer put back last, whatever its size: a
// file that does not fit grows it, and the larger buffer is put back.
var fileBufs bufpool.List[[]byte]

// getFileBuf returns a pooled buffer of length 0, or nil.
func getFileBuf() []byte {
	b, _ := fileBufs.Get(nil)
	return b
}

// putFileBuf gives b back to fileBufs; it must not be used afterwards.
func putFileBuf(b []byte) {
	if cap(b) > 0 {
		fileBufs.Put(b[:0], int64(cap(b)))
	}
}
