// HTTP authentication
// Copyright (c) 2010 Martin Storsjo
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

// Ported to Go from libavformat/httpauth.c in FFmpeg 9.1.

// Package httpauth makes the headers that tell a server the name and the password of a user. HTTP and RTSP use them.
package httpauth

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// Method is a method of authentication. A larger value is safer.
type Method int

// These are the values of [Method].
const (
	None Method = iota
	Basic
	Digest
)

// State has the information from the server. The zero value is correct before the first answer of the server.
type State struct {
	Method Method
	Stale  bool // The server rejected only the nonce, not the password.
	values map[string]string
	count  uint32 // The number of requests with the current nonce.
}

// hashes returns the hash function for the name of an algorithm.
var hashes = map[string]func([]byte) []byte{
	"":            func(b []byte) []byte { h := md5.Sum(b); return h[:] },
	"MD5":         func(b []byte) []byte { h := md5.Sum(b); return h[:] },
	"SHA-256":     func(b []byte) []byte { h := sha256.Sum256(b); return h[:] },
	"SHA-512-256": func(b []byte) []byte { h := sha512.Sum512_256(b); return h[:] },
}

// Challenge reads the header WWW-Authenticate or Proxy-Authenticate. If there are several headers, call the function for
// each one. It selects the safest method.
//
// Parameters:
//   - header: the value of the header.
func (s *State) Challenge(header string) {
	name, rest, _ := strings.Cut(strings.TrimSpace(header), " ")
	switch {
	case strings.EqualFold(name, "Basic") && s.Method <= Basic:
		*s = State{Method: Basic, values: parseValues(rest)}
	case strings.EqualFold(name, "Digest") && s.Method <= Digest:
		values := parseValues(rest)
		if _, known := hashes[strings.TrimSuffix(values["algorithm"], "-sess")]; !known {
			return
		}
		*s = State{Method: Digest, values: values, Stale: strings.EqualFold(values["stale"], "true")}
	}
}

// Update reads the header Authentication-Info, which can contain a new nonce.
//
// Parameters:
//   - header: the value of the header.
func (s *State) Update(header string) {
	if nonce := parseValues(header)["nextnonce"]; nonce != "" && s.values != nil {
		s.values["nonce"], s.count = nonce, 0
	}
}

// parseValues reads a list such as `realm="a", nonce="b"`.
//
// Parameters:
//   - text: the list.
func parseValues(text string) map[string]string {
	values := map[string]string{}
	for {
		text = strings.TrimLeft(text, " ,\t")
		name, rest, found := strings.Cut(text, "=")
		if !found {
			return values
		}
		var value strings.Builder
		if quoted, isQuoted := strings.CutPrefix(rest, `"`); isQuoted {
			i := 0
			for ; i < len(quoted) && quoted[i] != '"'; i++ {
				if quoted[i] == '\\' && i+1 < len(quoted) {
					i++
				}
				value.WriteByte(quoted[i])
			}
			text = quoted[min(i+1, len(quoted)):]
		} else {
			end := strings.IndexAny(rest, ", ")
			if end < 0 {
				end = len(rest)
			}
			value.WriteString(rest[:end])
			text = rest[end:]
		}
		values[strings.ToLower(strings.TrimSpace(name))] = value.String()
	}
}

// Header returns the value of the header Authorization or Proxy-Authorization. It is empty if the server did not ask for
// a password.
//
// Parameters:
//   - user, password: the credentials.
//   - path: the address in the request.
//   - method: the method of the request, such as "GET".
func (s *State) Header(user, password, path, method string) string {
	s.Stale = false
	switch s.Method {
	case Basic:
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	case Digest:
		return s.digest(user, password, path, method)
	}
	return ""
}

// digest calculates the answer for the method [Digest].
//
// Parameters: refer to [State.Header].
func (s *State) digest(user, password, path, method string) string {
	var random [8]byte
	rand.Read(random[:])
	own := hex.EncodeToString(random[:])
	s.count++
	count := fmt.Sprintf("%08x", s.count)
	algorithm, session := strings.CutSuffix(s.values["algorithm"], "-sess")
	hash := func(parts ...string) string {
		return hex.EncodeToString(hashes[algorithm]([]byte(strings.Join(parts, ":"))))
	}

	realm, nonce := s.values["realm"], s.values["nonce"]
	secret := hash(user, realm, password)
	if session {
		secret = hash(secret, nonce, own)
	}
	// The server gives a list of qualities. Only "auth" is possible, because "auth-int" needs the full body.
	quality := ""
	for q := range strings.SplitSeq(s.values["qop"], ",") {
		if strings.TrimSpace(q) == "auth" {
			quality = "auth"
		}
	}
	response := hash(secret, nonce, hash(method, path))
	if quality != "" {
		response = hash(secret, nonce, count, own, quality, hash(method, path))
	}

	var b strings.Builder
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	fmt.Fprintf(&b, `Digest username="%s", realm="%s", nonce="%s", uri="%s", response="%s"`,
		quote.Replace(user), quote.Replace(realm), quote.Replace(nonce), path, response)
	if value := s.values["algorithm"]; value != "" {
		fmt.Fprintf(&b, `, algorithm="%s"`, value)
	}
	if value, given := s.values["opaque"]; given {
		fmt.Fprintf(&b, `, opaque="%s"`, quote.Replace(value))
	}
	if quality != "" {
		fmt.Fprintf(&b, `, qop="%s", cnonce="%s", nc=%s`, quality, own, count)
	}
	return b.String()
}
