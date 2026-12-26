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

// Package codectest contains functions that encode and decode in the tests of the codecs.
package codectest

import (
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Encode gives packed or planar samples to an encoder and returns the packets. The garbage
// collector removes the packets, thus the caller does not release them.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the encoder.
//   - format: the format of the samples. The function returns the parameters of the stream in it.
//   - options: the options of the encoder. The map can be nil.
//   - planes: the samples of each plane.
func Encode(tb testing.TB, name string, format *avcodec.Parameters, options map[string]string, planes ...[]byte) []avcodec.Packet {
	tb.Helper()
	encoder, packets := OpenEncoder(tb, name, format, options)
	count, step := format.SampleFormat.Planes(format.Layout.Channels)
	if count != len(planes) {
		tb.Fatalf("got %d planes, want %d", len(planes), count)
	}
	frame := &avutil.Frame{
		SampleFormat: format.SampleFormat, SampleRate: format.SampleRate, Layout: format.Layout,
		Samples: len(planes[0]) / (step * format.SampleFormat.Size()),
	}
	frame.AllocateAudio()
	defer frame.Release()
	for i, plane := range planes {
		copy(frame.Data[i], plane)
	}
	for _, f := range []*avutil.Frame{frame, nil} {
		if err := encoder(f); err != nil {
			tb.Fatal(err)
		}
	}
	return packets()
}

// OpenEncoder makes an encoder. The results are the function that encodes a frame and the function that returns all packets.
// The second function also puts the parameters of the stream in format.
//
// Parameters: refer to [Encode].
func OpenEncoder(tb testing.TB, name string, format *avcodec.Parameters, options map[string]string) (encode func(*avutil.Frame) error, packets func() []avcodec.Packet) {
	tb.Helper()
	d, err := avcodec.EncoderByName(name)
	if err != nil {
		tb.Fatal(err)
	}
	e, err := avcodec.OpenEncoder(d, format, avutil.Rational{Num: 1, Den: format.SampleRate}, avutil.NewOptions(options))
	if err != nil {
		tb.Fatal(err)
	}
	var all []avcodec.Packet
	keep := func(p *avcodec.Packet) error {
		all = append(all, *p.Share())
		return nil
	}
	encode = func(f *avutil.Frame) error { return e.Encode(f, keep) }
	packets = func() []avcodec.Packet {
		*format = *e.Parameters()
		avcodec.Close(e)
		return all
	}
	return encode, packets
}

// Decode gives packets to the decoder of a stream. It returns the samples of each plane.
//
// Parameters:
//   - tb: the test.
//   - stream: the format of the stream.
//   - packets: the packets.
func Decode(tb testing.TB, stream *avcodec.Parameters, packets []avcodec.Packet) (planes [][]byte) {
	tb.Helper()
	d, err := avcodec.FindDecoder(stream.ID)
	if err != nil {
		tb.Fatal(err)
	}
	decoder, err := avcodec.OpenDecoder(d, stream, avutil.Rational{Num: 1, Den: stream.SampleRate}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	defer avcodec.Close(decoder)
	join := func(f *avutil.Frame) error {
		count, step := f.SampleFormat.Planes(f.Layout.Channels)
		if planes == nil {
			planes = make([][]byte, count)
		}
		for i := range planes {
			planes[i] = append(planes[i], f.Data[i][:f.Samples*step*f.SampleFormat.Size()]...)
		}
		return nil
	}
	for i := range packets {
		if err := decoder.Decode(&packets[i], join); err != nil {
			tb.Fatal(err)
		}
	}
	if err := decoder.Decode(nil, join); err != nil {
		tb.Fatal(err)
	}
	return planes
}

// Parse returns the packets that the parser of a codec finds in a stream.
//
// Parameters:
//   - tb: the test.
//   - id: the codec.
//   - data: the stream.
//   - block: the number of bytes for each call.
func Parse(tb testing.TB, id avcodec.ID, data []byte, block int) (packets [][]byte) {
	tb.Helper()
	parser, format := avcodec.NewParser(id), avcodec.Parameters{Type: avcodec.Audio, ID: id}
	for idle := 0; ; {
		part := data[:min(block, len(data))]
		frame, used := parser.Parse(&format, part, avutil.NoTimestamp, avutil.NoTimestamp, -1)
		data = data[used:]
		if len(frame) > 0 {
			packets = append(packets, slices.Clone(frame))
		} else if len(part) == 0 {
			return packets
		}
		if idle++; used > 0 {
			idle = 0
		}
		if idle > 10 {
			tb.Fatal("the parser does not use the data")
		}
	}
}
