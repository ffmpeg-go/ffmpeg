// Header of an HTTP request
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/http.c in FFmpeg 9.1.

package http

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/httpauth"
)

// methodFor returns the method of a request.
//
// Parameters:
//   - r: the request.
func (s *session) methodFor(r *request) string {
	switch {
	case s.method != "":
		return s.method
	case r.upload || s.postData != nil:
		return http.MethodPost
	}
	return http.MethodGet
}

// header makes the header of a request. The headers of the user have priority over the usual headers.
//
// Parameters:
//   - r: the request.
//   - target: the address of the file.
//   - proxy: the address of the proxy, or empty.
//
// The second result is true if the program must wait for the answer before it sends its data.
func (s *session) header(r *request, target *avformat.Address, proxy string) ([]byte, bool, error) {
	if strings.ContainsAny(target.Host, "\r\n") {
		return nil, false, errors.New("the name of the host is not correct")
	}
	method := s.methodFor(r)
	path, _, _ := strings.Cut(target.Path, "#")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	path = escapePath(path)
	host := *target
	host.Host, _, _ = strings.Cut(host.Host, "%") // The zone of an IPv6 address is only for this computer.

	b := &headerBuilder{user: "\r\n" + strings.ToLower(s.headers)}
	if proxy != "" {
		fmt.Fprintf(b, "%s http://%s%s HTTP/1.1\r\n", method, host.HostPort(), path)
	} else {
		fmt.Fprintf(b, "%s %s HTTP/1.1\r\n", method, path)
	}
	streams := r.upload && s.postData == nil // The size of the data is not known yet.
	if streams && s.chunked {
		b.WriteString("Transfer-Encoding: chunked\r\n")
	}
	b.add("User-Agent", s.userAgent)
	b.add("Referer", s.referer)
	b.add("Accept", "*/*")
	partial := false
	if !r.upload && s.postData == nil && (r.position > 0 || s.end > 0 || s.seekable != 0) {
		// This request also shows if the server supports seek operations.
		var value string
		value, partial = s.byteRange(r)
		b.add("Range", value)
	}
	expects := streams && s.expectsAnswer(target)
	if expects {
		b.add("Expect", "100-continue")
	}
	connection := "close"
	if s.keepAlive > 0 || s.keepAlive < 0 && partial {
		connection = "keep-alive"
	}
	r.closes = connection == "close"
	b.add("Connection", connection)
	b.add("Host", host.HostPort())
	if s.postData != nil {
		b.add("Content-Length", fmt.Sprint(len(s.postData)))
	}
	b.add("Content-Type", s.contentType)
	b.add("Cookie", s.cookieHeader())
	if s.icy {
		b.add("Icy-MetaData", "1")
	}
	b.WriteString(s.headers)
	b.add("Authorization", authorization(&s.auth, target, path, method))
	proxyTarget := avformat.SplitAddress(proxy)
	b.add("Proxy-Authorization", authorization(&s.proxyAuth, &proxyTarget, path, method))
	b.WriteString("\r\n")
	b.Write(s.postData)
	return b.Bytes(), !streams || expects, nil
}

// headerBuilder makes the lines of a header.
type headerBuilder struct {
	bytes.Buffer
	user string // The headers of the user in lower case, with a line break before each header.
}

// add writes a header if it has a value and the user did not give the same header.
//
// Parameters:
//   - name, value: the header.
func (b *headerBuilder) add(name, value string) {
	if value != "" && !strings.Contains(b.user, "\r\n"+strings.ToLower(name)+": ") {
		fmt.Fprintf(b, "%s: %s\r\n", name, value)
	}
}

// byteRange returns the header Range. The second result is true if the request is for a part with a known size.
//
// Parameters:
//   - r: the request.
func (s *session) byteRange(r *request) (string, bool) {
	end := s.end
	if r.size > 0 && r.position+r.size > 0 && (end == 0 || r.position+r.size < end) {
		end = r.position + r.size
	}
	if end == 0 {
		return fmt.Sprintf("bytes=%d-", r.position), false
	}
	return fmt.Sprintf("bytes=%d-%d", r.position, end-1), r.size > 0
}

// expectsAnswer tells if an upload asks the server for its permission before it sends the data. This is necessary if the
// program does not know yet how to send the password.
//
// Parameters:
//   - target: the address of the file.
func (s *session) expectsAnswer(target *avformat.Address) bool {
	if s.expect >= 0 {
		return s.expect == 1
	}
	return target.User != "" && s.auth.Method == httpauth.None
}

// cookieHeader returns the cookies for the current location.
func (s *session) cookieHeader() string {
	location, err := url.Parse(s.location)
	if err != nil {
		return ""
	}
	var cookies []string
	for _, c := range s.jar.Cookies(location) {
		cookies = append(cookies, c.Name+"="+c.Value)
	}
	return strings.Join(cookies, "; ")
}

// authorization returns the header with the password, or an empty text.
//
// Parameters:
//   - state: the information from the server.
//   - owner: the address with the name and the password.
//   - path, method: the request.
func authorization(state *httpauth.State, owner *avformat.Address, path, method string) string {
	user, password, found := owner.Credentials()
	if !found {
		return ""
	}
	return state.Header(user, password, path, method)
}

// escapePath replaces the characters that cannot be in a request. It does not change the characters that have an escape
// sequence already.
//
// Parameters:
//   - path: the path with the query.
func escapePath(path string) string {
	isHex := func(c byte) bool { return strings.IndexByte("0123456789abcdefABCDEF", c) >= 0 }
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		c := path[i]
		sequence := c == '%' && i+2 < len(path) && isHex(path[i+1]) && isHex(path[i+2])
		if !sequence && (c <= ' ' || c >= 0x7F || strings.IndexByte("\"%<>\\^`{}|", c) >= 0) {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}
