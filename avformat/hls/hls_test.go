// Tests of the HLS demuxer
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
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/aac"
	_ "github.com/avsuite-go/ffmpeg/avformat/crypto"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/http"
	_ "github.com/avsuite-go/ffmpeg/avformat/mpegts"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

const (
	perSegment = 8    // The number of packets in a segment.
	ticks      = 1125 // The duration of a packet: 12.5 ms.
)

// contents returns the data of a packet.
//
// Parameters:
//   - number: the number of the packet in the stream.
func contents(number int) []byte { return fmt.Appendf(nil, "\x06\x0E\x2B\x34 packet %d", number) }

// segmentFile makes a segment of 100 ms in the format MPEG-TS.
//
// Parameters:
//   - tb: the test.
//   - number: the number of the segment.
func segmentFile(tb testing.TB, number int) []byte {
	packets := formattest.Packets(0, perSegment, ticks, func(i int) ([]byte, bool) { return contents(number*perSegment + i), true })
	for i := range packets {
		packets[i].PTS += int64(number * perSegment * ticks)
		packets[i].DTS = packets[i].PTS
	}
	return formattest.Write(tb, "mpegts", formattest.File{Packets: packets, Setup: func(out *avformat.Output) {
		out.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "klv"}, avutil.Rational{Num: 1, Den: 90000})
	}})
}

// site is a web server with files. The function in live can make other files.
type site struct {
	*httptest.Server
	files       map[string][]byte
	live        func(name string) []byte
	connections atomic.Int32
	lock        sync.Mutex
	requests    []string
}

// serve starts a web server.
//
// Parameters:
//   - tb: the test.
//   - files: the contents of the files.
func serve(tb testing.TB, files map[string][]byte) *site {
	s := &site{files: files}
	s.Server = httptest.NewUnstartedServer(s)
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			s.connections.Add(1)
		}
	}
	s.Start()
	tb.Cleanup(s.Close)
	return s
}

// ServeHTTP implements [http.Handler].
func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.URL.Path)
	s.lock.Lock()
	defer s.lock.Unlock()
	s.requests = append(s.requests, name)
	data, found := s.files[name]
	if !found && s.live != nil {
		data = s.live(name)
	}
	if data == nil {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

// openAddress opens a playlist.
//
// Parameters:
//   - tb: the test.
//   - address: the address.
//   - options: the options of the demuxer.
//   - warn: gets the messages. It can be nil.
func openAddress(tb testing.TB, address string, options map[string]string, warn func(string)) *avformat.Input {
	tb.Helper()
	in, err := avformat.OpenInput(address, avformat.InputOptions{Private: options, Warn: warn})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { in.Close() })
	return in
}

// checkPackets reads the rest of an input and checks that it has all packets in the correct order.
//
// Parameters:
//   - t: the test.
//   - in: the input.
//   - first, end: the number of the first packet, and of the packet after the last one.
func checkPackets(t *testing.T, in *avformat.Input, first, end int) {
	t.Helper()
	for number := first; ; number++ {
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil {
			if number != end {
				t.Errorf("the input ended before packet %d: %v", number, err)
			}
			return
		}
		if want := contents(number); !bytes.Equal(p.Data, want) {
			t.Fatalf("got the packet %q, want %q", p.Data, want)
		}
		p.Release()
	}
}

// playlistFile makes a media playlist with segments of 100 ms.
//
// Parameters:
//   - first, end: the number of the first segment, and of the segment after the last one.
//   - tags: more lines, or empty.
//   - finished: true if no more segments follow.
func playlistFile(first, end int, tags string, finished bool) []byte {
	b := fmt.Appendf(nil, "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXT-X-MEDIA-SEQUENCE:%d\n%s", first, tags)
	for i := first; i < end; i++ {
		b = fmt.Appendf(b, "#EXTINF:0.1,\n%d.ts\n", i)
	}
	if finished {
		b = append(b, "#EXT-X-ENDLIST\n"...)
	}
	return b
}

// TestParse reads the tags of a master playlist and of a media playlist.
func TestParse(t *testing.T) {
	const base = "http://host/dir/list.m3u8?token"
	var warnings []string
	warn := func(text string) { warnings = append(warnings, text) }
	master, err := parse("#EXTM3U\r\n"+
		"#EXT-X-START:TIME-OFFSET=-2.5\r\n"+
		`#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="Deutsch, neu",LANGUAGE="de",ASSOC-LANGUAGE="en",DEFAULT=YES,URI="a.m3u8"`+"\r\n"+
		`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="s",FORCED=YES,CHARACTERISTICS="public.accessibility.describes-music-and-sound",URI="/s.m3u8"`+"\n"+
		`#EXT-X-MEDIA:TYPE=CLOSED-CAPTIONS,GROUP-ID="c",INSTREAM-ID="CC1"`+"\n"+
		`#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="s"`+"\n"+
		`#EXT-X-STREAM-INF:BANDWIDTH=1280000,AUDIO="a",SUBTITLES="s",CODECS="avc1.42c01e,mp4a.40.2"`+"\n\nhttps://other/v.m3u8\n", base, false, warn)
	if err != nil {
		t.Fatal(err)
	}
	if want := (&document{
		variants: []variant{{address: "https://other/v.m3u8", bandwidth: 1280000, audio: "a", subtitle: "s"}},
		renditions: []rendition{
			{kind: avcodec.Audio, address: "http://host/dir/a.m3u8", group: "a", language: "de,en", name: "Deutsch, neu", disposition: avformat.DispositionDefault},
			{kind: avcodec.Subtitle, address: "http://host/s.m3u8", group: "s", disposition: avformat.DispositionForced | avformat.DispositionHearingImpaired},
		},
		playlists: []string{"http://host/dir/a.m3u8", "http://host/s.m3u8", "https://other/v.m3u8"},
		start:     new(int64(-2_500_000)),
	}); !reflect.DeepEqual(master, want) {
		t.Errorf("got the master playlist %+v\nwant %+v", master, want)
	}
	if len(warnings) != 1 {
		t.Errorf("got the messages %q, want one about the subtitles", warnings)
	}

	list, err := parse(`#EXTM3U
#EXT-X-TARGETDURATION:10
#EXT-X-MEDIA-SEQUENCE:7
#EXT-X-PLAYLIST-TYPE:EVENT
#EXT-X-MAP:URI="init.mp4",BYTERANGE="100@20"
#EXTINF:9.5,The name
#EXT-X-BYTERANGE:1000@500
one.mp4
#EXTINF:0,
#EXT-X-BYTERANGE:2000
one.mp4
#EXT-X-KEY:METHOD=AES-128,URI="key"
#EXTINF:3,
two.mp4
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="key",IV=0x0102030405060708090A0B0C0D0E0F10
#EXTINF:3,
three.mp4
#EXT-X-ENDLIST`, base, true, warn)
	if err != nil {
		t.Fatal(err)
	}
	header := &span{address: "http://host/dir/init.mp4", offset: 20, size: 100}
	header.iv[15] = 7
	part := func(name string, offset, size int64, method encryption, iv ...byte) span {
		s := span{address: "http://host/dir/" + name, offset: offset, size: size, protection: protection{method: method}}
		if method != unencrypted {
			s.protection.address = "http://host/dir/key"
		}
		copy(s.iv[16-len(iv):], iv)
		return s
	}
	if want := (&media{growth: event, finished: true, target: 10_000_000, sequence: 7, segments: []segment{
		{part("one.mp4", 500, 1000, unencrypted, 7), 9_500_000, header, nil},
		{part("one.mp4", 1500, 2000, unencrypted, 8), 1000, header, nil},
		{part("two.mp4", 0, -1, encryptedFile, 9), 3_000_000, header, nil},
		{part("three.mp4", 0, -1, encryptedFrames, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16), 3_000_000, header, nil},
	}}); !reflect.DeepEqual(list.media, want) {
		t.Errorf("got the media playlist %+v\nwant %+v", list.media, want)
	}
	for name, text := range map[string]string{
		"empty":            "",
		"different file":   "<html>\n",
		"variant":          "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\n",
		"header":           "#EXTM3U\n#EXT-X-MAP:BYTERANGE=\"1@2\"\n",
		"negative target":  "#EXTM3U\n#EXT-X-TARGETDURATION:-1\n",
		"negative size":    "#EXTM3U\n#EXT-X-BYTERANGE:-5@1\n",
		"too large offset": "#EXTM3U\n#EXT-X-BYTERANGE:9223372036854775807@1\n",
	} {
		if _, err := parse(text, base, true, warn); err == nil {
			t.Errorf("%s: there is no error", name)
		}
	}
}

// FuzzParse reads playlists that the fuzzer makes.
func FuzzParse(f *testing.F) {
	f.Add(string(playlistFile(3, 6, "#EXT-X-KEY:METHOD=AES-128,URI=\"k\"\n#EXT-X-MAP:URI=\"i\"\n", true)), true)
	f.Add("#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",URI=\"a\"\n#EXT-X-STREAM-INF:AUDIO=\"a\"\nb\n", false)
	f.Fuzz(func(t *testing.T, text string, isMedia bool) {
		d, err := parse(text, "http://host/a", isMedia, func(string) {})
		if err != nil || d.media == nil {
			return
		}
		for i, s := range d.media.segments {
			if s.duration <= 0 || s.offset < 0 || s.size < -1 || d.media.at(d.media.sequence+int64(i)) == nil {
				t.Errorf("the segment %d is not correct: %+v", i, s)
			}
		}
	})
}

// TestLive reads a stream while the server adds segments and removes old ones.
func TestLive(t *testing.T) {
	const (
		count  = 12 // The number of segments.
		window = 4  // The number of segments in the playlist.
	)
	s := serve(t, map[string][]byte{})
	for i := range count {
		s.files[strconv.Itoa(i)+".ts"] = segmentFile(t, i)
	}
	started := time.Now()
	s.live = func(name string) []byte {
		if name != "live.m3u8" {
			return nil
		}
		end := min(window+int(time.Since(started)/(100*time.Millisecond)), count)
		return playlistFile(end-window, end, "", end == count)
	}
	in := openAddress(t, s.URL+"/live.m3u8", nil, func(text string) { t.Error(text) })
	if in.Duration() != 0 {
		t.Errorf("a live stream has the duration %d", in.Duration())
	}
	const behind = 3 // The demuxer starts at the third segment from the end.
	checkPackets(t, in, (window-behind)*perSegment, count*perSegment)
	if got := s.connections.Load(); got > 4 {
		t.Errorf("the program used %d connections, and did not use them again", got)
	}
}

// TestMissingSegment skips segments that the server does not have.
func TestMissingSegment(t *testing.T) {
	s := serve(t, map[string][]byte{"a.m3u8": playlistFile(0, 3, "", true), "0.ts": segmentFile(t, 0), "2.ts": segmentFile(t, 2)})
	var messages []string
	in := openAddress(t, s.URL+"/a.m3u8", nil, func(text string) { messages = append(messages, text) })
	var got []string
	for {
		var p avcodec.Packet
		if in.ReadPacket(&p) != nil {
			break
		}
		got = append(got, string(p.Data))
	}
	want := []string{}
	for _, segment := range []int{0, 2} {
		for i := range perSegment {
			want = append(want, string(contents(segment*perSegment+i)))
		}
	}
	if !slices.Equal(got, want) || !strings.Contains(strings.Join(messages, "\n"), "segment 1") {
		t.Errorf("got the packets %q and the messages %q", got, messages)
	}
}

// TestEncrypted reads segments that AES-128 encrypts, with a value for the first block from the playlist or from the number of
// the segment.
func TestEncrypted(t *testing.T) {
	key := []byte("0123456789abcdef")
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, tag string
		iv        func(number int) (iv [16]byte)
	}{
		{"playlist", ",IV=0x000000000000000000000000000000FF", func(int) (iv [16]byte) { iv[15] = 0xFF; return }},
		{"number", "", func(number int) (iv [16]byte) { binary.BigEndian.PutUint64(iv[8:], uint64(number)); return }},
	} {
		s := serve(t, map[string][]byte{"key": key, "a.m3u8": playlistFile(5, 8, "#EXT-X-KEY:METHOD=AES-128,URI=\"key\""+test.tag+"\n", true)})
		for i := 5; i < 8; i++ {
			data := segmentFile(t, i)
			fill := aes.BlockSize - len(data)%aes.BlockSize
			data = append(data, bytes.Repeat([]byte{byte(fill)}, fill)...)
			iv := test.iv(i)
			cipher.NewCBCEncrypter(block, iv[:]).CryptBlocks(data, data)
			s.files[strconv.Itoa(i)+".ts"] = data
		}
		t.Run(test.name, func(t *testing.T) {
			checkPackets(t, openAddress(t, s.URL+"/a.m3u8", nil, func(text string) { t.Error(text) }), 5*perSegment, 8*perSegment)
		})
		if n := len(slices.DeleteFunc(s.requests, func(name string) bool { return name != "key" })); n != 1 {
			t.Errorf("%s: the program read the key %d times", test.name, n)
		}
	}
}

// TestRanges reads segments that are parts of one file, with one request.
func TestRanges(t *testing.T) {
	text := "#EXTM3U\n#EXT-X-TARGETDURATION:1\n"
	file := []byte("something different")
	for i := range 5 {
		data := segmentFile(t, i)
		text += fmt.Sprintf("#EXTINF:0.1,\n#EXT-X-BYTERANGE:%d@%d\nall.ts\n", len(data), len(file))
		file = append(file, data...)
	}
	s := serve(t, map[string][]byte{"a.m3u8": []byte(text + "#EXT-X-ENDLIST\n"), "all.ts": file})
	checkPackets(t, openAddress(t, s.URL+"/a.m3u8", nil, nil), 0, 5*perSegment)
}

// TestSeek goes to different times of a complete playlist.
func TestSeek(t *testing.T) {
	const count = 10
	s := serve(t, map[string][]byte{"a.m3u8": playlistFile(0, count, "#EXT-X-PLAYLIST-TYPE:VOD\n", true)})
	for i := range count {
		s.files[strconv.Itoa(i)+".ts"] = segmentFile(t, i)
	}
	in := openAddress(t, s.URL+"/a.m3u8", nil, nil)
	if want := int64(count * second / 10); in.Duration() != want {
		t.Errorf("got the duration %d, want %d", in.Duration(), want)
	}
	first := in.Start
	for _, number := range []int{70, 3, 41, 0} { // The numbers of packets.
		if err := in.Seek(nil, first+int64(number*second/80), avformat.SeekBackward); err != nil {
			t.Fatal(err)
		}
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil || !bytes.Equal(p.Data, contents(number)) {
			t.Errorf("got the packet %q, want %q, error %v", p.Data, contents(number), err)
		}
	}
	checkPackets(t, in, 1, count*perSegment)
}

// TestLimits checks that a playlist cannot read all files of the user.
func TestLimits(t *testing.T) {
	const list = "#EXTM3U\n#EXT-X-TARGETDURATION:1\n#EXTINF:1,\n%s\n#EXT-X-ENDLIST\n"
	for _, address := range []string{"file:///etc/passwd", "tcp://127.0.0.1:1/a.ts", "concat:a.ts|b.ts"} {
		s := serve(t, map[string][]byte{"a.m3u8": fmt.Appendf(nil, list, address)})
		if in, err := avformat.OpenInput(s.URL+"/a.m3u8", avformat.InputOptions{}); err == nil {
			in.Close()
			t.Errorf("a playlist from a server can read %s", address)
		}
	}
}

// BenchmarkRead measures the speed of the demuxer with segments from a web server.
func BenchmarkRead(b *testing.B) {
	const count = 20
	segment := bytes.Repeat(segmentFile(b, 0), 500)
	s := serve(b, map[string][]byte{"a.m3u8": playlistFile(0, count, "", true)})
	for i := range count {
		s.files[strconv.Itoa(i)+".ts"] = segment
	}
	b.SetBytes(int64(count * len(segment)))
	for b.Loop() {
		in := openAddress(b, s.URL+"/a.m3u8", nil, nil)
		for {
			var p avcodec.Packet
			if in.ReadPacket(&p) != nil {
				break
			}
			p.Release()
		}
	}
}

// BenchmarkParse measures the speed for a playlist of a long film.
func BenchmarkParse(b *testing.B) {
	text := string(playlistFile(0, 5000, "", true))
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		if _, err := parse(text, "http://host/a", true, nil); err != nil {
			b.Fatal(err)
		}
	}
}
