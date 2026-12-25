// Hash functions by name
// Copyright (C) 2013 Reimar Döffinger <Reimar.Doeffinger@gmx.de>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavutil/hash.c in FFmpeg 9.1.

// Package hash finds hash functions by the names that FFmpeg gives them.
package hash

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"hash"
	"hash/adler32"
	"hash/crc32"
	"maps"
	"slices"
	"strings"
)

// Hash is a hash function with its name.
type Hash struct {
	hash.Hash
	Name string
}

// algorithms contains the hash functions that a user can select.
var algorithms = map[string]func() hash.Hash{
	"MD5": md5.New, "SHA160": sha1.New, "SHA224": sha256.New224, "SHA256": sha256.New, "SHA384": sha512.New384,
	"SHA512": sha512.New, "SHA512/224": sha512.New512_224, "SHA512/256": sha512.New512_256,
	"CRC32":   func() hash.Hash { return crc32.NewIEEE() },
	"adler32": func() hash.Hash { return adler32.New() },
}

// New makes a hash function.
//
// Parameters:
//   - name: the name of the algorithm. The function ignores the difference between capital and small letters.
func New(name string) (*Hash, error) {
	for known, newHash := range algorithms {
		if strings.EqualFold(name, known) {
			return &Hash{newHash(), known}, nil
		}
	}
	return nil, fmt.Errorf("unknown hash algorithm %q; the known algorithms are %s", name, strings.Join(slices.Sorted(maps.Keys(algorithms)), ", "))
}

// Of returns the hash value of some bytes as a hexadecimal text. It starts the calculation again.
//
// Parameters:
//   - data: the bytes.
func (h *Hash) Of(data []byte) string {
	h.Reset()
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil))
}
