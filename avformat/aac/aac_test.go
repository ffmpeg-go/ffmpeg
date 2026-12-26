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

package aac

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// testFile returns a file with stereo AAC-LC. The packets are not correct audio.
//
// Parameters:
//   - extradata: the configuration, or nil if the packets have headers.
//   - options: the options of the muxer.
//   - packets: the contents of the packets.
func testFile(extradata []byte, options map[string]string, packets ...[]byte) formattest.File {
	return formattest.File{
		Setup: func(out *avformat.Output) {
			stream := avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.AAC, SampleRate: 44100, Layout: avutil.Stereo, Extradata: extradata}
			out.AddStream(stream, avutil.Rational{Num: 1, Den: 44100})
			out.Metadata.Set("title", "text")
		},
		Packets: formattest.Packets(0, len(packets), 1024, func(i int) ([]byte, bool) { return packets[i], true }),
		Options: options,
	}
}

var (
	stereo = []byte{0x12, 0x10} // AAC-LC, 44100 Hz, stereo.

	// program is a configuration of AAC-LC that contains a program configuration with one pair and an empty comment.
	program = []byte{0x12, 0x00, 0x04, 0xC4, 0x00, 0x00, 0x10, 0x00}

	contents = [][]byte{{0x21, 1, 2, 3}, bytes.Repeat([]byte{0x20}, 700), {0x81, 5, 6, 7}, {0x21, 9}}
)

// TestADTS writes a file, finds its format and reads it again.
func TestADTS(t *testing.T) {
	for _, tt := range []struct {
		name      string
		extradata []byte
		options   map[string]string
		title     string
		extra     int // The number of bytes for the program configuration in the first frame.
	}{
		{"plain", stereo, nil, "", 0},
		{"tag at the start", stereo, map[string]string{"write_id3v2": "1"}, "text", 0},
		{"tag at the end", stereo, map[string]string{"write_apetag": "1", "write_mpeg2": "1"}, "text", 0},
		{"program configuration", program, nil, "", 7},
	} {
		file := formattest.Write(t, "adts", testFile(tt.extradata, tt.options, contents...))
		in, packets := formattest.Read(t, "", file, nil)
		if in.Format.Name != "aac" || len(packets) != len(contents) {
			t.Fatalf("%s: got %d packets in the format %s", tt.name, len(packets), in.Format.Name)
		}
		if got, _ := in.Metadata.Get("title"); got != tt.title {
			t.Errorf("%s: got the title %q", tt.name, got)
		}
		for i, p := range packets {
			size := headerSize
			if i == 0 {
				size += tt.extra
			}
			if len(p.Data) < size || !bytes.Equal(p.Data[size:], contents[i]) {
				t.Errorf("%s: packet %d is % x", tt.name, i, p.Data[:min(len(p.Data), 40)])
			}
		}
	}
}

// TestLATM writes a file and reads it again. The muxer also removes the headers of ADTS.
func TestLATM(t *testing.T) {
	want := formattest.Write(t, "latm", testFile(stereo, map[string]string{"smc-interval": "2"}, contents...))
	in, packets := formattest.Read(t, "", want, nil)
	if in.Format.Name != "loas" || in.Streams[0].ID != avcodec.AACLATM || len(packets) != len(contents) {
		t.Fatalf("got %d packets in the format %s", len(packets), in.Format.Name)
	}
	_, frames := formattest.Read(t, "", formattest.Write(t, "adts", testFile(stereo, nil, contents...)), nil)
	var packed [][]byte
	for _, p := range frames {
		packed = append(packed, p.Data)
	}
	if got := formattest.Write(t, "latm", testFile(nil, map[string]string{"smc-interval": "2"}, packed...)); !bytes.Equal(got, want) {
		t.Errorf("the file from ADTS has %d bytes, want %d", len(got), len(want))
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) {
	formattest.Damage(t, "aac", formattest.Write(t, "adts", testFile(stereo, map[string]string{"write_id3v2": "1", "write_apetag": "1"}, contents...)), nil)
	formattest.Damage(t, "loas", formattest.Write(t, "latm", testFile(stereo, nil, contents...)), nil)
}

// FuzzRead reads random files.
func FuzzRead(f *testing.F) {
	f.Add(formattest.Write(f, "adts", testFile(stereo, map[string]string{"write_id3v2": "1", "write_apetag": "1"}, contents...)))
	f.Add(formattest.Write(f, "latm", testFile(stereo, nil, contents...)))
	f.Fuzz(func(t *testing.T, data []byte) {
		formattest.CheckDamaged(t, "aac", data, false)
		formattest.CheckDamaged(t, "loas", data, true)
	})
}
