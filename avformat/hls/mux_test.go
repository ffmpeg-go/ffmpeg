// Tests of the muxer for HTTP Live Streaming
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

package hls

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/mov"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/formattest"
)

// receiver is a web server that keeps the files of a muxer.
type receiver struct {
	*httptest.Server
	lock        sync.Mutex
	files       map[string][]byte
	deleted     []string
	connections int
	failures    int // The number of the next uploads that the server rejects.
}

// receive starts the web server.
//
// Parameters:
//   - tb: the test.
func receive(tb testing.TB) *receiver {
	r := &receiver{files: map[string][]byte{}}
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
func (r *receiver) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	data, _ := io.ReadAll(q.Body)
	name := path.Base(q.URL.Path)
	r.lock.Lock()
	defer r.lock.Unlock()
	switch q.Method {
	case http.MethodPut:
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

// writeData writes a stream with data packets that last 12.5 ms.
//
// Parameters:
//   - tb: the test.
//   - address: the address of the playlist.
//   - count: the number of packets.
//   - options: the options of the muxer.
//
// The result is the first error.
func writeData(tb testing.TB, address string, count int, options map[string]string) error {
	tb.Helper()
	format, err := avformat.MuxerByName("hls")
	if err != nil {
		tb.Fatal(err)
	}
	out := avformat.NewOutput(nil, format)
	out.Address, out.BitExact = address, true
	out.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "klv"}, avutil.Rational{Num: 1, Den: 90000})
	if err := out.WriteHeader(options); err != nil {
		return err
	}
	for _, p := range formattest.Packets(0, count, ticks, func(i int) ([]byte, bool) { return contents(i), true }) {
		if err := out.WritePacket(&p); err != nil {
			return err
		}
	}
	return out.Close()
}

// TestUpload sends a stream to a web server and reads it again. The server deletes the old segments and uses one connection.
func TestUpload(t *testing.T) {
	for _, persistent := range []string{"0", "1"} {
		r := receive(t)
		r.failures = 1
		err := writeData(t, r.URL+"/live.m3u8", 80, map[string]string{
			"hls_time": "0.1", "hls_list_size": "3", "hls_flags": "delete_segments", "http_persistent": persistent,
		})
		if err != nil {
			t.Fatal(err)
		}
		names := slices.Sorted(maps.Keys(r.files))
		if got, want := strings.Join(names, " "), "live.m3u8 live6.ts live7.ts live8.ts live9.ts"; got != want {
			t.Errorf("persistent %s: the files are %s, want %s", persistent, got, want)
		}
		if got, want := strings.Join(r.deleted, " "), "live0.ts live1.ts live2.ts live3.ts live4.ts live5.ts"; got != want {
			t.Errorf("persistent %s: the server deleted %s, want %s", persistent, got, want)
		}
		if many := r.connections > 3; many == (persistent == "1") {
			t.Errorf("persistent %s: the program used %d connections", persistent, r.connections)
		}
		in := openAddress(t, r.URL+"/live.m3u8", map[string]string{"live_start_index": "0"}, nil)
		checkPackets(t, in, 7*perSegment, 10*perSegment)
	}
}

// TestUploadErrors examines the operation with a server that rejects all files.
func TestUploadErrors(t *testing.T) {
	r := receive(t)
	r.failures = 1 << 30
	if err := writeData(t, r.URL+"/live.m3u8", 80, map[string]string{"hls_time": "0.1"}); err == nil {
		t.Error("there is no error")
	}
	if err := writeData(t, r.URL+"/live.m3u8", 80, map[string]string{"hls_time": "0.1", "ignore_io_errors": "1"}); err != nil {
		t.Errorf("the muxer does not ignore the error: %v", err)
	}
}

// TestFiles writes streams with different options to the disk and reads them again.
func TestFiles(t *testing.T) {
	for name, options := range map[string]map[string]string{
		"usual":                  {},
		"single":                 {"hls_flags": "single_file"},
		"size":                   {"hls_segment_size": "4000"},
		"encryption":             {"hls_enc": "1"},
		"encryption in one file": {"hls_enc": "1", "hls_flags": "single_file", "hls_enc_iv": "0123456789abcdef"},
		"date": {
			"strftime": "1", "strftime_mkdir": "1", "hls_segment_filename": "%Y/%m/%%03d_%%05s_%%t.ts",
			"hls_flags": "second_level_segment_index+second_level_segment_size+second_level_segment_duration+temp_file",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			options["hls_time"], options["hls_list_size"] = "0.1", "0"
			if err := writeData(t, "o.m3u8", 40, options); err != nil {
				t.Fatal(err)
			}
			checkPackets(t, openAddress(t, "o.m3u8", map[string]string{"allowed_extensions": "ALL"}, nil), 0, 40)
		})
	}
}

// TestAppend continues a playlist from the last run.
func TestAppend(t *testing.T) {
	t.Chdir(t.TempDir())
	options := map[string]string{"hls_time": "0.1", "hls_list_size": "0", "hls_flags": "append_list+omit_endlist+program_date_time"}
	for range 2 {
		if err := writeData(t, "o.m3u8", 2*perSegment, options); err != nil {
			t.Fatal(err)
		}
	}
	text, err := os.ReadFile("o.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for line := range strings.Lines(string(text)) {
		if !strings.HasPrefix(line, "#") {
			names = append(names, strings.TrimSpace(line))
		}
	}
	if got, want := strings.Join(names, " "), "o0.ts o1.ts o2.ts o3.ts"; got != want {
		t.Errorf("the segments are %s, want %s", got, want)
	}
	if dates := bytes.Count(text, []byte("#EXT-X-PROGRAM-DATE-TIME:")); dates != 4 {
		t.Errorf("the playlist has %d dates, want 4\n%s", dates, text)
	}
	if breaks := bytes.Count(text, []byte("#EXT-X-DISCONTINUITY\n")); breaks != 2 {
		t.Errorf("the playlist has %d discontinuities, want 2", breaks)
	}
}

// TestPatterns examines the patterns for the names of the files.
func TestPatterns(t *testing.T) {
	for _, c := range []struct {
		pattern, want string
		found         bool
	}{{"a%d", "a7", true}, {"a%03d%d", "a0077", true}, {"%%d%5d%", "%%d00007%", true}, {"%5x%v", "%5x%v", false}, {"", "", false}} {
		if got, found := expandNumber(c.pattern, 'd', 7); got != c.want || found != c.found {
			t.Errorf("%q: got %q and %v, want %q and %v", c.pattern, got, found, c.want, c.found)
		}
	}
	if number := segmentNumber("http://localhost/a12_0034.ts"); number != 34 {
		t.Errorf("the number of the segment is %d", number)
	}
}

// BenchmarkMux writes a playlist with segments of 1 MB.
func BenchmarkMux(b *testing.B) {
	const size, count = 1 << 14, 1 << 9
	format, err := avformat.MuxerByName("hls")
	if err != nil {
		b.Fatal(err)
	}
	payload := bytes.Repeat([]byte("\x06\x0E\x2B\x34"), size/4)
	for _, options := range []map[string]string{
		{"hls_flags": "delete_segments"}, {"hls_flags": "delete_segments", "hls_enc": "1"},
	} {
		b.Run(fmt.Sprint("encryption ", options["hls_enc"]), func(b *testing.B) {
			address := filepath.Join(b.TempDir(), "o.m3u8")
			b.SetBytes(size * count)
			for b.Loop() {
				out := avformat.NewOutput(nil, format)
				out.Address = address
				out.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "klv"}, avutil.Rational{Num: 1, Den: 90000})
				if err := out.WriteHeader(maps.Clone(options)); err != nil {
					b.Fatal(err)
				}
				for i := range count {
					time := int64(i) * 2813
					p := avcodec.Packet{PTS: time, DTS: time, Data: payload, Key: true}
					if err := out.WritePacket(&p); err != nil {
						b.Fatal(err)
					}
				}
				if err := out.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
