// Passwords for RTMP servers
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

// Ported to Go from libavformat/rtmpproto.c in FFmpeg 9.1.

package rtmp

import (
	"bytes"
	"compress/zlib"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// logIn makes the login after a server rejected the connection. The program must then connect again.
//
// Parameters:
//   - reason: the text of the server, which has the method and its parameters in the form of a query.
func (s *session) logIn(reason string) error {
	_, method, _ := strings.Cut(reason, "authmod=")
	method, _, _ = strings.Cut(method, " ")
	if method != "adobe" && method != "llnw" {
		return fmt.Errorf("the RTMP server uses the unknown login method %q", method)
	}
	name, password, _ := s.target.Credentials()
	switch {
	case name == "" || password == "":
		return errors.New("the RTMP server needs a name and a password")
	case strings.Contains(reason, "?reason=authfailed"), strings.Contains(reason, "?reason=nosuchuser"), s.triedLogin:
		return errors.New("the RTMP server did not accept the name or the password")
	}
	s.reconnects = true
	if strings.Contains(reason, "code=403 need auth") {
		// The server gives the parameters only after it knows the name.
		s.login = fmt.Sprintf("?authmod=%s&user=%s", method, name)
		return nil
	}
	_, query, found := strings.Cut(reason, "?reason=needauth")
	if !found {
		return errors.New("the RTMP server gave no parameters for the login")
	}
	given := map[string]string{}
	for part := range strings.SplitSeq(query, "&") {
		key, value, _ := strings.Cut(part, "=")
		given[key] = value
	}
	s.triedLogin = true
	random := fmt.Sprintf("%08x", rand.Uint32())
	if method == "adobe" {
		s.login = adobeLogin(given, password, random)
		return nil
	}
	if given["nonce"] == "" {
		return errors.New("the RTMP server gave no nonce for the login")
	}
	s.login = limelightLogin(given, password, s.app, random)
	return nil
}

// adobeLogin calculates the answer for the method "adobe".
//
// Parameters:
//   - given: the parameters from the server.
//   - password: the password.
//   - random: a random text.
func adobeLogin(given map[string]string, password, random string) string {
	sum := func(text string) string {
		hash := md5.Sum([]byte(text))
		return base64.StdEncoding.EncodeToString(hash[:])
	}
	challenge, opaque := given["challenge"], ""
	if value, found := given["opaque"]; found {
		challenge, opaque = value, "&opaque="+value
	}
	response := sum(sum(given["user"]+given["salt"]+password) + challenge + random)
	return fmt.Sprintf("?authmod=adobe&user=%s&challenge=%s&response=%s%s", given["user"], random, response, opaque)
}

// limelightLogin calculates the answer for the method "llnw", which is almost the same as the Digest method of HTTP.
//
// Parameters:
//   - given: the parameters from the server.
//   - password: the password.
//   - app: the name of the application.
//   - random: a random text.
func limelightLogin(given map[string]string, password, app, random string) string {
	const count = "00000001"
	sum := func(parts ...string) string {
		hash := md5.Sum([]byte(strings.Join(parts, ":")))
		return hex.EncodeToString(hash[:])
	}
	if !strings.Contains(app, "/") {
		app += "/_definst_"
	}
	response := sum(sum(given["user"], "live", password), given["nonce"], count, random, "auth", sum("publish", "/"+app))
	return fmt.Sprintf("?authmod=llnw&user=%s&nonce=%s&cnonce=%s&nc=%s&response=%s",
		given["user"], given["nonce"], random, count, response)
}

// mostPlayerSize is the largest size of a Flash player.
const mostPlayerSize = 64 << 20

// fetchPlayer reads the Flash player, and calculates its size and its digest for the verification.
func (s *session) fetchPlayer() error {
	resource, err := s.access.With(avformat.ForReading, nil).Open(s.verifyAddress)
	if err != nil {
		return fmt.Errorf("opening the Flash player: %w", err)
	}
	defer resource.Close()
	data, err := io.ReadAll(io.LimitReader(resource, mostPlayerSize))
	if err != nil {
		return fmt.Errorf("reading the Flash player: %w", err)
	}
	const headerSize = 8
	if bytes.HasPrefix(data, []byte("CWS")) && len(data) >= headerSize { // The player is compressed.
		plain, err := zlib.NewReader(bytes.NewReader(data[headerSize:]))
		if err != nil {
			return fmt.Errorf("reading the Flash player: %w", err)
		}
		rest, err := io.ReadAll(io.LimitReader(plain, mostPlayerSize))
		if err != nil {
			return fmt.Errorf("reading the Flash player: %w", err)
		}
		data = append(data[:headerSize:headerSize], rest...)
		data[0] = 'F'
	}
	s.playerDigest, s.playerSize = digest(playerText, data), len(data)
	return nil
}

// verifyPlayer makes the answer for a server that examines the player.
//
// Parameters:
//   - key: the key from the handshake.
func (s *session) verifyPlayer(key []byte) error {
	if len(s.playerDigest) != digestSize {
		return fmt.Errorf("the option rtmp_swfhash must have %d bytes", digestSize)
	}
	s.verification = []byte{1, 1}
	for range 2 {
		s.verification = binary.BigEndian.AppendUint32(s.verification, uint32(s.playerSize))
	}
	s.verification = append(s.verification, digest(key, s.playerDigest)...)
	return nil
}
