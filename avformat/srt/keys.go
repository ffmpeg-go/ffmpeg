// The encryption of SRT
// Copyright (c) 2026 The ffmpeg-go authors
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

package srt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"slices"
)

// errPassword is the error for a key that the password does not open.
var errPassword = errors.New("the password is not correct")

// These are the two keys. A sender uses one key, and sends the other key to the receiver before it is necessary.
const (
	noKey   = 0
	evenKey = 1
	oddKey  = 2
)

// keys encrypts and decrypts the data with AES. Each packet starts at a different position of the key stream, which depends on its number.
type keys struct {
	password string
	salt     []byte
	secrets  [2][]byte
	blocks   [2]cipher.Block // They are nil until the program knows the secret.
}

const saltSize = 16

// newKeys makes keys with random secrets.
//
// Parameters:
//   - password: the password.
//   - size: the size of a key in bytes.
func newKeys(password string, size int) *keys {
	k := &keys{password: password, salt: make([]byte, saltSize)}
	rand.Read(k.salt)
	k.renew(evenKey, size)
	return k
}

// renew makes a new random secret.
//
// Parameters:
//   - which: evenKey or oddKey.
//   - size: the size in bytes.
func (k *keys) renew(which, size int) {
	secret := make([]byte, size)
	rand.Read(secret)
	k.set(which, secret)
}

// set sets a secret.
//
// Parameters:
//   - which: evenKey or oddKey.
//   - secret: the secret, with a permitted size.
func (k *keys) set(which int, secret []byte) {
	k.secrets[which-1] = secret
	k.blocks[which-1], _ = aes.NewCipher(secret)
}

// size returns the size of a key in bytes.
func (k *keys) size() int { return max(len(k.secrets[0]), len(k.secrets[1])) }

// lock returns the cipher that protects the secrets. Its key comes from the password.
//
// Parameters:
//   - size: the size of the key.
func (k *keys) lock(size int) (cipher.Block, error) {
	const rounds, used = 2048, 8
	key, err := pbkdf2.Key(sha1.New, k.password, k.salt[saltSize-used:], rounds, size)
	if err != nil {
		return nil, err
	}
	return aes.NewCipher(key)
}

// These are the constant parts of a message with keys.
const (
	keyVersion      = 0x12
	keySignature    = 0x2029
	counterMode     = 2
	keyHeaderSize   = 16
	keyStreamFormat = 2
	wrapSize        = 8 // The size of the checksum of the secrets.
)

// message returns the message that gives keys to the other program.
//
// Parameters:
//   - which: evenKey, oddKey, or the two together.
func (k *keys) message(which int) ([]byte, error) {
	var secrets []byte
	for i, s := range k.secrets {
		if which&(1<<i) != 0 {
			secrets = append(secrets, s...)
		}
	}
	size := k.size()
	lock, err := k.lock(size)
	if err != nil {
		return nil, err
	}
	b := binary.BigEndian.AppendUint16([]byte{keyVersion}, keySignature)
	b = append(b, byte(which), 0, 0, 0, 0, counterMode, 0, keyStreamFormat, 0, 0, 0, saltSize/4, byte(size/4))
	return append(append(b, k.salt...), wrap(lock, secrets)...), nil
}

// read reads the keys from a message of the other program.
//
// Parameters:
//   - b: the message.
func (k *keys) read(b []byte) error {
	if len(b) < keyHeaderSize+saltSize || b[0] != keyVersion || b[8] != counterMode || b[14] != saltSize/4 {
		return errors.New("the message with the keys has an unknown format")
	}
	which, size := int(b[3]&3), int(b[15])*4
	count := which&1 + which>>1
	if wrapped := b[keyHeaderSize+saltSize:]; count == 0 || size != 16 && size != 24 && size != 32 || len(wrapped) != wrapSize+count*size {
		return errors.New("the message with the keys has an incorrect size")
	}
	salt := k.salt
	k.salt = slices.Clone(b[keyHeaderSize:][:saltSize])
	lock, err := k.lock(size)
	if err != nil {
		return err
	}
	secrets, valid := unwrap(lock, b[keyHeaderSize+saltSize:])
	if !valid {
		k.salt = salt
		return errPassword
	}
	for i := range k.secrets {
		if which&(1<<i) != 0 {
			k.set(i+1, secrets[:size:size])
			secrets = secrets[size:]
		}
	}
	return nil
}

// apply encrypts or decrypts the data of a packet. The result is false if the key is not known.
//
// Parameters:
//   - data: the data. The function changes it.
//   - number: the number of the packet.
//   - which: evenKey or oddKey.
func (k *keys) apply(data []byte, number uint32, which int) bool {
	if which != evenKey && which != oddKey || k.blocks[which-1] == nil {
		return false
	}
	const numberAt, used = 10, 14
	var start [aes.BlockSize]byte
	binary.BigEndian.PutUint32(start[numberAt:], number)
	subtle.XORBytes(start[:used], start[:used], k.salt)
	cipher.NewCTR(k.blocks[which-1], start[:]).XORKeyStream(data, data)
	return true
}

// wrapStart is the first block of a wrapped key.
const wrapStart = 0xA6A6A6A6A6A6A6A6

// wrap encrypts secrets. Refer to RFC 3394.
//
// Parameters:
//   - lock: the cipher.
//   - secrets: the secrets. The size must be a multiple of 8.
func wrap(lock cipher.Block, secrets []byte) []byte {
	order := binary.BigEndian
	b := append(order.AppendUint64(nil, wrapStart), secrets...)
	var block [aes.BlockSize]byte
	copy(block[:], b[:wrapSize])
	step := uint64(0)
	for range 6 {
		for at := wrapSize; at < len(b); at += wrapSize {
			copy(block[wrapSize:], b[at:][:wrapSize])
			lock.Encrypt(block[:], block[:])
			step++
			order.PutUint64(block[:], order.Uint64(block[:])^step)
			copy(b[at:], block[wrapSize:])
		}
	}
	copy(b, block[:wrapSize])
	return b
}

// unwrap decrypts secrets. The last result is false if the cipher is not correct.
//
// Parameters:
//   - lock: the cipher.
//   - wrapped: the result of [wrap].
func unwrap(lock cipher.Block, wrapped []byte) ([]byte, bool) {
	order := binary.BigEndian
	b := slices.Clone(wrapped)
	var block [aes.BlockSize]byte
	copy(block[:], b[:wrapSize])
	step := uint64(6 * (len(b)/wrapSize - 1))
	for range 6 {
		for at := len(b) - wrapSize; at > 0; at -= wrapSize {
			order.PutUint64(block[:], order.Uint64(block[:])^step)
			step--
			copy(block[wrapSize:], b[at:][:wrapSize])
			lock.Decrypt(block[:], block[:])
			copy(b[at:], block[wrapSize:])
		}
	}
	return b[wrapSize:], order.Uint64(block[:]) == wrapStart
}
