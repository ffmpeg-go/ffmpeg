// Tests for Matroska and WebM files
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

package matroska_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/matroska"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

var milliseconds = avutil.Rational{Num: 1, Den: 1000}

// movie returns a file with one VP8 stream, one PCM stream and one subtitle stream.
//
// Parameters:
//   - pictures: the number of pictures.
//   - options: the options of the muxer.
func movie(pictures int, options ...string) formattest.File {
	noise := testmedia.Noise(3000)
	f := formattest.File{
		Options: map[string]string{},
		Setup: func(out *avformat.Output) {
			out.Metadata.Set("title", "A title")
			s := out.AddStream(avcodec.Parameters{
				Type: avcodec.Video, ID: avcodec.VP8, Width: 64, Height: 48, FrameRate: avutil.Rational{Num: 25, Den: 1},
			}, milliseconds)
			s.Metadata.Set("language", "ger")
			out.AddStream(avcodec.Parameters{
				Type: avcodec.Audio, ID: "pcm_s16le", SampleRate: 8000, Layout: avutil.Mono, SampleFormat: avutil.SampleS16,
				BitsPerCodedSample: 16, BlockAlign: 2,
			}, milliseconds)
			out.AddStream(avcodec.Parameters{Type: avcodec.Subtitle, ID: avcodec.SubRip}, milliseconds)
			out.AddChapter(1, milliseconds, 100, 200, "A chapter")
		},
	}
	for _, option := range options {
		name, value, _ := strings.Cut(option, "=")
		f.Options[name] = value
	}
	f.Packets = formattest.Packets(0, pictures, 40, func(i int) ([]byte, bool) {
		// The lowest bit of the first byte is zero for a key frame. The next bits show that the program can show the picture.
		if i%10 == 0 {
			return append([]byte{0x10, 0, 0, 0x9d, 0x01, 0x2a, 64, 0, 48, 0}, noise...), true
		}
		return append([]byte{0x11}, noise[:200+i%100]...), false
	})
	f.Packets = append(f.Packets, formattest.Packets(1, pictures, 40, func(i int) ([]byte, bool) { return noise[i%100:][:640], true })...)
	f.Packets = append(f.Packets, formattest.Packets(2, pictures/10, 400, func(i int) ([]byte, bool) {
		return []byte("Text " + strconv.Itoa(i)), true
	})...)
	return f
}

// TestRoundTrip writes files and reads them again.
func TestRoundTrip(t *testing.T) {
	for _, options := range [][]string{
		nil, {"live=1"}, {"write_crc32=0"}, {"cues_to_front=1"}, {"reserve_index_space=2000"}, {"cluster_time_limit=100"},
	} {
		t.Run(strings.Join(options, " "), func(t *testing.T) {
			file := movie(60, options...)
			in, packets := formattest.Read(t, "", formattest.Write(t, "matroska", file), nil)
			title, _ := in.Metadata.Get("title")
			language, _ := in.Streams[0].Metadata.Get("language")
			if title != "A title" || language != "ger" || len(in.Chapters) != 1 || in.Chapters[0].End != 200*1e6 {
				t.Errorf("got the title %q, the language %q and the chapters %+v", title, language, in.Chapters)
			}
			if len(packets) != len(file.Packets) {
				t.Fatalf("got %d packets, want %d", len(packets), len(file.Packets))
			}
			// The packets of the streams have a different order in the file.
			slices.SortStableFunc(packets, func(a, b *avcodec.Packet) int { return a.Stream - b.Stream })
			for i, want := range file.Packets {
				got := packets[i]
				if got.PTS != want.PTS || got.Key != want.Key || !bytes.Equal(got.Data, want.Data) {
					t.Errorf("stream %d, time %d: got %d bytes at %d", want.Stream, want.PTS, len(got.Data), got.PTS)
				}
			}
		})
	}
}

// TestDolbyVision makes sure that the two layers of a Dolby Vision video become a group.
func TestDolbyVision(t *testing.T) {
	file := formattest.File{Setup: func(out *avformat.Output) {
		for i := range 2 {
			s := out.AddStream(avcodec.Parameters{
				Type: avcodec.Video, ID: avcodec.HEVC, Width: 64 >> i, Height: 48 >> i, Extradata: append([]byte{1}, make([]byte, 22)...),
			}, avutil.Rational{Num: 1, Den: 1000})
			if i == 1 {
				config := avcodec.DolbyVision{Major: 1, Profile: 7, Level: 1, HasRPU: 1, HasEnhancement: 1}
				s.SideData.Set(avcodec.SideDolbyVision, avcodec.PackSideData(config))
			}
		}
	}}
	for i := range 2 {
		file.Packets = append(file.Packets, avcodec.Packet{Stream: i, Data: []byte{0, 0, 0, 2, 0x26, 1}, Key: true})
	}
	in, _ := formattest.Read(t, "matroska", formattest.Write(t, "matroska", file), nil)
	const want = "0 Dolby Vision (Split base and enhancement layer) {Kind:1 Enhancement:1 Width:64 Height:48}, disposition 0, entries 0 0\n"
	if got := formattest.DescribeGroups(in); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
}

// TestSeek goes to a time and reads the next key frame. A live file has no index, thus the demuxer must look for the frame.
func TestSeek(t *testing.T) {
	for _, options := range [][]string{nil, {"live=1"}} {
		in, _ := formattest.Read(t, "matroska", formattest.Write(t, "matroska", movie(100, options...)), nil)
		for _, c := range []struct{ time, want int64 }{{2100, 2000}, {100, 0}, {3600, 3600}} {
			if err := in.Seek(in.Streams[0], c.time, avformat.SeekBackward); err != nil {
				t.Fatal(err)
			}
			var p avcodec.Packet
			for {
				if err := in.ReadPacket(&p); err != nil {
					t.Fatal(err)
				}
				if p.Stream == 0 {
					break
				}
				p.Release()
			}
			if p.PTS != c.want || !p.Key {
				t.Errorf("%v: a seek to %d gives the frame at %d, want %d", options, c.time, p.PTS, c.want)
			}
		}
	}
}

// TestWebM examines the codecs that a WebM file can have.
func TestWebM(t *testing.T) {
	format, err := avformat.MuxerByName("webm")
	if err != nil {
		t.Fatal(err)
	}
	out := avformat.NewOutput(&testmedia.Memory{}, format)
	movie(1).Setup(out)
	if err := out.WriteHeader(nil); err == nil {
		t.Error("a WebM file can have PCM audio")
	}
}

// TestManifest writes a manifest for a WebM file.
func TestManifest(t *testing.T) {
	video := movie(30, "dash=1")
	setup := video.Setup
	video.Setup = func(out *avformat.Output) {
		setup(out)
		out.Streams, out.Chapters = out.Streams[:1], nil
	}
	video.Packets = video.Packets[:30]
	data := formattest.Write(t, "webm", video)
	in, _ := formattest.Read(t, "webm_dash_manifest", data, nil)
	manifest := formattest.File{
		Options: map[string]string{"adaptation_sets": "id=0,streams=0"},
		Setup: func(out *avformat.Output) {
			s := out.AddStream(in.Streams[0].Parameters, in.Streams[0].TimeBase)
			s.Metadata.Merge(&in.Streams[0].Metadata)
			s.Metadata.Set("webm_dash_manifest_file_name", "a&b.webm")
		},
	}
	text := string(formattest.Write(t, "webm_dash_manifest", manifest))
	for _, want := range []string{
		`mediaPresentationDuration="PT1.2S"`, `<AdaptationSet id="0" mimeType="video/webm" codecs="vp8" lang="ger" width="64" height="48"`,
		`subsegmentStartsWithSAP="1"`, "<BaseURL>a&amp;b.webm</BaseURL>", "</MPD>\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the manifest has no text %s:\n%s", want, text)
		}
	}
	format, _ := avformat.MuxerByName("webm_dash_manifest")
	for _, sets := range []string{"", "id=0", "id=0,streams=1", "id=0,streams=", "streams=0", "id=0123456789,streams=0", "id=0,streams=0,x"} {
		out := avformat.NewOutput(&testmedia.Memory{}, format)
		manifest.Setup(out)
		if err := out.WriteHeader(map[string]string{"adaptation_sets": sets}); err == nil {
			t.Errorf("the option %q is correct", sets)
		}
	}
}

// TestChunks writes a stream to several files, and puts these files together to one correct file.
func TestChunks(t *testing.T) {
	directory := t.TempDir()
	format, err := avformat.MuxerByName("webm_chunk")
	if err != nil {
		t.Fatal(err)
	}
	out := avformat.NewOutput(nil, format)
	out.Address = filepath.Join(directory, "a_%d.chk")
	file := movie(30)
	file.Setup(out)
	out.Streams, out.Chapters = out.Streams[:1], nil
	header := filepath.Join(directory, "a.hdr")
	if err := out.WriteHeader(map[string]string{"header": header, "chunk_start_index": "4"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range file.Packets[:30] {
		if err := out.WritePacket(&p); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	var all []byte
	for _, name := range []string{"a.hdr", "a_4.chk", "a_5.chk", "a_6.chk"} {
		part, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, part...)
	}
	if _, packets := formattest.Read(t, "", all, nil); len(packets) != 30 {
		t.Errorf("got %d packets", len(packets))
	}
}

// TestDamagedFiles reads files with errors.
func TestDamagedFiles(t *testing.T) {
	formattest.Damage(t, "matroska", formattest.Write(t, "matroska", movie(20)), nil)
	formattest.Damage(t, "matroska", formattest.Write(t, "matroska", movie(20, "live=1")), nil)
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "matroska", nil, formattest.Write(f, "matroska", movie(3)), formattest.Write(f, "matroska", movie(3, "live=1")))
}

func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "matroska", formattest.Write(b, "matroska", movie(2000)))
}

func BenchmarkWrite(b *testing.B) { formattest.BenchmarkWrite(b, "matroska", movie(2000)) }

// TestTimestamps writes the list of the times of the packets.
func TestTimestamps(t *testing.T) {
	got := formattest.Write(t, "mkvtimestamp_v2", formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.VP8, Width: 16, Height: 16}, avutil.Rational{Num: 1, Den: 25})
		},
		Packets: formattest.Packets(0, 3, 1, func(int) ([]byte, bool) { return []byte{0}, true }),
	})
	if want := "# timecode format v2\n0\n40\n80\n"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
