// The format of the CRI video library
// Copyright (c) 2023 Paul B Mahol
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

// Ported to Go from libavformat/usmdec.c in FFmpeg 9.1.

package oldvideo

import (
	"bytes"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "usm", LongName: "CRI USM", Extensions: []string{"usm"}},
		GenericIndex: true, NoByteSeek: true, NoBinarySearch: true,
	}, func(start audiofile.Head) int {
		if start.Has(0, "CRID") && start.Number(little, 4) != 0 {
			return avformat.ProbeScoreMax / 3
		}
		return 0
	}, openCRI)
}

// criTypes contains the types of the chunks that belong to a stream.
var criTypes = map[string]avcodec.MediaType{"@SFV": avcodec.Video, "@ALP": avcodec.Video, "@SFA": avcodec.Audio, "@SBT": avcodec.Subtitle}

// criAudio and criVideo contain the codecs for the numbers in the file.
var (
	criAudio = map[int64]avcodec.ID{2: criADX, 4: "hca"}
	criVideo = map[int64]avcodec.ID{1: avcodec.MPEG1Video, 5: avcodec.H264, 9: "vp9"}
)

const criADX avcodec.ID = "adpcm_adx"

// criKey identifies a channel. Each type of chunk has 256 channels.
type criKey struct {
	mark   string
	number byte
}

// criChannel describes a channel. The program adds a stream when it finds the first packet.
type criChannel struct {
	stream *avformat.Stream
	format avcodec.Parameters
	rate   avutil.Rational // The number of units of time in one second.
	frames int64
	length int64
	first  int64 // The position of the first packet.
}

// cri reads USM files.
type cri struct {
	*file
	channels map[criKey]*criChannel
}

func openCRI(f *file) error {
	c := &cri{file: f, channels: map[criKey]*criChannel{}}
	f.in.NoHeader = true
	f.read = c.readPacket
	return nil
}

func (c *cri) readPacket(p *avcodec.Packet) error {
	for {
		position := c.Tell()
		mark, size := c.Tag(), c.Big32()
		if size == 0 {
			return fmt.Errorf("a chunk has no data: %w", avutil.ErrInvalidData)
		}
		if _, isStream := criTypes[mark]; !isStream {
			c.Skip(int64(size))
			continue
		}
		found, err := c.readChunk(p, mark, size)
		if err != nil {
			return err
		}
		if found {
			p.Position = position
			return nil
		}
	}
}

// readChunk reads a chunk of a stream. The result is true if the chunk had a packet with data.
//
// Parameters:
//   - p: receives the packet.
//   - mark: the type of the chunk.
//   - size: the size of the chunk.
func (c *cri) readChunk(p *avcodec.Packet, mark string, size uint32) (found bool, err error) {
	const data, description = 0, 1
	start := c.Tell()
	c.Skip(1)
	offset, padding := int64(c.Byte()), int64(c.Big16())
	key := criKey{mark: mark, number: c.Byte()}
	c.Skip(2)
	kind := c.Byte()
	c.Skip(4)
	rate := int(int32(c.Big32()))
	c.Skip(8)
	c.Skip(max(0, c.Tell()-start-offset))

	channel := c.channels[key]
	switch {
	case kind == description && channel == nil:
		channel = &criChannel{format: avcodec.Parameters{Type: criTypes[mark], ID: avcodec.None}}
		c.channels[key] = channel
		if err := c.readTable(channel, mark, size); err != nil {
			return false, err
		}
	case kind == data && channel != nil:
		position := c.Tell()
		length := size - uint32(position-start) - uint32(padding)
		if channel.stream == nil {
			c.addStream(channel, rate)
			channel.first = position
			if channel.format.ID == criADX {
				// The first packet is the header of the ADX file.
				if channel.stream.Extradata, err = c.Bytes(int64(length)); err != nil {
					return false, err
				}
				c.Skip(padding)
				break
			}
		}
		read := uint32(0)
		if position == channel.first && channel.format.ID == criADX {
			c.Skip(int64(length))
		} else if err := c.ReadPacket(p, int(int32(length))); err != nil {
			return false, err
		} else {
			read = uint32(len(p.Data))
			p.Stream = channel.stream.Index
		}
		c.Skip(padding)
		if read != length {
			return false, fmt.Errorf("a packet is not complete: %w", avutil.ErrInvalidData)
		}
		return read > 0, nil
	}
	c.Skip(max(0, int64(size)-(c.Tell()-start)))
	return false, avformat.ErrAgain
}

// addStream adds the stream of a channel.
//
// Parameters:
//   - channel: the channel.
//   - rate: 100 times the number of units of time in one second. The program uses it if the description has no rate.
func (c *cri) addStream(channel *criChannel, rate int) {
	if channel.rate.Num == 0 || channel.rate.Den == 0 {
		channel.rate = avutil.Rational{Num: rate, Den: 100}
	}
	s := c.in.AddStream(channel.format, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, int64(channel.rate.Den), int64(channel.rate.Num))
	s.Parsing, s.Start = avformat.ParseTimestamps, 0
	switch channel.format.Type {
	case avcodec.Video:
		s.Frames = channel.frames
	case avcodec.Audio:
		s.Duration = channel.length
	}
	channel.stream = s
}

// criTable reads numbers from a part of a table. After the end, all numbers are zero.
type criTable []byte

// next reads a number.
//
// Parameters:
//   - size: the number of bytes.
func (t *criTable) next(size int) (value uint64) {
	if len(*t) < size {
		*t = nil
		return 0
	}
	for _, b := range (*t)[:size] {
		value = value<<8 | uint64(b)
	}
	*t = (*t)[size:]
	return value
}

// readTable reads the table that describes a channel. A table has a list of columns. The values are in the list, or in a second list.
//
// Parameters:
//   - channel: receives the values.
//   - mark: the type of the chunk.
//   - most: the size of the chunk.
func (c *cri) readTable(channel *criChannel, mark string, most uint32) error {
	const inList = 1 // The value is in the list of the columns.
	kind, size := c.Tag(), c.Big32()
	if kind != "@UTF" || size == 0 || size >= most {
		return fmt.Errorf("the table of a channel is not correct: %w", avutil.ErrInvalidData)
	}
	data, err := c.exact(int64(size))
	if err != nil {
		return err
	}
	list := criTable(data)
	valuesAt, textsAt := uint32(list.next(4)), uint32(list.next(4))
	list.next(8)
	columns, width, rows := int(list.next(2)), int(list.next(2)), list.next(4)
	values := criTable(data[min(int(valuesAt), len(data)):])
	if rows == 0 || len(values) < width {
		return fmt.Errorf("the table of a channel is not complete: %w", avutil.ErrInvalidData)
	}
	values = values[:width]
	fps := avutil.Rational{}
	for range columns {
		flags, at := list.next(1), textsAt+uint32(list.next(4))
		if int32(at) < 0 {
			at = 0
		}
		name, _, _ := bytes.Cut(data[min(int(at), len(data)):], []byte{0})
		source := &values
		if flags>>5 == inList {
			source = &list
		}
		channel.set(mark, string(name), source.value(flags&0x1F), &fps)
	}
	if mark == "@SFV" && fps.Num != 0 && fps.Den != 0 {
		channel.rate = fps
	}
	return nil
}

// value reads a value of a column. The result is -1 if the type is not a number.
//
// Parameters:
//   - kind: the type.
func (t *criTable) value(kind uint64) int64 {
	switch kind {
	case 0x10, 0x11:
		return int64(t.next(1))
	case 0x12, 0x13:
		return int64(t.next(2))
	case 0x14, 0x15:
		return int64(t.next(4))
	case 0x16, 0x17:
		return int64(t.next(8))
	case 0x18:
		return int64(math.Float32frombits(uint32(t.next(4))))
	case 0x19:
		return int64(math.Float64frombits(t.next(8)))
	}
	return -1
}

// set changes a property of a channel.
//
// Parameters:
//   - mark: the type of the chunk.
//   - name: the name of the property.
//   - value: the value.
//   - fps: receives the parts of the frame rate.
func (c *criChannel) set(mark, name string, value int64, fps *avutil.Rational) {
	number := int(int32(value))
	switch criTypes[mark] {
	case avcodec.Audio:
		switch name {
		case "sampling_rate":
			c.rate, c.format.SampleRate = avutil.Rational{Num: number, Den: 1}, number
		case "num_channels":
			c.format.Layout.Channels = number
		case "total_samples":
			c.length = value
		case "audio_codec":
			if id := criAudio[value]; id != "" {
				c.format.ID = id
			}
		}
	case avcodec.Video:
		switch name {
		case "width":
			c.format.Width = number
		case "height":
			c.format.Height = number
		case "total_frames":
			c.frames = int64(number)
		case "framerate_n":
			fps.Num = number
		case "framerate_d":
			fps.Den = number
		case "mpeg_codec":
			if id := criVideo[value]; id != "" {
				c.format.ID = id
			}
		}
	}
}
