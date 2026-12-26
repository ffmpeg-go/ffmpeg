// Tests of the encryption of MP4 files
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

package mov

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestSchemes encrypts samples with each scheme and decrypts them.
func TestSchemes(t *testing.T) {
	block, err := aes.NewCipher([]byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	vector := [keySize]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}
	counter := func() func([]byte) {
		stream := cipher.NewCTR(block, vector[:])
		return func(b []byte) { stream.XORKeyStream(b, b) }
	}
	chain := func() func([]byte) {
		mode := cipher.NewCBCEncrypter(block, vector[:])
		return func(b []byte) { mode.CryptBlocks(b, b[:len(b)/keySize*keySize]) }
	}
	parts := []subsample{{5, 160}, {20, 80}, {0, 32}}
	for _, c := range []struct {
		scheme           string
		start            func() func([]byte) // It returns a function that encrypts the next bytes.
		encrypted, clear int
		subsamples       []subsample
	}{
		{"cenc", counter, 0, 0, nil},
		{"cenc", counter, 0, 0, parts},
		{"cens", counter, 1, 9, parts},
		{"cbc1", chain, 0, 0, nil},
		{"cbc1", chain, 0, 0, parts},
		{"cbcs", chain, 1, 9, parts},
		{"cbcs", chain, 2, 3, parts},
	} {
		size := 0
		for _, s := range c.subsamples {
			size += int(s.clear + s.protected)
		}
		if size == 0 {
			size = 333
		}
		want := testmedia.Noise(size)
		data := slices.Clone(want)
		crypt := c.start()
		if c.subsamples == nil {
			crypt(data)
		}
		rest := data
		for _, s := range c.subsamples {
			if c.scheme == "cbcs" {
				crypt = c.start()
			}
			part := rest[s.clear:][:s.protected]
			rest = rest[s.clear+s.protected:]
			if c.encrypted == 0 {
				crypt(part)
				continue
			}
			for i := 0; i < len(part); i += (c.encrypted + c.clear) * keySize {
				if left := part[i:]; len(left) >= c.encrypted*keySize {
					crypt(left[:c.encrypted*keySize])
				}
			}
		}
		if bytes.Equal(data, want) {
			t.Fatalf("%s: the test did not encrypt the data", c.scheme)
		}
		e := encryption{scheme: c.scheme, vector: vector, encrypted: c.encrypted, clear: c.clear, subsamples: c.subsamples}
		if err := e.decrypt(block, data); err != nil || !bytes.Equal(data, want) {
			t.Errorf("%s with the pattern %d:%d and %d parts: the data is different, error %v",
				c.scheme, c.encrypted, c.clear, len(c.subsamples), err)
		}
	}

	for _, e := range []encryption{
		{scheme: "none"}, {scheme: "cenc", encrypted: 1}, {scheme: "cbcs", subsamples: parts},
		{scheme: "cenc", subsamples: []subsample{{1, 1000}}}, {scheme: "cenc", subsamples: []subsample{{1, 1}}},
		{scheme: "cbc1", subsamples: []subsample{{0, 17}}},
	} {
		if e.decrypt(block, make([]byte, 100)) == nil {
			t.Errorf("%+v: no error", e)
		}
	}
}

// TestCounter compares the counter with one that encrypts each block separately. The low 8 bytes become zero again in the test.
func TestCounter(t *testing.T) {
	block, err := aes.NewCipher(make([]byte, keySize))
	if err != nil {
		t.Fatal(err)
	}
	var vector [keySize]byte
	binary.BigEndian.PutUint64(vector[8:], ^uint64(0)-2)
	want := make([]byte, 0, 200)
	for next := vector; len(want) < 200; binary.BigEndian.PutUint64(next[8:], binary.BigEndian.Uint64(next[8:])+1) {
		var b [keySize]byte
		block.Encrypt(b[:], next[:])
		want = append(want, b[:]...)
	}
	for _, step := range []int{1, 7, 16, 48, 50, 200} {
		crypt, got := newCounter(block, vector), make([]byte, 200)
		for at := 0; at < len(got); at += step {
			crypt(got[at:min(at+step, len(got))])
		}
		if !bytes.Equal(got, want[:200]) {
			t.Errorf("parts of %d bytes: the data is different", step)
		}
	}
}
