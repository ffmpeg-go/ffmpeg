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

package rawvideo_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/rawvideo"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// FuzzDemuxer gives bad options to the demuxer.
func FuzzDemuxer(f *testing.F) {
	f.Add("4x4", "yuv420p", "25", "", 100)
	f.Add("9x7", "nv12", "ntsc", "16,16", 1000)
	f.Add("5x5", "pal8", "1/3", "5,1024", 2000)
	f.Fuzz(func(t *testing.T, size, format, rate, stride string, length int) {
		if length < 0 || length > 1<<16 {
			return
		}
		options := map[string]string{"video_size": size, "pixel_format": format, "framerate": rate}
		if stride != "" {
			options["stride"] = stride
		}
		demuxer, err := avformat.DemuxerByName("rawvideo")
		if err != nil {
			t.Fatal(err)
		}
		in, err := avformat.NewInput(&testmedia.Memory{Data: make([]byte, length)}, "", avformat.InputOptions{Format: demuxer, Private: options})
		if err != nil || in.Streams[0].Width*in.Streams[0].Height > 1<<20 {
			return
		}
		var packet avcodec.Packet
		for count := 0; in.ReadPacket(&packet) == nil; count++ {
			if count > length {
				t.Fatal("there are more packets than bytes")
			}
			packet.Release()
		}
	})
}

// TestPacked examines the size of the packets of the formats in which samples share bytes.
func TestPacked(t *testing.T) {
	for _, c := range []struct {
		name, format string
		size         int
	}{
		{"v210", "", 96 * 4 * 8 / 3},
		{"v210x", "", 96 * 4 * 8 / 3},
		{"bitpacked", "yuv422p10le", 50 * 4 * 5 / 2},
		{"bitpacked", "uyvy422", 50 * 4 * 2},
	} {
		options := map[string]string{"video_size": "50x4", "framerate": "10"}
		if c.format != "" {
			options["pixel_format"] = c.format
		}
		in, packets := formattest.Read(t, c.name, make([]byte, 3*c.size), options)
		if len(packets) != 3 || len(packets[2].Data) != c.size || packets[2].PTS != 2 {
			t.Errorf("%s %s: got %d packets", c.name, c.format, len(packets))
		}
		if got, want := in.Streams[0].BitRate, int64(c.size)*8*10; got != want {
			t.Errorf("%s %s: got the bit rate %d, want %d", c.name, c.format, got, want)
		}
	}
}

// TestFullRange examines that a format with the full range does not change to the format with the same code.
func TestFullRange(t *testing.T) {
	demuxer, err := avformat.DemuxerByName("rawvideo")
	if err != nil {
		t.Fatal(err)
	}
	options := map[string]string{"video_size": "4x4", "pixel_format": "yuvj420p"}
	in, err := avformat.NewInput(&testmedia.Memory{Data: make([]byte, 48)}, "", avformat.InputOptions{Format: demuxer, Private: options})
	if err != nil {
		t.Fatal(err)
	}
	if p := in.Streams[0]; p.PixelFormat != avutil.PixelFormatYUVJ420P || p.Tag != 0 {
		t.Errorf("the format is %v with the code %#x", p.PixelFormat, p.Tag)
	}
}
