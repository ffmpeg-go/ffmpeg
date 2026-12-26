// Tests for low-latency playlists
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
	"bytes"
	"cmp"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
)

const partsList = `#EXTM3U
#EXT-X-TARGETDURATION:1
#EXT-X-SERVER-CONTROL:CAN-BLOCK-RELOAD=YES,PART-HOLD-BACK=0.6
#EXT-X-PART-INF:PART-TARGET=0.2
#EXT-X-MEDIA-SEQUENCE:4
#EXTINF:1,
4.ts
#EXT-X-PART:DURATION=0.2,URI="5.ts",BYTERANGE="100@10",INDEPENDENT=YES
#EXT-X-PART:DURATION=0.1,URI="5.ts",BYTERANGE="50"
#EXTINF:0.3,
5.ts
#EXT-X-PART:DURATION=0.2,URI="6a.ts",INDEPENDENT=YES
#EXT-X-PART:DURATION=0.2,URI="6b.ts",GAP=YES
#EXT-X-PRELOAD-HINT:TYPE=PART,URI="6c.ts"
`

// TestParseParts reads the tags for a low delay, and selects the start.
func TestParseParts(t *testing.T) {
	list, err := parse(partsList, "http://host/a.m3u8", true, func(text string) { t.Error(text) })
	if err != nil {
		t.Fatal(err)
	}
	place := func(name string, offset, size int64, number byte) span {
		s := span{address: "http://host/" + name, offset: offset, size: size}
		s.iv[15] = number
		return s
	}
	want := delivery{
		partTarget: 200_000, holdBack: 600_000, blocks: true, hint: new(place("6c.ts", 0, -1, 6)),
		incomplete: &segment{span: span{size: -1, protection: place("", 0, 0, 6).protection}, duration: 400_000, parts: []part{
			{place("6a.ts", 0, -1, 6), 200_000, true, false}, {place("6b.ts", 0, -1, 6), 200_000, false, true},
		}},
	}
	if !reflect.DeepEqual(list.media.delivery, want) {
		t.Errorf("got %+v, want %+v", list.media.delivery, want)
	}
	if got, want := list.media.segments[1].parts, []part{
		{place("5.ts", 10, 100, 5), 200_000, true, false}, {place("5.ts", 110, 50, 5), 100_000, false, false},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("got the parts %+v, want %+v", got, want)
	}
	for _, test := range []struct{ holdBack, number, part, distance int64 }{
		{600_000, 5, 0, 700_000}, {100_000, 6, 0, 400_000}, {800_000, 4, 0, 1_700_000}, {9_000_000, 4, 0, 1_700_000}, {0, 5, 0, 700_000},
	} {
		pl := &playlist{media: *list.media}
		pl.holdBack = test.holdBack
		if got := pl.startNearEnd(0); got != test.distance || pl.current != test.number || int64(pl.firstPart) != test.part {
			t.Errorf("distance %d: the start is part %d of segment %d with the distance %d", test.holdBack, pl.firstPart, pl.current, got)
		}
	}
	if finished, _ := parse(partsList+"#EXT-X-ENDLIST\n", "", true, func(string) {}); finished.media.incomplete != nil || finished.media.hint != nil {
		t.Error("a complete playlist has an incomplete segment")
	}
}

// writeLive writes a stream while a player reads it.
//
// Parameters:
//   - tb: the test.
//   - address: the address of the playlist.
//   - count: the number of packets.
//   - options: the options of the muxer.
func writeLive(tb testing.TB, address string, count int, options map[string]string) error {
	format, err := avformat.MuxerByName("hls")
	if err != nil {
		return err
	}
	out := avformat.NewOutput(nil, format)
	out.Address, out.Access.Context = address, nettest.Context(tb)
	out.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "klv"}, avutil.Rational{Num: 1, Den: 90000})
	if err := out.WriteHeader(options); err != nil {
		return err
	}
	for _, p := range formattest.Packets(0, count, ticks, func(i int) ([]byte, bool) { return contents(i), true }) {
		if err := out.WritePacket(&p); err != nil {
			return err
		}
		time.Sleep(4 * time.Millisecond)
	}
	return out.Close()
}

// TestParts sends a stream with parts to a player.
func TestParts(t *testing.T) {
	const count = 240 // The stream has 3 seconds.
	for name, test := range map[string]struct {
		mux, demux map[string]string
	}{
		"usual":       {},
		"dates":       {mux: map[string]string{"strftime": "1", "hls_segment_filename": "%%03d.ts", "hls_flags": "second_level_segment_index"}},
		"no parts":    {demux: map[string]string{"low_latency": "0"}},
		"all":         {demux: map[string]string{"live_start_index": "0"}},
		"without end": {mux: map[string]string{"hls_flags": "omit_endlist"}, demux: map[string]string{"max_reload": "2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := fmt.Sprintf("127.0.0.1:%d", nettest.Port(t, "tcp"))
			options := map[string]string{"hls_time": "0.5", "hls_part_time": "0.1", "hls_server": server, "hls_flags": "delete_segments"}
			directory := t.TempDir()
			for name, value := range test.mux {
				if options[name] = value; name == "hls_segment_filename" {
					options[name] = filepath.Join(directory, value)
				}
			}
			result := make(chan error, 1)
			go func() { result <- writeLive(t, filepath.Join(directory, "live.m3u8"), count, options) }()
			var in *avformat.Input
			for in == nil { // The server is not ready immediately.
				in, _ = avformat.OpenInput("http://"+server+"/live.m3u8", avformat.InputOptions{
					Context: nettest.Context(t), Private: test.demux, Warn: func(text string) { t.Error(text) },
				})
			}
			defer in.Close()
			var p avcodec.Packet
			if err := in.ReadPacket(&p); err != nil {
				t.Fatal(err)
			}
			first := 0
			fmt.Sscanf(string(p.Data[4:]), " packet %d", &first)
			if first >= count/2 {
				t.Errorf("the first packet is %d", first)
			}
			checkPackets(t, in, first+1, count)
			if err := <-result; err != nil {
				t.Error(err)
			}
			if names, _ := filepath.Glob(filepath.Join(directory, "*.part*")); len(names) > 0 {
				t.Errorf("the muxer did not delete the parts %q", names)
			}
		})
	}
}

// TestPartsWithoutHelp reads a stream from a server that does not wait for a part, and that does not have the part in its hint.
func TestPartsWithoutHelp(t *testing.T) {
	const segments, parts = 5, 2
	s := serve(t, map[string][]byte{})
	for i := range segments * parts {
		s.files[fmt.Sprintf("%d.ts", i)] = segmentFile(t, i) // Each part has the size of a segment in the other tests.
	}
	started := time.Now()
	s.live = func(name string) []byte {
		if name != "live.m3u8" {
			return nil
		}
		const before = 4
		ready := min(before+int(time.Since(started)/(50*time.Millisecond)), segments*parts)
		text := &bytes.Buffer{}
		text.WriteString("#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-SERVER-CONTROL:PART-HOLD-BACK=0.1\n#EXT-X-PART-INF:PART-TARGET=0.1\n")
		for i := range ready {
			fmt.Fprintf(text, "#EXT-X-PART:DURATION=0.1,URI=\"%d.ts\",INDEPENDENT=YES\n", i)
			if i%parts == parts-1 {
				fmt.Fprintf(text, "#EXTINF:0.2,\nall%d.ts\n", i/parts)
			}
		}
		if ready == segments*parts {
			text.WriteString("#EXT-X-ENDLIST\n")
		} else {
			text.WriteString("#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"missing.ts\"\n")
		}
		return text.Bytes()
	}
	in := openAddress(t, s.URL+"/live.m3u8", nil, func(text string) { t.Error(text) })
	const first = 3 // The last part at the start.
	checkPackets(t, in, first*perSegment, segments*parts*perSegment)
}

// TestPlayerServer sends requests that the server must not accept.
func TestPlayerServer(t *testing.T) {
	directory := t.TempDir()
	address := filepath.Join(directory, "live.m3u8")
	server := fmt.Sprintf("127.0.0.1:%d", nettest.Port(t, "tcp"))
	s, err := startSite(nil, &partOptions{server: server}, address, time.Second/20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := &muxer{site: s}
	m.Site.Read(avutil.NewOptions(nil), "http_user_agent")
	m.Site.Start(&avformat.Output{Address: address})
	for _, name := range []string{"live.m3u8", "secret.key"} {
		if err := m.Site.Write(filepath.Join(directory, name), false, []byte("text")); err != nil {
			t.Fatal(err)
		}
	}
	get := func(method, request string) (int, string) {
		r, _ := http.NewRequest(method, "http://"+server+request, nil)
		answer, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer answer.Body.Close()
		text, _ := io.ReadAll(answer.Body)
		return answer.StatusCode, string(text)
	}
	if status, _ := get("GET", "/live.m3u8"); status != http.StatusServiceUnavailable {
		t.Errorf("a playlist that does not exist gives the status %d", status)
	}
	s.update(address, progress{number: 3, parts: 2, next: "/3.part2.ts"})
	for _, test := range []struct {
		method, request string
		status          int
	}{
		{"GET", "/live.m3u8", 200}, {"HEAD", "/live.m3u8", 200}, {"POST", "/live.m3u8", 405}, {"GET", "/secret.key", 404},
		{"GET", "/../secret.key", 404}, {"GET", "/live.m3u8?_HLS_msn=2", 200}, {"GET", "/live.m3u8?_HLS_msn=3&_HLS_part=1", 200},
		{"GET", "/live.m3u8?_HLS_msn=3&_HLS_part=2", 503}, {"GET", "/live.m3u8?_HLS_msn=3", 503}, {"GET", "/live.m3u8?_HLS_msn=6", 400},
		{"GET", "/live.m3u8?_HLS_msn=x", 400}, {"GET", "/live.m3u8?_HLS_part=1", 400}, {"GET", "/3.part2.ts", 503}, {"GET", "/3.part3.ts", 404},
	} {
		if status, text := get(test.method, test.request); status != test.status || status == 200 && test.method == "GET" && text != "text" {
			t.Errorf("%s %s: got the status %d and the text %q, want %d", test.method, test.request, status, text, test.status)
		}
	}
}

// TestSecurePlayerServer reads a file with HTTPS.
func TestSecurePlayerServer(t *testing.T) {
	certificate, key := nettest.Certificate(t)
	server, address := fmt.Sprintf("127.0.0.1:%d", nettest.Port(t, "tcp")), filepath.Join(t.TempDir(), "a.m3u8")
	s, err := startSite(t.Context(), &partOptions{server: server, serverCert: certificate, serverKey: key}, address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := os.WriteFile(address, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.add(address)
	in := avformat.Access{Context: nettest.Context(t), Options: map[string]string{"ca_file": certificate}}
	file, err := in.Open("https://" + server + "/a.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if text, err := io.ReadAll(file); err != nil || string(text) != "text" {
		t.Errorf("got %q and the error %v", text, err)
	}
}

// TestPartOptions examines options that are not possible together.
func TestPartOptions(t *testing.T) {
	for text, options := range map[string]map[string]string{
		"encryption":          {"hls_part_time": "1", "hls_enc": "1"},
		"one file":            {"hls_part_time": "1", "hls_flags": "single_file"},
		"live playlist":       {"hls_part_time": "1", "hls_playlist_type": "vod"},
		"missing port":        {"hls_server": "localhost"},
		"on this computer":    {"hls_server": "127.0.0.1:0", "address": "http://127.0.0.1:9/a.m3u8"},
		"hls_server_cert":     {"hls_server": "127.0.0.1:0", "hls_server_cert": "/nowhere"},
		"lookup":              {"hls_server": "a.invalid:80"},
		"no such file or dir": {"hls_server": "127.0.0.1:0", "address": "/nowhere/a.m3u8", "hls_part_time": "0.1", "hls_time": "0.1"},
	} {
		address := cmp.Or(options["address"], filepath.Join(t.TempDir(), "a.m3u8"))
		delete(options, "address")
		if err := writeData(t, address, 40, options); err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: got the error %v", text, err)
		}
	}
}
