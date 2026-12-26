// WMA 9/3/PRO compatible decoder
// Copyright (c) 2007 Baptiste Coudurier, Benjamin Larsson, Ulion
// Copyright (c) 2008 - 2009 Sascha Sommer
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

// Ported to Go from libavcodec/wmaprodec.c and libavcodec/xma_parser.c in FFmpeg 9.1.

package wma

import (
	"cmp"
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "xma", Codecs: []avcodec.ID{"xma2"}, New: func() avcodec.FrameParser { return new(xmaParser) },
	})
}

const (
	xmaPacketSize  = 2048
	xmaFlags       = 0x10d6 // The flags that the header of WMA Pro has. XMA always uses the same ones.
	xmaKept        = 4096   // The number of samples that the decoder keeps until it knows the end of the stream.
	xmaDelay       = 64
	maxXMAStreams  = 8
	maxXMAChannels = 2 // The largest number of channels in a stream.
)

// xmaStream is one of the streams that together have all channels. The streams have their own packets.
type xmaStream struct {
	*proStream
	samples   [][]float32 // The samples of each channel that are not in a frame yet.
	isStarted bool
	isEnded   bool // The samples have the last half of the last frame.
}

// xmaDecoder converts packets to frames.
type xmaDecoder struct {
	audiodec.Base
	streams   []xmaStream
	current   int  // The stream that has the next packet.
	isFlushed bool // The decoder gave the last frame.

	trimStart, trimEnd int // The number of samples to remove at the start and at the end of the stream.
}

// newXMADecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newXMADecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &xmaDecoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar)}
	data := stream.Extradata
	var channels []int
	switch {
	case d.Channels() < 1 || d.Channels() > maxXMAStreams*maxXMAChannels:
		return nil, audiodec.ErrChannels
	case stream.ID == "xma2" && len(data) == 34:
		d.Stream.Layout = avutil.ChannelLayout{Channels: d.Channels()}
		if mask := binary.LittleEndian.Uint32(data[2:]); mask != 0 {
			d.Stream.Layout = avutil.LayoutFromMask(uint64(mask))
		}
		for i := range int(binary.LittleEndian.Uint16(data)) {
			count := maxXMAChannels
			if (i+1)*maxXMAChannels > d.Channels() {
				count = 1
			}
			channels = append(channels, count)
		}
	case stream.ID == "xma2" && len(data) >= 2:
		size := 40
		if data[0] == 3 {
			size = 32
		}
		channels = readXMAChannels(data, size, 4, int(data[1]), 0)
	case stream.ID == "xma1" && len(data) >= 5:
		channels = readXMAChannels(data, 8, 20, int(data[4]), 17)
	}
	if len(channels) == 0 || len(channels) > maxXMAStreams {
		return nil, audiodec.ErrHeader
	}

	total := 0
	d.streams = make([]xmaStream, len(channels))
	for i, count := range channels {
		if count > maxXMAChannels {
			return nil, audiodec.ErrChannels
		}
		s, err := newProStream(kindXMA, xmaPacketSize, xmaFlags, stream.SampleRate, 16, count)
		if err != nil {
			return nil, err
		}
		x := &d.streams[i]
		x.proStream, x.samples = s, make([][]float32, count)
		s.planes = x.grow
		total += count
	}
	if total != d.Channels() {
		return nil, audiodec.ErrChannels
	}
	return d, nil
}

// readXMAChannels reads the number of channels in each stream.
//
// Parameters:
//   - data: the header.
//   - start: the size of the part of the header for all streams.
//   - size: the size of the part for each stream.
//   - count: the number of streams.
//   - position: the position of the number of channels in the part for a stream.
func readXMAChannels(data []byte, start, size, count, position int) (channels []int) {
	if len(data) != start+size*count {
		return nil
	}
	for part := range slices.Chunk(data[start:], size) {
		channels = append(channels, int(part[position]))
	}
	return channels
}

// grow returns memory for the samples of a frame. The memory comes after the samples that the stream has.
func (x *xmaStream) grow() [][]float32 {
	planes := make([][]float32, len(x.samples))
	for ch, samples := range x.samples {
		n := len(samples)
		x.samples[ch] = slices.Grow(samples, x.frameSize)[:n+x.frameSize]
		planes[ch] = x.samples[ch][n:]
	}
	return planes
}

// Delay implements [avcodec.Delayer].
func (d *xmaDecoder) Delay() int { return xmaDelay }

// Flush removes the effect of the packets before the next one.
func (d *xmaDecoder) Flush() {
	for i := range d.streams {
		x := &d.streams[i]
		x.flush()
		x.isEnded = false
		for ch := range x.samples {
			x.samples[ch] = x.samples[ch][:0]
		}
	}
	d.current, d.isFlushed = 0, false
}

// Decode implements [avcodec.Decoder].
func (d *xmaDecoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet != nil {
		return d.Run(packet, emit, func(data []byte) (int, error) { return d.Until(data, d.decodeFrame) })
	}
	for {
		d.finish()
		if d.Frame() == nil {
			return nil
		}
		if err := d.Send(emit, avutil.NoTimestamp, 0); err != nil {
			return err
		}
	}
}

// decodeFrame decodes the next frame of a stream.
//
// Parameters:
//   - data: the packets, from the position of the frame.
func (d *xmaDecoder) decodeFrame(data []byte) (used int, err error) {
	x := &d.streams[d.current]
	x.isStarted = true
	before := len(x.samples[0])
	used, err = x.next(data)
	if err != nil && len(x.samples[0]) == before {
		d.current = 0
		return 0, err
	}
	d.trimStart = cmp.Or(d.streams[0].trimStart, d.trimStart)
	d.trimEnd = cmp.Or(d.streams[0].trimEnd, d.trimEnd)
	if x.isDone || x.isLost {
		count := d.endPacket()
		d.join(count - min(count, xmaKept))
	}
	return used, err
}

// endPacket finds the stream that has the next packet. It returns the number of samples that all channels have.
func (d *xmaDecoder) endPacket() (count int) {
	if d.streams[d.current].skip != 0 {
		d.current = 0
		for i := range d.streams {
			if d.streams[i].skip < d.streams[d.current].skip {
				d.current = i
			}
		}
	}
	count = len(d.streams[0].samples[0])
	for i := range d.streams {
		x := &d.streams[i]
		x.skip = max(x.skip-1, 0)
		count = min(count, len(x.samples[0]))
	}
	return count
}

// join makes a frame from the samples of all streams.
//
// Parameters:
//   - count: the number of samples. If it is zero, there is no frame.
func (d *xmaDecoder) join(count int) {
	if count <= 0 || d.isFlushed {
		return
	}
	planes := audiodec.Planes[float32](d.NewFrame(count))
	for i := range d.streams {
		x := &d.streams[i]
		for ch, samples := range x.samples {
			copy(planes[ch], samples)
			x.samples[ch] = samples[:copy(samples, samples[count:])]
		}
		planes = planes[len(x.samples):]
	}
}

// finish makes a frame from the samples that remain after the last packet.
func (d *xmaDecoder) finish() {
	if x := &d.streams[d.current]; !x.isEnded {
		for ch, plane := range x.grow() {
			half := len(plane) / 2
			copy(plane, x.channel[ch].output[:half])
			clear(plane[half:])
		}
		x.isStarted = true
	}
	isLast := true
	for i := range d.streams {
		x := &d.streams[i]
		if x.isStarted {
			x.isEnded, x.isDone = true, true
		}
		isLast = isLast && x.isEnded
	}
	count := d.endPacket()
	if isLast {
		const removed = 3 * xmaDelay // The part of these samples that is not in the output, or that the caller removes.
		count -= min(max(d.trimStart+d.trimEnd-removed, 0), count)
	}
	d.join(count)
	d.isFlushed = d.isFlushed || isLast
}

// xmaParser finds the duration of packets.
type xmaParser struct {
	skip int // The number of packets before the next packet of the first stream.
}

// Parse implements [avcodec.FrameParser].
func (x *xmaParser) Parse(p *avcodec.Parser, _ *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if len(data)%xmaPacketSize == 0 {
		p.Duration = 0
		for packet := range slices.Chunk(data, xmaPacketSize) {
			if x.skip == 0 {
				p.Duration += int(packet[0]) * 128
				x.skip = int(packet[3]) + 1
			}
			x.skip--
		}
		p.Key = avcodec.KeyNo
		if p.Duration > 0 {
			p.Key = avcodec.KeyYes
		}
	}
	return data, len(data)
}
