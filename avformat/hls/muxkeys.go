// Encryption of the segments of a playlist
// Copyright (c) 2012, Luca Barbato
// Copyright (c) 2017 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/hlsenc.c in FFmpeg 9.1.

package hls

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

// keySize is the number of bytes in a key and in the value for the first block.
const keySize = 16

// keyOptions has the options for the encryption of the segments.
type keyOptions struct {
	file    string // The file with the address of the key, the path of the key and the value for the first block.
	encrypt bool   // Encrypt the segments with the values below.
	key, iv string // The first 16 bytes are the key and the value for the first block. The usual key is random.
	address string // The address of the key for the player.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (k *keyOptions) read(o *avutil.Options) {
	k.file, k.encrypt = o.String("hls_key_info_file", ""), o.Bool("hls_enc", false)
	k.key, k.iv, k.address = o.String("hls_enc_key", ""), o.String("hls_enc_iv", ""), o.String("hls_enc_key_url", "")
}

// given tells if the segments have encryption.
func (k *keyOptions) given() bool { return k.file != "" || k.encrypt }

// key is the present key of a stream.
type key struct {
	address string
	value   []byte
	iv      string // The value for the first block in hexadecimal digits.
}

// encrypt encrypts a segment. Without a key, it returns the same data.
//
// Parameters:
//   - data: the segment.
func (k *key) encrypt(data []byte) ([]byte, error) {
	if k.value == nil {
		return data, nil
	}
	iv, err := hex.DecodeString(k.iv)
	if err != nil {
		return nil, fmt.Errorf("the initialization vector %q is not correct: %w", k.iv, err)
	}
	return publish.Encrypt(data, k.value, iv)
}

// selectKey finds the key for the next segment.
func (r *feed) selectKey() error {
	m := r.m
	if !m.keys.given() || r.key.value != nil && !m.has(changeKeys) {
		return nil
	}
	if m.mp4 {
		return errors.New("the encryption of MP4 segments is not possible")
	}
	if m.keys.file == "" {
		if m.key.value == nil {
			if err := m.makeKey(r.sequence); err != nil {
				return err
			}
		}
		r.key = m.key
		return nil
	}
	if m.keys.encrypt && r.key.value == nil {
		m.out.Warn("Cannot use both -hls_key_info_file and -hls_enc, ignoring -hls_enc")
	}
	var err error
	if r.key, err = m.loadKey(); err == nil && r.key.iv == "" {
		r.key.iv = fmt.Sprintf("%032x", r.sequence)
	}
	return err
}

// makeKey makes a key from the options and writes it to a file.
//
// Parameters:
//   - sequence: the number of the segment. It is the usual value for the first block.
func (m *muxer) makeKey(sequence int64) error {
	k := key{address: m.keys.address, value: make([]byte, keySize), iv: fmt.Sprintf("%032X", sequence)}
	if k.address == "" {
		if k.address = m.master; k.address == "" {
			k.address = m.out.Address
		}
		k.address += ".key"
	}
	if iv := m.keys.iv; iv != "" {
		if len(iv) < keySize {
			return fmt.Errorf("the option hls_enc_iv has less than %d bytes", keySize)
		}
		k.iv = fmt.Sprintf("%X", iv[:keySize])
	}
	if m.keys.key == "" {
		rand.Read(k.value) // This function never returns an error.
	} else if copy(k.value, m.keys.key) < keySize {
		return fmt.Errorf("the option hls_enc_key has less than %d bytes", keySize)
	}
	m.key = k
	return m.Write(k.address, false, k.value)
}

// loadKey reads the key from the files of the user.
func (m *muxer) loadKey() (k key, err error) {
	text, err := m.Load(m.keys.file)
	if err != nil {
		return k, fmt.Errorf("the key info file: %w", err)
	}
	var lines [3]string
	scanner := bufio.NewScanner(bytes.NewReader(text))
	for i := 0; i < len(lines) && scanner.Scan(); i++ {
		lines[i] = strings.TrimSuffix(scanner.Text(), "\r")
	}
	if lines[0] == "" || lines[1] == "" {
		return k, errors.New("the key info file must have the address of the key and the path of the key")
	}
	data, err := m.Load(lines[1])
	if err != nil {
		return k, fmt.Errorf("the key file: %w", err)
	}
	if len(data) < keySize {
		return k, fmt.Errorf("the key file %s has less than %d bytes", lines[1], keySize)
	}
	const digits = 2 * keySize
	return key{address: lines[0], value: data[:keySize], iv: lines[2][:min(len(lines[2]), digits)]}, nil
}
