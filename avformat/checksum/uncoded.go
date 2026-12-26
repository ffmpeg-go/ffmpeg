// Muxer that writes the checksums of frames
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
// Lesser General Public License for more details.

// Ported to Go from libavformat/uncodedframecrcenc.c in FFmpeg 9.1.

package checksum

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	avadler32 "github.com/avsuite-go/ffmpeg/avutil/adler32"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "uncodedframecrc", LongName: "uncoded framecrc testing"},
		AudioCodec: avcodec.PCMS16LE, VideoCodec: avcodec.RawVideo, VariableRate: true, EqualTimes: true, NegativeTimes: true,
		New: func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
			return &rawFrames{avformat.RawMuxer{Out: out}}, nil
		},
	})
}

// rawFrames writes one line with checksums for each frame. A program must give it frames, not packets.
type rawFrames struct{ avformat.RawMuxer }

// WriteHeader describes the streams.
func (m *rawFrames) WriteHeader() error {
	writeStreams(m.Out)
	return nil
}

// WritePacket implements [avformat.Muxer]. The muxer cannot decode packets.
func (m *rawFrames) WritePacket(*avcodec.Packet) error {
	return errors.New("the format needs frames without compression, not packets")
}

// WriteFrame implements [avformat.FrameMuxer].
func (m *rawFrames) WriteFrame(stream int, f *avutil.Frame) error {
	t := m.Out.Streams[stream].Type
	var sums string
	var err error
	switch t {
	case avcodec.Video:
		sums, err = videoSums(f)
	case avcodec.Audio:
		sums, err = audioSums(f)
	}
	if err != nil {
		return err
	}
	m.Out.Writer.Printf("%d, %10d, %s%s\n", stream, f.PTS, t, sums)
	return nil
}

// videoSums returns the size, the pixel format, and the checksum of each plane.
//
// Parameters:
//   - f: the frame.
func videoSums(f *avutil.Frame) (string, error) {
	text := fmt.Sprintf(", %d x %d, %s", f.Width, f.Height, f.PixelFormat)
	sizes, err := avutil.ImageLinesizes(f.PixelFormat, f.Width)
	if err != nil {
		return text, err
	}
	d := f.PixelFormat.Descriptor()
	for i, size := range sizes {
		if size == 0 {
			break
		}
		sum := uint32(0)
		for y := range d.PlaneHeight(i, f.Height) {
			sum = avadler32.Update(sum, f.Data[i][y*f.Linesize[i]:][:size])
		}
		text += fmt.Sprintf(", 0x%08x", sum)
	}
	return text, nil
}

// audioSums returns the number of samples, the sample format, and the checksum of each plane.
//
// Parameters:
//   - f: the frame.
func audioSums(f *avutil.Frame) (string, error) {
	text := fmt.Sprintf(", %d samples, %s", f.Samples, f.SampleFormat)
	sum := sampleSums[f.SampleFormat.Packed()]
	if sum == nil {
		return "", fmt.Errorf("the muxer does not support the sample format %s", f.SampleFormat)
	}
	planes, step := f.SampleFormat.Planes(f.Layout.Channels)
	for _, data := range f.Data[:planes] {
		text += fmt.Sprintf(", 0x%08x", sum(data[:f.Samples*step*f.SampleFormat.Size()]))
	}
	return text, nil
}

// sampleSums has the function for the checksum of each sample format. The functions change each sample to a number without a sign.
var sampleSums = map[avutil.SampleFormat]func(data []byte) uint32{
	avutil.SampleU8:  func(data []byte) uint32 { return avadler32.Update(0, data) },
	avutil.SampleS16: sumSamples(func(v int16) uint32 { return uint32(int32(v) + 1<<15) }),
	avutil.SampleS32: sumSamples(func(v int32) uint32 { return uint32(v) ^ 1<<31 }),
	avutil.SampleFloat: sumSamples(func(v float32) uint32 {
		scaled := float32(v * (1 << 31)) // The conversion prevents a different result on some machines.
		return uint32(int64(scaled + 1<<31))
	}),
	avutil.SampleDouble: sumSamples(func(v float64) uint32 { return uint32(int64(float64(v*(1<<31)) + 1<<31)) }),
}

// sumSamples makes a function for a checksum that is similar to Adler-32, but it adds samples, not bytes.
//
// Parameters:
//   - number: the function that changes a sample to a number.
func sumSamples[T int16 | int32 | float32 | float64](number func(v T) uint32) func(data []byte) uint32 {
	return func(data []byte) uint32 {
		const prime = 65521
		a, b := uint32(0), uint32(0)
		for _, v := range avutil.View[T](data) {
			a = (a + number(v)) % prime
			b = (b + a) % prime
		}
		return a | b<<16
	}
}
