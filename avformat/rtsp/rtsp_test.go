// Tests for RTSP, SDP and SAP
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

package rtsp_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	_ "github.com/avsuite-go/ffmpeg/internal/components"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/rtsptest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

const (
	audioRate  = 8000
	frameSize  = 160 // The number of samples in an audio packet. It is 20 ms.
	audioCount = 300
	videoCount = 150
	videoRate  = 90000
	frameTime  = videoRate / 25
)

// media is the contents of a session.
type media struct {
	Streams []*avformat.Stream
	Packets []avcodec.Packet
}

// session returns streams for the tests: an audio stream and a video stream of 6 seconds. The video has a key frame in each second.
func session() media {
	noise := testmedia.Noise(audioCount * frameSize)
	audio := formattest.Packets(0, audioCount, frameSize, func(i int) ([]byte, bool) { return noise[i*frameSize:][:frameSize], true })
	video := formattest.Packets(1, videoCount, frameTime, func(i int) ([]byte, bool) {
		data := slices.Clone(noise[i*100:][:1000+i*20])
		const notKey = 1 // The lowest bit of a VP8 frame.
		if data[0] |= notKey; i%25 == 0 {
			data[0] &^= notKey
		}
		return data, i%25 == 0
	})
	return media{
		Streams: []*avformat.Stream{
			{Parameters: avcodec.Parameters{ID: avcodec.PCMMulaw, Type: avcodec.Audio, SampleRate: audioRate, Layout: avutil.DefaultLayout(1)},
				TimeBase: avutil.Rational{Num: 1, Den: audioRate}},
			{Parameters: avcodec.Parameters{ID: avcodec.VP8, Type: avcodec.Video, Width: 64, Height: 48},
				TimeBase: avutil.Rational{Num: 1, Den: videoRate}},
		},
		Packets: slices.Concat(audio, video),
	}
}

// newServer starts a server for the streams of [session]. The server can be nil.
func newServer(tb testing.TB, s *rtsptest.Server) *rtsptest.Server {
	tb.Helper()
	if s == nil {
		s = new(rtsptest.Server)
	}
	file := session()
	s.Record(tb, file.Streams, file.Packets)
	return rtsptest.Start(tb, s)
}

// open opens an address with the RTSP demuxer.
func open(tb testing.TB, address string, options map[string]string) *avformat.Input {
	tb.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	in, err := avformat.OpenInput(address, avformat.InputOptions{Private: options, Context: ctx, HeaderOnly: true})
	tb.Cleanup(cancel)
	if err != nil {
		tb.Fatal(err)
	}
	return in
}

// check compares the packets of an input with the streams of [session].
//
// Parameters:
//   - in: the input.
//   - start: the time of the first packet in seconds.
//   - tolerance: the largest error of the times, in parts of a second. It is zero if the times must be exact.
func check(tb testing.TB, in *avformat.Input, start int, tolerance int) {
	tb.Helper()
	file := session()
	var want, got [2][]*avcodec.Packet
	for i := range file.Packets {
		p := &file.Packets[i]
		if p.PTS >= int64(start*file.Streams[p.Stream].TimeBase.Den) {
			want[p.Stream] = append(want[p.Stream], p)
		}
	}
	for {
		p := new(avcodec.Packet)
		if err := in.ReadPacket(p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			tb.Fatal(err)
		}
		got[p.Stream] = append(got[p.Stream], p)
	}
	for i := range want {
		if len(got[i]) != len(want[i]) {
			tb.Fatalf("stream %d: got %d packets, want %d", i, len(got[i]), len(want[i]))
		}
		for j, p := range got[i] {
			most := int64(0)
			if tolerance > 0 {
				most = int64(in.Streams[i].TimeBase.Den / tolerance)
			}
			if w := want[i][j]; max(p.PTS-w.PTS, w.PTS-p.PTS) > most || !bytes.Equal(p.Data, w.Data) || p.Key != w.Key {
				tb.Fatalf("stream %d, packet %d: got %d bytes at %d, want %d bytes at %d", i, j, len(p.Data), p.PTS, len(w.Data), w.PTS)
			}
		}
	}
}

// TestPlay receives the streams with each transport.
func TestPlay(t *testing.T) {
	const usual = "OPTIONS DESCRIBE SETUP SETUP PLAY TEARDOWN"
	for name, test := range map[string]struct {
		server   *rtsptest.Server
		options  string
		user     string
		commands string
	}{
		"udp":            {commands: usual},
		"tcp":            {options: "rtsp_transport=tcp", commands: usual},
		"multicast":      {options: "rtsp_transport=udp_multicast", commands: usual},
		"prefer tcp":     {options: "rtsp_flags=prefer_tcp", server: &rtsptest.Server{Refused: "udp multicast"}, commands: usual},
		"udp refused":    {server: &rtsptest.Server{Refused: "udp"}, commands: "OPTIONS DESCRIBE SETUP SETUP SETUP PLAY TEARDOWN"},
		"only multicast": {server: &rtsptest.Server{Refused: "udp tcp"}, commands: "OPTIONS DESCRIBE SETUP SETUP SETUP SETUP PLAY TEARDOWN"},
		"only source":    {options: "rtsp_flags=filter_src", commands: usual},
		"password":       {server: &rtsptest.Server{User: "me:se@cret"}, user: "me:se%40cret@", commands: "OPTIONS " + usual},
		"redirect":       {server: &rtsptest.Server{Redirects: 2}, commands: "OPTIONS DESCRIBE OPTIONS DESCRIBE " + usual},
		"tunnel":         {options: "rtsp_transport=http", commands: "GET " + usual + " POST"},
		"silent udp": {server: &rtsptest.Server{Silent: true}, options: "timeout=300000",
			commands: "OPTIONS DESCRIBE SETUP SETUP PLAY PAUSE SETUP SETUP PLAY TEARDOWN"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := newServer(t, test.server)
			options := map[string]string{}
			if name, value, given := strings.Cut(test.options, "="); given {
				options[name] = value
			}
			in := open(t, strings.Replace(server.Address(), "//", "//"+test.user, 1), options)
			check(t, in, 0, 0)
			if err := in.Close(); err != nil {
				t.Error(err)
			}
			commands := server.Commands()
			if strings.Contains(commands, "POST") { // The commands of two connections have no order.
				commands = strings.Replace(commands, "POST ", "", 1) + " POST"
			}
			if commands != test.commands {
				t.Errorf("got the commands %s, want %s", commands, test.commands)
			}
		})
	}
}

// TestSeek goes to a different time while the streams arrive.
func TestSeek(t *testing.T) {
	for _, transport := range []string{"udp", "tcp"} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			in := open(t, newServer(t, nil).Address(), map[string]string{"rtsp_transport": transport})
			for range 10 {
				formattest.Next(t, in).Release()
			}
			const start = 3
			if err := in.SeekTo(start * 1_000_000); err != nil {
				t.Fatal(err)
			}
			check(t, in, start, 0)
			if err := in.Close(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestErrors examines the errors of the connection.
func TestErrors(t *testing.T) {
	for name, test := range map[string]struct {
		server  *rtsptest.Server
		options string
		want    string
	}{
		"password":  {&rtsptest.Server{User: "me:secret"}, "", "401"},
		"transport": {&rtsptest.Server{Refused: "udp tcp multicast"}, "", "461"},
		"redirects": {&rtsptest.Server{Redirects: 100}, "", "redirects"},
		"ports":     {&rtsptest.Server{}, "max_port=10", "range of ports"},
		"streams":   {&rtsptest.Server{}, "allowed_media_types=subtitle", "no streams"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			key, value, _ := strings.Cut(test.options, "=")
			options := map[string]string{}
			if key != "" {
				options[key] = value
			}
			in, err := avformat.OpenInput(newServer(t, test.server).Address(), avformat.InputOptions{Private: options})
			if err == nil {
				in.Close()
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got the error %v, want %q in it", err, test.want)
			}
		})
	}
}

// TestPublish sends the streams from the muxer to the demuxer that waits for a client.
func TestPublish(t *testing.T) {
	for _, options := range []map[string]string{
		{"rtsp_transport": "tcp"}, {"rtsp_transport": "udp"}, {}, {"rtsp_flags": "prefer_tcp"},
	} {
		t.Run(fmt.Sprint(options), func(t *testing.T) {
			t.Parallel()
			address := fmt.Sprintf("rtsp://127.0.0.1:%d/live", nettest.Port(t, "tcp"))
			sent := make(chan error, 1)
			go func() { sent <- publish(address, options) }()
			in := open(t, address, map[string]string{"listen_timeout": "10"})
			// The reports have the date of the computer, but the test sends faster than the time passes.
			const tolerance = 5
			check(t, in, 0, tolerance)
			if err := errors.Join(in.Close(), <-sent); err != nil {
				t.Error(err)
			}
		})
	}
}

// publish sends the streams of [session] to a server. It waits for the server.
func publish(address string, options map[string]string) error {
	var out *avformat.Output
	var err error
	file := session()
	for range 50 {
		if out, err = file.output("rtsp", address, options); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	if err := file.send(out, file.Packets); err != nil {
		return err
	}
	return out.Close()
}

// output makes an output with the streams.
//
// Parameters:
//   - format: the name of the format.
//   - address: the address.
//   - options: the options of the muxer.
func (m *media) output(format, address string, options map[string]string) (*avformat.Output, error) {
	descriptor, err := avformat.MuxerByName(format)
	if err != nil {
		return nil, err
	}
	out := avformat.NewOutput(nil, descriptor)
	out.Address = address
	for _, s := range m.Streams {
		out.AddStream(s.Parameters, s.TimeBase)
	}
	return out, out.WriteHeader(options)
}

// send writes packets to an output.
//
// Parameters:
//   - out: the output.
//   - packets: the packets.
func (m *media) send(out *avformat.Output, packets []avcodec.Packet) error {
	for i := range packets {
		if i%10 == 9 {
			time.Sleep(time.Millisecond) // The buffer of the receiver must not become full.
		}
		p := &packets[i]
		p.Rescale(m.Streams[p.Stream].TimeBase, out.Streams[p.Stream].TimeBase)
		if err := out.WritePacket(p); err != nil {
			return err
		}
	}
	return nil
}

// TestAnnouncement sends the streams to a multicast group. The demuxer finds them with an announcement.
func TestAnnouncement(t *testing.T) {
	const group, announcements = "239.255.43.1", "239.255.43.2"
	sent := make(chan error, 1)
	go func() {
		sent <- func() error {
			time.Sleep(200 * time.Millisecond) // The demuxer must wait before the first announcement.
			file := session()
			out, err := file.output("sap", "sap://"+group+":26000?ttl=1&announce_port=26100&announce_addr="+announcements, nil)
			if err != nil {
				return err
			}
			// The first packets start the announcement. The other packets need an open socket.
			out.InOrder = true
			slices.SortStableFunc(file.Packets, func(a, b avcodec.Packet) int {
				return avutil.CompareTimes(a.PTS, file.Streams[a.Stream].TimeBase, b.PTS, file.Streams[b.Stream].TimeBase)
			})
			first, rest := file.Packets[:2], file.Packets[2:]
			if err := file.send(out, first); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond)
			return errors.Join(file.send(out, rest), out.Close())
		}()
	}()
	in := open(t, "sap://"+announcements+":26100", nil)
	if len(in.Streams) != 2 || in.Streams[0].ID != avcodec.PCMMulaw || in.Streams[1].ID != avcodec.VP8 {
		t.Fatalf("got the streams %v", in.Streams)
	}
	count := [2]int{}
	for {
		p := new(avcodec.Packet)
		if err := in.ReadPacket(p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		count[p.Stream]++
	}
	// Usually, the first two packets have no receiver yet. Without its first packet, the video starts at the next key frame.
	if all, usual := [2]int{audioCount, videoCount}, [2]int{audioCount - 1, videoCount - 25}; count[0] != all[0] && count[0] != usual[0] ||
		count[1] != all[1] && count[1] != usual[1] {
		t.Errorf("got %d packets, want %d or %d", count, usual, all)
	}
	if err := errors.Join(in.Close(), <-sent); err != nil {
		t.Error(err)
	}
}

// TestProtocols examines that the user can prevent the connection.
func TestProtocols(t *testing.T) {
	in, err := avformat.OpenInput(newServer(t, nil).Address(), avformat.InputOptions{Hints: map[string]string{"protocol_whitelist": "udp"}})
	if err == nil {
		in.Close()
		t.Fatal("the program connected with a protocol that the user did not permit")
	}
}
