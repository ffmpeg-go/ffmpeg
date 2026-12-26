// RTMP through HTTP
// Copyright (c) 2012 Samuel Pitoiset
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

// Ported to Go from libavformat/rtmphttp.c in FFmpeg 9.1.

package rtmp

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/http"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// tunnel sends the data of a connection as HTTP requests, for networks that permit only HTTP. The answer to each request has
// the data for this program. Only Read and Close send requests, thus a program must also read if it only wants to write.
type tunnel struct {
	avformat.NotSeekable
	poster *http.Poster
	server string // The address without its path.
	client string // The name that the server gave to this connection.

	turn     sync.Mutex // The owner can send a request and read the answer.
	number   int        // The number of the next request.
	answer   io.Reader
	hasData  bool // The present answer had data.
	isClosed chan struct{}

	guard   sync.Mutex // It protects the fields after it.
	free    sync.Cond  // It tells that the program sent the data.
	pending []byte
	err     error
}

const (
	idleWait    = 50 * time.Millisecond // The time between two requests when there is no data.
	mostPending = 4 << 20               // Write waits if there is more data in the memory.
)

// openTunnel opens "ffrtmphttp://host:port".
//
// Parameters: refer to [avformat.Protocol].
func openTunnel(address string, a *avformat.Access) (avformat.Resource, error) {
	var isSecure bool
	if err := a.ReadOptions(address, func(o *avutil.Options) { isSecure = o.Bool("ffrtmphttp_tls", false) }); err != nil {
		return nil, err
	}
	target := avformat.SplitAddress(address)
	target.Path, target.User = "", ""
	if target.Scheme = "http"; isSecure {
		target.Scheme = "https"
	}
	t := &tunnel{server: target.String(), isClosed: make(chan struct{})}
	t.free.L = &t.guard
	t.poster = http.NewPoster(a, "Cache-Control: no-cache\r\nContent-type: application/x-fcs\r\nUser-Agent: Shockwave Flash\r\n")
	name, err := t.open()
	if err != nil {
		t.poster.Close()
		return nil, err
	}
	t.client = name
	return t, nil
}

// open starts the connection. The result is its name.
func (t *tunnel) open() (string, error) {
	const longest = 64
	answer, err := t.poster.Post(t.server+"/open/1", []byte{0})
	if err != nil {
		return "", err
	}
	name, err := io.ReadAll(io.LimitReader(answer, longest))
	if err != nil {
		return "", err
	}
	if len(name) == longest || len(bytes.TrimSpace(name)) == 0 {
		return "", errors.New("the RTMPT server did not give a name to the connection")
	}
	return strings.TrimSpace(string(name)), nil
}

// request sends a request. The first byte of the answer is the time that the server wants between the requests. As FFmpeg,
// the program ignores it.
//
// Parameters:
//   - command: the type of the request.
//   - data: the data.
func (t *tunnel) request(command string, data []byte) error {
	answer, err := t.poster.Post(fmt.Sprintf("%s/%s/%s/%d", t.server, command, t.client, t.number), data)
	if err != nil {
		return err
	}
	t.number++
	t.answer, t.hasData = answer, false
	var interval [1]byte
	if _, err := io.ReadFull(answer, interval[:]); err != nil && err != io.EOF {
		return err
	}
	return nil
}

// exchange sends the data that waits, or asks for data if there is none. The error is io.EOF if the program closes the tunnel.
func (t *tunnel) exchange() error {
	data := t.take()
	if data == nil && !t.hasData {
		select {
		case <-time.After(idleWait):
		case <-t.isClosed:
			return io.EOF
		}
		data = t.take()
	}
	if data == nil {
		return t.request("idle", []byte{0})
	}
	return t.request("send", data)
}

// take returns the data that waits, or nil.
func (t *tunnel) take() []byte {
	t.guard.Lock()
	defer t.guard.Unlock()
	data := t.pending
	t.pending = nil
	t.free.Broadcast()
	return data
}

// fail remembers an error for the next write operation.
//
// Parameters:
//   - err: the error.
func (t *tunnel) fail(err error) error {
	t.guard.Lock()
	defer t.guard.Unlock()
	t.err = err
	t.free.Broadcast()
	return err
}

// Read implements [avformat.Resource].
func (t *tunnel) Read(p []byte) (int, error) {
	t.turn.Lock()
	defer t.turn.Unlock()
	for {
		if t.answer != nil {
			n, err := t.answer.Read(p)
			if n > 0 {
				t.hasData = true
				return n, nil
			}
			if err != nil && err != io.EOF {
				return 0, t.fail(err)
			}
			if err == nil {
				continue
			}
			t.answer = nil
		}
		select {
		case <-t.isClosed:
			return 0, io.EOF
		default:
		}
		if err := t.exchange(); err == io.EOF {
			return 0, err
		} else if err != nil {
			return 0, t.fail(err)
		}
	}
}

// Write implements [avformat.Resource]. It keeps the data for the next request.
func (t *tunnel) Write(p []byte) (int, error) {
	t.guard.Lock()
	defer t.guard.Unlock()
	for len(t.pending) > mostPending && t.err == nil {
		t.free.Wait()
	}
	if t.err != nil {
		return 0, t.err
	}
	t.pending = append(t.pending, p...)
	return len(p), nil
}

// Close implements [avformat.Resource]. It sends the data that waits, and then tells the server that the connection ends.
func (t *tunnel) Close() error {
	close(t.isClosed)
	t.turn.Lock() // Wait for the end of the last request.
	defer t.turn.Unlock()
	defer t.poster.Close()
	t.guard.Lock()
	err := t.err
	t.guard.Unlock()
	t.fail(io.ErrClosedPipe)
	if err != nil {
		return nil // The connection did not operate, and the program knows it.
	}
	if err := t.discard(); err != nil {
		return err
	}
	if data := t.take(); data != nil {
		if err := t.request("send", data); err != nil {
			return err
		}
		if err := t.discard(); err != nil {
			return err
		}
	}
	if err := t.request("close", []byte{0}); err != nil {
		return err
	}
	return t.discard()
}

// discard reads the rest of an answer, so that the connection can have a new request.
func (t *tunnel) discard() error {
	if t.answer == nil {
		return nil
	}
	_, err := io.Copy(io.Discard, t.answer)
	t.answer = nil
	return err
}
