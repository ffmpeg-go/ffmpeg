// Tests for the parsers of RTSP, SDP and SAP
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

package rtsp

import (
	"bufio"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// example is a description with most of the possible lines.
const example = `v=0
o=- 0 0 IN IP4 127.0.0.1
s=Title
i=Comment
c=IN IP4 239.1.2.3/7
a=range:npt=1.5-10
a=source-filter: incl IN IP4 239.1.2.3 192.0.2.10 192.0.2.11
a=control:rtsp://host/session
a=lang:en
m=audio 5004 RTP/AVP 96
a=rtpmap:96 MPEG4-GENERIC/48000/2
a=fmtp:96 mode=AAC-hbr; config=1190
a=control:streamid=0
m=application 5006 RTP/AVP 97
m=unknown 5008 RTP/AVP 98
a=control:lost
m=video 5010 RTP/SAVPF 99
c=IN IP4 192.0.2.1
a=rtpmap:99 H264/90000
a=framesize:99 640-360
a=framerate:29.97
a=lang:fr
a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:key|2^20
a=control:rtsp://other/video
`

// TestDescription reads a description.
func TestDescription(t *testing.T) {
	onlyMedia := func(kind avcodec.MediaType) bool { return kind != avcodec.Data }
	d := parseDescription(strings.ReplaceAll(example, "\n", "\r\n"), "rtsp://usual", onlyMedia, 10)
	senders := []string{"192.0.2.10", "192.0.2.11"}
	want := &description{
		title: "Title", comment: "Comment", control: "rtsp://host/session", start: 1_500_000, end: 10_000_000,
		media: []*media{
			{
				Format: rtp.Format{Type: avcodec.Audio, Number: 96, Name: "MPEG4-GENERIC", Rate: 48000, Channels: 2,
					Parameters: []string{"mode=AAC-hbr; config=1190"}},
				origin: origin{host: "239.1.2.3", ttl: 7, permitted: senders}, port: 5004, control: "rtsp://host/session/streamid=0", language: "en",
			},
			{
				Format: rtp.Format{Type: avcodec.Video, Number: 99, Name: "H264", Rate: 90000, Width: 640, Height: 360},
				origin: origin{host: "192.0.2.1", ttl: usualLifetime, permitted: senders}, port: 5010, control: "rtsp://other/video",
				feedback: true, frameRate: avutil.Rational{Num: 2997, Den: 100}, language: "fr",
				suite: "AES_CM_128_HMAC_SHA1_80", key: "key|2^20",
			},
		},
	}
	if len(d.media) != len(want.media) {
		t.Fatalf("got %d streams, want %d", len(d.media), len(want.media))
	}
	for i, m := range d.media {
		if !reflect.DeepEqual(m, want.media[i]) {
			t.Errorf("stream %d: got %+v, want %+v", i, m, want.media[i])
		}
	}
	if d.media = want.media; !reflect.DeepEqual(d, want) {
		t.Errorf("got %+v, want %+v", d, want)
	}
	if most := parseDescription(example, "", accept, 1); len(most.media) != 1 {
		t.Errorf("got %d streams, want 1", len(most.media))
	}
}

// messages is the data of a control connection.
const messages = "\r\nRTSP/1.0 200 OK\r\nCSeq: 3\r\nSession: 1234 ;timeout=30\r\nRange: npt=2.5-\r\n" +
	"RTP-Info: url=rtsp://h/1;seq=5;rtptime=77, url=rtsp://h/2;rtptime=88\r\n" +
	"Transport: RTP/AVP;multicast;destination=239.1.1.1;port=6000-6001;ttl=9,RTP/AVP/TCP;unicast;interleaved=4-5;mode=\"RECORD\"," +
	"RTP/AVP/UDP;client_port=1-2;server_port=3-4;source=192.0.2.1,OTHER/X\r\nContent-Length: 4\r\n\r\nbody" +
	"$\x05\x00\x03abc" + "OPTIONS * RTSP/1.0\r\nX-Notice: 2101 End\r\n\r\n"

// TestMessages reads messages and packets.
func TestMessages(t *testing.T) {
	r := bufio.NewReader(strings.NewReader(messages))
	first, err := readArrival(r)
	if err != nil {
		t.Fatal(err)
	}
	m := first.message
	if m.status != statusOK || m.reason != "OK" || m.get("cseq") != "3" || string(m.body) != "body" {
		t.Errorf("got the message %+v", m)
	}
	if session, lifetime := m.session(); session != "1234" || lifetime != 30*time.Second {
		t.Errorf("got the session %q with %v", session, lifetime)
	}
	if start, valid := m.startTime(); !valid || start != 2_500_000 {
		t.Errorf("got the start time %d", start)
	}
	if times := m.streamTimes(); !reflect.DeepEqual(times, map[string]uint32{"rtsp://h/1": 77, "rtsp://h/2": 88}) {
		t.Errorf("got the times %v", times)
	}
	want := []transportField{
		{method: overMulticast, first: -1, last: -1, destination: "239.1.1.1", port: 6000, ttl: 9},
		{method: overTCP, first: 4, last: 5, records: true},
		{method: overUDP, first: -1, last: -1, client: 1, server: 3, source: "192.0.2.1"},
		{first: -1, last: -1},
	}
	if got := m.transports(); !slices.Equal(got, want) {
		t.Errorf("got the transports %+v, want %+v", got, want)
	}
	if second, err := readArrival(r); err != nil || second.channel != 5 || string(second.packet) != "abc" {
		t.Errorf("got the packet %+v, %v", second, err)
	}
	if third, err := readArrival(r); err != nil || third.message.method != "OPTIONS" || third.message.target != "*" || third.message.notice() != 2101 {
		t.Errorf("got the command %+v, %v", third.message, err)
	}
	if _, err := readArrival(r); err != io.EOF {
		t.Errorf("got the error %v at the end", err)
	}
}

// TestAnnouncementPacket writes and reads announcements.
func TestAnnouncementPacket(t *testing.T) {
	for _, source := range [][]byte{make([]byte, 4), make([]byte, 16)} {
		for _, want := range []announcement{{hash: 0x1234, description: "v=0\r\n"}, {hash: 5, deletion: true}} {
			got, err := parseAnnouncement(want.append(nil, source))
			if err != nil || *got != want {
				t.Errorf("got %+v, %v, want %+v", got, err, want)
			}
		}
	}
	for name, packet := range map[string]string{
		"short": "\x20\x00", "version": "\x40\x00\x00\x01\x7f\x00\x00\x01v=0", "signature": "\x20\xff\x00\x01\x7f\x00\x00\x01v=0\r\n",
		"type": "\x20\x00\x00\x01\x7f\x00\x00\x01text/plain\x00v=0",
	} {
		if _, err := parseAnnouncement([]byte(packet)); err == nil {
			t.Errorf("no error for a packet with an incorrect %s", name)
		}
	}
}

// FuzzParsers gives random data to all parsers.
func FuzzParsers(f *testing.F) {
	f.Add([]byte(example))
	f.Add([]byte(messages))
	f.Add((&announcement{description: example}).append(nil, make([]byte, 4)))
	f.Fuzz(func(t *testing.T, data []byte) {
		const most = 5
		if d := parseDescription(string(data), "", accept, most); len(d.media) > most {
			t.Errorf("got %d streams", len(d.media))
		}
		parseAnnouncement(data)
		for r := bufio.NewReader(strings.NewReader(string(data))); ; {
			a, err := readArrival(r)
			if err != nil {
				break
			}
			if a.message != nil {
				a.message.session()
				a.message.startTime()
				a.message.streamTimes()
				a.message.transports()
			}
		}
	})
}
