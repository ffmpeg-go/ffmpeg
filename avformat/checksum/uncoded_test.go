// Tests for the checksums of frames
// Copyright (c) 2013 Nicolas George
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

package checksum_test

import (
	"os"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/checksum"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// video describes the pictures of the tests.
var video = avcodec.Parameters{Type: avcodec.Video, ID: avcodec.RawVideo, Width: 33, Height: 17}

// noise makes the same bytes as the C program that made the reference.
type noise uint32

// next returns the next number.
func (n *noise) next() uint32 {
	*n = *n*1103515245 + 12345
	return uint32(*n)
}

// newPicture makes a frame with noise.
//
// Parameters:
//   - format: the name of the pixel format.
//   - seed: the first state of the noise.
func newPicture(t *testing.T, format string, seed noise) *avutil.Frame {
	t.Helper()
	pixels, err := avutil.ParsePixelFormat(format)
	if err != nil {
		t.Fatal(err)
	}
	f := &avutil.Frame{PixelFormat: pixels, Width: 33, Height: 17}
	size, err := avutil.ImageSize(pixels, f.Width, f.Height)
	if err != nil {
		t.Fatal(err)
	}
	image := make([]byte, size)
	for i := range image {
		image[i] = byte(seed.next() >> 16)
	}
	if err := f.SetImage(image); err != nil {
		t.Fatal(err)
	}
	return f
}

// newSound makes a frame with noise.
//
// Parameters:
//   - format: the name of the sample format.
//   - seed: the first state of the noise.
func newSound(t *testing.T, format string, seed noise) *avutil.Frame {
	t.Helper()
	samples, err := avutil.ParseSampleFormat(format)
	if err != nil {
		t.Fatal(err)
	}
	f := &avutil.Frame{SampleFormat: samples, Samples: 100, SampleRate: 8000, Layout: avutil.DefaultLayout(2)}
	f.AllocateAudio()
	planes, step := samples.Planes(2)
	for _, plane := range f.Data[:planes] {
		for i := range f.Samples * step {
			x := seed.next() >> 8
			level := float64(x%2000)/1000 - 1
			switch samples.Packed() {
			case avutil.SampleU8:
				plane[i] = byte(x)
			case avutil.SampleS16:
				avutil.View[int16](plane)[i] = int16(x)
			case avutil.SampleS32:
				avutil.View[uint32](plane)[i] = x * 177
			case avutil.SampleFloat:
				avutil.View[float32](plane)[i] = float32(level)
			case avutil.SampleDouble:
				avutil.View[float64](plane)[i] = level
			}
		}
	}
	return f
}

// newOutput starts an output in the memory with one stream.
//
// Parameters:
//   - format: the name of the muxer.
//   - parameters: the format of the stream.
//   - base: the time base of the stream.
func newOutput(t *testing.T, format string, parameters avcodec.Parameters, base avutil.Rational) *avformat.Output {
	t.Helper()
	muxer, err := avformat.MuxerByName(format)
	if err != nil {
		t.Fatal(err)
	}
	out := avformat.NewOutput(nil, muxer)
	out.Writer = avformat.NewMemoryWriter()
	out.BitExact = true
	out.AddStream(parameters, base)
	if err := out.WriteHeader(nil); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestFrames compares the checksums of frames in different formats with those of FFmpeg.
func TestFrames(t *testing.T) {
	want, err := os.ReadFile("testdata/uncoded.txt")
	if err != nil {
		t.Fatal(err)
	}
	audio := avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.PCMS16LE, SampleRate: 8000, Layout: avutil.DefaultLayout(2)}
	var got strings.Builder
	for i, format := range strings.Fields("yuv420p rgb24 gray nv12 yuva420p yuv422p10le monob u8 s16 s32 flt dbl u8p s16p s32p fltp dblp") {
		parameters, base, newFrame := video, avutil.Rational{Num: 1, Den: 25}, newPicture
		if i >= 7 {
			parameters, base, newFrame = audio, avutil.Rational{Num: 1, Den: 8000}, newSound
		}
		out := newOutput(t, "uncodedframecrc", parameters, base)
		for n := range 2 {
			f := newFrame(t, format, noise(i+n))
			f.PTS = int64(100 * n)
			if err := out.WriteFrame(0, f); err != nil {
				t.Fatal(err)
			}
		}
		got.Write(out.Writer.Contents())
	}
	if got.String() != string(want) {
		t.Errorf("got:\n%s\nwant:\n%s", got.String(), want)
	}
}

// TestPacket makes sure that the muxer refuses packets, and that other muxers refuse frames.
func TestPacket(t *testing.T) {
	for name, frame := range map[string]bool{"uncodedframecrc": false, "framecrc": true} {
		out := newOutput(t, name, video, avutil.Rational{Num: 1, Den: 25})
		var err error
		if frame {
			err = out.WriteFrame(0, newPicture(t, "gray", 0))
		} else {
			err = out.WritePacket(&avcodec.Packet{Data: []byte{1}})
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
