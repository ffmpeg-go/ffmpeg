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

package ahx

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// rate is the sample rate of the test stream. It is not the same as the rate in the headers.
const rate = 24000

// frames makes a stream of AHX frames from MPEG audio frames.
//
// Parameters:
//   - t: the test.
func frames(t testing.TB) (list [][]byte) {
	format := &avcodec.Parameters{SampleFormat: avutil.SampleS16, SampleRate: 22050, Layout: avutil.Mono}
	var samples []byte
	for i := range 100 * frameSamples {
		samples = binary.LittleEndian.AppendUint16(samples, uint16(int16(9000*math.Sin(float64(i*i)/1e6))))
	}
	for _, p := range codectest.Encode(t, "mp2", format, map[string]string{"b": "160000"}, samples) {
		// Most of the frames have a padding byte, but the frames of AHX files do not.
		if len(p.Data) == frameSize {
			list = append(list, bytes.TrimRight(p.Data, "\x00"))
		}
	}
	if len(list) < 2 {
		t.Fatalf("the encoder gives %d frames", len(list))
	}
	return list
}

// parameters returns the format of the stream.
func parameters() *avcodec.Parameters {
	return &avcodec.Parameters{Type: avcodec.Audio, ID: id, SampleRate: rate, Layout: avutil.Mono}
}

// TestDecoder compares the samples with the samples of the C version.
func TestDecoder(t *testing.T) {
	list := append(frames(t), []byte{0xFF, 0xF5}, []byte{1, 2, 3, 4, 5})
	codectest.CheckSummary(t, "fltp 11 12672 2 d2cd05459293a829", "ahx", parameters(), list, map[string]string{})
	d, err := newDecoder(parameters(), avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	err = d.Decode(&avcodec.Packet{Data: list[0]}, func(f *avutil.Frame) error {
		if f.SampleRate != rate {
			t.Errorf("the frame has %d samples in a second, want %d", f.SampleRate, rate)
		}
		return nil
	})
	if got := d.Parameters().SampleRate; err != nil || got != rate {
		t.Errorf("the decoder has %d samples in a second and the error %v, want %d", got, err, rate)
	}
}

// TestParser divides a stream into frames.
func TestParser(t *testing.T) {
	want := frames(t)
	data := bytes.Join(want, nil)
	for _, block := range []int{1, 100, len(data)} {
		if got := codectest.Parse(t, id, data, block); !slices.EqualFunc(got, want, bytes.Equal) {
			t.Errorf("blocks of %d bytes: got %d frames, want %d", block, len(got), len(want))
		}
	}
}

// TestFilter changes a frame to MPEG audio layer 2.
func TestFilter(t *testing.T) {
	descriptor, err := avcodec.BitstreamFilterByName("ahx_to_mp2")
	if err != nil {
		t.Fatal(err)
	}
	format := &avcodec.BitstreamFormat{Parameters: *parameters()}
	f, err := descriptor.New(format, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	if format.ID != "mp2" {
		t.Errorf("the output has the codec %q", format.ID)
	}
	for _, size := range []int{1, 900, frameSize, 2000} {
		data, count := bytes.Repeat([]byte{7}, size), 0
		err := f.Filter(&avcodec.Packet{Data: data}, func(p *avcodec.Packet) error {
			count++
			if len(p.Data) != max(size, frameSize) || !bytes.HasPrefix(p.Data, data) {
				t.Errorf("a packet of %d bytes gives %d bytes", size, len(p.Data))
			}
			return nil
		})
		if err != nil || count != 1 {
			t.Errorf("a packet of %d bytes gives %d packets and the error %v", size, count, err)
		}
	}
}

// FuzzDecoder examines that incorrect packets do not cause a panic.
func FuzzDecoder(f *testing.F) {
	f.Add(frames(f)[0])
	f.Fuzz(func(t *testing.T, data []byte) { codectest.Summary(t, "ahx", parameters(), [][]byte{data, data}, nil) })
}
