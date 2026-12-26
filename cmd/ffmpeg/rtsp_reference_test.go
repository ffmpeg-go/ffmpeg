// Comparison of RTP and RTSP with the C version of FFmpeg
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

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/nettest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/rtsptest"
)

// rtspInput makes a file with H.264-like video and audio for a session of three seconds.
func rtspInput(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "in.mp4")
	reftest.FFmpeg(t, "-f", "lavfi", "-i", "testsrc=s=128x96:r=25:d=3", "-f", "lavfi", "-i", "sine=d=3:r=48000",
		"-c:v", "mpeg4", "-g", "12", "-c:a", "aac", "-bitexact", path)
	return path
}

// contents returns the sizes and the checksums of the packets of a stream in the output of the muxer framemd5.
//
// Parameters:
//   - text: the output.
//   - stream: the number of the stream.
func contents(text []byte, stream int) []string {
	var lines []string
	for line := range strings.Lines(string(text)) {
		if fields := strings.Split(line, ","); fields[0] == fmt.Sprint(stream) {
			lines = append(lines, strings.TrimSpace(fields[4])+" "+strings.TrimSpace(fields[5]))
		}
	}
	return lines
}

// TestRTSPPublishAgainstFFmpeg sends a session from the port to the C program, and from the C program to the port.
func TestRTSPPublishAgainstFFmpeg(t *testing.T) {
	input := rtspInput(t)
	want := reftest.FFmpeg(t, "-i", input, "-c", "copy", "-f", "framemd5", "-")
	for _, transport := range []string{"tcp", "udp"} {
		for direction, programs := range map[string][2]program{"from the port": {port, reftest.Command}, "to the port": {reftest.Command, port}} {
			t.Run(transport+" "+direction, func(t *testing.T) {
				t.Parallel()
				address := fmt.Sprintf("rtsp://127.0.0.1:%d/live", nettest.Port(t, "tcp"))
				out := filepath.Join(t.TempDir(), "out")
				connect(t,
					programs[1](t, "-listen_timeout", "20", "-i", address, "-c", "copy", "-f", "framemd5", out),
					programs[0](t, "-re", "-i", input, "-c", "copy", "-f", "rtsp", "-rtsp_transport", transport, address))
				checkContents(t, out, want)
			})
		}
	}
}

// checkContents compares the packets that a program received. The C program does not send the last packets of some formats, thus they can be
// missing.
//
// Parameters:
//   - t: the test.
//   - path: the file with the output of the muxer framemd5.
//   - want: the packets of the input in the same format.
func checkContents(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for stream := range 2 {
		got, want := contents(got, stream), contents(want, stream)
		const mostMissing = 10
		if len(got) > len(want) || len(got) < len(want)-mostMissing || !slices.Equal(got, want[:len(got)]) {
			t.Errorf("stream %d: got %d packets %v, want %d packets %v", stream, len(got), got, len(want), want)
		}
	}
}

// TestRTPAgainstFFmpeg sends two RTP streams that a description in a file tells.
func TestRTPAgainstFFmpeg(t *testing.T) {
	input := rtspInput(t)
	want := reftest.FFmpeg(t, "-i", input, "-c", "copy", "-f", "framemd5", "-")
	for direction, programs := range map[string][2]program{"from the port": {port, reftest.Command}, "to the port": {reftest.Command, port}} {
		t.Run(direction, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			description, out := filepath.Join(dir, "in.sdp"), filepath.Join(dir, "out")
			first, second := nettest.Port(t, "udp"), nettest.Port(t, "udp")
			args := []string{"-re", "-i", input, "-c", "copy", "-sdp_file", description,
				"-map", "0:v", "-f", "rtp", fmt.Sprintf("rtp://127.0.0.1:%d", first), "-map", "0:a", "-c", "copy", "-f", "rtp", fmt.Sprintf("rtp://127.0.0.1:%d", second)}
			// The receiver needs the description before the streams start.
			if err := programs[0](t, append([]string{"-t", "0.1"}, args...)...).Run(); err != nil {
				t.Fatal(err)
			}
			connect(t, programs[1](t, "-listen_timeout", "2", "-protocol_whitelist", "file,rtp,udp", "-i", description,
				"-c", "copy", "-f", "framemd5", out), programs[0](t, args...))
			checkContents(t, out, want)
		})
	}
}

// TestRTSPPlayAgainstFFmpeg compares the packets that the two programs receive from a server.
func TestRTSPPlayAgainstFFmpeg(t *testing.T) {
	in, err := avformat.OpenInput(rtspInput(t), avformat.InputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var packets []avcodec.Packet
	for {
		var p avcodec.Packet
		if err := in.ReadPacket(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		packets = append(packets, p)
	}
	server := rtsptest.Server{User: "me:secret"}
	server.Record(t, in.Streams, packets)
	rtsptest.Start(t, &server)
	address := strings.Replace(server.Address(), "//", "//me:secret@", 1)
	for _, options := range []string{
		"-rtsp_transport udp", "-rtsp_transport tcp", "-rtsp_transport udp_multicast", "-rtsp_transport http", "-allowed_media_types audio",
		"-ss 1 -rtsp_transport tcp",
	} {
		t.Run(options, func(t *testing.T) {
			// receive returns the packets that a program gets. The programs can read the two streams in a different order.
			receive := func(p program) []byte {
				var log bytes.Buffer
				cmd := p(t, append(strings.Fields(options), "-i", address, "-c", "copy", "-f", "framemd5", "-")...)
				cmd.Stderr = &log
				text, err := cmd.Output()
				if err != nil {
					t.Fatalf("%v: %v\n%s", cmd.Args, err, log.Bytes())
				}
				lines := bytes.Split(text, []byte("\n"))
				slices.SortFunc(lines, bytes.Compare)
				return bytes.Join(lines, []byte("\n"))
			}
			if want, got := receive(reftest.Command), receive(port); !bytes.Equal(got, want) {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
