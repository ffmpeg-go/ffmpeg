// The encryption of the files of portable players of Sony
// Copyright (c) 2011 David Goldwich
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

// Ported to Go from libavformat/omadec.c in FFmpeg 9.1.

package oma

import (
	"bytes"
	"crypto/cipher"
	"crypto/des"
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	desBlock     = des.BlockSize
	infoSize     = 16 // The size of the start of the encryption header.
	sessionKeyAt = infoSize + 40
	masterKeyAt  = 48 // The position of the key that a root key encrypts.
)

// leafKeys lists the keys that all programs know.
var leafKeys = [][]byte{
	keyBytes(0xd79e8283acea4620, 0x7a9762f445afd0d8),
	keyBytes(0x354d60a60b8c79f1, 0x584e1cde00b07aee),
	keyBytes(0x1573cd93da7df623, 0x47f98d79620dd535),
}

// keyBytes returns the bytes of a key.
//
// Parameters:
//   - low, high: the two parts.
func keyBytes(low, high uint64) []byte {
	return binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64(nil, low), high)
}

// decrypter decrypts the packets. Each block of 8 bytes also needs the encrypted block before it.
type decrypter struct {
	block cipher.Block
	last  [desBlock]byte
}

// decrypt replaces the data of a packet with its contents.
//
// Parameters:
//   - data: the packet.
func (d *decrypter) decrypt(data []byte) {
	if data = data[:len(data)&^(desBlock-1)]; len(data) == 0 {
		return
	}
	next := [desBlock]byte(data[len(data)-desBlock:])
	cipher.NewCBCDecrypter(d.block, d.last[:]).CryptBlocks(data, data)
	d.last = next
}

// singleDES returns a cipher with a key of 8 bytes.
//
// Parameters:
//   - key: the key.
func singleDES(key []byte) cipher.Block {
	c, err := des.NewCipher(key)
	if err != nil {
		panic(err) // The size of the key is constant.
	}
	return c
}

// decryptTriple decrypts blocks with a key of 16 bytes. The blocks do not depend on each other.
//
// Parameters:
//   - key: the key. If it is shorter, the remaining bytes are zero.
//   - data: the blocks.
func decryptTriple(key, data []byte) []byte {
	full := make([]byte, 24)
	copy(full[:16], key)
	copy(full[16:], full[:8]) // The third step uses the first part of the key again.
	c, err := des.NewTripleDESCipher(full)
	if err != nil {
		panic(err)
	}
	result := make([]byte, len(data))
	for i := 0; i+desBlock <= len(data); i += desBlock {
		c.Decrypt(result[i:], data[i:])
	}
	return result
}

// info is the encryption header of a file.
type info struct {
	data             []byte
	key, entry, item int // The sizes of the parts.
	root             uint32
}

// parseInfo finds the encryption header in the files of the tag.
//
// Parameters:
//   - in: the input. It gets the warnings.
//   - objects: the files of the tag.
func parseInfo(in *avformat.Input, objects []id3.Object) (*info, error) {
	for _, o := range objects {
		if o.Description != "OMG_LSI" && o.Description != "OMG_BKLSI" {
			continue
		}
		if len(o.Data) < 64 {
			return nil, fmt.Errorf("the encryption header has only %d bytes: %w", len(o.Data), avutil.ErrInvalidData)
		}
		field := func(position int) int { return int(binary.BigEndian.Uint16(o.Data[position:])) }
		if field(0) != 1 {
			in.Warn("Unknown version in encryption header")
		}
		i := &info{o.Data, field(2), field(4), field(6), binary.BigEndian.Uint32(o.Data[infoSize+28:])}
		if string(o.Data[infoSize:][:12]) != "KEYRING     " || len(o.Data) < i.checksum()+desBlock {
			return nil, fmt.Errorf("the encryption header is not correct: %w", avutil.ErrInvalidData)
		}
		return i, nil
	}
	return nil, fmt.Errorf("the file is encrypted, but it has no encryption header: %w", avutil.ErrInvalidData)
}

// checksum returns the position of the checksum.
func (i *info) checksum() int { return infoSize + i.key + i.entry + i.item }

// master decrypts the master key with a root key. The result is nil if the root key is not correct.
//
// Parameters:
//   - root: the root key.
func (i *info) master(root []byte) []byte {
	master := decryptTriple(root, i.data[masterKeyAt:][:desBlock])
	session := make([]byte, desBlock)
	singleDES(master).Encrypt(session, session)
	// The last encrypted block is the checksum of the item.
	sum := make([]byte, desBlock)
	c, item := singleDES(session), i.data[i.checksum()-i.item:]
	for at := 0; at+desBlock <= i.item; at += desBlock {
		for j := range sum {
			sum[j] ^= item[at+j]
		}
		c.Encrypt(sum, sum)
	}
	if !bytes.Equal(sum, i.data[i.checksum():][:desBlock]) {
		return nil
	}
	return master
}

// masterFromNode finds the root key in the list of keys that a node key encrypts, and returns the master key. The result is nil
// if the node key is not correct.
//
// Parameters:
//   - node: the node key.
func (i *info) masterFromNode(node []byte) []byte {
	at := infoSize + i.key
	if len(i.data) < at+4 {
		return nil
	}
	if string(i.data[at:][:4]) == "EKB " {
		at += 32
	}
	if len(i.data) < at+44 {
		return nil
	}
	tag, count := int64(binary.BigEndian.Uint32(i.data[at+32:])), int64(binary.BigEndian.Uint32(i.data[at+36:])>>4)
	start := int64(at) + 44 + tag
	if start+count*16 > int64(len(i.data)) {
		return nil
	}
	for ; count > 0; count-- {
		if master := i.master(decryptTriple(node, i.data[start:][:16])); master != nil {
			return master
		}
		start += 16
	}
	return nil
}

// newDecrypter finds the key of a file.
//
// Parameters:
//   - in: the input. It can have a key from the user.
//   - objects: the files of the tag.
//   - header: the header of the file.
func newDecrypter(in *avformat.Input, objects []id3.Object, header []byte) (*decrypter, error) {
	i, err := parseInfo(in, objects)
	if err != nil {
		return nil, err
	}
	keys := leafKeys
	if user := in.Key(); len(user) >= desBlock && !bytes.Equal(user[:desBlock], make([]byte, desBlock)) {
		keys = append([][]byte{user}, keys...)
	}
	for _, key := range keys {
		key = key[:min(len(key), 16)]
		master := i.master(key)
		if master == nil {
			master = i.masterFromNode(key)
		}
		if master == nil {
			continue
		}
		packetKey := make([]byte, desBlock)
		singleDES(master).Encrypt(packetKey, i.data[sessionKeyAt:][:desBlock])
		return &decrypter{singleDES(packetKey), [desBlock]byte(header[0x58:])}, nil
	}
	return nil, fmt.Errorf("the key is not correct: %w", avutil.ErrInvalidData)
}
