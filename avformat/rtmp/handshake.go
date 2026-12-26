// Start of RTMP connections
// Copyright (c) 2009 Konstantin Shishkov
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

// Ported to Go from libavformat/rtmpproto.c and rtmpdigest.c in FFmpeg 9.1.

package rtmp

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// handshakeSize is the number of bytes in each part of a handshake.
const handshakeSize = 1536

// digestSize is the number of bytes in a digest.
const digestSize = sha256.Size

// These are the keys for the digests. The first digest of a program uses only the text at the start of its key.
var (
	secretPart = []byte{
		0xF0, 0xEE, 0xC2, 0x4A, 0x80, 0x68, 0xBE, 0xE8, 0x2E, 0x00, 0xD0, 0xD1, 0x02, 0x9E, 0x7E, 0x57,
		0x6E, 0xEC, 0x5D, 0x2D, 0x29, 0x80, 0x6F, 0xAB, 0x93, 0xB8, 0xE6, 0x36, 0xCF, 0xEB, 0x31, 0xAE,
	}
	playerText = []byte("Genuine Adobe Flash Player 001")
	serverText = []byte("Genuine Adobe Flash Media Server 001")
	playerKey  = append(bytes.Clone(playerText), secretPart...)
	serverKey  = append(bytes.Clone(serverText), secretPart...)
)

// These are the positions in a handshake that give the place of the digest.
const (
	plainScheme     = 8
	encryptedScheme = 772
)

// clientVersion is the version of the Flash player that the program claims to be.
var clientVersion = [4]byte{9, 0, 124, 2}

// digest calculates a digest.
//
// Parameters:
//   - key: the key.
//   - parts: the data.
func digest(key []byte, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, key)
	for _, part := range parts {
		h.Write(part)
	}
	return h.Sum(nil)
}

// place calculates a position from 4 bytes in a handshake.
//
// Parameters:
//   - data: the handshake.
//   - offset: the position of the 4 bytes.
//   - count: the number of different results.
//   - first: the smallest result.
func place(data []byte, offset, count, first int) int {
	sum := 0
	for _, b := range data[offset:][:4] {
		sum += int(b)
	}
	return sum%count + first
}

// digestIn calculates the digest of a handshake. The bytes at its position are not a part of the calculation.
//
// Parameters:
//   - data: the handshake.
//   - scheme: plainScheme or encryptedScheme.
//   - key: the key.
//
// The result has the position of the digest and its value.
func digestIn(data []byte, scheme int, key []byte) (position int, sum []byte) {
	position = place(data, scheme, 728, scheme+4)
	return position, digest(key, data[:position], data[position+digestSize:])
}

// findDigest finds the digest in a handshake.
//
// Parameters:
//   - data: the handshake.
//   - key: the key of the program that made it.
//
// The second result is the scheme.
func findDigest(data, key []byte) (sum []byte, scheme int, err error) {
	for _, scheme := range []int{encryptedScheme, plainScheme} {
		if position, sum := digestIn(data, scheme, key); hmac.Equal(sum, data[position:][:digestSize]) {
			return sum, scheme, nil
		}
	}
	return nil, 0, errors.New("the RTMP handshake has no correct digest")
}

// makeGreeting makes the first message of a client.
//
// Parameters:
//   - secret: the encryption, or nil.
//
// The results are the version with the message, and the digest.
func makeGreeting(secret *crypt) (greeting, sum []byte, err error) {
	greeting = make([]byte, 1+handshakeSize)
	rand.Read(greeting)
	data, scheme := greeting[1:], plainScheme
	greeting[0] = versionPlain
	binary.BigEndian.PutUint32(data, 0) // The time.
	copy(data[4:], clientVersion[:])
	if secret != nil {
		greeting[0], scheme = versionCrypt, encryptedScheme
		copy(data[4:], []byte{128, 0, 3, 2}) // Only new versions of the player support the encryption.
		if err := secret.makeKeys(); err != nil {
			return nil, nil, err
		}
		copy(data[keyPlace(data, scheme):], secret.public)
	}
	position, sum := digestIn(data, scheme, playerText)
	copy(data[position:], sum)
	return greeting, sum, nil
}

// greetServer does the handshake of a client.
//
// Parameters:
//   - conn: the connection.
//   - checks: examine the answer. A program that publishes a stream does not do this.
//
// The result is the key for the verification of the player.
func greetServer(conn avformat.Resource, checks bool) ([]byte, error) {
	secret, _ := conn.(*crypt)
	greeting, sum, err := makeGreeting(secret)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Write(greeting); err != nil {
		return nil, err
	}
	answer := make([]byte, 1+2*handshakeSize)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return nil, fmt.Errorf("reading the RTMP handshake: %w", err)
	}
	version, server, echo := answer[0], answer[1:][:handshakeSize], answer[1+handshakeSize:]
	reply := server // A simple server gets a copy of its message.
	scheme := plainScheme
	hasDigest := checks && server[4] >= 3
	var serverSum []byte
	if hasDigest || secret != nil {
		if serverSum, scheme, err = findDigest(server, serverText); err != nil {
			if hasDigest {
				return nil, err
			}
			scheme = plainScheme
		}
	}
	if secret != nil {
		if err := secret.agree(server[keyPlace(server, scheme):][:keySize]); err != nil {
			return nil, err
		}
	}
	if hasDigest {
		if !bytes.Equal(sign(echo, serverKey, sum, version), echo[handshakeSize-digestSize:]) {
			return nil, errors.New("the signature of the RTMP server is not correct")
		}
		reply = make([]byte, handshakeSize)
		rand.Read(reply)
		copy(reply[handshakeSize-digestSize:], sign(reply, playerKey, serverSum, version))
	}
	if _, err := conn.Write(reply); err != nil {
		return nil, err
	}
	if secret != nil {
		secret.start()
	}
	return server[handshakeSize-digestSize:], nil
}

// sign calculates the signature at the end of the second message of a program.
//
// Parameters:
//   - data: the message.
//   - key: the key of the program.
//   - sum: the digest in the first message of the other program.
//   - version: the type of encryption.
func sign(data, key, sum []byte, version byte) []byte {
	own := digest(key, sum)
	signature := digest(own, data[:handshakeSize-digestSize])
	encryptSignature(signature, own, version)
	return signature
}

// greetClient does the handshake of a server.
//
// Parameters:
//   - conn: the connection.
//   - warn: the function for messages.
func greetClient(conn io.ReadWriter, warn func(string)) error {
	greeting := make([]byte, 1+handshakeSize)
	if _, err := io.ReadFull(conn, greeting); err != nil {
		return fmt.Errorf("reading the RTMP handshake: %w", err)
	}
	if greeting[0] != versionPlain {
		return fmt.Errorf("version %d of RTMP is not supported", greeting[0])
	}
	client := greeting[1:]
	answer := make([]byte, 1+2*handshakeSize)
	answer[0] = versionPlain
	own, echo := answer[1:][:handshakeSize], answer[1+handshakeSize:]
	rand.Read(own)
	copy(own, client[:4]) // Use the time of the client.
	copy(echo, client)
	for _, part := range [][]byte{own, echo} {
		clear(part[4:8])
	}
	if _, err := conn.Write(answer); err != nil {
		return err
	}
	reply := make([]byte, handshakeSize)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return fmt.Errorf("reading the RTMP handshake: %w", err)
	}
	if !bytes.Equal(reply[8:], own[8:]) {
		warn("The RTMP client did not send the random data back")
	}
	return nil
}
