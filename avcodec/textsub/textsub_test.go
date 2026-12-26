// Tests of the codecs for text subtitles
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

package textsub_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	_ "github.com/avsuite-go/ffmpeg/avcodec/captions"
	_ "github.com/avsuite-go/ffmpeg/avcodec/textsub"
	_ "github.com/avsuite-go/ffmpeg/avcodec/timedtext"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/textsub"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/subtest"
)

// decode returns the frames of all packets, and the header with the styles.
//
// Parameters:
//   - tb: the test.
//   - s: the format of the packets.
//   - packets: the packets.
//   - options: the options of the decoder.
func decode(tb testing.TB, s *avformat.Stream, packets []*avcodec.Packet, options map[string]string) (frames []*avutil.Frame, header []byte) {
	tb.Helper()
	descriptor, err := avcodec.FindDecoder(s.ID)
	if err != nil {
		tb.Fatal(err)
	}
	d, err := avcodec.OpenDecoder(descriptor, &s.Parameters, s.TimeBase, avutil.NewOptions(options))
	if err != nil {
		tb.Fatal(err)
	}
	for _, p := range packets {
		if err := d.Decode(p, func(f *avutil.Frame) error {
			frames = append(frames, f.Take())
			return nil
		}); err != nil {
			tb.Fatal(err)
		}
	}
	return frames, d.Parameters().SubtitleHeader
}

// encode returns a file with the frames.
//
// Parameters:
//   - tb: the test.
//   - format: the name of the file format and of the encoder.
//   - header: the header with the styles.
//   - frames: the frames.
func encode(tb testing.TB, format string, header []byte, frames []*avutil.Frame) []byte {
	tb.Helper()
	descriptor, err := avcodec.EncoderByName(format)
	if err != nil {
		tb.Fatal(err)
	}
	e, err := avcodec.OpenEncoder(descriptor, &avcodec.Parameters{Type: avcodec.Subtitle, SubtitleHeader: header}, avutil.Microseconds, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	file := formattest.File{Setup: func(out *avformat.Output) { out.AddStream(*e.Parameters(), avutil.Microseconds) }}
	for _, f := range frames {
		if err := e.Encode(f, func(p *avcodec.Packet) error {
			file.Packets = append(file.Packets, *p.Take())
			return nil
		}); err != nil {
			tb.Fatal(err)
		}
	}
	return formattest.Write(tb, format, file)
}

// TestConversion converts each example to all formats. The directory testdata has the files from the C version, and those of
// this port for the formats that FFmpeg cannot read.
func TestConversion(t *testing.T) {
	for name, demuxer := range subtest.All() {
		in, packets := formattest.Read(t, demuxer, subtest.Load(t, name), nil)
		frames, header := decode(t, in.Streams[0], packets, nil)
		for _, format := range []string{"ass", "srt", "webvtt"} {
			file := filepath.Join("testdata", demuxer+"."+format)
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if got := encode(t, format, header, frames); !bytes.Equal(got, want) {
				t.Errorf("%s:\ngot:\n%s\nwant:\n%s", file, got, want)
			}
		}
	}
}

// TestCharacterSet decodes text that is not UTF-8.
func TestCharacterSet(t *testing.T) {
	for _, test := range []struct{ options, text, want string }{
		{"", "\xCF\xF0\xE8\xE2\xE5\xF2", ""},
		{"sub_charenc=windows-1251", "\xCF\xF0\xE8\xE2\xE5\xF2", "Привет"},
		{"sub_charenc_mode=ignore", "\xCF\xF0", "\xCF\xF0"},
		{"", "Привет", "Привет"},
	} {
		s := avcodec.Parameters{Type: avcodec.Subtitle, ID: avcodec.Text}
		options := map[string]string{}
		if name, value, found := strings.Cut(test.options, "="); found {
			options[name] = value
		}
		descriptor, err := avcodec.FindDecoder(s.ID)
		if err != nil {
			t.Fatal(err)
		}
		d, err := avcodec.OpenDecoder(descriptor, &s, avutil.Rational{Num: 1, Den: 1000}, avutil.NewOptions(options))
		if err != nil {
			t.Fatal(err)
		}
		var got string
		err = d.Decode(&avcodec.Packet{Data: []byte(test.text), PTS: 1500, Duration: 250}, func(f *avutil.Frame) error {
			got = ass.ParseEvent(f.Subtitle.Regions[0].Event).Text
			if f.PTS != 1_500_000 || f.Subtitle.End != 250 {
				t.Errorf("got the time %d and the duration %d", f.PTS, f.Subtitle.End)
			}
			return nil
		})
		if got != test.want || (err != nil) != (test.want == "") {
			t.Errorf("%q with the options %q: got %q and the error %v, want %q", test.text, test.options, got, err, test.want)
		}
	}
	descriptor, err := avcodec.FindDecoder(avcodec.Text)
	if err != nil {
		t.Fatal(err)
	}
	_, err = avcodec.OpenDecoder(descriptor, &avcodec.Parameters{}, avutil.Microseconds, avutil.NewOptions(map[string]string{"sub_charenc": "nosuch"}))
	if !errors.Is(err, avutil.ErrUnsupported) {
		t.Errorf("an unknown character set gives the error %v", err)
	}
}

// TestImages gives an image to the encoders for text.
func TestImages(t *testing.T) {
	for _, name := range []string{"ass", "srt", "text", "webvtt"} {
		descriptor, err := avcodec.EncoderByName(name)
		if err != nil {
			t.Fatal(err)
		}
		e, err := avcodec.OpenEncoder(descriptor, &avcodec.Parameters{SubtitleHeader: ass.NewHeader().Text(true)}, avutil.Microseconds, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		frame := &avutil.Frame{Subtitle: &avutil.Subtitle{Regions: []avutil.SubtitleRegion{{Width: 1, Height: 1, Linesize: 1, Pixels: []byte{0}}}}}
		if err := e.Encode(frame, func(*avcodec.Packet) error { return nil }); !errors.Is(err, ass.ErrOnlyText) {
			t.Errorf("%s: got the error %v", name, err)
		}
	}
}

// FuzzCodecs decodes text from the fuzzer, and encodes the results.
func FuzzCodecs(f *testing.F) {
	names := []string{"ass", "subrip", "webvtt", "text", "pjs", "stl", "subviewer1", "vplayer"}
	for i := range names {
		f.Add(i, []byte("<b>a</b> <font color=\"#ff0000\" size=3>{\\an8\\c&HFF&\\k20\\rDefault}<00:01.500>&amp;|\\N\n"))
		f.Add(i, []byte("0,0,Default,,0,0,0,,{\\b1}a{\\r}{\\fs30\\fnX}"))
	}
	f.Fuzz(func(t *testing.T, codec int, data []byte) {
		descriptor, err := avcodec.FindDecoder(avcodec.ID(names[uint(codec)%uint(len(names))]))
		if err != nil {
			t.Fatal(err)
		}
		d, err := avcodec.OpenDecoder(descriptor, &avcodec.Parameters{Type: avcodec.Subtitle}, avutil.Microseconds, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		var frames []*avutil.Frame
		if d.Decode(&avcodec.Packet{Data: data}, func(f *avutil.Frame) error {
			frames = append(frames, f.Take())
			return nil
		}) != nil {
			return // The text is not UTF-8.
		}
		for _, format := range []string{"ass", "srt", "webvtt"} {
			encode(t, format, d.Parameters().SubtitleHeader, frames)
		}
	})
}

// BenchmarkDecoders measures the decoders with their examples.
func BenchmarkDecoders(b *testing.B) {
	for _, name := range []string{"example.ass", "example.srt", "example.vtt"} {
		b.Run(name, func(b *testing.B) {
			in, packets := formattest.Read(b, subtest.All()[name], subtest.Load(b, name), nil)
			size := 0
			for _, p := range packets {
				size += len(p.Data)
			}
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				decode(b, in.Streams[0], packets, nil)
			}
		})
	}
}

// BenchmarkEncoders measures the encoders and the muxers with the example that has the most markup.
func BenchmarkEncoders(b *testing.B) {
	in, packets := formattest.Read(b, "ass", subtest.Load(b, "example.ass"), nil)
	frames, header := decode(b, in.Streams[0], packets, nil)
	for _, format := range []string{"ass", "srt", "webvtt"} {
		b.Run(format, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				encode(b, format, header, frames)
			}
		})
	}
}
