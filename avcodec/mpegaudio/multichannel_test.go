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

package mpegaudio_test

import (
	"errors"
	"hash/crc32"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/mpegtest"
)

// multichannelTests has the checksum of the samples of 10 packets for each channel configuration, for "mp3on4" and
// "mp3on4float". FFmpeg 9.1 gives the same samples.
var multichannelTests = []struct {
	stream, config int
	layout         string
	sums           [2]uint32
}{
	{5, 1, "mono", [2]uint32{0xd41e3e71, 0x772dd038}},
	{6, 2, "stereo", [2]uint32{0x5f0b8a68, 0x9313b146}},
	{7, 3, "3.0", [2]uint32{0x378db4a8, 0xc4bb6db5}},
	{8, 4, "4.0", [2]uint32{0xc6701bcd, 0xd5f4c110}},
	{5, 5, "5.0(side)", [2]uint32{0x3ca8a02a, 0x27cf2a26}},
	{6, 6, "5.1(side)", [2]uint32{0x632574a0, 0xdadf65b}},
	{7, 7, "7.1", [2]uint32{0x1363926e, 0xd81c4c1}},
	{2, 6, "5.1(side)", [2]uint32{0xd956d058, 0x86eb133e}},
}

// TestMultichannel compares the samples with those of FFmpeg.
func TestMultichannel(t *testing.T) {
	for _, c := range multichannelTests {
		s := mpegtest.Streams[c.stream]
		extradata, packets := s.Multichannel(c.config, 10)
		for i, name := range []string{"mp3on4", "mp3on4float"} {
			if got, samples := decode(t, name, extradata, packets); got != c.sums[i] || samples == 0 {
				t.Errorf("%s, %s, %s: the checksum of %d samples is %#x, not %#x", s.Name, c.layout, name, samples, got, c.sums[i])
			}
		}
	}
}

// openMultichannel makes a decoder for a stream with 5.1 channels. The other result has the packets of the stream.
//
// Parameters:
//   - t: the test.
func openMultichannel(t *testing.T) (avcodec.Decoder, [][]byte) {
	t.Helper()
	k, err := avcodec.FindDecoder(mpegaudio.MP3On4)
	if err != nil {
		t.Fatal(err)
	}
	extradata, packets := mpegtest.Streams[5].Multichannel(6, 3)
	d, err := k.New(&avcodec.Parameters{Type: avcodec.Audio, ID: k.ID, Extradata: extradata}, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	return d, packets
}

// TestMultichannelFlush checks that a decoder has no memory of the packets before a seek.
func TestMultichannelFlush(t *testing.T) {
	d, packets := openMultichannel(t)
	var sums [2]uint32
	for i := range sums {
		for _, data := range packets {
			err := d.Decode(&avcodec.Packet{Data: data}, func(f *avutil.Frame) error {
				for _, plane := range f.Data {
					sums[i] = crc32.Update(sums[i], crc32.IEEETable, plane)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		d.(avcodec.Flusher).Flush()
	}
	if sums[0] != sums[1] {
		t.Errorf("the checksum is %#x before the seek and %#x after it", sums[0], sums[1])
	}
	if p := d.Parameters(); p.BitRate != 4*128000 || p.SampleRate != 44100 || p.Layout.String() != "5.1(side)" {
		t.Errorf("the parameters are %+v", p)
	}
}

// TestMultichannelErrors checks incorrect configurations and packets.
func TestMultichannelErrors(t *testing.T) {
	d, packets := openMultichannel(t)
	for name, data := range map[string][]byte{
		"empty packet":      {},
		"small frame":       {0, 0x3B, 0x90, 0x40},
		"incorrect header":  {0xFF, 0xF0, 0xFF, 0xFF},
		"missing frames":    packets[0][:500],
		"too many channels": append(packets[0][417:len(packets[0]):len(packets[0])], packets[0][417:]...),
	} {
		err := d.Decode(&avcodec.Packet{Data: data}, func(*avutil.Frame) error { return nil })
		if !errors.Is(err, avutil.ErrInvalidData) {
			t.Errorf("%s: the error is %v", name, err)
		}
	}
	k, err := avcodec.DecoderByName("mp3on4")
	if err != nil {
		t.Fatal(err)
	}
	for _, extradata := range [][]byte{nil, {0xF8}, {0xF8, 0x48, 0x00}, {0xF8, 0x49, 0x60}} {
		if _, err := k.New(&avcodec.Parameters{ID: k.ID, Extradata: extradata}, avutil.NewOptions(nil)); !errors.Is(err, avutil.ErrInvalidData) {
			t.Errorf("configuration %x: the error is %v", extradata, err)
		}
	}
}
