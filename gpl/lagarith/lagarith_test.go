// Tests of the Lagarith encoder
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package lagarith_test

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/lagarith"
	"github.com/avsuite-go/ffmpeg/avutil"
	_ "github.com/avsuite-go/ffmpeg/gpl/lagarith"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// decode gives packets to the decoder and returns the frames.
//
// Parameters:
//   - tb: the test.
//   - stream: the format of the stream.
//   - packets: the packets.
func decode(tb testing.TB, stream *avcodec.Parameters, packets ...[]byte) (frames []*avutil.Frame) {
	tb.Helper()
	found, err := avcodec.FindDecoder(avcodec.Lagarith)
	if err != nil {
		tb.Fatal(err)
	}
	d, err := found.New(stream, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	for _, p := range packets {
		if err := d.Decode(&avcodec.Packet{Data: p}, func(f *avutil.Frame) error {
			frames = append(frames, f.Take())
			return nil
		}); err != nil {
			tb.Fatal(err)
		}
	}
	return frames
}

// open makes an encoder. The result is a function that encodes one frame, and the format of the stream.
//
// Parameters:
//   - tb: the test.
//   - format: the pixel format.
//   - width, height: the size.
func open(tb testing.TB, format avutil.PixelFormat, width, height int) (encode func(f *avutil.Frame) []byte, stream *avcodec.Parameters) {
	tb.Helper()
	found, err := avcodec.FindEncoder(avcodec.Lagarith)
	if err != nil {
		tb.Fatal(err)
	}
	e, err := found.New(&avcodec.Parameters{Type: avcodec.Video, PixelFormat: format, Width: width, Height: height}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	return func(f *avutil.Frame) (data []byte) {
		if err := e.Encode(f, func(p *avcodec.Packet) error {
			data = bytes.Clone(p.Data)
			return nil
		}); err != nil {
			tb.Fatal(err)
		}
		return data
	}, e.Parameters()
}

// TestOriginal decodes the packets of the original encoder and encodes the pictures again. The packets must be the same.
func TestOriginal(t *testing.T) {
	for _, name := range []string{"rgb.ivf", "rgba.ivf", "solid.ivf", "yuy2.ivf", "yv12.ivf"} {
		file, err := os.ReadFile(filepath.Join("../../avcodec/lagarith/testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		const header, packetHeader = 32, 12
		stream := &avcodec.Parameters{
			Type: avcodec.Video, ID: avcodec.Lagarith, BitsPerCodedSample: 24,
			Width: int(binary.LittleEndian.Uint16(file[12:])), Height: int(binary.LittleEndian.Uint16(file[14:])),
		}
		for number, rest := 0, file[header:]; len(rest) > 0; number++ {
			size := int(binary.LittleEndian.Uint32(rest))
			want := rest[packetHeader:][:size]
			rest = rest[packetHeader+size:]
			f := decode(t, stream, want)[0]
			encode, _ := open(t, f.PixelFormat, f.Width, f.Height)
			if got := encode(f); !bytes.Equal(got, want) {
				t.Errorf("%s: packet %d has %d bytes and is different, want %d bytes", name, number, len(got), len(want))
			}
		}
	}
}

// picture makes a frame with random contents.
//
// Parameters:
//   - random: the source of the random numbers.
//   - format: the pixel format.
//   - width, height: the size.
func picture(random *rand.Rand, format avutil.PixelFormat, width, height int) *avutil.Frame {
	f := &avutil.Frame{PixelFormat: format, Width: width, Height: height}
	if err := f.AllocateImage(); err != nil {
		panic(err)
	}
	for _, plane := range f.Data {
		slope, noise := random.IntN(3), random.IntN(256)
		if random.IntN(3) == 0 {
			noise = 0
		}
		changes := random.IntN(200) // The number of random values in 200 values.
		value := byte(random.Uint32())
		for i := range plane {
			if plane[i] = value + byte(i*slope); random.IntN(200) < changes {
				plane[i] += byte(random.IntN(noise + 1))
			}
		}
	}
	return f
}

// formats contains the pixel formats of the encoder.
var formats = []avutil.PixelFormat{avutil.PixelFormatGBRP, avutil.PixelFormatGBRAP, avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P}

// checkRoundTrip encodes a picture and makes sure that the decoder returns the same picture. It returns the packet.
//
// Parameters:
//   - t: the test.
//   - f: the picture.
func checkRoundTrip(t *testing.T, f *avutil.Frame) []byte {
	t.Helper()
	encode, stream := open(t, f.PixelFormat, f.Width, f.Height)
	data := encode(f)
	got := decode(t, stream, data)[0]
	if got.PixelFormat != f.PixelFormat || !bytes.Equal(codectest.AppendImage(nil, got), codectest.AppendImage(nil, f)) {
		t.Errorf("%s %dx%d: the decoder returns a different picture", f.PixelFormat, f.Width, f.Height)
	}
	return data
}

// TestRoundTrip encodes random pictures with many sizes. The C version of the decoder must also return the same pictures.
func TestRoundTrip(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for i := range 400 {
		format := formats[i%len(formats)]
		width, height := 4*(1+random.IntN(12)), 2*(1+random.IntN(12))
		if format == avutil.PixelFormatGBRP || format == avutil.PixelFormatGBRAP {
			width, height = width-random.IntN(4), height-random.IntN(2)
		}
		f := picture(random, format, width, height)
		data := checkRoundTrip(t, f)
		if i < 100 {
			t.Run("reference", func(t *testing.T) {
				file := codectest.AppendIVF(nil, "LAGS", data)
				binary.LittleEndian.PutUint16(file[12:], uint16(width))
				binary.LittleEndian.PutUint16(file[14:], uint16(height))
				codectest.CompareVideo(t, avcodec.Lagarith, file)
			})
		}
	}
}

// TestLimits encodes pictures with special frequencies: only large differences, one color, and more symbols than the range
// coder can count.
func TestLimits(t *testing.T) {
	decreasing := picture(rand.New(rand.NewPCG(0, 0)), avutil.PixelFormatGBRP, 7, 1)
	for _, plane := range decreasing.Data {
		for i := range plane {
			plane[i] = byte(200 - 60*i)
		}
	}
	checkRoundTrip(t, decreasing)
	for _, values := range [][4]byte{{7, 7, 7, 7}, {1, 2, 3, 4}} {
		for _, format := range formats {
			f := picture(rand.New(rand.NewPCG(0, 0)), format, 64, 8)
			for i, plane := range f.Data {
				for at := range plane {
					plane[at] = values[i]
				}
			}
			if data := checkRoundTrip(t, f); len(data) > 30 { // The second pixel of YUY2 has no prediction.
				t.Errorf("%s: a picture with one color has %d bytes", format, len(data))
			}
		}
	}
	checkRoundTrip(t, picture(rand.New(rand.NewPCG(3, 4)), avutil.PixelFormatYUV420P, 1024, 1024))
}

// TestSize makes sure that the encoder refuses the sizes that the original codec does not support.
func TestSize(t *testing.T) {
	found, err := avcodec.FindEncoder(avcodec.Lagarith)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []avcodec.Parameters{
		{PixelFormat: avutil.PixelFormatYUV420P, Width: 6, Height: 4}, {PixelFormat: avutil.PixelFormatYUV420P, Width: 8, Height: 3},
		{PixelFormat: avutil.PixelFormatYUV422P, Width: 7, Height: 4}, {PixelFormat: avutil.PixelFormatRGB24, Width: 8, Height: 4},
	} {
		if _, err := found.New(&p, avutil.NewOptions(nil)); err == nil {
			t.Errorf("the encoder accepts %s %dx%d", p.PixelFormat, p.Width, p.Height)
		}
	}
}

// BenchmarkEncode measures the time for pictures with noise.
func BenchmarkEncode(b *testing.B) {
	const width, height = 1280, 720
	for _, format := range formats {
		b.Run(format.String(), func(b *testing.B) {
			random := rand.New(rand.NewPCG(1, 1))
			f := &avutil.Frame{PixelFormat: format, Width: width, Height: height}
			if err := f.AllocateImage(); err != nil {
				b.Fatal(err)
			}
			for _, plane := range f.Data {
				for i := range plane {
					plane[i] = byte(i>>3 + random.IntN(1+i>>8&15))
				}
			}
			encode, _ := open(b, format, width, height)
			b.SetBytes(int64(len(codectest.AppendImage(nil, f))))
			for b.Loop() {
				encode(f)
			}
		})
	}
}
