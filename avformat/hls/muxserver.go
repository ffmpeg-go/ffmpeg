// Web server for the players of a stream
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2013 Anssi Hannula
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

package hls

import (
	"cmp"
	"context"
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/avsuite-go/ffmpeg/internal/publish"
)

// progress tells which parts of a playlist are available.
type progress struct {
	number int64  // The number of the segment that is not complete.
	parts  int    // The number of its parts.
	ended  bool   // No more segments follow.
	next   string // The name of the next part, or empty.
}

// has tells if a player can get a segment or a part.
//
// Parameters:
//   - number: the number of the segment.
//   - part: the index of the part, or -1 for the complete segment.
func (p *progress) has(number int64, part int) bool {
	return p.ended || number < p.number || number == p.number && part >= 0 && part < p.parts
}

// playerServer is a web server with the files of the muxer. It has no other files. If a player asks for a part or for a playlist that does not exist
// yet, the server waits until the muxer writes it. Thus the player gets each part immediately.
type playerServer struct {
	root     string // The directory of the playlist.
	longest  time.Duration
	server   http.Server
	stopping func() bool // It releases the context.

	guard   sync.Mutex
	changed chan struct{} // The server closes it after each change.
	files   map[string]string
	lists   map[string]progress
	asked   time.Time // The time of the last request.
}

// startSite starts the web server.
//
// Parameters:
//   - ctx: the context that stops the server, or nil.
//   - o: the options.
//   - address: the address of the playlist.
//   - target: the largest duration of a segment.
func startSite(ctx context.Context, o *partOptions, address string, target time.Duration) (*playerServer, error) {
	const targets = 3 // A player can wait for this number of segments.
	root, _ := publish.Split(address)
	s := &playerServer{
		root: root, longest: targets * target, changed: make(chan struct{}), files: map[string]string{}, lists: map[string]progress{},
	}
	s.server.Handler = s
	if o.serverCert != "" {
		certificate, err := tls.LoadX509KeyPair(o.serverCert, cmp.Or(o.serverKey, o.serverCert))
		if err != nil {
			return nil, fmt.Errorf("the option hls_server_cert: %w", err)
		}
		s.server.TLSConfig = &tls.Config{Certificates: []tls.Certificate{certificate}}
	}
	listener, err := net.Listen("tcp", o.server)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.stopping = context.AfterFunc(ctx, func() { s.server.Close() })
	// Serve gives an error only when the server stops.
	if o.serverCert == "" {
		go s.server.Serve(listener)
	} else {
		go s.server.ServeTLS(listener, "", "")
	}
	return s, nil
}

// name returns the name of a file for the players. The second result is false if the file is not below the directory of the playlist.
//
// Parameters:
//   - address: the address of the file.
func (s *playerServer) name(address string) (string, bool) {
	name, found := strings.CutPrefix(address, s.root)
	return "/" + filepath.ToSlash(name), found
}

// change changes the data of the server, and tells all requests that wait.
//
// Parameters:
//   - update: changes the data.
func (s *playerServer) change(update func()) {
	s.guard.Lock()
	defer s.guard.Unlock()
	update()
	close(s.changed)
	s.changed = make(chan struct{})
}

// add lets the players get a file.
//
// Parameters:
//   - address: the address of the file.
func (s *playerServer) add(address string) {
	if name, found := s.name(address); found {
		s.change(func() { s.files[name] = strings.TrimPrefix(address, "file:") })
	}
}

// remove takes a file from the players.
//
// Parameters:
//   - address: the address of the file.
func (s *playerServer) remove(address string) {
	if name, found := s.name(address); found {
		s.change(func() { delete(s.files, name) })
	}
}

// update tells the server about a new version of a playlist.
//
// Parameters:
//   - address: the address of the playlist.
//   - p: the available parts.
func (s *playerServer) update(address string, p progress) {
	if name, found := s.name(address); found {
		s.change(func() {
			s.files[name] = strings.TrimPrefix(address, "file:")
			s.lists[name] = p
		})
	}
}

// await waits until a condition is true. The result is false if this takes too much time.
//
// Parameters:
//   - ctx: the context of the request.
//   - isReady: the condition. The server calls it after each change.
func (s *playerServer) await(ctx context.Context, isReady func() bool) bool {
	expired := time.After(s.longest)
	for {
		s.guard.Lock()
		ready, changed := isReady(), s.changed
		s.guard.Unlock()
		if ready {
			return true
		}
		select {
		case <-changed:
		case <-expired:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// isExpected tells if the muxer will write a file soon.
//
// Parameters:
//   - name: the name of the file.
func (s *playerServer) isExpected(name string) bool {
	if len(s.lists) == 0 {
		return strings.HasSuffix(name, ".m3u8") // The stream did not start yet.
	}
	for _, p := range s.lists {
		if p.next == name {
			return true
		}
	}
	return false
}

// ServeHTTP implements [http.Handler].
func (s *playerServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*") // The page with the player can be on a different server.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the server only sends files", http.StatusMethodNotAllowed)
		return
	}
	name := path.Clean("/" + r.URL.Path)
	file, expected, isList := "", false, false
	find := func() bool {
		s.asked = time.Now()
		file = s.files[name]
		_, isList = s.lists[name]
		expected = s.isExpected(name)
		return file != "" || !expected
	}
	if !s.await(r.Context(), find) {
		http.Error(w, "the file is not ready", http.StatusServiceUnavailable)
		return
	}
	if file == "" {
		http.NotFound(w, r)
		return
	}
	kind := map[string]string{
		".m3u8": "application/vnd.apple.mpegurl", ".ts": "video/mp2t", ".m4s": "video/iso.segment", ".mp4": "video/mp4", ".vtt": "text/vtt",
	}[path.Ext(name)]
	w.Header().Set("Content-Type", cmp.Or(kind, mime.TypeByExtension(path.Ext(name)), "application/octet-stream"))
	if isList {
		w.Header().Set("Cache-Control", "no-cache")
		if status := s.awaitList(r, name); status != http.StatusOK {
			http.Error(w, "the server cannot give this version of the playlist", status)
			return
		}
	}
	data, err := os.Open(file)
	if err != nil {
		http.NotFound(w, r) // The muxer deleted the file.
		return
	}
	defer data.Close()
	http.ServeContent(w, r, "", time.Time{}, data)
}

// awaitList waits until a playlist has the segment or the part that the player asks for. The result is the status for the answer.
//
// Parameters:
//   - r: the request.
//   - name: the name of the playlist.
func (s *playerServer) awaitList(r *http.Request, name string) int {
	const mostAhead = 2 // The largest number of segments that a player can ask for after the last one.
	query := r.URL.Query()
	numberText, partText := query.Get("_HLS_msn"), query.Get("_HLS_part")
	if numberText == "" && partText == "" {
		return http.StatusOK
	}
	number, err := strconv.ParseInt(numberText, 10, 64)
	part := -1
	if err == nil && partText != "" {
		part, err = strconv.Atoi(partText)
	}
	s.guard.Lock()
	list := s.lists[name]
	s.guard.Unlock()
	if err != nil || !list.ended && number > list.number+mostAhead {
		return http.StatusBadRequest
	}
	if !s.await(r.Context(), func() bool { list := s.lists[name]; return list.has(number, part) }) {
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
}

// Close stops the server when the players have the end of the stream.
func (s *playerServer) Close() error {
	const quiet, step = time.Second, 50 * time.Millisecond
	limit := time.After(s.longest)
	for isUsed := true; isUsed; {
		s.guard.Lock()
		isUsed = time.Since(s.asked) < quiet
		s.guard.Unlock()
		if isUsed {
			select {
			case <-time.After(step):
			case <-limit:
				isUsed = false
			}
		}
	}
	s.stopping()
	return s.server.Close()
}
