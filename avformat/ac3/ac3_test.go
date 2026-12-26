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

package ac3

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ac3"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// frame returns a frame at 48 kHz that has only a correct header and a correct check.
//
// Parameters:
//   - id: the codec.
func frame(id avcodec.ID) []byte {
	f := make([]byte, 128)
	copy(f, []byte{0x0B, 0x77, 0, 0, 0, 8 << 3, 2 << 5}) // Version 8, 32 kbit/s, stereo.
	if id == avcodec.EAC3 {
		copy(f[2:], []byte{0, 128/2 - 1, 3<<4 | 2<<1, 16 << 3}) // Version 16, 6 blocks, stereo.
	}
	sum := crc.ANSI16.Update(0, f[2:126])
	f[126], f[127] = byte(sum>>8), byte(sum)
	return f
}

// TestRoundTrip writes files, finds their format and reads them again. The bytes of a pair can also be in the opposite
// order. Then only a decoder finds the sample rate, but it cannot decode these frames.
func TestRoundTrip(t *testing.T) {
	for _, id := range []avcodec.ID{avcodec.AC3, avcodec.EAC3} {
		var packets []avcodec.Packet
		for i := range 10 {
			packets = append(packets, avcodec.Packet{Data: frame(id), PTS: int64(1536 * i), DTS: int64(1536 * i)})
		}
		file := formattest.Write(t, string(id), formattest.File{Packets: packets, Setup: func(out *avformat.Output) {
			stream := avcodec.Parameters{Type: avcodec.Audio, ID: id, SampleRate: 48000, Layout: avutil.Stereo}
			out.AddStream(stream, avutil.Rational{Num: 1, Den: 48000})
		}})
		for i, data := range [][]byte{file, ac3.SwapBytes(nil, file)} {
			rate, duration := 48000, int64(2880)
			if i == 1 {
				rate, duration = 0, 0
			}
			in, got := formattest.Read(t, "", data, nil)
			s := in.Streams[0]
			if in.Format.Name != string(id) || s.ID != id || s.Start != 0 || s.SampleRate != rate || s.Layout != avutil.Stereo {
				t.Errorf("%s: got a file %s with %+v", id, in.Format.Name, s.Parameters)
			}
			if len(got) != len(packets) {
				t.Fatalf("%s: got %d packets", id, len(got))
			}
			for i, p := range got {
				isTimed := p.PTS == duration*int64(i) || rate == 0 && p.PTS == avutil.NoTimestamp
				if !bytes.Equal(p.Data, data[128*i:][:128]) || !isTimed || p.Duration != duration {
					t.Errorf("%s: packet %d has %d bytes at %d (%d)", id, i, len(p.Data), p.PTS, p.Duration)
				}
			}
		}
	}
}

// TestProbe examines data that is not a complete file.
func TestProbe(t *testing.T) {
	f := frame(avcodec.AC3)
	extra := append([]byte{0x01, 0x10}, make([]byte, extraHeaderSize-2)...)
	for name, test := range map[string]struct {
		data []byte
		want int
	}{
		"empty":        {nil, 0},
		"noise":        {bytes.Repeat([]byte{0x0B, 0x77}, 100), 0},
		"one frame":    {f, 1},
		"late frames":  {append(make([]byte, 5), bytes.Repeat(f, 5)...), avformat.ProbeScoreExtension / 2},
		"extra header": {bytes.Repeat(append(extra, f...), 8), avformat.ProbeScoreExtension + 2},
	} {
		if got := probe(test.data, avcodec.AC3); got != test.want {
			t.Errorf("%s: got %d, not %d", name, got, test.want)
		}
	}
}

// FuzzProbe examines random data.
func FuzzProbe(f *testing.F) {
	f.Add(bytes.Repeat(frame(avcodec.EAC3), 3))
	f.Fuzz(func(t *testing.T, data []byte) {
		if probe(data, avcodec.AC3) > 0 && probe(data, avcodec.EAC3) > 0 {
			t.Error("the data has two formats")
		}
	})
}
