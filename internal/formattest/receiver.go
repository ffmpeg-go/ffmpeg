// Web server for the tests of muxers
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

package formattest

import (
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Receiver is a web server that keeps the files of a muxer.
type Receiver struct {
	*httptest.Server
	lock        sync.Mutex // The server and the test use the other fields at the same time.
	files       map[string][]byte
	deleted     []string
	connections int
	failures    int
}

// Fail makes the server reject uploads.
//
// Parameters:
//   - count: the number of the next uploads to reject.
func (r *Receiver) Fail(count int) {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.failures = count
}

// Names returns the names of the files that the server has, in alphabetical order, with spaces between them. The names do not
// contain the directories.
func (r *Receiver) Names() string {
	r.lock.Lock()
	defer r.lock.Unlock()
	return strings.Join(slices.Sorted(maps.Keys(r.files)), " ")
}

// File returns the contents of a file.
//
// Parameters:
//   - name: the name without the directory.
func (r *Receiver) File(name string) string {
	r.lock.Lock()
	defer r.lock.Unlock()
	return string(r.files[name])
}

// Deleted returns the names of the files that the client deleted, in the order of the requests.
func (r *Receiver) Deleted() string {
	r.lock.Lock()
	defer r.lock.Unlock()
	return strings.Join(r.deleted, " ")
}

// Connections returns the number of connections that the server accepted.
func (r *Receiver) Connections() int {
	r.lock.Lock()
	defer r.lock.Unlock()
	return r.connections
}

// Receive starts the web server.
//
// Parameters:
//   - tb: the test.
func Receive(tb testing.TB) *Receiver {
	r := &Receiver{files: map[string][]byte{}}
	r.Server = httptest.NewUnstartedServer(r)
	r.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			r.lock.Lock()
			defer r.lock.Unlock()
			r.connections++
		}
	}
	r.Start()
	tb.Cleanup(r.Close)
	return r
}

// ServeHTTP implements [http.Handler].
func (r *Receiver) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	data, _ := io.ReadAll(q.Body)
	name := path.Base(q.URL.Path)
	r.lock.Lock()
	defer r.lock.Unlock()
	switch q.Method {
	case http.MethodPut, http.MethodPost:
		if r.failures > 0 {
			r.failures--
			http.Error(w, "try again", http.StatusServiceUnavailable)
			return
		}
		r.files[name] = data
	case http.MethodDelete:
		delete(r.files, name)
		r.deleted = append(r.deleted, name)
	default:
		w.Write(r.files[name])
	}
}
