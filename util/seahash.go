//  Copyright 2018-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package util

import (
	"encoding/binary"
)

// based on seahash, see https://ticki.github.io/blog/seahash-explained

const (
	seed1  = 0x16f11fe89b0d677c
	seed2  = 0xb480a793d8e6c86c
	seed3  = 0x6fe2e5aaf078ebc9
	seed4  = 0x14f994a4c5259381
	pcgRNG = 0x6eed0e9da4d94a4f
)

// Given a byte slice, compute a 64 bit checksum (hash value)
func SeaHashSum64(b []byte) uint64 {
	s := NewSeaHash()
	s.write(b)
	return diffuse(s.a ^ s.b ^ s.c ^ s.d ^ uint64(s.inputLen))
}

type seaHash struct {
	a uint64
	b uint64
	c uint64
	d uint64

	inputLen uint64
}

func NewSeaHash() *seaHash {
	return &seaHash{
		a: seed1,
		b: seed2,
		c: seed3,
		d: seed4,
	}
}

func (this *seaHash) write(p []byte) {
	a, b, c, d := this.a, this.b, this.c, this.d
	n := len(p)

	// 4 rounds of the a, b, c, d rotation mix word i into state value i, so the 4 words
	// of a 32-byte block can be mixed independently with no rotation (same result)
	for len(p) >= 32 {
		a = diffuse(a ^ binary.LittleEndian.Uint64(p[0:8]))
		b = diffuse(b ^ binary.LittleEndian.Uint64(p[8:16]))
		c = diffuse(c ^ binary.LittleEndian.Uint64(p[16:24]))
		d = diffuse(d ^ binary.LittleEndian.Uint64(p[24:32]))
		p = p[32:]
	}
	// handle chunks of 8; a single little-endian word load is equivalent to readInt64() on 8 bytes
	for len(p) >= 8 {
		x := diffuse(a ^ binary.LittleEndian.Uint64(p))
		a, b, c, d = b, c, d, x
		p = p[8:]
	}
	// handle any remaining bytes
	if len(p) > 0 {
		x := diffuse(a ^ readInt64(p))
		a, b, c, d = b, c, d, x
	}

	this.a, this.b, this.c, this.d = a, b, c, d
	this.inputLen += uint64(n)
}

func diffuse(x uint64) uint64 {
	x *= pcgRNG
	a, b := x>>32, x>>60
	x ^= a >> b
	x *= pcgRNG
	return x
}

// caller to ensure len(b) <= 8
func readInt64(b []uint8) uint64 {
	var x uint64

	for i := len(b) - 1; i >= 0; i-- {
		x <<= 8
		x |= uint64(b[i])
	}

	return x
}
