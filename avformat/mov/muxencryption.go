// Encryption of MP4 files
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

// Ported to Go from libavformat/movenccenc.c in FFmpeg 9.1.

package mov

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// vectorSize is the number of bytes in the part of the counter that each packet has in the file.
const vectorSize = 8

// encryptionScheme is the common encryption with AES in counter mode.
type encryptionScheme struct {
	block cipher.Block
	keyID []byte
}

// selectEncryption reads the options of the encryption.
func (m *muxer) selectEncryption() error {
	switch m.scheme {
	case "", "none":
		return nil
	case "cenc-aes-ctr":
	default:
		return fmt.Errorf("unsupported encryption scheme %s", m.scheme)
	}
	if len(m.key) != keySize {
		return fmt.Errorf("invalid encryption key len %d expected %d", len(m.key), keySize)
	}
	if len(m.keyID) != keySize {
		return fmt.Errorf("invalid encryption kid len %d expected %d", len(m.keyID), keySize)
	}
	block, err := aes.NewCipher(m.key)
	m.encryption = &encryptionScheme{block, m.keyID}
	return err
}

// writeScheme writes the box that describes the encryption of a track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - tag: the code of the codec. The sample description does not have it.
func (e *encryptionScheme) writeScheme(b *boxes, tag uint32) {
	b.box("sinf", func() {
		b.box("frma", func() { b.tag(tag) })
		b.fullBox("schm", 0, 0, func() {
			b.text("cenc")
			b.u32(0x10000) // The version of the scheme.
		})
		b.box("schi", func() {
			b.fullBox("tenc", 0, 0, func() {
				b.u32(1<<8 | vectorSize) // The track is encrypted.
				b.bytes(e.keyID)
			})
		})
	})
}

// packetTable is the information that a decoder needs about encrypted packets.
type packetTable struct {
	info    []byte // The information about each packet.
	sizes   []byte // The size of the information of each packet, if the packets have units.
	packets int
}

// encryptor encrypts the packets of a track, and collects the information for a decoder.
type encryptor struct {
	packetTable             // The packets of the present fragment.
	written     packetTable // The packets of the earlier fragments, if the final header must contain them.

	block     cipher.Block
	vector    [keySize]byte // The first half is different for each packet. The second half counts the blocks.
	hasUnits  bool          // The headers of the units in a packet are not encrypted.
	encrypt   func([]byte)  // It encrypts the next bytes of the present packet.
	unitCount int           // The number of units in the present packet.
	start     int           // The position of the present packet in the information.

	tiles *av1.TileFinder // It is nil if the codec is not AV1.
}

// newEncryptor makes the encryptor for a track.
//
// Parameters:
//   - id: the codec.
//   - bitExact: true to start with zero instead of a random number.
func (e *encryptionScheme) newEncryptor(id avcodec.ID, bitExact bool) (*encryptor, error) {
	withUnits := []avcodec.ID{avcodec.H264, avcodec.HEVC, avcodec.VVC, avcodec.AV1}
	c := &encryptor{block: e.block, hasUnits: slices.Contains(withUnits, id)}
	if id == avcodec.AV1 {
		c.tiles = av1.NewTileFinder()
	}
	if bitExact {
		return c, nil
	}
	_, err := rand.Read(c.vector[:vectorSize])
	return c, err
}

// begin starts a packet.
func (e *encryptor) begin() {
	e.encrypt = newCounter(e.block, e.vector)
	e.start, e.unitCount = len(e.info), 0
	e.info = append(e.info, e.vector[:vectorSize]...)
	if e.hasUnits {
		e.info = append(e.info, 0, 0) // The number of units.
	}
}

// add adds a part of the packet to a buffer. It encrypts the end of the part.
//
// Parameters:
//   - dst: the buffer.
//   - part: the part.
//   - header: the number of bytes at the start of the part that a player can read without the key.
//   - before: the number of bytes at the end of the buffer that belong to the part.
func (e *encryptor) add(dst, part []byte, header, before int) []byte {
	header = min(header, len(part)) // A damaged packet can have an empty unit.
	dst = append(dst, part...)
	e.encrypt(dst[len(dst)-len(part)+header:])
	if e.hasUnits {
		e.describe(header+before, len(part)-header)
	}
	return dst
}

// describe adds the information about a part of the present packet.
//
// Parameters:
//   - clear: the number of bytes that a player can read without the key.
//   - encrypted: the number of encrypted bytes after them.
func (e *encryptor) describe(clear, encrypted int) {
	for ; clear > math.MaxUint16; clear -= math.MaxUint16 {
		e.info = append(e.info, 0xFF, 0xFF, 0, 0, 0, 0)
		e.unitCount++
	}
	e.info = binary.BigEndian.AppendUint16(e.info, uint16(clear))
	e.info = binary.BigEndian.AppendUint32(e.info, uint32(encrypted))
	e.unitCount++
}

// end completes a packet.
func (e *encryptor) end() error {
	binary.BigEndian.PutUint64(e.vector[:], binary.BigEndian.Uint64(e.vector[:])+1)
	e.packets++
	if !e.hasUnits {
		return nil
	}
	size := len(e.info) - e.start
	if size > math.MaxUint8 {
		return fmt.Errorf("a packet with %d units cannot be encrypted: %w", e.unitCount, avutil.ErrUnsupported)
	}
	e.sizes = append(e.sizes, byte(size))
	binary.BigEndian.PutUint16(e.info[e.start+vectorSize:], uint16(e.unitCount))
	return nil
}

// appendWhole encrypts a packet that does not have units.
//
// Parameters:
//   - dst: the function adds the result to this buffer.
//   - data: the packet.
func (e *encryptor) appendWhole(dst, data []byte) ([]byte, error) {
	e.begin()
	dst = e.add(dst, data, 0, 0)
	return dst, e.end()
}

// appendUnits encrypts a packet with units. The length and the first byte of each unit are not encrypted.
//
// Parameters:
//   - dst: the function adds the result to this buffer.
//   - units: the units.
//   - sizeBytes: the number of bytes in the length of a unit.
func (e *encryptor) appendUnits(dst []byte, units iter.Seq[[]byte], sizeBytes int) ([]byte, error) {
	e.begin()
	for unit := range units {
		length := binary.BigEndian.AppendUint32(nil, uint32(len(unit)))
		dst = append(dst, length[4-sizeBytes:]...)
		dst = e.add(dst, unit, 1, sizeBytes)
	}
	return dst, e.end()
}

// appendTiles encrypts the tiles of an AV1 packet. The number of encrypted bytes in a tile must be a multiple of the block
// size. The other bytes are at the start of the tile.
//
// Parameters:
//   - dst: the function adds the result to this buffer.
//   - data: the packet.
func (e *encryptor) appendTiles(dst, data []byte) ([]byte, error) {
	e.begin()
	clear := 0 // The number of bytes after the last encrypted part.
	err := e.tiles.Find(data, func(before, tile []byte) {
		start := len(tile) % aes.BlockSize
		dst = append(append(dst, before...), tile...)
		clear += len(before) + start
		if size := len(tile) - start; size > 0 {
			e.encrypt(dst[len(dst)-size:])
			e.describe(clear, size)
			clear = 0
		}
	})
	if err != nil {
		return dst, fmt.Errorf("CENC-AV1: %w", err)
	}
	if clear > 0 {
		e.describe(clear, 0)
	}
	return dst, e.end()
}

// appendPacket encrypts a packet of a track. The packet has the same form as in the file.
//
// Parameters:
//   - dst: the function adds the result to this buffer.
//   - id: the codec.
//   - extradata: the configuration of the codec.
//   - data: the packet.
func (e *encryptor) appendPacket(dst []byte, id avcodec.ID, extradata, data []byte) ([]byte, error) {
	position := -1 // The position of the size of a length in the configuration.
	switch {
	case id == avcodec.H264 && len(extradata) > 4:
		position = 4
	case id == avcodec.HEVC && len(extradata) > 21:
		position = 21
	case id == avcodec.AV1:
		return e.appendTiles(dst, data)
	case id == avcodec.VVC:
		return nil, fmt.Errorf("the encryption of VVC: %w", avutil.ErrUnsupported)
	}
	if position < 0 {
		return e.appendWhole(dst, data)
	}
	sizeBytes := int(extradata[position]&3) + 1
	result, err := e.appendUnits(dst, nal.SizedUnits(data, sizeBytes), sizeBytes)
	if err == nil && len(result)-len(dst) != len(data) {
		err = errors.New("CENC-AVC: the size of a unit is not correct")
	}
	return result, err
}

// writeTables writes the boxes with the information about the packets.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
//   - base: the position of the buffer in the file, or zero if the positions in a fragment start at the fragment.
func (e *encryptor) writeTables(b *boxes, base int64) {
	flags, size := uint32(0), byte(vectorSize)
	if e.hasUnits {
		flags, size = 2, 0
	}
	position := int64(0)
	b.fullBox("senc", 0, flags, func() {
		b.u32(uint32(e.packets))
		position = base + int64(len(*b))
		b.bytes(e.info)
	})
	version := byte(0)
	if position > math.MaxUint32 {
		version = 1
	}
	b.fullBox("saio", version, 0, func() {
		b.u32(1)
		b.time(version, position)
	})
	b.fullBox("saiz", 0, 0, func() {
		b.byte(size)
		b.u32(uint32(e.packets))
		b.bytes(e.sizes)
	})
}

// endFragment removes the information about the packets after the end of a fragment.
//
// Parameters:
//   - keep: true to keep the information for the function restore.
func (e *encryptor) endFragment(keep bool) {
	if keep {
		e.written.info = append(e.written.info, e.info...)
		e.written.sizes = append(e.written.sizes, e.sizes...)
		e.written.packets += e.packets
	}
	e.info, e.sizes, e.packets = e.info[:0], e.sizes[:0], 0
}

// restore gets the information about the packets of all fragments for the final header.
func (e *encryptor) restore() { e.packetTable, e.written = e.written, packetTable{} }
