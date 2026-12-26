// SEGA CRI ADX codec
// Copyright (c) 2001, 2003 BERO; Copyright (c) 2011 Justin Ruggles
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

// Ported to Go from libavcodec/adx.c, libavcodec/adxdec.c, libavcodec/adxenc.c and libavcodec/adx_parser.c in FFmpeg 9.1.

// Package adx contains the decoder, the encoder and the parser of the SEGA CRI ADX codec.
//
// The decoder adds the difference in each code to a prediction from the last two samples. The factors of the prediction
// depend on the sample rate.
package adx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These are the names of the codec.
const (
	ID       avcodec.ID = "adpcm_adx"
	longName            = "SEGA CRI ADX ADPCM"
)

// These are the values of the format.
const (
	BlockSize    = 18 // The number of bytes in a block of one channel.
	BlockSamples = 32

	Signature   = 0x8000 // The first 16 bits of a header.
	copyright   = "(c)CRI"
	headerSize  = 24 // The number of bytes in the shortest header.
	encoding    = 3
	sampleBits  = 4
	maxChannels = 6
	factorBits  = 12
	endMark     = 0x8000 // This bit is set in the first 16 bits of the last block.
)

func init() {
	descriptor := avcodec.Descriptor{Name: string(ID), LongName: longName, ID: ID, Type: avcodec.Audio}
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: descriptor, ChannelsFromData: true, New: newDecoder})
	descriptor.Options = []string{"b"}
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: descriptor, SampleFormats: []avutil.SampleFormat{avutil.SampleS16}, New: newEncoder,
	})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "adx", Codecs: []avcodec.ID{ID}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

var errPacket = fmt.Errorf("incorrect ADX data: %w", avutil.ErrInvalidData)

// predictor calculates a sample from the last two samples.
type predictor struct{ first, second int }

// newPredictor calculates the factors.
//
// Parameters:
//   - cutoff: the frequency of the filter.
//   - rate: the sample rate.
func newPredictor(cutoff, rate int) predictor {
	a := math.Sqrt2 - libm.Cos(2*math.Pi*float64(cutoff)/float64(rate))
	const b = math.Sqrt2 - 1.0
	c := (a - math.Sqrt((a+b)*(a-b))) / b
	round := func(v float64) int { return int(math.RoundToEven(float64(float32(v)))) }
	return predictor{round(c * 2 * (1 << factorBits)), round(-(c * c) * (1 << factorBits))}
}

// predict returns the prediction for the next sample.
//
// Parameters:
//   - s: the state of the channel.
func (p predictor) predict(s *adpcm.State) int {
	return (p.first*s.Sample1 + p.second*s.Sample2) >> factorBits
}

// decoder converts packets to frames.
type decoder struct {
	stream    avcodec.Parameters
	predictor predictor
	states    [maxChannels]adpcm.State
	hasHeader bool
	atEnd     bool
	frame     avutil.Frame
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{stream: *stream}
	if len(stream.Extradata) >= headerSize {
		if _, err := d.readHeader(stream.Extradata); err != nil {
			return nil, err
		}
	}
	d.stream.SampleFormat = avutil.SampleS16Planar
	return d, nil
}

// readHeader reads the header of a stream. It returns the position of the first block.
//
// Parameters:
//   - data: the header.
func (d *decoder) readHeader(data []byte) (offset int, err error) {
	if len(data) < headerSize || binary.BigEndian.Uint16(data) != Signature {
		return 0, errPacket
	}
	offset = int(binary.BigEndian.Uint16(data[2:])) + 4
	if end := offset - len(copyright); len(data) >= offset && end >= 0 && string(data[end:offset]) != copyright {
		return 0, errPacket
	}
	if data[4] != encoding || data[5] != BlockSize || data[6] != sampleBits {
		return 0, fmt.Errorf("this ADX format is not supported: %w", avutil.ErrInvalidData)
	}
	channels, rate := int(data[7]), int(binary.BigEndian.Uint32(data[8:]))
	if channels == 0 || channels > maxChannels || rate == 0 || rate > math.MaxInt32/(channels*BlockSize*8) {
		return 0, errPacket
	}
	if d.stream.Layout.Channels != channels {
		d.stream.Layout = avutil.ChannelLayout{Channels: channels}
	}
	d.stream.SampleRate = rate
	d.stream.BitRate = int64(rate) * int64(channels) * BlockSize * 8 / BlockSamples
	d.predictor = newPredictor(int(binary.BigEndian.Uint16(data[16:])), rate)
	d.hasHeader = true
	return offset, nil
}

// Parameters returns the format of the frames.
func (d *decoder) Parameters() *avcodec.Parameters { return &d.stream }

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() { d.states, d.atEnd = [maxChannels]adpcm.State{}, false }

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	if header := packet.SideData.Get(avcodec.SideNewExtradata); len(header) > 0 {
		channels := d.stream.Layout.Channels
		if _, err := d.readHeader(header); err != nil {
			return err
		}
		if d.atEnd = false; channels != d.stream.Layout.Channels {
			d.Flush()
		}
	}
	if d.atEnd {
		return nil
	}
	data := packet.Data
	if !d.hasHeader {
		offset, err := d.readHeader(data)
		if err != nil {
			return err
		}
		if len(data) < offset {
			return errPacket
		}
		data = data[offset:]
	}
	channels := d.stream.Layout.Channels
	count := len(data) / (BlockSize * channels)
	if count == 0 || len(data)%(BlockSize*channels) != 0 {
		if len(data) >= 4 && isEnd(data) {
			d.atEnd = true
			return nil
		}
		return errPacket
	}

	f := &d.frame
	f.SampleFormat, f.SampleRate, f.Layout, f.Samples = d.stream.SampleFormat, d.stream.SampleRate, d.stream.Layout, count*BlockSamples
	f.PTS, f.Duration, f.Key = packet.PTS, packet.Duration, true
	f.AllocateAudio()
	defer f.Release()
	f.Samples = 0
blocks:
	for range count {
		for c := range channels {
			if isEnd(data) {
				d.atEnd = true
				break blocks
			}
			d.decodeBlock(avutil.View[int16](f.Data[c])[f.Samples:][:BlockSamples], data[:BlockSize], c)
			data = data[BlockSize:]
		}
		f.Samples += BlockSamples
	}
	if f.Samples == 0 {
		return nil
	}
	return emit(f)
}

// isEnd tells if a block is the last one, which has no sound.
//
// Parameters:
//   - block: the block.
func isEnd(block []byte) bool { return binary.BigEndian.Uint16(block)&endMark != 0 }

// decodeBlock reads one block. The first 16 bits are the scale of all codes.
//
// Parameters:
//   - out: the memory for the samples.
//   - block: the block.
//   - channel: the channel.
func (d *decoder) decodeBlock(out []int16, block []byte, channel int) {
	s, p := d.states[channel], d.predictor
	scale := int(binary.BigEndian.Uint16(block))
	for i, codes := range block[2:BlockSize] {
		high, low := int(int8(codes))>>4, int(int8(codes<<4))>>4
		for j, code := range [2]int{high, low} {
			sample := adpcm.Clip16(code*scale + p.predict(&s))
			s.Sample2, s.Sample1 = s.Sample1, sample
			out[2*i+j] = int16(sample)
		}
	}
	d.states[channel] = s
}

// These are the values in the header that the encoder writes.
const (
	encoderHeaderSize = 36
	encoderCutoff     = 500 // Other values are possible, but this one operates correctly for most sounds.
	encoderVersion    = 3
)

// encoder converts frames to packets.
type encoder struct {
	parameters avcodec.Parameters
	predictor  predictor
	states     [2]adpcm.State
	started    bool
	finished   bool
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{parameters: *frames, predictor: newPredictor(encoderCutoff, frames.SampleRate)}
	if channels := frames.Layout.Channels; channels < 1 || channels > len(e.states) {
		return nil, errors.New("invalid number of channels")
	}
	p := &e.parameters
	p.ID, p.Tag, p.FrameSize = ID, 0, BlockSamples
	p.BitRate = int64(options.Int("b", 128_000, 0, math.MaxInt64)) // It has no effect, but some formats contain it.
	return e, nil
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode makes a packet from one frame. The first packet starts with the header, and the last packet only marks the end.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	var packet avcodec.Packet
	defer packet.Release()
	if frame == nil {
		if e.finished {
			return nil
		}
		e.finished = true
		packet.Allocate(BlockSize)
		clear(packet.Data)
		binary.BigEndian.PutUint16(packet.Data, endMark|1)
		binary.BigEndian.PutUint16(packet.Data[2:], BlockSize-4) // The number of bytes that follow.
		packet.PTS, packet.DTS, packet.Key = avutil.NoTimestamp, avutil.NoTimestamp, true
		return emit(&packet)
	}
	channels := e.parameters.Layout.Channels
	size := BlockSize * channels
	if !e.started {
		size += encoderHeaderSize
	}
	packet.Allocate(size)
	out := packet.Data
	if !e.started {
		e.started = true
		e.writeHeader(out[:encoderHeaderSize])
		out = out[encoderHeaderSize:]
	}
	samples := avutil.View[int16](frame.Data[0])
	for c := range channels {
		var block [BlockSamples]int
		for i := range block {
			block[i] = int(samples[i*channels+c])
		}
		e.encodeBlock(out[c*BlockSize:][:BlockSize], &block, c)
	}
	packet.SetAudioTimes(frame, 0)
	return emit(&packet)
}

// writeHeader writes the header of the stream.
//
// Parameters:
//   - out: the memory for the header.
func (e *encoder) writeHeader(out []byte) {
	clear(out)
	binary.BigEndian.PutUint16(out, Signature)
	binary.BigEndian.PutUint16(out[2:], encoderHeaderSize-4)
	out[4], out[5], out[6], out[7] = encoding, BlockSize, sampleBits, byte(e.parameters.Layout.Channels)
	binary.BigEndian.PutUint32(out[8:], uint32(e.parameters.SampleRate))
	binary.BigEndian.PutUint16(out[16:], encoderCutoff)
	out[18] = encoderVersion
	copy(out[encoderHeaderSize-len(copyright):], copyright)
}

// encodeBlock writes one block.
//
// Parameters:
//   - out: the memory for the block.
//   - samples: the samples.
//   - channel: the channel.
func (e *encoder) encodeBlock(out []byte, samples *[BlockSamples]int, channel int) {
	s, p := e.states[channel], e.predictor
	// predict of the encoder rounds in the opposite direction, because the C version changes the sign before the shift.
	predict := func(s *adpcm.State) int { return -((-p.first*s.Sample1 - p.second*s.Sample2) >> factorBits) }
	least, most := 0, 0
	for _, sample := range samples {
		difference := sample - predict(&s)
		least, most = min(least, difference), max(most, difference)
		s.Sample2, s.Sample1 = s.Sample1, sample
	}
	clear(out)
	if least == 0 && most == 0 {
		e.states[channel] = s
		return
	}
	scale := max(most/7, -least/8, 1)
	binary.BigEndian.PutUint16(out, uint16(scale))
	s = e.states[channel]
	for i, sample := range samples {
		difference := sample - predict(&s)
		half := scale >> 1
		if difference < 0 {
			half = -half
		}
		code := min(max((difference+half)/scale, -8), 7)
		out[2+i/2] |= byte(code&15) << (4 * (^i & 1))
		s.Sample2, s.Sample1 = s.Sample1, code*scale+p.predict(&s)
	}
	e.states[channel] = s
}

// parser divides a stream into blocks. The first packet also has the header.
type parser struct {
	avcodec.Combiner
	hasHeader bool
	blockSize int // For all channels.
	remaining int // The number of bytes that the present packet does not have yet.
	examined  int // The number of bytes that a call left, and in which there is no header.
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if !p.hasHeader {
		p.findHeader(data)
	}
	if !p.hasHeader && p.blockSize == 0 {
		p.blockSize = stream.Layout.Channels * BlockSize
	}
	next := avcodec.NotFound
	if p.blockSize > 0 {
		if p.remaining == 0 {
			p.remaining = p.blockSize
		}
		if p.remaining <= len(data) {
			next, p.remaining = p.remaining, 0
		} else {
			p.remaining -= len(data)
		}
	}
	frame, complete := p.Combine(next, data)
	if !complete || len(frame) == 0 {
		return nil, len(data)
	}
	parent.Duration = BlockSamples
	used = max(next, 0)
	p.examined = len(data) - used
	return frame, used
}

// findHeader looks for the fields of a header that always have the same value.
//
// Parameters:
//   - data: the next bytes.
func (p *parser) findHeader(data []byte) {
	const fields, mask = Signature<<48 | encoding<<24 | BlockSize<<16 | sampleBits<<8, 0xFFFF0000FFFFFF00
	start := min(p.examined, len(data))
	p.examined = 0
	for i, b := range data[start:] {
		p.State64 = p.State64<<8 | uint64(b)
		if p.State64&mask != fields {
			continue
		}
		size, channels := int(p.State64>>32&0xFFFF)+4, int(b)
		if channels > 0 && size >= 8 {
			p.hasHeader, p.blockSize = true, BlockSize*channels
			p.remaining = start + i - 7 + size + p.blockSize
			return
		}
	}
}
