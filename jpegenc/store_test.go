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

import (
	"testing"

	core "github.com/lEx0/go-jpeg-turbo/internal/jpeg"
)

var _ core.XStoreAlloc = storeAlloc{}

// TestStoreAlloc checks that storeAlloc returns buffers of the length
// asked for, and the buffers given back when the budget keeps them.
func TestStoreAlloc(t *testing.T) {
	var a storeAlloc
	const n = 1000
	coefs, nzs := a.GetStore(n)
	if len(coefs) != n || len(nzs) != n {
		t.Fatalf("GetStore(%d): lengths %d and %d", n, len(coefs), len(nzs))
	}
	a.PutStore(coefs, nzs)
	again, nzsAgain := a.GetStore(n)
	if &again[0] != &coefs[0] || &nzsAgain[0] != &nzs[0] {
		t.Error("GetStore did not reuse the buffers that PutStore gave back")
	}
	a.PutStore(again, nzsAgain)
}
