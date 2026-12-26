// Tests of the HTTP protocol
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

package http

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

type settings = map[string]string

// web is a server that records the requests.
type web struct {
	*httptest.Server
	mutex    sync.Mutex
	requests []*http.Request
	clients  map[string]bool // The addresses of the connections.
}

// serve starts a server.
//
// Parameters:
//   - t: the current test.
//   - handler: makes the answers.
func serve(t *testing.T, handler http.HandlerFunc) *web {
	s := &web{clients: map[string]bool{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mutex.Lock()
		s.requests = append(s.requests, r)
		s.clients[r.RemoteAddr] = true
		s.mutex.Unlock()
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// headers returns the values of a header in all requests.
//
// Parameters:
//   - name: the header.
func (s *web) headers(name string) (values []string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, r := range s.requests {
		values = append(values, r.Header.Get(name))
	}
	return values
}

// file is a handler that supports ranges.
//
// Parameters:
//   - data: the contents of the file.
func file(data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "file.bin", time.Time{}, bytes.NewReader(data))
	}
}

// open opens an address for reading.
//
// Parameters:
//   - t: the current test.
//   - address: the address.
//   - o: the options.
func openFile(t *testing.T, address string, o settings) (*download, error) {
	a := avformat.Access{Context: nettest.Context(t), Options: o}
	r, err := a.Open(address)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { r.Close() })
	return r.(*download), nil
}

// readAll opens an address and reads all data.
//
// Parameters: refer to [openFile].
func readAll(t *testing.T, address string, o settings) ([]byte, error) {
	r, err := openFile(t, address, o)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// TestDownload reads a file with different options.
func TestDownload(t *testing.T) {
	data := testmedia.Noise(500_000)
	for _, test := range []struct {
		name        string
		options     settings
		first, last int // The part of the file.
		requests    int
		connections int
	}{
		{"full", nil, 0, 500_000, 1, 1},
		{"part", settings{"offset": "1000", "end_offset": "3000"}, 1000, 3000, 1, 1},
		{"small requests", settings{"request_size": "100000"}, 0, 500_000, 5, 1},
		{"small requests, more connections", settings{"request_size": "150000", "multiple_requests": "0"}, 0, 500_000, 4, 4},
		{"small first request", settings{"initial_request_size": "10000"}, 0, 500_000, 2, 1},
		{"not seekable", settings{"seekable": "0", "request_size": "1000"}, 0, 500_000, 1, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := serve(t, file(data))
			got, err := readAll(t, s.URL+"/a", test.options)
			if err != nil || !bytes.Equal(got, data[test.first:test.last]) {
				t.Errorf("got %d bytes and error %v", len(got), err)
			}
			if len(s.requests) != test.requests || len(s.clients) != test.connections {
				t.Errorf("%d requests and %d connections", len(s.requests), len(s.clients))
			}
		})
	}
}

// TestCloseOrder reads a file from a server that examines the connection a short time after the last chunk, as the server of
// FFmpeg does. The client must not close the connection before the server, but it must not wait for all time.
func TestCloseOrder(t *testing.T) {
	for _, test := range []struct {
		name   string
		wait   time.Duration // The time before the server examines the connection.
		closed bool          // The client closes first.
	}{{"correct server", 30 * time.Millisecond, false}, {"server that does not close", 5 * time.Second, true}} {
		t.Run(test.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			result := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					result <- err
					return
				}
				defer conn.Close()
				if _, err = http.ReadRequest(bufio.NewReader(conn)); err == nil {
					io.WriteString(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\ndata\r\n0\r\n\r\n")
					conn.SetReadDeadline(time.Now().Add(test.wait))
					_, err = conn.Read(make([]byte, 1))
				}
				result <- err
			}()
			r, err := openFile(t, "http://"+listener.Addr().String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(r); err != nil || string(got) != "data" {
				t.Errorf("got %q and error %v", got, err)
			}
			r.Close()
			if err := <-result; (err == io.EOF) != test.closed {
				t.Errorf("the server got %v", err)
			}
		})
	}
}

// TestSeek goes to positions in a file, with and without persistent connections.
func TestSeek(t *testing.T) {
	data := testmedia.Noise(1 << 20)
	for _, o := range []settings{nil, {"multiple_requests": "1", "request_size": "50000"}} {
		s := serve(t, file(data))
		r, err := openFile(t, s.URL, o)
		if err != nil || !r.Seekable() || r.Size() != 1<<20 {
			t.Fatalf("error %v", err)
		}
		for _, position := range []int64{700_000, 10, 1<<20 - 5, 1 << 20, 100} {
			if got, err := r.Seek(position, io.SeekStart); got != position || err != nil {
				t.Fatalf("Seek(%d) gives %d and error %v", position, got, err)
			}
			got, err := io.ReadAll(io.LimitReader(r, 1000))
			if want := data[position:min(position+1000, 1<<20)]; err != nil || !bytes.Equal(got, want) {
				t.Errorf("position %d: got %d bytes and error %v", position, len(got), err)
			}
		}
		if o != nil && len(s.clients) > 2 {
			t.Errorf("%d connections for %d requests", len(s.clients), len(s.requests))
		}
		if _, err := r.Seek(-10, io.SeekEnd); err != nil {
			t.Error(err)
		}
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data[len(data)-10:]) {
			t.Errorf("got %d bytes from the end and error %v", len(got), err)
		}
	}
}

// TestRequest checks the header of a request, a redirect and the cookies.
func TestRequest(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.SetCookie(w, &http.Cookie{Name: "new", Value: "2", Path: "/"})
			w.Header().Set("Location", "sub/../end me?x=%41")
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		file([]byte("data"))(w, r)
	})
	r, err := openFile(t, s.URL+"/start", settings{
		"headers": "X-Own: 1\r\nAccept: text/plain", "referer": "me", "user_agent": "own",
		"cookies": "old=1; path=/\nother=3; domain=example.org\nsub=4; path=/sub\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Seek(2, io.SeekStart)
	// The seek operation uses the redirect again, without a new request to the first address.
	if len(s.requests) != 3 || s.requests[1].URL.String() != "/end%20me?x=%41" || s.requests[2].URL.String() != "/end%20me?x=%41" {
		t.Errorf("got %d requests, the last one for %v", len(s.requests), s.requests[len(s.requests)-1].URL)
	}
	for name, want := range map[string]string{"X-Own": "1", "Accept": "text/plain", "Referer": "me", "User-Agent": "own", "Icy-Metadata": "1",
		"Cookie": "old=1; new=2", "Range": "bytes=2-", "Connection": "close"} {
		values := s.headers(name)
		if got := values[len(values)-1]; got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}

	loop := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/", http.StatusFound) })
	if _, err := openFile(t, loop.URL, nil); !errors.Is(err, errRedirects) || len(loop.requests) != 9 {
		t.Errorf("got %d requests and error %v", len(loop.requests), err)
	}
	away := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/hosts", http.StatusFound)
	})
	if _, err := openFile(t, away.URL, nil); err == nil {
		t.Error("the server can redirect to a file of this computer")
	}
}

// TestPassword reads a file that needs a password.
func TestPassword(t *testing.T) {
	for _, header := range []string{`Basic realm="a"`, `Digest realm="a", nonce="b", qop="auth"`} {
		s := serve(t, func(w http.ResponseWriter, r *http.Request) {
			method, _, _ := strings.Cut(header, " ")
			if !strings.HasPrefix(r.Header.Get("Authorization"), method) {
				w.Header().Set("WWW-Authenticate", header)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if user, password, ok := r.BasicAuth(); ok && (user != "me" || password != "x y") {
				t.Errorf("got the password %q for %q", password, user)
			}
			file([]byte("secret"))(w, r)
		})
		if got, err := readAll(t, strings.Replace(s.URL, "//", "//me:x%20y@", 1), nil); string(got) != "secret" || err != nil {
			t.Errorf("%s: got %q and error %v", header, got, err)
		}
		var status *statusError
		if _, err := openFile(t, s.URL, nil); !errors.As(err, &status) || status.code != http.StatusUnauthorized {
			t.Errorf("without a password: got the error %v", err)
		}
	}
}

// TestReconnect closes the connection too early, and gives errors for some requests.
func TestReconnect(t *testing.T) {
	data := testmedia.Noise(300_000)
	drop := func(s **web) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var first int
			fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &first)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, len(data)-1, len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(len(data)-first))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[first:min(first+200_000, len(data))])
			if first+200_000 < len(data) {
				panic(http.ErrAbortHandler)
			}
		}
	}
	busy := func(s **web) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if len((*s).requests) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			file(data)(w, r)
		}
	}
	for _, test := range []struct {
		name     string
		handler  func(**web) http.HandlerFunc
		options  settings
		requests int
		failure  bool
	}{
		{"early end", drop, settings{"reconnect": "1"}, 2, false},
		{"early end without the option", drop, nil, 1, true},
		{"early end, no attempts", drop, settings{"reconnect": "1", "reconnect_max_retries": "0"}, 1, true},
		{"busy", busy, settings{"reconnect_on_http_error": "404,5xx"}, 2, false},
		{"busy, other code", busy, settings{"reconnect_on_http_error": "404,4xx"}, 1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var s *web
			s = serve(t, func(w http.ResponseWriter, r *http.Request) { test.handler(&s)(w, r) })
			got, err := readAll(t, s.URL, test.options)
			if test.failure != (err != nil) || !test.failure && !bytes.Equal(got, data) {
				t.Errorf("got %d bytes and error %v", len(got), err)
			}
			if len(s.requests) != test.requests {
				t.Errorf("%d requests", len(s.requests))
			}
		})
	}
	address := fmt.Sprintf("http://127.0.0.1:%d", nettest.Port(t, "tcp"))
	start := time.Now()
	_, err := openFile(t, address, settings{"reconnect_on_network_error": "1", "reconnect_max_retries": "2"})
	if err == nil || time.Since(start) < time.Second {
		t.Errorf("no server: got the error %v after %v", err, time.Since(start))
	}
}

// TestRadio reads a station with metadata in the stream.
func TestRadio(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.0 200 OK\r\nicy-name:My Radio\r\nBad line\r\nicy-br: 128\r\nicy-metaint:4\r\nContent-Type: audio/mpeg; x=1\r\n\r\n")
		block := "StreamTitle='It's a song';StreamUrl='';"
		block += strings.Repeat("\x00", 48-len(block))
		io.WriteString(conn, "abcd\x00efgh\x03"+block+"ijkl\x00m")
	})
	r, err := openFile(t, s.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.ContentType() != "audio/mpeg" || r.Seekable() || r.Size() != -1 {
		t.Errorf("content type %q, seekable %t, size %d", r.ContentType(), r.Seekable(), r.Size())
	}
	var tags []string
	take := func() {
		metadata := r.TakeMetadata()
		for key, value := range metadata.All() {
			tags = append(tags, key+"="+value)
		}
	}
	take()
	got, err := io.ReadAll(r)
	take()
	if string(got) != "abcdefghijklm" || err != nil {
		t.Errorf("got %q and error %v", got, err)
	}
	if want := []string{"icy-name=My Radio", "icy-br=128", "StreamTitle=It's a song", "StreamUrl="}; !slices.Equal(tags, want) {
		t.Errorf("got the metadata %q", tags)
	}
}

// TestCompressed reads a file that the server compresses.
func TestCompressed(t *testing.T) {
	data := bytes.Repeat([]byte("abc"), 10_000)
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		z.Write(data)
		z.Close()
	})
	if got, err := readAll(t, s.URL, nil); !bytes.Equal(got, data) || err != nil {
		t.Errorf("got %d bytes and error %v", len(got), err)
	}
}

// TestUpload sends a file with different options, and checks that the program finds the errors of the server.
func TestUpload(t *testing.T) {
	data := testmedia.Noise(200_000)
	for _, test := range []struct {
		name, scheme, path string
		options            settings
		method             string
		failure            string
	}{
		{"POST", "http", "/a", nil, "POST", ""},
		{"PUT with password", "http", "/secret", settings{"method": "PUT", "content_type": "video/mp4"}, "PUT", ""},
		{"rejected", "http", "/no", nil, "POST", "403"},
		{"Icecast", "icecast", "/secret", settings{"ice_name": "Me"}, "PUT", ""},
		{"wrong password", "icecast", "/secret2", nil, "PUT", "401"},
	} {
		t.Run(test.name, func(t *testing.T) {
			received := make(chan []byte, 10)
			s := serve(t, func(w http.ResponseWriter, r *http.Request) {
				user, password, _ := r.BasicAuth()
				if strings.HasPrefix(r.URL.Path, "/secret") && (user != "me" || password != "pass" || r.URL.Path != "/secret") {
					w.Header().Set("WWW-Authenticate", `Basic realm="a"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				body := io.Reader(r.Body)
				if len(r.TransferEncoding) == 0 {
					// The end of the connection is the end of the data. The package net/http does not support this.
					conn, buffer, _ := w.(http.Hijacker).Hijack()
					defer conn.Close()
					io.WriteString(conn, "HTTP/1.1 100 Continue\r\n\r\n")
					body = buffer
				}
				got, _ := io.ReadAll(body)
				received <- got
				if len(r.TransferEncoding) > 0 && r.URL.Path == "/no" {
					w.WriteHeader(http.StatusForbidden)
				}
			})
			address := strings.Replace(s.URL, "http://", test.scheme+"://me:pass@", 1) + test.path
			a := avformat.Access{Direction: avformat.ForWriting, Context: nettest.Context(t), Options: test.options}
			w, err := a.Open(address)
			if err == nil {
				for part := range slices.Chunk(data, 30_000) {
					if _, err = w.Write(part); err != nil {
						break
					}
				}
				err = errors.Join(err, w.Close())
			}
			if test.failure != "" {
				if err == nil || !strings.Contains(err.Error(), test.failure) {
					t.Errorf("got the error %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := <-received; !bytes.Equal(got, data) {
				t.Errorf("the server got %d bytes", len(got))
			}
			if last := s.requests[len(s.requests)-1]; last.Method != test.method {
				t.Errorf("the method is %s", last.Method)
			}
		})
	}
}

// TestPostData sends data from the option post_data and reads the answer.
func TestPostData(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s", r.Method, got)
	})
	if got, err := readAll(t, s.URL, settings{"post_data": "4869"}); string(got) != "POST Hi" || err != nil {
		t.Errorf("got %q and error %v", got, err)
	}
}

// TestProxy sends a request through a proxy.
func TestProxy(t *testing.T) {
	s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") == "" {
			w.Header().Set("Proxy-Authenticate", `Basic realm="a"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		fmt.Fprint(w, r.RequestURI)
	})
	proxy := strings.Replace(s.URL, "//", "//me:pass@", 1)
	if got, err := readAll(t, "http://example.org/a?b", settings{"http_proxy": proxy}); string(got) != "http://example.org/a?b" || err != nil {
		t.Errorf("got %q and error %v", got, err)
	}
}

// TestServer sends data to this program and from this program while it is the server, also with encryption.
func TestServer(t *testing.T) {
	certificate, key := nettest.Certificate(t)
	data := testmedia.Noise(300_000)
	for _, scheme := range []string{"http", "https"} {
		listening := settings{"listen": "1", "cert_file": certificate, "key_file": key}
		calling := settings{"ca_file": certificate}
		address := fmt.Sprintf("%s://127.0.0.1:%d/a", scheme, nettest.Port(t, "tcp"))
		nettest.Transfer(t, nettest.Side{Address: address, Options: calling}, nettest.Side{Address: address, Options: listening}, data)
		nettest.Transfer(t, nettest.Side{Address: address, Options: listening}, nettest.Side{Address: address, Options: calling}, data)
	}
}

// BenchmarkDownload measures how fast the program reads a file from a server on the same computer.
func BenchmarkDownload(b *testing.B) {
	data := testmedia.Noise(16 << 20)
	s := httptest.NewServer(file(data))
	defer s.Close()
	b.SetBytes(int64(len(data)))
	buffer := make([]byte, 32<<10)
	for b.Loop() {
		r, err := avformat.OpenResource(s.URL, false)
		if err != nil {
			b.Fatal(err)
		}
		for {
			if _, err := r.Read(buffer); err != nil {
				break
			}
		}
		r.Close()
	}
}
