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

package image2_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/pictureparse"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/gif"
	_ "github.com/avsuite-go/ffmpeg/avformat/image2"
)

// files lists the files in testdata. Each file contains three pictures with 16x12 pixels, one after the other. FFmpeg made
// the pictures.
var files = strings.Fields("joined.bmp joined.dpx joined.hdr joined.j2k joined.jls joined.pbm " +
	"joined.pcx joined.pgm joined.pgmyuv joined.phm joined.png joined.ppm joined.qoi joined.ras joined.sgi joined.tif " +
	"joined.xbm joined.xwd")

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) {
	formattest.CheckFiles(t, "", files...)
	// The demuxer does not find this format from the contents.
	formattest.CheckFiles(t, "pam_pipe", "joined.pam")
}

// TestProbe finds the format of pictures from their first bytes. Each line of the file has a name, the format that FFmpeg finds
// and the bytes. A script made them.
func TestProbe(t *testing.T) {
	for line := range strings.Lines(string(formattest.Load(t, "starts.txt"))) {
		fields := strings.Fields(line)
		data, err := base64.StdEncoding.DecodeString(fields[2])
		if err != nil {
			t.Fatal(err)
		}
		got := "none"
		if in, err := avformat.NewInput(avformat.NewMemoryResource(data), "", avformat.InputOptions{HeaderOnly: true}); err == nil {
			got = in.Format.Name
		}
		if got != fields[1] {
			t.Errorf("%s: got the format %s, want %s", fields[0], got, fields[1])
		}
	}
}

// TestSeek goes to a picture of a sequence.
func TestSeek(t *testing.T) {
	dir, want := folder(t)
	for _, options := range []map[string]string{nil, {"loop": "1"}} {
		o := avformat.InputOptions{Private: options}
		o.Format, _ = avformat.DemuxerByName("image2")
		in, err := avformat.OpenInput(filepath.Join(dir, "%03d.png"), o)
		if err != nil {
			t.Fatal(err)
		}
		if err := in.Seek(in.Streams[0], 1, avformat.SeekBackward); err != nil {
			t.Fatal(err)
		}
		if p := formattest.Next(t, in); p.PTS != 1 || !bytes.Equal(p.Data, want[1].Data) {
			t.Errorf("%v: got the picture at %d", options, p.PTS)
		}
		if err := in.Seek(in.Streams[0], 100, avformat.SeekBackward); (err == nil) != (options != nil) {
			t.Errorf("%v: a time after the end gives %v", options, err)
		}
		in.Close()
	}
}

// pictures returns the three pictures of a file.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the file.
func pictures(tb testing.TB, name string) (*avformat.Input, []*avcodec.Packet) {
	in, packets := formattest.Read(tb, "", formattest.Load(tb, name), nil)
	if len(packets) != 3 {
		tb.Fatalf("got %d pictures, want 3", len(packets))
	}
	return in, packets
}

// folder makes a directory with the files 003.png, 004.png and 005.png.
//
// Parameters:
//   - tb: the test.
func folder(tb testing.TB) (dir string, packets []*avcodec.Packet) {
	dir = tb.TempDir()
	_, packets = pictures(tb, "joined.png")
	for i, p := range packets {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.png", i+3)), p.Data, 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	return dir, packets
}

// readAddress returns the packets at an address. It reads no more than 10 packets.
//
// Parameters:
//   - t: the test.
//   - address: the address, which can be a pattern.
//   - options: the options of the demuxer.
func readAddress(t *testing.T, address string, options map[string]string) (*avformat.Input, []avcodec.Packet) {
	t.Helper()
	o := avformat.InputOptions{Private: options}
	if len(options) > 0 {
		o.Format, _ = avformat.DemuxerByName("image2")
	}
	in, err := avformat.OpenInput(address, o)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var packets []avcodec.Packet
	for range 10 {
		var p avcodec.Packet
		if in.ReadPacket(&p) != nil {
			break
		}
		packets = append(packets, *p.Share())
	}
	return in, packets
}

// TestSequence reads files with a number in their names, and files that agree with a pattern of the shell.
func TestSequence(t *testing.T) {
	dir, want := folder(t)
	for _, c := range []struct {
		pattern string
		options map[string]string
		first   int // The first picture in the result.
		count   int
	}{
		{"%03d.png", nil, 0, 3},
		{"%03d.png", map[string]string{"start_number": "4"}, 1, 2},
		{"%03d.png", map[string]string{"loop": "1"}, 0, 10},
		{"*.png", map[string]string{"pattern_type": "glob"}, 0, 3},
		{"00[!34].png", map[string]string{"pattern_type": "glob"}, 2, 1},
		{"00{4,5}.png", map[string]string{"pattern_type": "glob"}, 1, 2},
		{"004.png", nil, 1, 1},
		{"005.png", map[string]string{"pattern_type": "none"}, 2, 1},
	} {
		in, got := readAddress(t, filepath.Join(dir, c.pattern), c.options)
		if len(got) != c.count {
			t.Errorf("%s %v: got %d pictures, want %d", c.pattern, c.options, len(got), c.count)
			continue
		}
		for i, p := range got {
			if !bytes.Equal(p.Data, want[(c.first+i)%len(want)].Data) || p.PTS != int64(i) || !p.Key {
				t.Errorf("%s %v: the picture %d is different", c.pattern, c.options, i)
			}
		}
		if s := in.Streams[0]; s.ID != "png" || s.TimeBase.String() != "1/25" {
			t.Errorf("%s %v: got the codec %s and the time base %v", c.pattern, c.options, s.ID, s.TimeBase)
		}
	}
}

// TestSequenceErrors examines the addresses that have no files.
func TestSequenceErrors(t *testing.T) {
	dir, _ := folder(t)
	for pattern, options := range map[string]map[string]string{
		"%02d.png": nil,
		"%d.png":   {"start_number": "50"},
		"%03d.png": {"start_number_range": "0"},
		"*.png":    nil, // Only the option pattern_type permits this.
		"x*.png":   {"pattern_type": "glob"},
		"004.png":  {"pattern_type": "5"},
	} {
		o := avformat.InputOptions{Private: options}
		if options != nil {
			o.Format, _ = avformat.DemuxerByName("image2")
		}
		if in, err := avformat.OpenInput(filepath.Join(dir, pattern), o); err == nil {
			if err := in.ReadPacket(&avcodec.Packet{}); err == nil {
				t.Errorf("%s %v: there is no error", pattern, options)
			}
		}
	}
}

// TestFileProperties examines the times and the names of the files in the packets.
func TestFileProperties(t *testing.T) {
	dir, _ := folder(t)
	changed := time.Unix(1_000_000_000, 250_000_000)
	for i := range 3 {
		if err := os.Chtimes(filepath.Join(dir, fmt.Sprintf("%03d.png", i+3)), changed, changed.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	pattern := filepath.Join(dir, "%03d.png")
	for clock, want := range map[string]int64{"sec": 1_000_000_001, "ns": 1_000_000_001_250_000_000} {
		_, packets := readAddress(t, pattern, map[string]string{"ts_from_file": clock, "export_path_metadata": "1"})
		if len(packets) != 3 || packets[1].PTS != want {
			t.Fatalf("%s: got the packets %v", clock, packets)
		}
		if names := string(packets[1].SideData.Get(avcodec.SideStrings)); !strings.Contains(names, "source_basename\x00004.png\x00") {
			t.Errorf("got the names %q", names)
		}
	}
}

// TestFrameSize reads a file in blocks with an equal size.
func TestFrameSize(t *testing.T) {
	data := formattest.Load(t, "joined.png")
	_, packets := formattest.Read(t, "image2pipe", data, map[string]string{"frame_size": "100", "framerate": "10"})
	size := 0
	for _, p := range packets {
		size += len(p.Data)
	}
	if size != len(data) {
		t.Errorf("got %d bytes, want %d", size, len(data))
	}
}

// writeAddress writes pictures with the muxer image2.
//
// Parameters:
//   - address: the address, which can be a pattern.
//   - in: the input that has the stream.
//   - packets: the pictures.
//   - options: the options of the muxer.
func writeAddress(address string, in *avformat.Input, packets []*avcodec.Packet, options map[string]string) error {
	format, err := avformat.MuxerByName("image2")
	if err != nil {
		return err
	}
	out := avformat.NewOutput(nil, format)
	out.Address = address
	out.Metadata.Set("creation_time", "2001-02-03T04:05:06Z")
	s := out.AddStream(in.Streams[0].Parameters, in.Streams[0].TimeBase)
	if err := out.WriteHeader(options); err != nil {
		return err
	}
	for i, p := range packets {
		copied := p.Share()
		copied.PTS, copied.DTS, copied.Stream = int64(i*10), int64(i*10), 0
		copied.Rescale(avutil.Rational{Num: 1, Den: 25}, s.TimeBase)
		if err := out.WritePacket(copied); err != nil {
			return err
		}
	}
	return out.Finish()
}

// TestWrite writes one file for each picture.
func TestWrite(t *testing.T) {
	in, packets := pictures(t, "joined.png")
	for _, c := range []struct {
		pattern string
		options map[string]string
		names   string // The names of the files.
		last    bool   // True if the only file has the last picture.
	}{
		{"%d.png", nil, "1.png 2.png 3.png", false},
		{"a%02d.png", map[string]string{"start_number": "9"}, "a09.png a10.png a11.png", false},
		{"one.png", map[string]string{"update": "1"}, "one.png", true},
		{"%d.png", map[string]string{"frame_pts": "1"}, "0.png 10.png 20.png", false},
		{"%d.png", map[string]string{"atomic_writing": "1"}, "1.png 2.png 3.png", false},
	} {
		dir := t.TempDir()
		if err := writeAddress(filepath.Join(dir, c.pattern), in, packets, c.options); err != nil {
			t.Errorf("%s %v: %v", c.pattern, c.options, err)
			continue
		}
		var names []string
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if got := strings.Join(names, " "); got != c.names {
			t.Errorf("%s %v: got the files %s, want %s", c.pattern, c.options, got, c.names)
			continue
		}
		last := packets[2].Data
		got, _ := os.ReadFile(filepath.Join(dir, names[len(names)-1]))
		if !bytes.Equal(got, last) {
			t.Errorf("%s %v: the last picture is different", c.pattern, c.options)
		}
	}
}

// TestWriteTime sets the time of the files.
func TestWriteTime(t *testing.T) {
	in, packets := pictures(t, "joined.png")
	dir := t.TempDir()
	if err := writeAddress(filepath.Join(dir, "%d.png"), in, packets, map[string]string{"update_filemtime": "1"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "3.png"))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2001, 2, 3, 4, 5, 6, 800_000_000, time.UTC); !info.ModTime().Equal(want) {
		t.Errorf("got the time %v, want %v", info.ModTime(), want)
	}
	name := filepath.Join(dir, "%Y.png")
	if err := writeAddress(name, in, packets[:1], map[string]string{"strftime": "1"}); err != nil {
		t.Fatal(err)
	}
	if found, _ := filepath.Glob(filepath.Join(dir, "2[0-9][0-9][0-9].png")); len(found) != 1 {
		t.Errorf("there is no file with the year in its name")
	}
}

// TestWriteErrors examines that the muxer does not write two pictures to one file.
func TestWriteErrors(t *testing.T) {
	in, packets := pictures(t, "joined.png")
	if writeAddress(filepath.Join(t.TempDir(), "one.png"), in, packets, nil) == nil {
		t.Error("the muxer wrote more than one picture to a file")
	}
	if writeAddress(filepath.Join(t.TempDir(), "missing", "%d.png"), in, packets, nil) == nil {
		t.Error("the muxer wrote to a directory that does not exist")
	}
}

// TestPlanes writes and reads a raw picture with one file for each plane.
func TestPlanes(t *testing.T) {
	dir := t.TempDir()
	picture := make([]byte, 16*12*3/2)
	for i := range picture {
		picture[i] = byte(i)
	}
	in := &avformat.Input{Streams: []*avformat.Stream{{
		Parameters: avcodec.Parameters{Type: avcodec.Video, ID: avcodec.RawVideo, Width: 16, Height: 12, PixelFormat: avutil.PixelFormatYUV420P},
		TimeBase:   avutil.Rational{Num: 1, Den: 25},
	}}}
	packet := &avcodec.Packet{Duration: 1}
	packet.SetBuffer(nil, picture)
	if err := writeAddress(filepath.Join(dir, "p%d.Y"), in, []*avcodec.Packet{packet}, nil); err != nil {
		t.Fatal(err)
	}
	for name, size := range map[string]int64{"p1.Y": 192, "p1.U": 48, "p1.V": 48} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Size() != size {
			t.Errorf("the file %s does not have %d bytes: %v", name, size, err)
		}
	}
	options := map[string]string{"video_size": "16x12", "pixel_format": "yuv420p"}
	if _, got := readAddress(t, filepath.Join(dir, "p%d.Y"), options); len(got) != 1 || !bytes.Equal(got[0].Data, picture) {
		t.Errorf("got %d different pictures", len(got))
	}
	// Without options, the size of the file gives the dimensions.
	if err := os.WriteFile(filepath.Join(dir, "large.raw"), make([]byte, 352*288), 0o644); err != nil {
		t.Fatal(err)
	}
	in, _ = readAddress(t, filepath.Join(dir, "large.raw"), map[string]string{"pixel_format": "gray"})
	if s := in.Streams[0]; s.ID != avcodec.RawVideo || s.Width != 352 || s.Height != 288 {
		t.Errorf("got the codec %s and the dimensions %dx%d", s.ID, s.Width, s.Height)
	}
}

// TestContainer examines that each GIF picture becomes a complete file.
func TestContainer(t *testing.T) {
	in, packets := formattest.Read(t, "gif", formattest.Load(t, filepath.Join("..", "..", "gif", "testdata", "loop.gif")), nil)
	dir := t.TempDir()
	if err := writeAddress(filepath.Join(dir, "%d.gif"), in, packets[:1], nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "1.gif"))
	if err != nil || !bytes.HasPrefix(got, []byte("GIF89a")) || got[len(got)-1] != ';' {
		t.Errorf("the file is not complete: %q, %v", got, err)
	}
}

// FuzzDemuxer reads files that the fuzzer makes. The demuxer finds the codec from the contents.
func FuzzDemuxer(f *testing.F) {
	var seeds [][]byte
	for _, name := range files {
		seeds = append(seeds, formattest.Load(f, name))
	}
	formattest.Fuzz(f, "image2pipe", nil, seeds...)
}

// BenchmarkRead measures the speed of the demuxer and the parser.
func BenchmarkRead(b *testing.B) {
	for _, name := range files {
		b.Run(strings.TrimPrefix(name, "joined."), func(b *testing.B) {
			formattest.BenchmarkRead(b, "image2pipe", bytes.Repeat(formattest.Load(b, name), 100))
		})
	}
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := pictures(b, "joined.png")
	formattest.BenchmarkWrite(b, "image2pipe", formattest.Copy(in, packets, nil))
}
