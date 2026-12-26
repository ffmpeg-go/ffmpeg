// HTTP requests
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
	"bufio"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/internal/httpauth"
)

// statusError is the answer of a server that rejected a request.
type statusError struct {
	status string // The code and its text, such as "404 Not Found".
	code   int
}

// Error implements [error].
func (e *statusError) Error() string { return "server returned " + e.status }

// session sends the requests for one address. It remembers what it learned from the earlier answers.
type session struct {
	*options
	access            *avformat.Access
	address, location string // The address from the user, and the address after the redirects.
	jar               *cookiejar.Jar
	shared            *Shared // It is nil if the session has its own cookies and connections.
	auth, proxyAuth   httpauth.State
	redirects         map[string]redirect // The redirects that the server permits to use again.
}

// redirect is the new address of a file.
type redirect struct {
	location string
	expires  time.Time // If it is zero, the redirect is permanent.
}

// request is one request to a server.
type request struct {
	upload   bool      // The program sends data after the header.
	position int64     // The first byte to read.
	size     int64     // The number of bytes to read, or zero to read all.
	reuse    *exchange // A complete exchange. The request can use its connection. It can be nil.
	closes   bool      // The header asks the server to close the connection after the answer.
}

// exchange is a request together with its answer.
type exchange struct {
	target    string // The address of the connection.
	conn      *network.Stream
	source    *restorer
	reader    *bufio.Reader
	keepAlive bool // The server accepts more requests through the connection.
	complete  bool // The program read all data.
	closes    bool // The request asked the server to close the connection.

	// The answer is nil if an upload did not wait for it.
	*http.Response
	icyHeaders [][2]string // The header lines that start with "icy-".
	compressed bool
	body       io.Reader // The data without compression.

	first, end int64 // The part of the file in the answer. The value end is zero if it is not known.
	total      int64 // The size of the file, or -1.
}

// close closes the connection. The exchange can be nil.
func (x *exchange) close() {
	if x != nil {
		x.conn.Close()
	}
}

// closeAfterServer waits until the server closes the connection, if this is its next step, and then closes the connection. The
// exchange can be nil. The server of FFmpeg gives an error if its client closes the connection first.
func (x *exchange) closeAfterServer() {
	const longest = 200 * time.Millisecond // Some servers do not obey the request to close.
	if x != nil && x.complete && (x.closes || x.Close) {
		x.conn.SetReadDeadline(time.Now().Add(longest))
		x.conn.Conn.Read(make([]byte, 1)) // The result is not important, because the program has all data.
	}
	x.close()
}

// newSession starts a session.
//
// Parameters:
//   - address: the address.
//   - o: the options.
//   - a: refer to [avformat.Protocol].
func newSession(address string, o *options, a *avformat.Access) (*session, error) {
	s := &session{options: o, access: a, address: address, location: address, redirects: map[string]redirect{}}
	s.auth.Method = o.authMethod
	if s.shared, _ = a.Shared.(*Shared); s.shared != nil {
		s.jar = s.shared.jar
	} else {
		s.jar, _ = cookiejar.New(nil) // Without options, there is no error.
	}
	target, err := url.Parse(address)
	if err != nil {
		return s, nil // The parser is more strict than this program. Then the session has no cookies.
	}
	if s.shared != nil {
		if s.shared.seen[target.Hostname()] {
			return s, nil // Do not replace the new values that the server gave.
		}
		s.shared.seen[target.Hostname()] = true
	}
	for line := range strings.Lines(o.cookies) {
		cookie, err := http.ParseSetCookie(strings.TrimSpace(line))
		if err != nil {
			a.Warn(fmt.Sprintf("Unable to parse the cookie %q", line))
			continue
		}
		origin := *target
		if cookie.Domain != "" {
			// The user can also give cookies for the hosts of a redirect.
			origin.Host = strings.TrimPrefix(cookie.Domain, ".")
		}
		if cookie.Path == "" {
			cookie.Path = "/"
		}
		origin.Scheme = "https" // The jar rejects secure cookies from other addresses.
		s.jar.SetCookies(&origin, []*http.Cookie{cookie})
	}
	return s, nil
}

// do sends a request. It follows the redirects, sends the password if the server needs it, and tries again after an error if
// the user wants this.
//
// Parameters:
//   - r: the request.
func (s *session) do(r request) (*exchange, error) {
	b := backoff{retry: &s.retry}
	redirects, passwords := 0, 0
	for {
		for known, found := s.redirects[s.location]; found; known, found = s.redirects[s.location] {
			if !known.expires.IsZero() && time.Now().After(known.expires) {
				break
			}
			if redirects++; redirects > s.maxRedirects {
				return nil, errRedirects
			}
			s.location = known.location
		}
		x, err := s.exchange(&r)
		if err != nil {
			if !s.onNetworkError || !b.wait(s, 0, fmt.Sprintf("connect again after an error: %v", err)) {
				return nil, err
			}
			continue
		}
		if x.Response == nil {
			return x, nil
		}
		code := x.StatusCode
		if location := x.Header.Get("Location"); isRedirect(code) && location != "" {
			x.close()
			if redirects++; redirects > s.maxRedirects {
				return nil, errRedirects
			}
			s.follow(x.Response, location)
			passwords = 0
			continue
		}
		if code < 400 {
			return x, nil
		}
		x.close()
		failure := &statusError{x.Status, code}
		if passwords++; passwords < 4 && s.canAnswer(x.Response) {
			continue
		}
		after := retryAfter(x.Header.Get("Retry-After"))
		if x.total >= 0 && code == http.StatusRequestedRangeNotSatisfiable && x.total <= r.position {
			return nil, io.EOF // The position is the end of a file whose size was not known.
		}
		if !s.retriesCode(code) || !b.wait(s, after, "try again after the status "+x.Status) {
			return nil, failure
		}
	}
}

var errRedirects = errors.New("too many redirects")

// isRedirect tells if a status gives a new address.
//
// Parameters:
//   - code: the status.
func isRedirect(code int) bool { return slices.Contains([]int{301, 302, 303, 307, 308}, code) }

// follow changes the address after a redirect.
//
// Parameters:
//   - r: the answer.
//   - location: the new address.
func (s *session) follow(r *http.Response, location string) {
	const most = 32 // The largest number of redirects in the memory.
	location = avformat.ResolveAddress(s.location, location)
	if known, usable := lifetime(r); usable && len(s.redirects) < most {
		known.location = location
		s.redirects[s.location] = known
	}
	s.location = location
	s.auth = httpauth.State{} // The new server can use a different method.
}

// lifetime tells for how long a redirect is correct. The second result is false if the program must not keep it.
//
// Parameters:
//   - r: the answer with the redirect.
func lifetime(r *http.Response) (redirect, bool) {
	if expires, err := http.ParseTime(r.Header.Get("Expires")); err == nil {
		return redirect{expires: expires}, expires.After(time.Now())
	}
	control := strings.ToLower(r.Header.Get("Cache-Control"))
	if strings.Contains(control, "no-cache") || strings.Contains(control, "no-store") {
		return redirect{}, false
	}
	for _, name := range []string{"s-maxage=", "max-age="} {
		if _, value, found := strings.Cut(control, name); found {
			value, _, _ = strings.Cut(value, ",")
			seconds, err := strconv.Atoi(strings.TrimSpace(value))
			return redirect{expires: time.Now().Add(time.Duration(seconds) * time.Second)}, err == nil && seconds > 0
		}
	}
	return redirect{}, r.StatusCode == http.StatusMovedPermanently || r.StatusCode == http.StatusPermanentRedirect
}

// canAnswer tells if a new request can give the password that the server needs.
//
// Parameters:
//   - r: the answer that rejected the request.
func (s *session) canAnswer(r *http.Response) bool {
	state, header, owner := &s.auth, "WWW-Authenticate", s.location
	switch r.StatusCode {
	case http.StatusUnauthorized:
	case http.StatusProxyAuthRequired:
		state, header, owner = &s.proxyAuth, "Proxy-Authenticate", s.proxyAddress()
	default:
		return false
	}
	address := avformat.SplitAddress(owner)
	_, _, known := address.Credentials()
	before := state.Method
	for _, challenge := range r.Header.Values(header) {
		state.Challenge(challenge)
	}
	return known && state.Method != httpauth.None && (before == httpauth.None || state.Stale)
}

// proxyAddress returns the address of the proxy for the current location, or an empty text. An encrypted connection uses the
// proxy in a different way: the protocol tls opens a tunnel.
func (s *session) proxyAddress() string {
	target := avformat.SplitAddress(s.location)
	if target.Scheme != "http" {
		return ""
	}
	return network.ProxyFor(s.proxy, target.Host)
}

// exchange sends a request to the current location, and reads the header of the answer.
//
// Parameters:
//   - r: the request.
func (s *session) exchange(r *request) (*exchange, error) {
	target := avformat.SplitAddress(s.location)
	lower := avformat.Address{Scheme: "tcp", Host: target.Host, Port: target.Port}
	switch target.Scheme {
	case "http":
		if lower.Port < 0 {
			lower.Port = 80
		}
	case "https":
		if lower.Scheme = "tls"; lower.Port < 0 {
			lower.Port = 443
		}
	default:
		return nil, fmt.Errorf("a web server cannot redirect to %q", s.location)
	}
	if err := s.access.Permits(target.Scheme); err != nil {
		return nil, err
	}
	proxy := s.proxyAddress()
	if proxy != "" {
		p := avformat.SplitAddress(proxy)
		if lower.Host, lower.Port = p.Host, p.Port; p.Port < 0 {
			lower.Port = 80
		}
	}
	header, waits, err := s.header(r, &target, proxy)
	if err != nil {
		return nil, err
	}
	old := r.reuse
	if r.reuse = nil; old == nil {
		old = s.shared.take(lower.String())
	}
	if old != nil && old.keepAlive && old.target == lower.String() {
		x := &exchange{target: old.target, conn: old.conn, source: old.source, reader: old.reader}
		if err := s.send(x, r, header, waits); err == nil {
			return x, nil
		}
		// The server can close a connection that waits. Thus this is not an error yet.
	}
	old.close()
	x := &exchange{target: lower.String()}
	if x.conn, err = network.Dial(x.target, s.access, map[string]string{"listen": "0"}); err != nil {
		return nil, err
	}
	x.source = &restorer{next: x.conn}
	x.reader = bufio.NewReaderSize(x.source, readBuffer)
	if err := s.send(x, r, header, waits); err != nil {
		x.close()
		return nil, err
	}
	return x, nil
}

// readBuffer is the size of the buffer for a connection.
const readBuffer = 32 << 10

// send sends a header, and then reads the answer if the program does not send data before it.
//
// Parameters:
//   - x: the connection. The function adds the answer.
//   - r: the request.
//   - header: the header and the data that belongs to it.
//   - waits: the program waits for the answer.
func (s *session) send(x *exchange, r *request, header []byte, waits bool) error {
	x.closes = r.closes
	if _, err := x.conn.Write(header); err != nil {
		return err
	}
	if !waits {
		return nil
	}
	return s.receive(x, r)
}

// receive reads an answer.
//
// Parameters:
//   - x: the connection. The function adds the answer.
//   - r: the request.
func (s *session) receive(x *exchange, r *request) error {
	method := s.methodFor(r)
	for {
		lines, err := x.normalizeHeader()
		if err != nil {
			return fmt.Errorf("reading the HTTP answer: %w", err)
		}
		if x.Response, err = http.ReadResponse(x.reader, &http.Request{Method: method}); err != nil {
			return fmt.Errorf("reading the HTTP answer: %w", err)
		}
		x.icyHeaders = lines
		if x.StatusCode == http.StatusContinue && r.upload {
			x.Response = nil // The program can send its data now.
			return nil
		}
		if x.StatusCode >= 200 {
			break
		}
	}
	x.keepAlive = !x.Close
	if x.StatusCode/100 != 2 && x.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		return s.keepCookies(x)
	}
	if err := x.findRange(r.position); err != nil {
		return err
	}
	if err := x.openBody(); err != nil {
		return err
	}
	return s.keepCookies(x)
}

// keepCookies keeps the cookies in an answer for the next requests.
//
// Parameters:
//   - x: the exchange.
func (s *session) keepCookies(x *exchange) error {
	if location, err := url.Parse(s.location); err == nil {
		s.jar.SetCookies(location, x.Cookies())
	}
	return nil
}

// findRange finds the part of the file that the answer contains.
//
// Parameters:
//   - position: the position in the request.
func (x *exchange) findRange(position int64) error {
	x.first, x.end, x.total = 0, 0, -1
	if x.ContentLength >= 0 {
		x.end = x.ContentLength
		if x.StatusCode == http.StatusOK {
			x.total = x.ContentLength
		}
	}
	if text, found := strings.CutPrefix(x.Header.Get("Content-Range"), "bytes "); found {
		part, total, _ := strings.Cut(text, "/")
		if size, err := strconv.ParseInt(strings.TrimSpace(total), 10, 64); err == nil {
			x.total = size
		}
		if first, last, found := strings.Cut(part, "-"); found {
			start, startErr := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
			end, endErr := strconv.ParseInt(strings.TrimSpace(last), 10, 64)
			if startErr != nil || endErr != nil || end < start {
				return fmt.Errorf("the server gave the incorrect range %q", text)
			}
			x.first, x.end = start, end+1
		}
	}
	if x.StatusCode/100 == 2 && x.first != position {
		return fmt.Errorf("the server gave the data at %d, not at %d", x.first, position)
	}
	return nil
}

// openBody prepares the data of the answer.
func (x *exchange) openBody() (err error) {
	x.body = x.Response.Body
	switch coding := strings.ToLower(x.Header.Get("Content-Encoding")); {
	case strings.HasPrefix(coding, "gzip"):
		x.compressed = true
		x.body, err = gzip.NewReader(x.Response.Body)
	case strings.HasPrefix(coding, "deflate"):
		x.compressed = true
		x.body, err = zlib.NewReader(x.Response.Body)
	}
	return err
}

// restorer gives bytes to a reader again.
type restorer struct {
	pending []byte
	next    io.Reader
}

// Read implements [io.Reader].
func (r *restorer) Read(p []byte) (int, error) {
	if len(r.pending) > 0 {
		n := copy(p, r.pending)
		r.pending = r.pending[n:]
		return n, nil
	}
	return r.next.Read(p)
}

// normalizeHeader corrects the header of an answer for the package net/http, which is more strict than many servers. It
// removes the lines that have no colon. The result has the lines for internet radio in their order.
func (x *exchange) normalizeHeader() (icy [][2]string, err error) {
	const most = 1 << 18 // The largest size of a header.
	var header []byte
	for len(header) < most {
		line, err := x.reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" && len(header) > 0 {
			rest, _ := x.reader.Peek(x.reader.Buffered())
			x.source.pending = append(append(header, "\r\n"...), rest...)
			x.reader.Reset(x.source)
			return icy, nil
		}
		name, value, found := strings.Cut(line, ":")
		switch {
		case len(header) == 0:
			if line == "" {
				return nil, errors.New("the answer has no status")
			}
		case !found || strings.ContainsAny(name, " \t"):
			continue
		case len(name) > 4 && strings.EqualFold(name[:4], "icy-") && !strings.EqualFold(name, "icy-metaint"):
			icy = append(icy, [2]string{name, strings.TrimSpace(value)})
		}
		header = append(append(header, line...), "\r\n"...)
	}
	return nil, errors.New("the header is too large")
}

// retriesCode tells if the program tries again after a status.
//
// Parameters:
//   - code: the status.
func (r *retry) retriesCode(code int) bool {
	return slices.Contains(r.codes, strconv.Itoa(code)) || slices.Contains(r.codes, strconv.Itoa(code/100)+"xx")
}

// retryAfter reads the header Retry-After, which has a number of seconds or a date.
//
// Parameters:
//   - text: the value of the header.
func retryAfter(text string) time.Duration {
	if date, err := http.ParseTime(text); err == nil {
		return max(time.Until(date), 0)
	}
	seconds, _ := strconv.Atoi(text)
	return time.Duration(max(seconds, 0)) * time.Second
}

// backoff controls the time between the attempts to connect. Each delay is longer than the last one: 0, 1, 3, 7 seconds.
type backoff struct {
	*retry
	delay, total time.Duration
	attempts     int
}

// wait waits before the next attempt. The result is false if there are no more attempts.
//
// Parameters:
//   - s: the session.
//   - given: the delay that the server needs, or zero.
//   - reason: the text for the message.
func (b *backoff) wait(s *session, given time.Duration, reason string) bool {
	if given > 0 && b.useRetryAfter {
		b.delay = given
	}
	if b.delay > b.largestDelay || b.total > b.largestTotal || b.retry.attempts >= 0 && b.attempts >= b.retry.attempts {
		return false
	}
	s.access.Warn(fmt.Sprintf("In %v, the program will %s", b.delay, reason))
	timer := time.NewTimer(b.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-s.access.Context.Done():
		return false
	}
	b.total += b.delay
	b.delay = 2*b.delay + time.Second
	b.attempts++
	return true
}
