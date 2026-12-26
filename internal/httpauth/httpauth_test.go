// Tests of the HTTP authentication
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

package httpauth

import (
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/attributes"
)

// TestBasic uses the example of RFC 7617.
func TestBasic(t *testing.T) {
	var s State
	if got := s.Header("a", "b", "/", "GET"); got != "" {
		t.Errorf("got %q before the challenge", got)
	}
	s.Challenge(`Basic realm="foo"`)
	if got := s.Header("Aladdin", "open sesame", "/", "GET"); got != "Basic QWxhZGRpbjpvcGVuIHNlc2FtZQ==" {
		t.Errorf("got %q", got)
	}
}

// TestDigest calculates the answer again from the values in the header.
func TestDigest(t *testing.T) {
	for _, algorithm := range []string{"", "MD5", "SHA-256", "SHA-512-256", "MD5-sess"} {
		var s State
		s.Challenge(`Basic realm="other"`)
		s.Challenge(`Digest realm="a, \"b\"", qop="auth-int, auth", nonce="abc=", algorithm=` + algorithm + `, opaque="x"`)
		if s.Method != Digest || s.values["realm"] != `a, "b"` || s.values["nonce"] != "abc=" || s.values["opaque"] != "x" {
			t.Fatalf("got %+v", s)
		}
		s.Header("user", "secret", "/file", "GET")
		name, rest, _ := strings.Cut(s.Header("user", "secret", "/file", "GET"), " ")
		v := attributes.Parse(rest)
		if name != "Digest" || v["nc"] != "00000002" || v["qop"] != "auth" || v["algorithm"] != algorithm {
			t.Errorf("got %+v", v)
		}
		base, session := strings.CutSuffix(algorithm, "-sess")
		hash := func(text string) string { return hexOf(hashes[base]([]byte(text))) }
		secret := hash(`user:a, "b":secret`)
		if session {
			secret = hash(secret + ":abc=:" + v["cnonce"])
		}
		if want := hash(secret + ":abc=:00000002:" + v["cnonce"] + ":auth:" + hash("GET:/file")); v["response"] != want {
			t.Errorf("algorithm %q: the response is not correct", algorithm)
		}
	}
}

// TestDigestExample uses the example of RFC 2069, which has no random part.
func TestDigestExample(t *testing.T) {
	var s State
	s.Challenge(`Digest realm="testrealm@host.com", nonce="dcd98b7102dd2f0e8b11d0f600bfb0c093", opaque="5ccc069c403ebaf9f0171e9517f40e41"`)
	if got := s.Header("Mufasa", "CircleOfLife", "/dir/index.html", "GET"); !strings.Contains(got, `response="1949323746fe6a43ef61f9606e7febea"`) {
		t.Errorf("got %s", got)
	}
}

// hexOf returns the hexadecimal form of some bytes.
//
// Parameters:
//   - b: the bytes.
func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	var text strings.Builder
	for _, v := range b {
		text.WriteByte(digits[v>>4])
		text.WriteByte(digits[v&15])
	}
	return text.String()
}
