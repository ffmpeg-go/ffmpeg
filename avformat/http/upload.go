// Output to a web server or a web client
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
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
)

// answerLimit is the longest wait for the answer of the server after the end of an upload.
const answerLimit = 5 * time.Second

// chunkWriter sends data whose size is not known before its end.
type chunkWriter struct {
	next    io.Writer
	chunked bool // Send the size before each part. Without this, only the end of the connection shows the end of the data.
	buffer  []byte
}

// Write implements [io.Writer].
func (w *chunkWriter) Write(p []byte) (int, error) {
	if !w.chunked {
		return w.next.Write(p)
	}
	if len(p) == 0 {
		return 0, nil // An empty chunk is the end of the data.
	}
	w.buffer = fmt.Appendf(w.buffer[:0], "%x\r\n", len(p))
	w.buffer = append(append(w.buffer, p...), "\r\n"...)
	if _, err := w.next.Write(w.buffer); err != nil {
		return 0, err
	}
	return len(p), nil
}

// finish sends the mark for the end of the data.
func (w *chunkWriter) finish() error {
	if !w.chunked {
		return nil
	}
	_, err := io.WriteString(w.next, "0\r\n\r\n")
	return err
}

// upload writes a file to a web server.
type upload struct {
	avformat.NotSeekable
	*session
	chunkWriter
	current *exchange
	failed  bool
}

// newUpload sends the header of an upload.
//
// Parameters:
//   - s: the session.
func newUpload(s *session) (*upload, error) {
	x, err := s.do(request{upload: true})
	if err != nil {
		return nil, err
	}
	u := &upload{session: s, current: x, chunkWriter: chunkWriter{next: x.conn, chunked: s.chunked && s.postData == nil}}
	return u, nil
}

// Write implements [avformat.Resource].
func (u *upload) Write(p []byte) (int, error) {
	n, err := u.chunkWriter.Write(p)
	if err != nil && !u.failed && u.access.Context.Err() == nil {
		// The server usually tells why it closed the connection.
		if answer := u.answer(); answer != nil {
			err = answer
		}
	}
	u.failed = u.failed || err != nil
	return n, err
}

// answer reads the answer of the server. The result is nil if the server accepted the data or did not give an answer.
func (u *upload) answer() error {
	if u.current.Response == nil {
		stop := time.AfterFunc(answerLimit, func() { u.current.conn.Conn.Close() })
		defer stop.Stop()
		if err := u.receive(u.current, &request{}); err != nil || u.current.Response == nil {
			return nil // Many servers for live streams never give an answer.
		}
	}
	if code := u.current.StatusCode; code >= 300 {
		return &statusError{u.current.Status, code}
	}
	return nil
}

// Close implements [avformat.Resource]. It waits for the answer of the server, because the server can reject the file.
func (u *upload) Close() error {
	accepted := false
	defer func() {
		if x := u.current; accepted && u.shared != nil && x.Response != nil && x.keepAlive {
			if _, err := io.Copy(io.Discard, x.Response.Body); err == nil {
				u.shared.give(x) // The next file uses the same connection.
				return
			}
		}
		u.current.close()
	}()
	if u.failed || u.access.Context.Err() != nil {
		return nil // The program knows the error already.
	}
	if err := u.finish(); err != nil {
		return err
	}
	if !u.chunked {
		return nil // The server does not know yet that the data is complete.
	}
	err := u.answer()
	accepted = err == nil
	return err
}

// Read implements [avformat.Resource].
func (u *upload) Read([]byte) (int, error) { return 0, errors.ErrUnsupported }

// server is the program as a web server for one client. The client downloads the output, or uploads the input.
type server struct {
	avformat.NotSeekable
	chunkWriter
	conn *network.Stream
	body io.Reader
}

// listen waits for a client.
//
// Parameters:
//   - address: the address of this program.
//   - o: the options.
//   - a: refer to [avformat.Protocol].
func listen(address string, o *options, a *avformat.Access) (avformat.Resource, error) {
	if o.listen > 1 {
		return nil, errors.New("a server for several clients is not possible here; use listen=1")
	}
	target := avformat.SplitAddress(address)
	lower := avformat.Address{Scheme: "tcp", Host: target.Host, Port: target.Port}
	if target.Scheme == "https" {
		lower.Scheme = "tls"
	}
	conn, err := network.Dial(lower.String(), a, nil)
	if err != nil {
		return nil, err
	}
	s := &server{conn: conn, chunkWriter: chunkWriter{next: conn, chunked: true}}
	if err := s.accept(o, a.Direction); err != nil {
		conn.Close()
		return nil, err
	}
	return s, nil
}

// accept reads the request of the client and sends the header of the answer.
//
// Parameters:
//   - o: the options.
//   - direction: the direction of the data.
func (s *server) accept(o *options, direction avformat.Direction) error {
	reader := bufio.NewReader(s.conn)
	r, err := http.ReadRequest(reader)
	if err != nil {
		return fmt.Errorf("reading the HTTP request: %w", err)
	}
	expected := o.method
	if expected == "" {
		if expected = http.MethodGet; direction&avformat.ForReading != 0 {
			expected = http.MethodPost
		}
	}
	if !strings.EqualFold(expected, r.Method) {
		const text = "400 Bad Request"
		fmt.Fprintf(s.conn, "HTTP/1.1 %s\r\nContent-Type: text/plain\r\nContent-Length: %d\r\n%s\r\n%s\r\n",
			text, len(text)+2, o.headers, text)
		return fmt.Errorf("the client used the method %s, not %s", r.Method, expected)
	}
	s.body = r.Body
	if r.ContentLength == 0 && r.Header.Get("Content-Length") == "" {
		s.body = reader // The end of the connection is the end of the data.
	}
	contentType := o.contentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	_, err = fmt.Fprintf(s.conn, "HTTP/1.1 200 OK\r\nContent-Type: %s\r\nTransfer-Encoding: chunked\r\n%s\r\n", contentType, o.headers)
	return err
}

// Read implements [avformat.Resource].
func (s *server) Read(p []byte) (int, error) { return s.body.Read(p) }

// Close implements [avformat.Resource].
func (s *server) Close() error { return errors.Join(s.finish(), s.conn.Close()) }
