// Tests for the RealMedia formats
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

package rm_test

import (
	"crypto/md5"
	"encoding/hex"
	"testing"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/ac3"
	_ "github.com/avsuite-go/ffmpeg/avformat/rm"
)

// files lists the files in testdata. FFmpeg made the first file. The others have parts that FFmpeg does not write.
var files = []string{
	"usual.rm",     // Video and AC-3 audio, and metadata.
	"variants.rm",  // Variants of a stream, slices, several frames in one packet, Cook and AAC audio, a stream with metadata, and an index.
	"wide.rm",      // An index with large positions, and Sipro, ATRAC3 and RealAudio Lossless audio.
	"old.ra",       // The first version of RealAudio files.
	"frames.ra",    // Groups of RealAudio 2 frames.
	"recorder.ivr", // The file of a video recorder.
}

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "", files...) }

// TestWrite copies a file as "ffmpeg -i usual.rm -map 0 -c copy -bitexact" does it, and compares the checksum.
func TestWrite(t *testing.T) {
	in, packets := formattest.Read(t, "rm", formattest.Load(t, files[0]), nil)
	f := formattest.Copy(in, packets, map[string]string{"fflags": "bitexact"})
	addStreams := f.Setup
	f.Setup = func(out *avformat.Output) {
		addStreams(out)
		out.Metadata.Merge(&in.Metadata)
	}
	sum := md5.Sum(formattest.Write(t, "rm", f))
	if got := hex.EncodeToString(sum[:]); got != "db2fcb27f6f4e0b94a17877f5fe91732" {
		t.Errorf("incorrect file with the checksum %s", got)
	}
}

// TestSeek goes to a time in files with an index and without an index. The expected times are from FFmpeg.
func TestSeek(t *testing.T) {
	for _, c := range []struct {
		name        string
		time, start int64 // In milliseconds.
	}{{"usual.rm", 1200, 1000}, {"variants.rm", 1300, 500}, {"wide.rm", 700, 600}} {
		in, err := avformat.NewInput(avformat.NewMemoryResource(formattest.Load(t, c.name)), "", avformat.InputOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		if err := in.Seek(in.Streams[0], c.time, avformat.SeekBackward); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		p := formattest.Next(t, in)
		for p.Stream != 0 {
			p = formattest.Next(t, in)
		}
		if !p.Key || p.PTS != c.start {
			t.Errorf("%s: a seek operation to %d finds the time %d, not %d", c.name, c.time, p.PTS, c.start)
		}
	}
}

// FuzzDemuxer reads RealMedia files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { fuzz(f, "rm", files[:5]) }

// FuzzIVR reads IVR files that the fuzzer makes.
func FuzzIVR(f *testing.F) { fuzz(f, "ivr", files[5:]) }

// fuzz starts a fuzz test.
//
// Parameters:
//   - f: the test.
//   - format: the name of the format.
//   - names: the names of correct files.
func fuzz(f *testing.F, format string, names []string) {
	var all [][]byte
	for _, name := range names {
		all = append(all, formattest.Load(f, name))
	}
	formattest.Fuzz(f, format, nil, all...)
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "rm", formattest.Load(b, files[0])) }

// BenchmarkGroups measures the speed of the demuxer for audio data whose order changes.
func BenchmarkGroups(b *testing.B) {
	formattest.BenchmarkRead(b, "rm", formattest.Load(b, "frames.ra"))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := formattest.Read(b, "rm", formattest.Load(b, files[0]), nil)
	formattest.BenchmarkWrite(b, "rm", formattest.Copy(in, packets, nil))
}
