// RTP input of Vorbis and Theora
// Copyright (c) 2009 Colin McQuillian
// Copyright (c) 2010 Josh Allmann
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

// Ported to Go from libavformat/rtpdec_xiph.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/vp3"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// xiphUnpacker receives Vorbis and Theora. Refer to RFC 5215.
type xiphUnpacker struct {
	*Receiver
	assembly
	configuration uint32 // The number of the configuration. The packets must have the same number.
}

// newXiphUnpacker makes a [xiphUnpacker].
//
// Parameters:
//   - r: the receiver.
func newXiphUnpacker(r *Receiver) (unpacker, error) { return &xiphUnpacker{Receiver: r}, nil }

// parameter implements [configurable].
func (x *xiphUnpacker) parameter(name, value string) error {
	switch name {
	case "sampling":
		formats := map[string]avutil.PixelFormat{
			"YCbCr-4:2:0": avutil.PixelFormatYUV420P, "YCbCr-4:4:4": avutil.PixelFormatYUV444P,
			"YCbCr-4:2:2": avutil.PixelFormatYUV422P,
			"YCbCr-4:4:2": avutil.PixelFormatYUV422P, // FFmpeg writes this name.
		}
		format, known := formats[value]
		if !known {
			return fmt.Errorf("the pixel format %q: %w", value, avutil.ErrUnsupported)
		}
		x.Stream.PixelFormat = format
	case "width":
		x.Stream.Width = number(value)
	case "height":
		x.Stream.Height = number(value)
	case "configuration":
		return x.readConfiguration(value)
	}
	return nil
}

// isTheora tells if the stream is a video.
func (x *xiphUnpacker) isTheora() bool { return x.Stream.Type == avcodec.Video }

// finish makes a packet.
//
// Parameters:
//   - frame: the data.
func (x *xiphUnpacker) finish(frame []byte) {
	const difference = 0x40 // This bit is zero in the first byte of a key frame of Theora.
	x.emit(frame).Key = !x.isTheora() || len(frame) > 0 && frame[0]&difference == 0
}

// configure implements [configurable].
func (*xiphUnpacker) configure() error { return nil }

// readConfiguration reads the headers of the stream.
//
// Parameters:
//   - text: the headers in the form base64.
func (x *xiphUnpacker) readConfiguration(text string) error {
	data, err := decodeBase64(text)
	if err != nil {
		return err
	}
	const fixedSize = 9
	if len(data) < fixedSize {
		return errShort
	}
	count := binary.BigEndian.Uint32(data)
	x.configuration = binary.BigEndian.Uint32(data[3:]) & 0xFFFFFF
	size := int(binary.BigEndian.Uint16(data[7:]))
	data = data[fixedSize:]
	var numbers [3]int // The number of headers minus one, and the sizes of the first two headers.
	for i := range numbers {
		if numbers[i], data = readBase128(data); data == nil {
			return errShort
		}
	}
	first, second := numbers[1], numbers[2]
	if count != 1 || numbers[0] > 3 {
		return fmt.Errorf("%d configurations with %d headers: %w", count, numbers[0]+1, avutil.ErrUnsupported)
	}
	if size != len(data) || first > size || second > size-first {
		return errSize
	}
	if x.isTheora() {
		if header, err := vp3.ReadTheoraHeader(data[:first]); err == nil {
			x.Stream.SampleAspect = header.Aspect
		}
	}
	x.Stream.Extradata = xiph.Join([3][]byte{data[:first], data[first : first+second], data[first+second:]})
	return nil
}

// readBase128 reads a number with 7 bits in each byte.
//
// Parameters:
//   - data: the bytes.
//
// The second result is the data after the number. It is nil if the number is not complete.
func readBase128(data []byte) (value int, rest []byte) {
	for i, b := range data {
		if i == 4 {
			break // The number is too large.
		}
		if value = value<<7 | int(b&0x7F); b < 0x80 {
			return value, data[i+1:]
		}
	}
	return 0, nil
}

// unpack implements [unpacker].
func (x *xiphUnpacker) unpack(a *arrival) error {
	const headerSize = 6
	const complete, first, last = 0, 1, 3 // The types of parts. The other type is a part in the middle.
	if len(a.data) < headerSize {
		return errShort
	}
	header := binary.BigEndian.Uint32(a.data)
	part, contents, count := header>>6&3, header>>4&3, int(header&15)
	switch {
	case header>>8 != x.configuration:
		return fmt.Errorf("a change of the configuration: %w", avutil.ErrUnsupported)
	case contents != 0:
		return fmt.Errorf("configuration packets in the stream: %w", avutil.ErrUnsupported)
	}
	data := a.data[headerSize-2:]
	next := func() ([]byte, error) {
		if len(data) < 2 {
			return nil, errShort
		}
		size := int(binary.BigEndian.Uint16(data))
		if data = data[2:]; size > len(data) {
			return nil, errSize
		}
		frame := data[:size]
		data = data[size:]
		return frame, nil
	}
	if part == complete {
		for range max(count, 1) {
			frame, err := next()
			if err != nil {
				return err
			}
			x.finish(frame)
		}
		return nil
	}
	fragment, err := next()
	if err != nil {
		return err
	}
	if part == first {
		x.start(a.time)
	}
	if err := x.add(a.time, fragment); err != nil || part != last {
		return err
	}
	x.finish(x.close())
	return nil
}
