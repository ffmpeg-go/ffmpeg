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

// Package picturetest compares the decoders of pictures and of simple video formats with the C version of FFmpeg.
//
// The test files are in a ZIP archive, because they are small and there are many of them. The first part of the name of a file
// is the codec. A file is one packet, but a file with the extension "nut", "flv", "avi" or "apng" contains many packets.
package picturetest

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avformat/flv"
	_ "github.com/avsuite-go/ffmpeg/avformat/nut" // Almost all files with more than one packet have this format.
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// Stream is a video stream in memory.
type Stream struct {
	Parameters avcodec.Parameters
	Packets    []avcodec.Packet
}

// Load reads all files of an archive.
//
// Parameters:
//   - tb: the test.
//   - archive: the path of the archive.
func Load(tb testing.TB, archive string) map[string][]byte {
	tb.Helper()
	r, err := zip.OpenReader(archive)
	if err != nil {
		tb.Fatal(err)
	}
	defer r.Close()
	files := map[string][]byte{}
	for _, f := range r.File {
		if files[f.Name], err = fs.ReadFile(r, f.Name); err != nil {
			tb.Fatal(err)
		}
	}
	return files
}

// NewStream finds the packets in a file.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the file in the archive.
//   - file: the contents of the file.
func NewStream(tb testing.TB, name string, file []byte) Stream {
	tb.Helper()
	switch extension := path.Ext(name); extension {
	case ".nut", ".flv":
		in, packets := formattest.Read(tb, extension[1:], file, nil)
		s := Stream{Parameters: in.Streams[0].Parameters}
		for _, p := range packets {
			s.Packets = append(s.Packets, *p)
		}
		return s
	case ".avi":
		return splitAVI(tb, avcodec.ID(path.Dir(name)), file)
	case ".apng":
		return splitAPNG(tb, file)
	}
	return Stream{
		Parameters: avcodec.Parameters{Type: avcodec.Video, ID: avcodec.ID(path.Dir(name))},
		Packets:    []avcodec.Packet{{Data: file, Key: true}},
	}
}

// splitAVI finds the packets in an AVI file that has only one stream.
//
// Parameters:
//   - tb: the test.
//   - codec: the codec.
//   - file: the contents of the file.
func splitAVI(tb testing.TB, codec avcodec.ID, file []byte) Stream {
	tb.Helper()
	const head, bitmapInfo = 8, 40 // The sizes of the start of a chunk and of the structure in the chunk strf.
	s := Stream{Parameters: avcodec.Parameters{Type: avcodec.Video, ID: codec}}
	for file = file[head+4:]; len(file) >= head; {
		size := int(binary.LittleEndian.Uint32(file[4:]))
		tag, data := string(file[:4]), file[head:]
		if tag == "LIST" {
			file = data[4:] // The contents of a list are also chunks.
			continue
		}
		switch tag {
		case "strf":
			s.Parameters.Width = int(binary.LittleEndian.Uint32(data[4:]))
			height := int(int32(binary.LittleEndian.Uint32(data[8:])))
			s.Parameters.Height = max(height, -height) // The number is negative if the codec has no tag.
			s.Parameters.BitsPerCodedSample = int(binary.LittleEndian.Uint16(data[14:]))
			s.Parameters.Tag = binary.LittleEndian.Uint32(data[16:])
			s.Parameters.Extradata = data[bitmapInfo:size]
		case "00dc", "00db":
			s.Packets = append(s.Packets, avcodec.Packet{Data: data[:size], Key: len(s.Packets) == 0})
		}
		file = data[min(size+size&1, len(data)):] // The size of a chunk is a multiple of two bytes.
	}
	if s.Parameters.Width == 0 {
		tb.Fatal("the AVI file has no stream")
	}
	return s
}

// splitAPNG finds the packets in an APNG file, as the demuxer of FFmpeg does. A packet starts with the chunk fcTL.
//
// Parameters:
//   - tb: the test.
//   - file: the contents of the file.
func splitAPNG(tb testing.TB, file []byte) Stream {
	tb.Helper()
	const signature, around = 8, 12 // The size of a chunk without its contents.
	s := Stream{Parameters: avcodec.Parameters{Type: avcodec.Video, ID: "apng"}}
	for file = file[signature:]; len(file) >= around; {
		size := int(binary.BigEndian.Uint32(file)) + around
		chunk, tag := file[:size], string(file[4:8])
		file = file[size:]
		switch {
		case tag == "IEND":
			return s
		case tag == "fcTL":
			s.Packets = append(s.Packets, avcodec.Packet{Key: len(s.Packets) == 0})
		case len(s.Packets) == 0:
			s.Parameters.Extradata = append(s.Parameters.Extradata, chunk...)
			continue
		}
		last := &s.Packets[len(s.Packets)-1]
		last.Data = append(last.Data, chunk...)
	}
	tb.Fatal("the APNG file has no end")
	return s
}

// Decode decodes the packets.
//
// Parameters:
//   - tb: the test.
//   - emit: the function that gets each frame.
//
// The result is the number of packets that the decoder could not decode.
func (s Stream) Decode(tb testing.TB, emit func(*avutil.Frame) error) (failed int) {
	tb.Helper()
	descriptor, err := avcodec.FindDecoder(s.Parameters.ID)
	if err != nil {
		tb.Fatal(err)
	}
	parameters := s.Parameters
	decoder, err := avcodec.OpenDecoder(descriptor, &parameters, avutil.Rational{Num: 1, Den: 25}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	defer avcodec.Close(decoder)
	for i := range s.Packets {
		packet := s.Packets[i]
		if decoder.Decode(&packet, emit) != nil {
			failed++
		}
	}
	if err := decoder.Decode(nil, emit); err != nil {
		tb.Fatal(err)
	}
	return failed
}

// Summary decodes the packets and describes the result in one line: the pixel format and the size of the last frame, the
// number of frames, the checksum of the samples and of the palettes, and the number of packets with an error.
//
// Parameters:
//   - tb: the test.
func (s Stream) Summary(tb testing.TB) string {
	tb.Helper()
	var (
		format string
		frames int
		sum    uint32
	)
	failed := s.Decode(tb, func(f *avutil.Frame) error {
		format = fmt.Sprintf("%s %dx%d", f.PixelFormat, f.Width, f.Height)
		sum = crc32.Update(sum, crc32.IEEETable, image(f))
		frames++
		return nil
	})
	return fmt.Sprintf("%s %d %08x %d", format, frames, sum, failed)
}

// image returns the raw video of a frame.
//
// Parameters:
//   - f: the frame.
func image(f *avutil.Frame) []byte {
	const paletteSize = 1024
	data := codectest.AppendImage(nil, f)
	if f.PixelFormat == avutil.PixelFormatPAL8 {
		data = append(data[:f.Width*f.Height], f.Data[1][:paletteSize]...)
	}
	return data
}

// Check decodes the files of an archive and compares each result with a line of a list. If there is a C version, the function
// also compares the samples of all frames with it.
//
// Parameters:
//   - t: the test.
//   - archive: the path of the archive.
//   - list: the lines. A line has the name of the file and the result of [Stream.Summary].
func Check(t *testing.T, archive, list string) {
	files := Load(t, archive)
	for line := range strings.Lines(list) {
		name, want, _ := strings.Cut(strings.TrimSpace(line), " ")
		file, found := files[name]
		if !found {
			t.Fatalf("%s is not in the archive", name)
		}
		delete(files, name)
		t.Run(name, func(t *testing.T) {
			if got := NewStream(t, name, file).Summary(t); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
			t.Run("reference", func(t *testing.T) {
				t.Parallel()
				compare(t, name, file)
			})
		})
	}
	for name, file := range files {
		t.Errorf("the list does not have this line:\n%s %s", name, NewStream(t, name, file).Summary(t))
	}
}

// compare compares the frames of a file with those of the C version.
//
// Parameters:
//   - t: the test.
//   - name: the name of the file in the archive.
//   - file: the contents of the file.
func compare(t *testing.T, name string, file []byte) {
	input := filepath.Join(t.TempDir(), "input"+path.Ext(name))
	if err := os.WriteFile(input, file, 0o600); err != nil {
		t.Fatal(err)
	}
	arguments := []string{"-cpuflags", "0"} // Some transforms have a different result with the assembly for x86.
	switch path.Ext(name) {
	case ".nut", ".flv", ".apng":
	case ".avi":
		arguments = append(arguments, "-c:v", path.Dir(name)) // The container has no tag for some codecs.
	default:
		arguments = append(arguments, "-f", "image2", "-pattern_type", "none", "-c:v", path.Dir(name))
	}
	arguments = append(arguments, "-i", input, "-fps_mode", "passthrough", "-f", "rawvideo", "-")
	want := reftest.FFmpeg(t, arguments...)
	var got []byte
	NewStream(t, name, file).Decode(t, func(f *avutil.Frame) error {
		got = append(got, image(f)...)
		return nil
	})
	if !bytes.Equal(got, want) {
		t.Errorf("the port gives %d bytes, and the C version gives %d different bytes", len(got), len(want))
	}
}

// Fuzz makes sure that damaged packets do not stop the program.
//
// Parameters:
//   - f: the test.
//   - archive: the path of the archive with the correct files.
func Fuzz(f *testing.F, archive string) {
	streams := map[string]Stream{}
	for name, file := range Load(f, archive) {
		s := NewStream(f, name, file)
		if len(s.Packets) == 0 {
			f.Fatalf("%s has no packets", name)
		}
		streams[name] = s
		f.Add(name, s.Packets[len(s.Packets)-1].Data)
	}
	f.Fuzz(func(t *testing.T, name string, packet []byte) {
		s, found := streams[name]
		if !found {
			return
		}
		// The packet comes after a correct packet, and also before one.
		s.Packets = []avcodec.Packet{s.Packets[0], {Data: packet}, {Data: packet, Key: true}, s.Packets[0]}
		s.Decode(t, func(*avutil.Frame) error { return nil })
	})
}

// Benchmark measures the speed of the decoders.
//
// Parameters:
//   - b: the benchmark.
//   - archive: the path of the archive with the files.
//   - names: the files to use.
func Benchmark(b *testing.B, archive string, names ...string) {
	files := Load(b, archive)
	for _, name := range names {
		s := NewStream(b, name, files[name])
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				size := 0
				s.Decode(b, func(f *avutil.Frame) error {
					size += f.Linesize[0] * f.Height
					return nil
				})
				b.SetBytes(int64(size))
			}
		})
	}
}
