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
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
	"github.com/avsuite-go/ffmpeg/avutil"
	_ "github.com/avsuite-go/ffmpeg/internal/components"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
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

// recorder is a resource that keeps the RTP packets.
type recorder struct {
	avformat.NotSeekable
	packets [][]byte
}

func (*recorder) Read([]byte) (int, error) { return 0, io.EOF }
func (*recorder) MaxPacketSize() int       { return 1200 }
func (*recorder) Close() error             { return nil }
func (r *recorder) Write(p []byte) (int, error) {
	if !rtp.IsReport(p) {
		r.packets = append(r.packets, bytes.Clone(p))
	}
	return len(p), nil
}

// newServer starts a server for the streams of [session]. The server can be nil.
func newServer(tb testing.TB, s *rtsptest.Server) *rtsptest.Server {
	tb.Helper()
	if s == nil {
		s = new(rtsptest.Server)
	}
	format, err := avformat.MuxerByName("rtp")
	if err != nil {
		tb.Fatal(err)
	}
	file := session()
	var outputs []*avformat.Output
	var recorders []*recorder
	for i := range file.Streams {
		r := new(recorder)
		out := avformat.NewOutput(r, format)
		out.AddStream(file.Streams[i].Parameters, file.Streams[i].TimeBase).Code = 96 + i
		if err := out.WriteHeader(map[string]string{}); err != nil {
			tb.Fatal(err)
		}
		outputs, recorders = append(outputs, out), append(recorders, r)
	}
	if s.Description, err = rtp.DescribeAt(context.Background(), "rtsp://127.0.0.1", "test", outputs); err != nil {
		tb.Fatal(err)
	}
	for i := range file.Packets {
		p := &file.Packets[i]
		out := outputs[p.Stream]
		p.Rescale(file.Streams[p.Stream].TimeBase, out.Streams[0].TimeBase)
		p.Stream = 0
		if err := out.WritePacket(p); err != nil {
			tb.Fatal(err)
		}
	}
	for i, r := range recorders {
		outputs[i].Close()
		s.Tracks = append(s.Tracks, rtsptest.Track{Rate: outputs[i].Streams[0].TimeBase.Den, Packets: r.packets})
	}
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
	for i, options := range []map[string]string{
		{"rtsp_transport": "tcp"}, {"rtsp_transport": "udp"}, {}, {"rtsp_flags": "prefer_tcp"},
	} {
		t.Run(fmt.Sprint(options), func(t *testing.T) {
			t.Parallel()
			address := fmt.Sprintf("rtsp://127.0.0.1:%d/live", 18554+i)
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
	format, err := avformat.MuxerByName("rtsp")
	if err != nil {
		return err
	}
	file := session()
	var out *avformat.Output
	for range 50 {
		out = avformat.NewOutput(nil, format)
		out.Address = address
		for i := range file.Streams {
			out.AddStream(file.Streams[i].Parameters, file.Streams[i].TimeBase)
		}
		if err = out.WriteHeader(options); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	for i := range file.Packets {
		p := &file.Packets[i]
		p.Rescale(file.Streams[p.Stream].TimeBase, out.Streams[p.Stream].TimeBase)
		if err := out.WritePacket(p); err != nil {
			return err
		}
	}
	return out.Close()
}

// TestProtocols examines that the user can prevent the connection.
func TestProtocols(t *testing.T) {
	in, err := avformat.OpenInput(newServer(t, nil).Address(), avformat.InputOptions{Hints: map[string]string{"protocol_whitelist": "udp"}})
	if err == nil {
		in.Close()
		t.Fatal("the program connected with a protocol that the user did not permit")
	}
}
