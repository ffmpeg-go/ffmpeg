// Tests for the codecs for DVD, DVB, Blu-ray and DivX subtitles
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

package bitmapsub_test

import (
	"fmt"
	"hash/adler32"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/bitmapsub"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/elementary"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/textsub"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// clip is a stream of subtitles.
type clip struct {
	avcodec.Parameters
	base    avutil.Rational
	packets []*avcodec.Packet
}

// load reads a file from the directory testdata.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the file.
func load(tb testing.TB, name string) *clip {
	tb.Helper()
	in, err := avformat.OpenInput(filepath.Join("testdata", name), avformat.InputOptions{})
	if err != nil {
		tb.Fatal(err)
	}
	defer in.Close()
	c := &clip{Parameters: in.Streams[0].Parameters, base: in.Streams[0].TimeBase}
	for {
		p := new(avcodec.Packet)
		if in.ReadPacket(p) != nil {
			return c
		}
		c.packets = append(c.packets, p)
	}
}

// open starts a codec.
//
// Parameters:
//   - tb: the test.
//   - err: the error from the search for the codec.
//   - start: starts the codec.
func open[T any](tb testing.TB, err error, start func() (T, error)) T {
	tb.Helper()
	var codec T
	if err == nil {
		codec, err = start()
	}
	if err != nil {
		tb.Fatal(err)
	}
	return codec
}

// decode returns the subtitles of the stream and the format from the decoder. It ignores damaged packets.
//
// Parameters:
//   - tb: the test.
//   - options: the options of the decoder.
func (c *clip) decode(tb testing.TB, options map[string]string) (frames []*avutil.Frame, s *avcodec.Parameters) {
	tb.Helper()
	descriptor, err := avcodec.FindDecoder(c.ID)
	d := open(tb, err, func() (avcodec.Decoder, error) {
		return avcodec.OpenDecoder(descriptor, &c.Parameters, c.base, avutil.NewOptions(options))
	})
	for _, p := range append(c.packets, nil) {
		_ = d.Decode(p, func(f *avutil.Frame) error {
			frames = append(frames, f.Take())
			return nil
		})
	}
	return frames, d.Parameters()
}

// encode makes a stream.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the encoder.
//   - s: the format of the subtitles.
//   - frames: the subtitles.
//   - options: the options of the encoder.
func encode(tb testing.TB, name string, s *avcodec.Parameters, frames []*avutil.Frame, options map[string]string) (*clip, error) {
	tb.Helper()
	descriptor, err := avcodec.EncoderByName(name)
	size := &avcodec.Parameters{Type: avcodec.Subtitle, Width: s.Width, Height: s.Height}
	e := open(tb, err, func() (avcodec.Encoder, error) {
		return avcodec.OpenEncoder(descriptor, size, avutil.Microseconds, avutil.NewOptions(options))
	})
	c := &clip{Parameters: *e.Parameters(), base: avutil.Microseconds}
	for _, f := range frames {
		if len(f.Subtitle.Regions) == 0 {
			continue
		}
		if err := e.Encode(f, func(p *avcodec.Packet) error {
			c.packets = append(c.packets, p.Take())
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// String returns the size and the checksum of each packet.
func (c *clip) String() string {
	var out strings.Builder
	for _, p := range c.packets {
		// The checksum of FFmpeg starts with zero, and that of the standard library starts with one.
		sum := adler32.Checksum(p.Data)
		low, high := (sum&0xFFFF+65520)%65521, (sum>>16+uint32(65521-len(p.Data)%65521))%65521
		fmt.Fprintf(&out, "%d 0x%08x\n", len(p.Data), high<<16|low)
	}
	return out.String()
}

// parseOptions reads a text such as "name=value".
func parseOptions(text string) map[string]string {
	options := map[string]string{}
	if name, value, found := strings.Cut(text, "="); found {
		options[name] = value
	}
	return options
}

// TestPictures converts each file with each encoder. Then it decodes the result, and encodes it with all colors. The file
// pictures.txt has the results of the C version.
func TestPictures(t *testing.T) {
	for section := range strings.SplitSeq(string(formattest.Load(t, "pictures.txt")), "== ") {
		if section == "" {
			continue
		}
		title, want, _ := strings.Cut(section, "\n")
		t.Run(title, func(t *testing.T) {
			words := append(strings.Fields(title), "")
			frames, s := load(t, words[0]).decode(t, nil)
			encoded, err := encode(t, words[1], s, frames, parseOptions(words[2]))
			if err != nil {
				t.Fatal(err)
			}
			frames, s = encoded.decode(t, nil)
			if encoded.ID == avcodec.DVBSubtitle {
				s.Width, s.Height = 0, 0 // The container for the C version does not have the size for these subtitles.
			}
			again, err := encode(t, "dvbsub", s, frames, map[string]string{"min_bpp": "8"})
			if err != nil {
				t.Fatal(err)
			}
			if got := encoded.String() + "decoded:\n" + again.String(); got != want {
				t.Errorf("got\n%swant\n%s", got, want)
			}
		})
	}
}

// TestForced decodes only the subtitles that a player must show.
func TestForced(t *testing.T) {
	c := load(t, "pictures.sup")
	all, _ := c.decode(t, nil)
	forced, _ := c.decode(t, map[string]string{"forced_subs_only": "1"})
	// count returns the number of images that have visible colors.
	count := func(frames []*avutil.Frame) (n int) {
		for _, f := range frames {
			for _, r := range f.Subtitle.Regions {
				if slices.Max(r.Palette) != 0 {
					n++
				}
			}
		}
		return n
	}
	if count(all) != 4 || count(forced) != 1 {
		t.Errorf("got %d images, and %d forced images", count(all), count(forced))
	}
}

// TestIncorrect gives subtitles to the encoders that they cannot write.
func TestIncorrect(t *testing.T) {
	region := avutil.SubtitleRegion{Width: 800, Height: 2, Linesize: 800, Pixels: make([]byte, 1600), Palette: []uint32{0}}
	size := &avcodec.Parameters{Width: 720, Height: 576}
	for _, test := range []struct {
		name, encoder string
		frame         avutil.Frame
	}{
		{"text", "dvbsub", avutil.Frame{Subtitle: &avutil.Subtitle{Regions: []avutil.SubtitleRegion{{Event: "text"}}}}},
		{"text", "dvdsub", avutil.Frame{Subtitle: &avutil.Subtitle{Regions: []avutil.SubtitleRegion{{Event: "text"}}}}},
		{"a wide image", "dvdsub", avutil.Frame{Subtitle: &avutil.Subtitle{Regions: []avutil.SubtitleRegion{region}}}},
		{"a late subtitle", "xsub", avutil.Frame{PTS: 360_000_000_000, Subtitle: &avutil.Subtitle{Regions: []avutil.SubtitleRegion{region}}}},
	} {
		if _, err := encode(t, test.encoder, size, []*avutil.Frame{&test.frame}, nil); err == nil {
			t.Errorf("%s: %s gives no error", test.encoder, test.name)
		}
	}
	descriptor, err := avcodec.EncoderByName("dvbsub")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := avcodec.OpenEncoder(descriptor, size, avutil.Microseconds, avutil.NewOptions(map[string]string{"min_bpp": "5"})); err == nil {
		t.Error("5 bits for a pixel give no error")
	}
}

// encoders contains the names of the encoders.
var encoders = []string{"dvbsub", "dvdsub", "xsub"}

// FuzzPictures decodes packets from the fuzzer and encodes the results.
func FuzzPictures(f *testing.F) {
	ids := []avcodec.ID{avcodec.PGSSubtitle, avcodec.DVDSubtitle, avcodec.DVBSubtitle, "xsub"}
	add := func(c *clip) {
		for i, id := range ids {
			if id == c.ID {
				for _, p := range c.packets {
					f.Add(i, p.Data)
				}
			}
		}
	}
	add(load(f, "pictures.sup"))
	discs := load(f, "pictures.idx")
	add(discs)
	frames, s := discs.decode(f, nil)
	for _, name := range []string{"dvbsub", "xsub"} {
		c, err := encode(f, name, s, frames, nil)
		if err != nil {
			f.Fatal(err)
		}
		add(c)
	}
	f.Fuzz(func(t *testing.T, codec int, data []byte) {
		id := ids[uint(codec)%uint(len(ids))]
		c := &clip{Parameters: avcodec.Parameters{Type: avcodec.Subtitle, ID: id}, base: avutil.Microseconds}
		c.packets = []*avcodec.Packet{{Data: data}, {Data: data[len(data)/2:]}, {Data: data}}
		frames, s := c.decode(t, nil)
		for _, name := range encoders {
			_, _ = encode(t, name, s, frames, nil) // The images can be too large for a packet, but there must be no crash.
		}
	})
}

// BenchmarkDecoders measures the decoders.
func BenchmarkDecoders(b *testing.B) {
	source := load(b, "pictures.idx")
	frames, s := source.decode(b, nil)
	clips := []*clip{load(b, "pictures.sup"), source}
	for _, name := range []string{"dvbsub", "xsub"} {
		c, err := encode(b, name, s, frames, nil)
		if err != nil {
			b.Fatal(err)
		}
		clips = append(clips, c)
	}
	for _, c := range clips {
		b.Run(string(c.ID), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.decode(b, nil)
			}
		})
	}
}

// BenchmarkEncoders measures the encoders.
func BenchmarkEncoders(b *testing.B) {
	frames, s := load(b, "pictures.idx").decode(b, nil)
	for _, name := range encoders {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := encode(b, name, s, frames, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
