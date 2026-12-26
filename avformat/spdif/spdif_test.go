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

package spdif

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/aac"
	_ "github.com/avsuite-go/ffmpeg/avcodec/ac3"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// encoded returns a file with half a second of audio from an encoder.
//
// Parameters:
//   - tb: the test.
//   - codec: the name of the encoder.
//   - rate: the sample rate.
//   - options: the options of the muxer.
func encoded(tb testing.TB, codec string, rate int, options map[string]string) formattest.File {
	tb.Helper()
	samples := avutil.View[int16](testmedia.Audio(rate, 2))[:rate]
	format := &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: rate, Layout: avutil.Stereo}
	planes := make([][]byte, 2)
	if codec == "mp2" {
		format.SampleFormat, planes = avutil.SampleS16, [][]byte{testmedia.Audio(rate, 2)[:2*rate]}
	} else {
		for i, v := range samples {
			planes[i%2] = binary.LittleEndian.AppendUint32(planes[i%2], math.Float32bits(float32(v)/(1<<15)))
		}
	}
	f := formattest.File{Options: options, Packets: codectest.Encode(tb, codec, format, nil, planes...)}
	f.Setup = func(out *avformat.Output) { out.AddStream(*format, avutil.Rational{Num: 1, Den: rate}) }
	return f
}

// synthetic returns a file with packets that are not from an encoder.
//
// Parameters:
//   - codec: the codec.
//   - options: the options of the muxer.
//   - packets: the contents of the packets.
func synthetic(codec avcodec.ID, options map[string]string, packets ...[]byte) formattest.File {
	return formattest.File{
		Options: options,
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: codec, SampleRate: 48000, Layout: avutil.Stereo}, avutil.Rational{Num: 1, Den: 48000})
		},
		Packets: formattest.Packets(0, len(packets), 512, func(i int) ([]byte, bool) { return packets[i], true }),
	}
}

// TestCopy writes the packets of encoders, and reads them again. The distance between two bursts must agree with the duration.
func TestCopy(t *testing.T) {
	for _, test := range []struct {
		codec  string
		rate   int
		period int
	}{{"ac3", 48000, 1536 * 4}, {"eac3", 48000, 1536 * 4 * 4}, {"mp2", 48000, 1152 * 4}, {"mp2", 24000, 2304 * 4}} {
		f := encoded(t, test.codec, test.rate, nil)
		file := formattest.Write(t, "spdif", f)
		if want := len(f.Packets) * test.period; len(file) != want {
			t.Errorf("%+v: the file has %d bytes, not %d", test, len(file), want)
		}
		in, packets := formattest.Read(t, "", file, nil)
		if in.Format.Name != "spdif" || len(packets) != len(f.Packets) {
			t.Errorf("%+v: got %d packets from the format %s", test, len(packets), in.Format.Name)
			continue
		}
		for i, p := range packets {
			if !bytes.Equal(p.Data, f.Packets[i].Data) || p.Position != int64(i*test.period) {
				t.Errorf("%+v: packet %d at position %d is incorrect", test, i, p.Position)
			}
		}
		if s := in.Streams[0]; s.SampleRate != test.rate || s.Layout.Channels != 2 {
			t.Errorf("%+v: got %d Hz and %d channels", test, s.SampleRate, s.Layout.Channels)
		}
	}
}

// TestShortFrames puts several short frames of E-AC-3 in one burst, and reads them again.
func TestShortFrames(t *testing.T) {
	f := encoded(t, "eac3", 48000, nil)
	short := make([][]byte, 0, len(f.Packets))
	for _, p := range f.Packets {
		data := bytes.Clone(p.Data)
		data[4] = data[4]&^0x30 | 1<<4 // The frame has two blocks. Thus a burst needs three frames.
		short = append(short, data)
	}
	file := formattest.Write(t, "spdif", synthetic(avcodec.EAC3, nil, short[:6]...))
	if len(file) != 2*periodEAC3 {
		t.Fatalf("got %d bytes", len(file))
	}
	first := bytes.Join(short[:3], nil)
	got := make([]byte, len(first))
	if swapWords(got, file[headerSize:][:len(first)]); !bytes.Equal(got, first) {
		t.Error("the burst does not contain the three frames")
	}
}

// adtsFrame returns an AAC frame with an ADTS header.
//
// Parameters:
//   - blocks: the number of blocks with 1024 samples.
//   - size: the number of bytes in the frame.
func adtsFrame(blocks, size int) []byte {
	frame := bytes.Repeat([]byte{0x21}, size)
	copy(frame, []byte{0xFF, 0xF1, 0x4C, 0x80 | byte(size>>11), byte(size >> 3), byte(size<<5) | 0x1F, 0xFC | byte(blocks-1)})
	return frame
}

// dtsFrame returns a DTS frame. Only its header is correct.
//
// Parameters:
//   - blocks: the number of blocks with 32 samples.
//   - core: the number of bytes of the core.
//   - size: the number of bytes in the frame.
func dtsFrame(blocks, core, size int) []byte {
	frame := bytes.Repeat([]byte{0x12, 0x34, 0x56}, size/3+1)[:size]
	header := 1<<63 | uint64(blocks-1)<<50 | uint64(core-1)<<36 | 13<<26
	binary.BigEndian.PutUint64(frame[4:], header)
	copy(frame, "\x7F\xFE\x80\x01")
	return frame
}

// losslessFrames returns packets of TrueHD. Only the parts that the muxer reads are correct.
//
// Parameters:
//   - count: the number of packets.
func losslessFrames(count int) [][]byte {
	random := rand.New(rand.NewPCG(1, 2))
	var frames [][]byte
	input, output := uint16(65000), uint16(65300)
	for i := range count {
		frame := make([]byte, 200+random.IntN(3000)&^1)
		for j := range frame {
			frame[j] = byte(random.Uint32())
		}
		binary.BigEndian.PutUint16(frame[2:], input)
		if frame[4] = 0; i%8 == 0 {
			copy(frame[4:], "\xF8\x72\x6F\xBA\x00")
			frame[4+16] = 2 << 4
			frame[4+25] = byte(i / 8 % 2) // Some headers have an extension.
			frame[4+26] = 1 << 4
			substreams := frame[4+28+4*(i/8%2):]
			copy(substreams, "\x80\x00\x00\x00\x00\x00") // Only the first substream has more information.
			binary.BigEndian.PutUint64(substreams[6:], 3<<62|0x31EA>>1<<49|uint64(output)<<32)
		}
		frames = append(frames, frame)
		input += uint16(30 + random.IntN(21))
		if output += 40; i%50 == 49 {
			output += 60 // The stream continues with different times.
		}
	}
	return frames
}

// swapped returns a copy of a packet in the opposite byte order.
//
// Parameters:
//   - packet: the packet. Its size is even.
func swapped(packet []byte) []byte {
	out := make([]byte, len(packet))
	swapWords(out, packet)
	return out
}

// TestWrite compares files with those of FFmpeg 9.1.
func TestWrite(t *testing.T) {
	hd := [][]byte{dtsFrame(16, 1000, 1500), dtsFrame(16, 1000, 2100), dtsFrame(16, 1000, 1500), dtsFrame(16, 1000, 1501)}
	packed := []byte("\x1F\xFF\xE8\x00\x07\xF0\x7F\xF0\x00\x00") // DTS with 14 bits in each word.
	for name, test := range map[string]struct {
		file     formattest.File
		checksum uint32
	}{
		"AC-3, big-endian": {synthetic(avcodec.AC3, map[string]string{"spdif_flags": "+be"}, []byte{0x0B, 0x77, 1, 2, 3, 0x45, 6}), 0x26c5bf},
		"AAC":              {synthetic(avcodec.AAC, nil, adtsFrame(1, 300), adtsFrame(2, 401), adtsFrame(4, 500)), 0xc13c4b82},
		"MPEG audio": {synthetic(avcodec.MP3, nil,
			[]byte{0xFF, 0xFB, 0x90, 1}, []byte{0xFF, 0xFD, 0x90, 2}, []byte{0xFF, 0xFF, 0x90, 3}, []byte{0xFF, 0xF3, 0x90, 4}, []byte{0xFF, 0xF3, 0x91, 5}), 0x936998a6},
		"DTS": {synthetic(avcodec.DTS, nil, dtsFrame(16, 1000, 1000), dtsFrame(32, 1000, 1200), dtsFrame(64, 4000, 4000), dtsFrame(16, 2048, 2048),
			swapped(dtsFrame(16, 1000, 1000)), packed, swapped(packed)), 0xd5d7c7b1},
		"DTS-HD":              {synthetic(avcodec.DTS, map[string]string{"dtshd_rate": "192000"}, hd...), 0xbb19181d},
		"DTS-HD, core":        {synthetic(avcodec.DTS, map[string]string{"dtshd_rate": "48000"}, hd...), 0xa6575bfd},
		"DTS-HD, one core":    {synthetic(avcodec.DTS, map[string]string{"dtshd_rate": "48000", "dtshd_fallback_time": "0"}, hd...), 0xb4b63c82},
		"DTS-HD, always core": {synthetic(avcodec.DTS, map[string]string{"dtshd_rate": "48000", "dtshd_fallback_time": "-1"}, hd...), 0xa6575bfd},
		"TrueHD":              {synthetic(avcodec.TrueHD, nil, losslessFrames(300)...), 0x7b84c27e},
	} {
		if got := crc32.ChecksumIEEE(formattest.Write(t, "spdif", test.file)); got != test.checksum {
			t.Errorf("%s: the checksum is %#x", name, got)
		}
	}
}

// TestWriteErrors writes packets that the format cannot have.
func TestWriteErrors(t *testing.T) {
	hd := map[string]string{"dtshd_rate": "192000"}
	for name, f := range map[string]formattest.File{
		"codec":            synthetic(avcodec.Opus, nil, nil),
		"short AC-3":       synthetic(avcodec.AC3, nil, []byte{0x0B}),
		"long AC-3":        synthetic(avcodec.AC3, nil, make([]byte, periodAC3)),
		"short E-AC-3":     synthetic(avcodec.EAC3, nil, []byte{0x0B}),
		"short MP3":        synthetic(avcodec.MP3, nil, []byte{0xFF}),
		"MP3 header":       synthetic(avcodec.MP3, nil, []byte{0xFF, 0xE9, 0, 0}),
		"AAC header":       synthetic(avcodec.AAC, nil, make([]byte, 10)),
		"AAC, 3 blocks":    synthetic(avcodec.AAC, nil, adtsFrame(3, 100)),
		"short DTS":        synthetic(avcodec.DTS, nil, []byte{0x7F}),
		"DTS header":       synthetic(avcodec.DTS, nil, make([]byte, 10)),
		"DTS without core": synthetic(avcodec.DTS, nil, []byte("\x64\x58\x20\x25      ")),
		"DTS, 17 blocks":   synthetic(avcodec.DTS, nil, dtsFrame(17, 100, 100)),
		"DTS-HD rate":      synthetic(avcodec.DTS, map[string]string{"dtshd_rate": "50000"}, dtsFrame(16, 100, 100)),
		"DTS-HD order":     synthetic(avcodec.DTS, hd, swapped(dtsFrame(16, 100, 100))),
		"DTS-HD, no rate":  synthetic(avcodec.DTS, hd, append([]byte("\x7F\xFE\x80\x01\x00\x3C\x00\x00\x00"), 1)),
		"short TrueHD":     synthetic(avcodec.TrueHD, nil, []byte{1}),
		"TrueHD start":     synthetic(avcodec.TrueHD, nil, make([]byte, 100)),
		"TrueHD type":      synthetic(avcodec.TrueHD, nil, []byte("\x00\x00\x00\x00\xF8\x72\x6F\x00\x00\x00")),
	} {
		descriptor, err := avformat.MuxerByName("spdif")
		if err != nil {
			t.Fatal(err)
		}
		out := avformat.NewOutput(&testmedia.Memory{}, descriptor)
		f.Setup(out)
		if err = out.WriteHeader(f.Options); err == nil {
			if err = out.WritePacket(&f.Packets[0]); err == nil {
				err = out.Close()
			}
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestProbe examines starts of streams.
func TestProbe(t *testing.T) {
	file := formattest.Write(t, "spdif", encoded(t, "ac3", 48000, nil))
	moved := bytes.Repeat(append(make([]byte, 100), file[:2000]...), 10)
	for name, test := range map[string]struct {
		data  []byte
		score int
	}{
		"empty": {nil, 0}, "zeros": {make([]byte, 100000), 0}, "bursts": {file, avformat.ProbeScoreMax},
		"one burst": {file[:1000], avformat.ProbeScoreExtension / 4}, "distances": {moved, avformat.ProbeScoreExtension / 4},
		"headers": {[]byte(strings.Repeat("\x72\xF8\x1F\x4E\x00\x00\x00\x00", 20)), avformat.ProbeScoreExtension},
	} {
		if score, _ := Probe(test.data); score != test.score {
			t.Errorf("%s: got %d, want %d", name, score, test.score)
		}
	}
}

// TestDamagedFiles reads files with incorrect bytes.
func TestDamagedFiles(t *testing.T) {
	formattest.Damage(t, "spdif", formattest.Write(t, "spdif", encoded(t, "ac3", 48000, nil)), nil)
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "spdif", nil,
		formattest.Write(f, "spdif", encoded(f, "ac3", 48000, nil)),
		formattest.Write(f, "spdif", synthetic(avcodec.AAC, nil, adtsFrame(1, 30), adtsFrame(1, 40))),
		formattest.Write(f, "spdif", synthetic(avcodec.DTS, nil, dtsFrame(16, 100, 100), dtsFrame(16, 100, 100))))
}

// FuzzMuxer writes packets that the fuzzer makes.
func FuzzMuxer(f *testing.F) {
	f.Add(byte(0), losslessFrames(1)[0])
	f.Add(byte(1), dtsFrame(16, 100, 100))
	f.Fuzz(func(_ *testing.T, codec byte, packet []byte) {
		makers := []burstMaker{
			&losslessMaker{warn: func(string) {}}, &dtsMaker{warn: func(string) {}}, &dtsMaker{hdRate: 192000, warn: func(string) {}},
			&enhancedMaker{}, makerFunc(makeAAC), makerFunc(makeMPEG), makerFunc(makeAC3),
		}
		m := makers[int(codec)%len(makers)]
		for range 3 {
			_ = m.make(&burst{data: packet}) // The function must not fail with a panic.
		}
	})
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "spdif", formattest.Write(b, "spdif", encoded(b, "ac3", 48000, nil)))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	formattest.BenchmarkWrite(b, "spdif", synthetic(avcodec.TrueHD, nil, losslessFrames(300)...))
}
