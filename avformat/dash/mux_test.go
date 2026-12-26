// Tests of the DASH muxer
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

package dash

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/matroska"
	_ "github.com/avsuite-go/ffmpeg/avformat/mov"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// frameRate is the number of frames in a second of the test streams.
const frameRate = 25

// newOutput makes an output with one video stream and one audio stream.
//
// Parameters:
//   - tb: the test.
//   - address: the address of the manifest.
//   - video, audio: the codecs.
//   - options: the options of the muxer.
func newOutput(tb testing.TB, address string, video, audio avcodec.ID, options map[string]string) (*avformat.Output, error) {
	tb.Helper()
	format, err := avformat.MuxerByName("dash")
	if err != nil {
		tb.Fatal(err)
	}
	out := avformat.NewOutput(nil, format)
	out.Address, out.BitExact = address, true
	base := avutil.Rational{Num: 1, Den: frameRate}
	v := avcodec.Parameters{Type: avcodec.Video, ID: video, Width: 64, Height: 48, BitRate: 100_000}
	a := avcodec.Parameters{Type: avcodec.Audio, ID: audio, SampleRate: 48000, Layout: avutil.DefaultLayout(2), FrameSize: 1920}
	out.AddStream(v, base).AverageRate = base.Inverse()
	out.AddStream(a, base)
	return out, out.WriteHeader(options)
}

// writeFrames writes frames to both streams. Each video stream has a key frame every second.
//
// Parameters:
//   - out: the output.
//   - count: the number of frames.
//   - data: the contents of each frame.
func writeFrames(out *avformat.Output, count int, data []byte) error {
	for i := range count * 2 {
		time := int64(i / 2)
		p := avcodec.Packet{Stream: i % 2, PTS: time, DTS: time, Duration: 1, Data: data, Key: i%2 == 1 || time%frameRate == 0}
		p.Rescale(avutil.Rational{Num: 1, Den: frameRate}, out.Streams[p.Stream].TimeBase)
		if err := out.WritePacket(&p); err != nil {
			return err
		}
	}
	return out.Close()
}

// TestTemplate examines the names of the files.
func TestTemplate(t *testing.T) {
	values := &fields{"1", 42, 64000, -5}
	for template, want := range map[string]string{
		"a.m4s": "a.m4s",
		"$RepresentationID$-$Number$-$Bandwidth$": "1-42-64000",
		"$Number%05d$$Time$$$":                    "00042-5$",
		"$Time%04d$ $Number%01d$":                 "-005 42",
		"$Foo$Number$ $Number%5d$ $Number%05x$ $": "$Foo42 $Number%5d$ $Number%05x$ $",
		"$RepresentationID%02d$":                  "$RepresentationID%02d$",
	} {
		if got := fill(template, values); got != want {
			t.Errorf("%q: got %q, want %q", template, got, want)
		}
	}
}

// TestUpload sends a live stream to a web server. The server gets the manifest at the start of each segment, and it deletes
// the old segments.
func TestUpload(t *testing.T) {
	r := formattest.Receive(t)
	out, err := newOutput(t, r.URL+"/live.mpd", avcodec.MPEG4, avcodec.MP3, map[string]string{
		"seg_duration": "1", "window_size": "2", "extra_window_size": "1", "streaming": "1", "http_persistent": "1", "lhls": "1",
		"strict": "experimental", "ldash": "1", "utc_timing_url": "http://localhost/time", "target_latency": "3",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFrames(out, 5*frameRate, []byte("frame")); err != nil {
		t.Fatal(err)
	}
	want := "chunk-stream0-00003.m4s chunk-stream0-00004.m4s chunk-stream0-00005.m4s chunk-stream1-00003.m4s chunk-stream1-00004.m4s " +
		"chunk-stream1-00005.m4s init-stream0.m4s init-stream1.m4s live.mpd master.m3u8 media_0.m3u8 media_1.m3u8"
	if got := r.Names(); got != want {
		t.Errorf("the files are %s, want %s", got, want)
	}
	if manifest := r.File("live.mpd"); !strings.Contains(manifest, `mediaPresentationDuration="PT5.0S"`) ||
		!strings.Contains(manifest, `startNumber="4"`) {
		t.Errorf("the manifest is not correct:\n%s", manifest)
	}
	if r.Connections() > 6 {
		t.Errorf("the program used %d connections", r.Connections())
	}
}

// TestUploadErrors examines the operation with a server that rejects all files.
func TestUploadErrors(t *testing.T) {
	r := formattest.Receive(t)
	r.Fail(1 << 30)
	for _, ignore := range []string{"0", "1"} {
		out, err := newOutput(t, r.URL+"/live.mpd", avcodec.MPEG4, avcodec.MP3, map[string]string{"ignore_io_errors": ignore, "seg_duration": "1"})
		if err == nil {
			err = writeFrames(out, 2*frameRate, []byte("frame"))
		}
		if (err == nil) != (ignore == "1") {
			t.Errorf("ignore_io_errors %s: the error is %v", ignore, err)
		}
	}
}

// TestWebM writes segments in the format WebM. FFmpeg uses random numbers in these files, thus a comparison is not possible.
func TestWebM(t *testing.T) {
	t.Chdir(t.TempDir())
	out, err := newOutput(t, "o.mpd", avcodec.VP8, avcodec.Opus, map[string]string{"seg_duration": "1", "streaming": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFrames(out, 3*frameRate, []byte("frame")); err != nil {
		t.Fatal(err)
	}
	const header, cluster = "\x1A\x45\xDF\xA3", "\x1F\x43\xB6\x75"
	for stream := range 2 {
		data, err := os.ReadFile(fmt.Sprintf("init-stream%d.webm", stream))
		if err != nil || !bytes.HasPrefix(data, []byte(header)) {
			t.Errorf("the header of stream %d is not correct: %v", stream, err)
		}
		for number := 1; number <= 3; number++ {
			data, err := os.ReadFile(fmt.Sprintf("chunk-stream%d-%05d.webm", stream, number))
			// As in FFmpeg, the last audio frame of a segment is in the next segment.
			frames := bytes.Count(data, []byte("frame"))
			if err != nil || !bytes.HasPrefix(data, []byte(cluster)) || frames != frameRate && (stream == 0 || frames < frameRate-1) {
				t.Errorf("segment %d of stream %d is not correct: %v", number, stream, err)
			}
		}
	}
}

// TestGroupErrors examines incorrect adaptation sets.
func TestGroupErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, sets := range []string{
		"streams=0,1", "id=2,streams=0", "id=x,streams=0", "id=0,streams=0", "id=0,streams=0,1", "id=0,streams=0,0", "id=0,streams=7",
		"id=0,foo=1,streams=0", "id=0,descriptor=<a/>", "id=0,descriptor=a,streams=0", "id=0,frag_type=x,streams=0",
		"id=0,seg_duration=x,streams=0", "id=0,trick_id=-1,streams=0", "id=0,trick_id=5,streams=0 id=1,streams=1",
	} {
		if _, err := newOutput(t, "o.mpd", avcodec.MPEG4, avcodec.MP3, map[string]string{"adaptation_sets": sets}); err == nil {
			t.Errorf("%q: there is no error", sets)
		}
	}
}

// BenchmarkMux writes one minute of a stream with segments of 1 MB.
func BenchmarkMux(b *testing.B) {
	const size, count = 1 << 14, 60 * frameRate
	data := bytes.Repeat([]byte("data"), size/4)
	for _, streaming := range []string{"0", "1"} {
		b.Run("streaming "+streaming, func(b *testing.B) {
			address := filepath.Join(b.TempDir(), "o.mpd")
			b.SetBytes(2 * size * count)
			for b.Loop() {
				out, err := newOutput(b, address, avcodec.MPEG4, avcodec.MP3, map[string]string{
					"seg_duration": "2", "window_size": "5", "streaming": streaming,
				})
				if err != nil {
					b.Fatal(err)
				}
				if err := writeFrames(out, count, data); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
