//  Copyright 2018-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package util

import (
	"fmt"
	"math/rand"
	"testing"
)

func TestSeaHash(t *testing.T) {
	s := SeaHashSum64([]byte("to be or not to be"))

	if s != 0x1b993a826f4ae575 {
		t.Errorf("Expected 0x1b993a826f4ae575, got %x", s)
	}

	s = SeaHashSum64([]byte(""))

	if s != 0xc920ca43256fdcb9 {
		t.Errorf("Expected 0xc920ca43256fdcb9, got %x", s)
	}

	s = SeaHashSum64([]byte("couchbase"))

	if s != 0x4e5d5535342df6ef {
		t.Errorf("Expected 0x, got %x4e5d5535342df6ef", s)
	}

	s = SeaHashSum64([]byte("12345678"))

	if s != 0x79476d25d4c6dfc4 {
		t.Errorf("Expected 0x79476d25d4c6dfc4, got %x", s)
	}

	s = SeaHashSum64([]byte("Couchbase N1QL"))

	if s != 0x682b2cc0145769e3 {
		t.Errorf("Expected 0x682b2cc0145769e3, got %x", s)
	}
}

// seaHashSum64Ref is the original byte-at-a-time implementation, kept as a reference
func seaHashSum64Ref(p []byte) uint64 {
	a, b, c, d := uint64(seed1), uint64(seed2), uint64(seed3), uint64(seed4)
	var i int
	for ; i < len(p); i += 8 {
		end := i + 8
		if end > len(p) {
			end = len(p)
		}
		var x uint64
		for j := end - 1; j >= i; j-- {
			x <<= 8
			x |= uint64(p[j])
		}
		a, b, c, d = b, c, d, diffuse(a^x)
	}
	return diffuse(a ^ b ^ c ^ d ^ uint64(len(p)))
}

func TestSeaHashSum64Unchanged(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := 0; n <= 300; n++ {
		for k := 0; k < 4; k++ {
			b := make([]byte, n)
			r.Read(b)
			if got, want := SeaHashSum64(b), seaHashSum64Ref(b); got != want {
				t.Fatalf("len %d: got %x, want %x", n, got, want)
			}
		}
	}
}

func BenchmarkSeaHashSum64(b *testing.B) {
	for _, n := range []int{5, 8, 15, 36, 100, 1000} {
		buf := make([]byte, n)
		rand.New(rand.NewSource(int64(n))).Read(buf)
		b.Run(fmt.Sprintf("%dB", n), func(b *testing.B) {
			b.SetBytes(int64(n))
			for i := 0; i < b.N; i++ {
				SeaHashSum64(buf)
			}
		})
	}
}
