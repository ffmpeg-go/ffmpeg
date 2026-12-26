// Packets and headers of Opus
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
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

// Ported to Go from libavcodec/opus/tab.c and libavcodec/opus/parse.c in FFmpeg 9.1.

// Package opus contains the decoder and the parser for Opus.
package opus

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec/vorbis"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// SampleRate is the sample rate of the output of each decoder. The times of Opus use it.
const SampleRate = 48000

const (
	maxFrameSize      = 1275 // The largest number of bytes in a frame.
	maxFrames         = 48
	maxPacketDuration = 5760 // The largest number of samples in a packet: 120 ms.
)

// mode is the method that a frame uses.
type mode uint8

const (
	modeSilk   mode = iota // For a voice.
	modeHybrid             // Silk for the low frequencies and CELT for the high ones.
	modeCelt               // For all types of sound.
)

// bandwidth is the range of the frequencies in a frame.
type bandwidth uint8

const (
	narrowBand bandwidth = iota
	mediumBand
	wideBand
	superWideBand
	fullBand
)

// packetInfo describes a packet of one stream.
type packetInfo struct {
	mode      mode
	bandwidth bandwidth
	isStereo  bool
	duration  int // The number of samples in each frame.
	size      int // The number of bytes in the packet, with the padding.
	frames    []frameRange
	memory    [maxFrames]frameRange
}

// frameRange is the position of a frame in a packet.
type frameRange struct{ offset, size int }

// frameDuration returns the number of samples in a frame.
//
// Parameters:
//   - first: the first byte of the packet.
func frameDuration(first byte) int {
	switch config := int(first >> 3); {
	case config < 12:
		return max(480, 960*(config&3))
	case config < 16:
		return 480 << (config & 1)
	default:
		return 120 << (config & 3)
	}
}

// PacketDuration returns the number of samples in a packet. The second result is false if the packet is damaged.
//
// Parameters:
//   - packet: the packet.
func PacketDuration(packet []byte) (samples int64, correct bool) {
	if len(packet) == 0 {
		return 0, false
	}
	frames := int64(1)
	switch packet[0] & 3 {
	case 1, 2:
		frames = 2
	case 3:
		if len(packet) < 2 {
			return 0, false
		}
		frames = int64(packet[1] & 0x3F)
	}
	return int64(frameDuration(packet[0])) * frames, true
}

// errPacket shows that the header of a packet is damaged.
var errPacket = fmt.Errorf("the header of an Opus packet is not correct: %w", avutil.ErrInvalidData)

// readSize reads the size of a frame.
//
// Parameters:
//   - data: the packet.
//   - position: the position of the size.
//
// The results are the size and the position after it. The size is negative if the packet is too short.
func readSize(data []byte, position int) (size, next int) {
	if position >= len(data) {
		return -1, position
	}
	size = int(data[position])
	if size < 252 {
		return size, position + 1
	}
	if position+1 >= len(data) {
		return -1, position
	}
	return size + 4*int(data[position+1]), position + 2
}

// parse reads the header of a packet.
//
// Parameters:
//   - data: the packet. More bytes can follow it if hasSize is true.
//   - hasSize: true if the header contains the size of the last frame. This is necessary if the packets of several streams
//     are together.
func (p *packetInfo) parse(data []byte, hasSize bool) error {
	if len(data) == 0 {
		return errPacket
	}
	code := data[0] & 3
	count, isVariable, padding, position := 1, false, 0, 1
	switch code {
	case 1, 2:
		count, isVariable = 2, code == 2
	case 3:
		if len(data) < 2 {
			return errPacket
		}
		flags := data[1]
		count, isVariable, position = int(flags&0x3F), flags&0x80 != 0, 2
		if count == 0 || count > maxFrames {
			return errPacket
		}
		if flags&0x40 != 0 {
			for next := byte(255); next == 255; position++ {
				if position >= len(data) {
					return errPacket
				}
				if next = data[position]; next == 255 {
					padding--
				}
				padding += int(next)
			}
		}
	}
	if code == 2 && len(data) < 2 {
		return errPacket
	}

	p.frames = p.memory[:count]
	coded := 0 // The number of bytes in all frames before the last one.
	if isVariable {
		for i := range p.frames[:count-1] {
			var size int
			if size, position = readSize(data, position); size < 0 {
				return errPacket
			}
			p.frames[i].size = size
			coded += size
		}
	}
	end := len(data)
	last := end - position - padding - coded
	if hasSize {
		if last, position = readSize(data, position); last < 0 {
			return errPacket
		}
	} else if !isVariable {
		if last%count != 0 {
			return errPacket
		}
		last /= count
	}
	if !isVariable {
		for i := range p.frames {
			p.frames[i].size = last
		}
		coded = last * (count - 1)
	}
	p.frames[count-1].size = last
	if hasSize {
		if end = position + coded + last + padding; end > len(data) {
			return errPacket
		}
	}
	// FFmpeg accepts some packets with a padding that is too large. The frames then have a negative size, and are silent. It
	// also accepts a last frame that is too large if the header has its size.
	if last < 0 && !(code == 3 && !isVariable && !hasSize) || last > maxFrameSize && !(code == 3 && (isVariable || hasSize)) {
		return errPacket
	}
	for i := range p.frames {
		p.frames[i].offset = position
		position += p.frames[i].size
	}

	p.size, p.duration, p.isStereo = end, frameDuration(data[0]), data[0]&4 != 0
	if p.duration*count > maxPacketDuration {
		return errPacket
	}
	switch config := data[0] >> 3; {
	case config < 12:
		p.mode, p.bandwidth = modeSilk, bandwidth(config>>2)
	case config < 16:
		p.mode, p.bandwidth = modeHybrid, superWideBand+bandwidth(config>>1&1)
	default:
		// CELT does not have the medium band.
		p.mode, p.bandwidth = modeCelt, bandwidth((config-16)>>2)
		if p.bandwidth > narrowBand {
			p.bandwidth++
		}
	}
	return nil
}

// channelSource tells where the samples of an output channel come from.
type channelSource struct {
	isSilent bool
	copyOf   int // The output channel with the same samples, or -1.
	stream   int
	channel  int // The channel in the stream.
}

// header contains the data of the extradata.
type header struct {
	layout        avutil.ChannelLayout
	delay         int // The number of samples to remove at the start.
	gain          int // In units of 1/256 dB.
	streams       int
	stereoStreams int // The first streams have two channels.
	sources       []channelSource
}

// parseHeader reads the extradata.
//
// Parameters:
//   - extradata: the extradata. It can be empty for one or two channels.
//   - channels: the number of channels if there is no extradata.
func parseHeader(extradata []byte, channels int) (*header, error) {
	if len(extradata) == 0 {
		if channels > 2 {
			return nil, fmt.Errorf("an Opus stream with %d channels has no header: %w", channels, avutil.ErrInvalidData)
		}
		extradata = make([]byte, 19)
		if extradata[9] = 2; channels == 1 {
			extradata[9] = 1
		}
	}
	incorrect := fmt.Errorf("the Opus header is not correct: %w", avutil.ErrInvalidData)
	if len(extradata) < 19 {
		return nil, incorrect
	}
	if version := extradata[8]; version > 15 {
		return nil, fmt.Errorf("the version %d of the Opus header: %w", version, avutil.ErrUnsupported)
	}
	channels = int(extradata[9])
	if channels == 0 {
		return nil, incorrect
	}
	h := &header{
		delay: int(binary.LittleEndian.Uint16(extradata[10:])), gain: int(int16(binary.LittleEndian.Uint16(extradata[16:]))),
		streams: 1, stereoStreams: channels - 1,
	}
	mapping, family := []byte{0, 1}, extradata[18]
	if family != 0 {
		if len(extradata) < 21+channels {
			return nil, incorrect
		}
		h.streams, h.stereoStreams, mapping = int(extradata[19]), int(extradata[20]), extradata[21:]
		if h.streams == 0 || h.stereoStreams > h.streams || h.streams+h.stereoStreams > 255 {
			return nil, incorrect
		}
	}
	order := func(i int) int { return i }
	switch family {
	case 0:
		if channels > 2 {
			return nil, incorrect
		}
		h.layout = vorbis.Layout(channels)
	case 1:
		if channels > len(vorbis.ChannelOrder) {
			return nil, incorrect
		}
		h.layout = vorbis.Layout(channels)
		order = func(i int) int { return int(vorbis.ChannelOrder[channels-1][i]) }
	case 2:
		var err error
		if h.layout, err = ambisonicLayout(channels); err != nil {
			return nil, err
		}
	case 255:
		h.layout = avutil.ChannelLayout{Channels: channels}
	default:
		return nil, fmt.Errorf("the channel mapping %d of Opus: %w", family, avutil.ErrUnsupported)
	}

	first := map[int]int{} // The first output channel for each channel in the streams.
	for i := range channels {
		index := int(mapping[order(i)])
		source := channelSource{copyOf: -1, isSilent: index == 255}
		if !source.isSilent {
			if index >= h.streams+h.stereoStreams {
				return nil, incorrect
			}
			if other, found := first[index]; found {
				source.copyOf = other
			} else {
				first[index] = i
			}
			if index < 2*h.stereoStreams {
				source.stream, source.channel = index/2, index&1
			} else {
				source.stream = index - h.stereoStreams
			}
		}
		h.sources = append(h.sources, source)
	}
	return h, nil
}

// ambisonicLayout returns the layout of a sound field. Two more channels can follow it.
//
// Parameters:
//   - channels: the number of channels.
func ambisonicLayout(channels int) (avutil.ChannelLayout, error) {
	side := int(squareRoot(uint32(channels)))
	extra := channels - side*side
	if extra != 0 && extra != 2 || channels > 227 {
		return avutil.ChannelLayout{}, fmt.Errorf("an Opus sound field with %d channels: %w", channels, avutil.ErrInvalidData)
	}
	list := make([]avutil.Channel, 0, channels)
	for i := range side * side {
		list = append(list, avutil.ChannelAmbisonic+avutil.Channel(i))
	}
	if extra != 0 {
		list = append(list, avutil.Stereo.List()...)
	}
	return avutil.OrderedLayout(list), nil
}
