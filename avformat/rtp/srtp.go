// SRTP encryption and decryption
// Copyright (c) 2012 Martin Storsjo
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

// Ported to Go from libavformat/srtp.c in FFmpeg 9.1.

package rtp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"strings"
)

// These are the sizes of the keys.
const (
	cipherKeySize  = 16
	cipherSaltSize = 14
	hashKeySize    = 20
)

// direction has the keys for one type of packets: RTP or RTCP.
type direction struct {
	block     cipher.Block
	salt      [cipherSaltSize]byte
	hash      hash.Hash
	proofSize int // The number of bytes that prove that nobody changed the packet.
}

// Cipher encrypts and decrypts RTP and RTCP packets. Refer to RFC 3711. Only one goroutine can use it.
type Cipher struct {
	data, control direction

	received, sent packetCounter
	sentControl    uint32 // The number of the next RTCP packet to send.

	buffer []byte // The memory for the result of Encrypt.
}

// errProof is the error if a packet does not have the correct proof.
var errProof = errors.New("the packet does not have the correct proof")

// NewCipher makes a cipher.
//
// Parameters:
//   - suite: the name of the encryption.
//   - key: the master key and the salt in the form base64. Information after a vertical bar has no effect.
func NewCipher(suite, key string) (*Cipher, error) {
	c := new(Cipher)
	switch suite {
	case "AES_CM_128_HMAC_SHA1_80", "SRTP_AES128_CM_HMAC_SHA1_80":
		c.data.proofSize, c.control.proofSize = 10, 10
	case "AES_CM_128_HMAC_SHA1_32":
		c.data.proofSize, c.control.proofSize = 4, 4
	case "SRTP_AES128_CM_HMAC_SHA1_32":
		// This name comes from DTLS, in which the proof of an RTCP packet stays long. Refer to RFC 5764, section 4.1.2.
		c.data.proofSize, c.control.proofSize = 4, 10
	default:
		return nil, fmt.Errorf("the SRTP suite %q is not supported", suite)
	}
	key, _, _ = strings.Cut(key, "|")
	master, err := decodeBase64(key)
	if err != nil {
		return nil, fmt.Errorf("the SRTP key: %w", err)
	}
	if len(master) != cipherKeySize+cipherSaltSize {
		return nil, fmt.Errorf("the SRTP key has %d bytes, but it must have %d", len(master), cipherKeySize+cipherSaltSize)
	}
	block, err := aes.NewCipher(master[:cipherKeySize])
	if err != nil {
		return nil, err
	}
	// The numbers of the keys start with these values. Refer to RFC 3711, section 4.3.2.
	const dataLabel, controlLabel = 0, 3
	if err := c.data.derive(block, master[cipherKeySize:], dataLabel); err != nil {
		return nil, err
	}
	return c, c.control.derive(block, master[cipherKeySize:], controlLabel)
}

// derive makes the keys from the master key.
//
// Parameters:
//   - block: the cipher with the master key.
//   - salt: the master salt.
//   - label: the number of the first key.
func (d *direction) derive(block cipher.Block, salt []byte, label byte) (err error) {
	generate := func(key []byte, label byte) {
		var counter [aes.BlockSize]byte
		copy(counter[:], salt)
		counter[7] ^= label
		cipher.NewCTR(block, counter[:]).XORKeyStream(key, key)
	}
	var cipherKey [cipherKeySize]byte
	var hashKey [hashKeySize]byte
	generate(cipherKey[:], label)
	generate(hashKey[:], label+1)
	generate(d.salt[:], label+2)
	d.hash = hmac.New(sha1.New, hashKey[:])
	d.block, err = aes.NewCipher(cipherKey[:])
	return err
}

// apply encrypts or decrypts data. The two operations are the same.
//
// Parameters:
//   - data: the data. The function changes it.
//   - source: the number that identifies the sender.
//   - index: the number of the packet. It has 48 bits.
func (d *direction) apply(data []byte, source uint32, index uint64) {
	var counter [aes.BlockSize]byte
	binary.BigEndian.PutUint32(counter[4:], source)
	binary.BigEndian.PutUint64(counter[8:], index<<16) // The last two bytes count the blocks.
	for i, b := range d.salt {
		counter[i] ^= b
	}
	cipher.NewCTR(d.block, counter[:]).XORKeyStream(data, data)
}

// proof calculates the proof of a packet.
//
// Parameters:
//   - parts: the data.
func (d *direction) proof(parts ...[]byte) []byte {
	d.hash.Reset()
	for _, part := range parts {
		d.hash.Write(part)
	}
	return d.hash.Sum(nil)[:d.proofSize]
}

// These are parts of an encrypted RTCP packet.
const (
	controlHeader  = 8       // The size of the part that is not encrypted.
	controlCounter = 4       // The size of the number after the data.
	isEncrypted    = 1 << 31 // The flag in this number.
)

// payloadStart returns the position of the payload in an RTP packet, or an error if the packet is too short.
//
// Parameters:
//   - packet: the packet.
func payloadStart(packet []byte) (int, error) {
	const hasExtension, sources = 0x10, 0x0F
	if len(packet) < headerSize {
		return 0, errShort
	}
	start := headerSize + 4*int(packet[0]&sources)
	if packet[0]&hasExtension != 0 {
		if len(packet) < start+4 {
			return 0, errShort
		}
		start += 4 + 4*int(binary.BigEndian.Uint16(packet[start+2:]))
	}
	if start > len(packet) {
		return 0, errShort
	}
	return start, nil
}

// Encrypt returns an encrypted copy of a packet. The result is valid until the next call.
//
// Parameters:
//   - packet: an RTP packet or an RTCP packet.
func (c *Cipher) Encrypt(packet []byte) ([]byte, error) {
	if len(packet) < controlHeader {
		return nil, errShort
	}
	order := binary.BigEndian
	c.buffer = append(c.buffer[:0], packet...)
	if IsReport(packet) {
		c.control.apply(c.buffer[controlHeader:], order.Uint32(packet[4:]), uint64(c.sentControl))
		c.buffer = order.AppendUint32(c.buffer, isEncrypted|c.sentControl)
		c.sentControl = (c.sentControl + 1) &^ isEncrypted
		c.buffer = append(c.buffer, c.control.proof(c.buffer)...)
		return c.buffer, nil
	}
	start, err := payloadStart(packet)
	if err != nil {
		return nil, err
	}
	number := order.Uint16(packet[2:])
	overflows := c.sent.at(number)
	c.sent.update(number, overflows)
	c.data.apply(c.buffer[start:], order.Uint32(packet[8:]), uint64(overflows)<<16|uint64(number))
	c.buffer = append(c.buffer, c.data.proof(c.buffer, order.AppendUint32(nil, overflows))...)
	return c.buffer, nil
}

// Decrypt decrypts a packet in its own memory, and returns the part with the packet.
//
// Parameters:
//   - packet: an RTP packet or an RTCP packet.
func (c *Cipher) Decrypt(packet []byte) ([]byte, error) {
	if len(packet) < 2 {
		return nil, errShort
	}
	if IsReport(packet) {
		return c.decryptControl(packet)
	}
	end := len(packet) - c.data.proofSize
	if end < headerSize {
		return nil, errShort
	}
	order := binary.BigEndian
	number := order.Uint16(packet[2:])
	overflows := c.received.at(number)
	if !hmac.Equal(packet[end:], c.data.proof(packet[:end], order.AppendUint32(nil, overflows))) {
		return nil, errProof
	}
	c.received.update(number, overflows)
	packet = packet[:end]
	start, err := payloadStart(packet)
	if err != nil {
		return nil, err
	}
	c.data.apply(packet[start:], order.Uint32(packet[8:]), uint64(overflows)<<16|uint64(number))
	return packet, nil
}

// packetCounter counts the overflows of the packet numbers of one sender.
type packetCounter struct {
	started   bool
	highest   uint16 // The number of the newest packet.
	overflows uint32 // The number of overflows before this packet.
}

// at returns the number of overflows for a packet. The packet can be a little older or newer than the other packets.
//
// Parameters:
//   - number: the number of the packet.
func (c *packetCounter) at(number uint16) uint32 {
	if !c.started {
		return 0
	}
	switch distance := int16(number - c.highest); {
	case distance > 0 && number < c.highest:
		return c.overflows + 1
	case distance < 0 && number > c.highest && c.overflows > 0:
		return c.overflows - 1
	}
	return c.overflows
}

// update stores the number of a packet if it is the newest one.
//
// Parameters:
//   - number: the number of the packet.
//   - overflows: the result of [packetCounter.at].
func (c *packetCounter) update(number uint16, overflows uint32) {
	if newer := int32(overflows - c.overflows); !c.started || newer > 0 || newer == 0 && number > c.highest {
		c.started, c.highest, c.overflows = true, number, overflows
	}
}

// decryptControl decrypts an RTCP packet.
//
// Parameters: refer to [Cipher.Decrypt].
func (c *Cipher) decryptControl(packet []byte) ([]byte, error) {
	end := len(packet) - c.control.proofSize
	if end < controlHeader+controlCounter {
		return nil, errShort
	}
	if !hmac.Equal(packet[end:], c.control.proof(packet[:end])) {
		return nil, errProof
	}
	end -= controlCounter
	index := binary.BigEndian.Uint32(packet[end:])
	if packet = packet[:end]; index&isEncrypted != 0 {
		c.control.apply(packet[controlHeader:], binary.BigEndian.Uint32(packet[4:]), uint64(index&^isEncrypted))
	}
	return packet, nil
}
