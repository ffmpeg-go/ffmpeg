// Encryption of Audible files
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

package mov

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"encoding/hex"
	"slices"
)

// audibleCipher decrypts the packets of an audio book from Audible.
type audibleCipher struct {
	block  cipher.Block // It is nil if the file is not from Audible.
	vector [keySize]byte
}

// set starts the use of a key.
//
// Parameters:
//   - key: the key, with 16 bytes.
//   - vector: the initialization vector for each packet.
func (c *audibleCipher) set(key, vector []byte) error {
	block, err := aes.NewCipher(key)
	c.block = block
	copy(c.vector[:], vector)
	return err
}

// decrypt decrypts the full blocks of a packet. The bytes after them are not encrypted.
//
// Parameters:
//   - data: the packet.
func (c *audibleCipher) decrypt(data []byte) {
	if c.block == nil {
		return
	}
	data = data[:len(data)&^(keySize-1)]
	cipher.NewCBCDecrypter(c.block, c.vector[:]).CryptBlocks(data, data)
}

// setAudibleKey uses the key from the options, which files with the code "aaxc" need.
func (d *demuxer) setAudibleKey() {
	keys := &d.options.keys
	if len(keys.audibleKey) != keySize || len(keys.audibleVector) != keySize {
		d.warn("[aaxc] audible_key and audible_iv must have 16 bytes!")
		return
	}
	if err := d.audible.set(keys.audibleKey, keys.audibleVector); err != nil {
		d.warn("%v", err)
	}
}

// digest returns the SHA-1 checksum of some parts.
//
// Parameters:
//   - parts: the parts.
func digest(parts ...[]byte) []byte {
	sum := sha1.Sum(slices.Concat(parts...))
	return sum[:]
}

// readAudibleKey calculates the key from the activation bytes, which belong to an account, and from data in the file.
func (d *demuxer) readAudibleKey(atom) error {
	const blobSize = 56
	r := d.r
	r.Skip(8)
	blob := bytes.Clone(r.Next(blobSize))
	r.Skip(4)
	checksum, err := d.bytes(sha1.Size)
	if err != nil {
		return err
	}
	d.warn("[aax] file checksum == %s", hex.EncodeToString(checksum))

	// Without the activation bytes, the program can only show the properties of the file.
	if err := d.audible.set(make([]byte, keySize), make([]byte, keySize)); err != nil {
		return err
	}
	keys := &d.options.keys
	activation, fixed := keys.audibleActivation, keys.audibleFixed
	switch {
	case activation == nil:
		d.warn("[aax] activation_bytes option is missing!")
		return nil
	case len(activation) != 4:
		return damaged("activation_bytes must have 4 bytes")
	case len(fixed) != keySize:
		return damaged("audible_fixed_key must have %d bytes", keySize)
	}
	key := digest(fixed, activation)
	vector := digest(fixed, key, activation)
	key, vector = key[:keySize], vector[:keySize]
	if !bytes.Equal(digest(key, vector), checksum) {
		return damaged("the activation bytes do not agree with the checksum of the file")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	blob = blob[:len(blob)&^(keySize-1)]
	cipher.NewCBCDecrypter(block, vector).CryptBlocks(blob, blob)
	for i, b := range activation {
		if b != blob[3-i] {
			return damaged("the data with the key is not correct")
		}
	}
	fileKey := blob[8:][:keySize]
	return d.audible.set(fileKey, digest(blob[26:][:keySize], fileKey, fixed))
}
