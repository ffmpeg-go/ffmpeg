// Decryption protocol handler
// Copyright (c) 2011 Martin Storsjo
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

// Ported to Go from libavformat/crypto.c in FFmpeg 9.1.

// Package crypto contains the protocol crypto, which encrypts or decrypts a file of a different protocol. It uses AES with keys
// of 128 bits in the mode CBC, and the padding of PKCS #7. HTTP Live Streaming uses the same method.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// bufferSize is the number of encrypted bytes that a read operation asks for.
const bufferSize = 256 * aes.BlockSize

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "crypto", Options: avformat.OptionNames(new(options).read), Allowed: "crypto,file,http,https,data", Nested: true, Open: open,
	})
}

// secret is a key together with the value that changes the first block.
type secret struct{ key, iv []byte }

// options has the options of the protocol.
type options struct{ common, reading, writing secret }

// read reads the options.
//
// Parameters:
//   - o: the options.
func (c *options) read(o *avutil.Options) {
	bytes := func(name string) []byte { return avutil.Option(o, name, nil, hex.DecodeString) }
	c.common = secret{bytes("key"), bytes("iv")}
	c.reading = secret{bytes("decryption_key"), bytes("decryption_iv")}
	c.writing = secret{bytes("encryption_key"), bytes("encryption_iv")}
}

// complete returns the secret with the missing parts from the usual secret.
//
// Parameters:
//   - usual: the usual secret.
func (s secret) complete(usual secret) secret {
	if len(s.key) == 0 {
		s.key = usual.key
	}
	if len(s.iv) == 0 {
		s.iv = usual.iv
	}
	return s
}

// block makes the cipher. The error tells which part is missing.
func (s secret) block() (cipher.Block, error) {
	for name, part := range map[string][]byte{"key": s.key, "iv": s.iv} {
		if len(part) != aes.BlockSize {
			return nil, fmt.Errorf("the option %s has %d bytes, but AES needs %d", name, len(part), aes.BlockSize)
		}
	}
	return aes.NewCipher(s.key)
}

// open opens "crypto:ADDRESS" or "crypto+ADDRESS".
//
// Parameters: refer to [avformat.Protocol].
func open(address string, a *avformat.Access) (avformat.Resource, error) {
	var o options
	if err := a.ReadOptions("", o.read); err != nil {
		return nil, err
	}
	const prefix = "crypto:" // The other prefix has the same length.
	if len(address) <= len(prefix) {
		return nil, errors.New("the crypto protocol needs the address of a file")
	}
	inner := address[len(prefix):]
	if a.Direction&avformat.ForWriting == 0 {
		return connect(inner, a, o.reading.complete(o.common), NewReader)
	}
	return connect(inner, a, o.writing.complete(o.common), NewWriter)
}

// connect opens the encrypted file.
//
// Parameters:
//   - address: the address of the file.
//   - a: refer to [avformat.Protocol].
//   - s: the key.
//   - wrap: [NewReader] or [NewWriter].
func connect(address string, a *avformat.Access, s secret,
	wrap func(avformat.Resource, []byte, []byte) (avformat.Resource, error)) (avformat.Resource, error) {
	if _, err := s.block(); err != nil {
		return nil, err // Do not make a file that the program cannot write.
	}
	file, err := a.Open(address)
	if err != nil {
		return nil, err
	}
	return wrap(file, s.key, s.iv)
}

// reader decrypts a file.
type reader struct {
	avformat.Resource // The encrypted file.
	secret
	cipher   cipher.Block
	mode     cipher.BlockMode
	memory   []byte
	waiting  []byte // The encrypted bytes that the program did not use.
	plain    []byte // The bytes without encryption that the program did not use.
	position int64  // The position of the next byte without encryption.
	ended    bool
}

// NewReader decrypts a resource.
//
// Parameters:
//   - file: the encrypted file. Close closes it.
//   - key, iv: the key and the value for the first block. Each has 16 bytes.
func NewReader(file avformat.Resource, key, iv []byte) (avformat.Resource, error) {
	r := &reader{Resource: file, secret: secret{key, iv}, memory: make([]byte, 0, bufferSize+2*aes.BlockSize)}
	block, err := r.block()
	if err != nil {
		return nil, err
	}
	r.cipher, r.mode = block, cipher.NewCBCDecrypter(block, iv)
	return r, nil
}

// Read implements [avformat.Resource].
func (r *reader) Read(p []byte) (int, error) {
	for len(r.plain) == 0 {
		if err := r.decrypt(); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.plain)
	r.plain = r.plain[n:]
	r.position += int64(n)
	return n, nil
}

// decrypt reads and decrypts the next blocks. It keeps one block until the end of the file, because the last block contains
// the padding.
func (r *reader) decrypt() error {
	r.waiting = append(r.memory, r.waiting...)
	for len(r.waiting) < 2*aes.BlockSize && !r.ended {
		n, err := r.Resource.Read(r.waiting[len(r.waiting):cap(r.waiting)])
		r.waiting = r.waiting[:len(r.waiting)+n]
		if err != nil && err != io.EOF {
			return err
		}
		r.ended = err == io.EOF
	}
	size := len(r.waiting) / aes.BlockSize * aes.BlockSize
	if size == 0 {
		return io.EOF
	}
	if !r.ended {
		size -= aes.BlockSize
	}
	r.plain, r.waiting = r.waiting[:size], slices.Clone(r.waiting[size:])
	r.mode.CryptBlocks(r.plain, r.plain)
	if r.ended {
		r.plain = r.plain[:max(size-int(r.plain[size-1]), 0)]
	}
	return nil
}

// Seek implements [avformat.Resource].
func (r *reader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.position
	case io.SeekEnd:
		offset += r.Size()
	}
	if offset < 0 {
		return 0, errors.New("negative position")
	}
	// Each block needs the encrypted block before it.
	block, iv := offset/aes.BlockSize, slices.Clone(r.iv)
	if _, err := r.Resource.Seek(max(block-1, 0)*aes.BlockSize, io.SeekStart); err != nil {
		return 0, err
	}
	r.plain, r.waiting, r.ended = nil, nil, false
	if block > 0 {
		if _, err := io.ReadFull(r.Resource, iv); err != nil {
			return 0, err
		}
	}
	r.mode, r.position = cipher.NewCBCDecrypter(r.cipher, iv), block*aes.BlockSize
	if _, err := io.CopyN(io.Discard, onlyReader{r}, offset-r.position); err != nil && err != io.EOF {
		return 0, err
	}
	return offset, nil
}

// onlyReader hides the other methods of a resource from the package io.
type onlyReader struct{ io.Reader }

// Write implements [avformat.Resource].
func (r *reader) Write([]byte) (int, error) { return 0, errors.ErrUnsupported }

// writer encrypts a file.
type writer struct {
	avformat.NotSeekable
	file    avformat.Resource
	mode    cipher.BlockMode
	waiting []byte // The bytes of a block that is not complete.
}

// NewWriter encrypts a resource.
//
// Parameters:
//   - file: gets the encrypted data. Close writes the last block and closes it.
//   - key, iv: the key and the value for the first block. Each has 16 bytes.
func NewWriter(file avformat.Resource, key, iv []byte) (avformat.Resource, error) {
	block, err := secret{key, iv}.block()
	if err != nil {
		return nil, err
	}
	return &writer{file: file, mode: cipher.NewCBCEncrypter(block, iv)}, nil
}

// Write implements [avformat.Resource].
func (w *writer) Write(p []byte) (int, error) {
	w.waiting = append(w.waiting, p...)
	size := len(w.waiting) / aes.BlockSize * aes.BlockSize
	if size == 0 {
		return len(p), nil
	}
	w.mode.CryptBlocks(w.waiting[:size], w.waiting[:size])
	if _, err := w.file.Write(w.waiting[:size]); err != nil {
		return 0, err
	}
	w.waiting = w.waiting[:copy(w.waiting, w.waiting[size:])]
	return len(p), nil
}

// Read implements [avformat.Resource].
func (w *writer) Read([]byte) (int, error) { return 0, errors.ErrUnsupported }

// Close writes the last block with its padding.
func (w *writer) Close() error {
	padding := aes.BlockSize - len(w.waiting)
	_, err := w.Write(slices.Repeat([]byte{byte(padding)}, padding))
	return errors.Join(err, w.file.Close())
}
