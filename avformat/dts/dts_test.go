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

package dts

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

const frameSize = 1024

// coreFrame returns a frame that has only a correct header: 512 samples, 48 kHz, 768 kbit/s, stereo.
//
// Parameters:
//   - r: makes the contents.
func coreFrame(r *rand.Rand) []byte {
	f := make([]byte, frameSize)
	for i := range f {
		f[i] = byte(r.Uint32())
	}
	binary.BigEndian.PutUint32(f, 0x7FFE8001)
	// 1 bit: usual frame. 5: samples in the block. 1: no check. 7: blocks. 14: frame size. 6: channels. 4: rate. 5: bit rate.
	header := uint64(1)<<63 | 31<<58 | 15<<50 | (frameSize-1)<<36 | 2<<30 | 13<<26 | 15<<21
	binary.BigEndian.PutUint64(f[4:], header)
	return f
}

// substream returns an extension substream that has only a correct header.
//
// Parameters:
//   - size: the size in bytes.
func substream(size int) []byte {
	const headerSize = 32
	s := make([]byte, size)
	binary.BigEndian.PutUint32(s, substreamWord)
	binary.BigEndian.PutUint64(s[5:], (headerSize-1)<<53|uint64(size-1)<<37)
	binary.BigEndian.PutUint16(s[headerSize-2:], uint16(crc.CCITT16.Update(0xFFFF, s[5:headerSize-2])))
	return s
}

// file returns a DTS file and its frames.
func file() (data []byte, frames [][]byte) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 12 {
		frames = append(frames, coreFrame(r))
	}
	return slices.Concat(frames...), frames
}

// chunk returns a chunk of a DTS-HD file.
//
// Parameters:
//   - name: the name with 8 characters.
//   - contents: the contents.
func chunk(name string, contents []byte) []byte {
	return append(binary.BigEndian.AppendUint64([]byte(name), uint64(len(contents))), contents...)
}

// fileHD returns a DTS-HD file with 12 frames.
func fileHD() []byte {
	data, _ := file()
	audio := []byte{
		0, 0, 0, 0, 0xBB, 0x80, // The flags, and 48 kHz.
		0, 0, 0, 12, 2, 0, // The frames, and the samples in one frame.
		0, 0, 0, 21, 136, // The samples without the padding: 5512.
		0, 2, 0, 100, 0, 0, // A mask with a pair of channels, and the delay.
	}
	return slices.Concat(
		chunk(chunkFile, make([]byte, 16)), chunk(chunkInfo, []byte("a name\x00\x00")), chunk(chunkAudio, audio),
		chunk(chunkStream, data), chunk("BLACKOUT", make([]byte, 4)),
	)
}

// TestRoundTrip writes a file, finds its format and reads it again.
func TestRoundTrip(t *testing.T) {
	want, frames := file()
	var packets []avcodec.Packet
	for _, f := range frames {
		packets = append(packets, avcodec.Packet{Data: f})
	}
	data := formattest.Write(t, "dts", formattest.File{Packets: packets, Setup: func(out *avformat.Output) {
		stream := avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.DTS, SampleRate: 48000, Layout: avutil.Stereo}
		out.AddStream(stream, avutil.Rational{Num: 1, Den: 48000})
	}})
	if !bytes.Equal(data, want) {
		t.Errorf("the file has %d bytes, not %d", len(data), len(want))
	}
	in, got := formattest.Read(t, "", data, nil)
	if in.Format.Name != "dts" || in.Streams[0].ID != avcodec.DTS {
		t.Errorf("got a file %s with %+v", in.Format.Name, in.Streams[0].Parameters)
	}
	check(t, got, frames, 960) // 512 samples in units of 1/90000 second.
}

// TestDTSHD reads a DTS-HD file.
func TestDTSHD(t *testing.T) {
	_, frames := file()
	in, got := formattest.Read(t, "", fileHD(), nil)
	s := in.Streams[0]
	if in.Format.Name != "dtshd" || s.ID != avcodec.DTS || s.SampleRate != 48000 || s.Layout.Channels != 2 {
		t.Errorf("got a file %s with %+v", in.Format.Name, s.Parameters)
	}
	if name, _ := in.Metadata.Get("fileinfo"); name != "a name" {
		t.Errorf("the name is %q", name)
	}
	if s.InitialPadding != 100 || s.TrailingPadding != 12*512-5512-100 {
		t.Errorf("the padding is %d and %d", s.InitialPadding, s.TrailingPadding)
	}
	check(t, got, frames, 512)
}

// check compares packets with frames.
//
// Parameters:
//   - t: the test.
//   - got: the packets.
//   - frames: the frames.
//   - duration: the duration of a packet.
func check(t *testing.T, got []*avcodec.Packet, frames [][]byte, duration int64) {
	t.Helper()
	if len(got) != len(frames) {
		t.Fatalf("got %d packets, not %d", len(got), len(frames))
	}
	for i, p := range got {
		if !bytes.Equal(p.Data, frames[i]) || p.PTS != duration*int64(i) || p.Duration != duration {
			t.Errorf("packet %d has %d bytes at %d (%d)", i, len(p.Data), p.PTS, p.Duration)
		}
	}
}

// TestProbe examines data that is not a usual file.
func TestProbe(t *testing.T) {
	core, _ := file()
	found := avformat.ProbeScoreExtension + 1
	start := make([]byte, 4096)
	damaged := substream(400)
	damaged[10]++
	quiet := bytes.Clone(core)
	for i := range quiet {
		if i%frameSize >= 16 {
			quiet[i] = byte((i + 1) % 2 * (i % 5)) // The samples of quiet PCM audio.
		}
	}
	for name, test := range map[string]struct {
		data []byte
		want int
	}{
		"empty":              {nil, 0},
		"zeros":              {make([]byte, 20000), 0},
		"core":               {core, found},
		"few frames":         {core[:4096+3*frameSize], 0},
		"quiet audio":        {quiet, 0},
		"substreams":         {append(start, bytes.Repeat(substream(400), 6)...), found},
		"damaged substreams": {append(start, bytes.Repeat(damaged, 6)...), 0},
		"distant substreams": {append(start, bytes.Repeat(append(substream(400), 0, 0), 20)...), 0},
	} {
		if got := probe(test.data); got != test.want {
			t.Errorf("%s: got %d, not %d", name, got, test.want)
		}
	}
}

// TestDamagedFiles reads files with incorrect data.
func TestDamagedFiles(t *testing.T) {
	core, _ := file()
	formattest.Damage(t, "dts", core, nil)
	formattest.Damage(t, "dtshd", fileHD(), nil)
}

// FuzzDTS reads random DTS files.
func FuzzDTS(f *testing.F) {
	data, _ := file()
	formattest.Fuzz(f, "dts", nil, data)
}

// FuzzDTSHD reads random DTS-HD files.
func FuzzDTSHD(f *testing.F) { formattest.Fuzz(f, "dtshd", nil, fileHD()) }
