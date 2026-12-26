// Tests for the MXF demuxer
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

package mxf_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/mpegvideo"
	_ "github.com/avsuite-go/ffmpeg/avformat/mxf"
)

// files lists the files in testdata. FFmpeg made the first file. The others have parts that FFmpeg does not write.
var files = []string{
	"usual.mxf",      // Video with B-frames, audio, an index and a timecode.
	"features.mxf",   // Data before the file, several partitions, HDR metadata, AES3 audio with labels, captions, and a reel.
	"clip.mxf",       // One packet of the file has all the audio, without an index. The clip is in a group.
	"containers.mxf", // Two parts, each with an index for frames of equal size.
	"intra.mxf",      // AVC-Intra video without its headers, and an index with two entries for each frame.
	"codecs.mxf",     // Many codecs, the configuration of FFV1, and picture layouts.
	"encrypted.mxf",  // Audio with encryption.
}

// key is the key for the last file.
const key = "000102030405060708090a0b0c0d0e0f"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "", files...) }

// TestDecryption compares the data of an encrypted file with the data that the file contained before the encryption.
func TestDecryption(t *testing.T) {
	_, packets := formattest.Read(t, "mxf", formattest.Load(t, "encrypted.mxf"), map[string]string{"cryptokey": key})
	_, clear := formattest.Read(t, "mxf", formattest.Load(t, "clip.mxf"), nil)
	var want []byte
	for _, p := range clear {
		want = append(want, p.Data...)
	}
	// Each packet of the encrypted file has a different size, because the last bytes of some packets are missing.
	const step = 768
	for n, p := range packets {
		if !bytes.Equal(p.Data, want[n*step:n*step+len(p.Data)]) || len(p.Data) != step-n {
			t.Errorf("packet %d is incorrect", n)
		}
	}
	if len(packets) != 6 {
		t.Errorf("%d packets, not 6", len(packets))
	}
}

// TestSeek goes to a time in files with different types of index. The expected times are from FFmpeg.
func TestSeek(t *testing.T) {
	for _, c := range []struct {
		name        string
		time, start int64 // In the time base of the first stream.
	}{{"usual.mxf", 7, 6}, {"usual.mxf", 2, 0}, {"features.mxf", 7, 6}, {"clip.mxf", 4800, 4800}} {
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

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	var all [][]byte
	for _, name := range files {
		all = append(all, formattest.Load(f, name))
	}
	formattest.Fuzz(f, "mxf", nil, all...)
}

// BenchmarkRead measures the speed of the demuxer for a file whose streams are interleaved.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "mxf", formattest.Load(b, files[0])) }

// BenchmarkClip measures the speed of the demuxer for a file with all its data in one part.
func BenchmarkClip(b *testing.B) { formattest.BenchmarkRead(b, "mxf", formattest.Load(b, "clip.mxf")) }
