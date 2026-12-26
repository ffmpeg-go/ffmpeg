// Monkey's Audio lossless audio decoder
// Copyright (c) 2007 Benjamin Zores <ben@geexbox.org>
//  based upon libdemac from Dave Chapman.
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

// Ported to Go from libavcodec/apedec.c in FFmpeg 9.1.

// Package ape contains the decoder for Monkey's Audio, a lossless audio codec.
//
// A packet has many samples, and the decoder makes several frames from it. For each frame, it reads the codes, applies up to three
// long adaptive filters, applies a short predictor, and calculates the left and the right channel from the results. There are many
// versions of the format. The version selects the codes and the predictor.
package ape

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "ape", LongName: "Monkey's Audio", Options: []string{"max_samples"}, New: newDecoder})
}

// These are the compression levels that have an effect on the decoder.
const (
	levelFast      = 1000
	levelHigh      = 3000
	levelExtraHigh = 4000
	levelInsane    = 5000
)

// These are the flags of a packet. If both flags for silence are set, the packet has no codes.
const (
	flagSilence      = 3
	flagPseudoStereo = 4 // The two channels are the same.
)

// predictor converts the results of the filters to samples.
type predictor interface {
	// predict changes one or two channels.
	predict(channels [][]int32)
}

// decoder converts packets to frames.
type decoder struct {
	audiodec.Base
	version    int
	level      int
	blockSize  int // The largest number of samples in a frame.
	sampleSize int // The number of bits in a sample.

	data      []byte // The packet.
	flags     uint32
	left      int // The number of samples that remain in the packet.
	entropy   entropyDecoder
	filters   []filterPair
	predictor predictor
	isWide    choice
	samples   [2][]int32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{blockSize: options.NamedInt("max_samples", 4608, 1, math.MaxInt32, map[string]int{"all": math.MaxInt32})}
	header := stream.Extradata
	if len(header) != 6 {
		return nil, audiodec.ErrHeader
	}
	if stream.Layout.Channels < 1 || stream.Layout.Channels > len(d.samples) {
		return nil, audiodec.ErrChannels
	}
	d.version, d.level = int(binary.LittleEndian.Uint16(header)), int(binary.LittleEndian.Uint16(header[2:]))
	if d.level%1000 != 0 || d.level == 0 || d.level > levelInsane || d.version < 3930 && d.level == levelInsane {
		return nil, fmt.Errorf("compression level %d: %w", d.level, avutil.ErrInvalidData)
	}
	var format avutil.SampleFormat
	switch stream.BitsPerCodedSample {
	case 8:
		format = avutil.SampleU8Planar
	case 16:
		format = avutil.SampleS16Planar
	case 24:
		format, d.isWide = avutil.SampleS32Planar, unknown
	default:
		return nil, fmt.Errorf("samples with %d bits: %w", stream.BitsPerCodedSample, avutil.ErrUnsupported)
	}
	d.sampleSize = stream.BitsPerCodedSample
	d.Base = audiodec.NewBase(stream, format)
	d.Stream.BitsPerRawSample = d.sampleSize
	d.Stream.Layout = avutil.DefaultLayout(d.Channels())
	return d, nil
}

// Decode makes frames from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	d.left = 0
	return d.Run(packet, emit, d.decodeFrame)
}

// decodeFrame makes the next frame of a packet. The number of used bytes is zero until the last frame.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decodeFrame(data []byte) (used int, err error) {
	if d.left == 0 {
		if err := d.start(data); err != nil {
			return 0, err
		}
	}
	count := min(d.blockSize, d.left)
	if d.version < versionJoined {
		count = d.left // The codes of a channel follow after those of the other channel.
	}
	for ch := range d.samples {
		if cap(d.samples[ch]) < count {
			d.samples[ch] = make([]int32, count)
		}
		d.samples[ch] = d.samples[ch][:count]
	}
	if !d.decodeSamples() {
		return 0, audiodec.ErrPacket
	}
	d.store(d.NewFrame(count))
	if d.left -= count; d.left == 0 {
		used = len(data)
	}
	return used, nil
}

// start reads the header of a packet and removes the effect of the packets before it.
//
// Parameters:
//   - data: the packet.
func (d *decoder) start(data []byte) error {
	const (
		headerSize       = 8
		mostSamples      = math.MaxInt32/8 - 8
		mostSamplesOld   = 73728 // The limit for the versions before versionJoined.
		versionFlags     = 3820  // After this version, a packet can have flags.
		versionByteStart = 3800  // After this version, the start of the codes is in bytes.
		hasFlags         = 1 << 31
	)
	if len(data) < headerSize {
		return audiodec.ErrPacket
	}
	// The stream has words of 4 bytes in the little-endian order. The old versions can read 2 bytes more.
	d.data = d.data[:0]
	for ; len(data) >= 4; data = data[4:] {
		d.data = binary.BigEndian.AppendUint32(d.data, binary.LittleEndian.Uint32(data))
	}
	if d.version < 3950 {
		d.data = append(d.data, 0, 0)
	}
	samples, offset := binary.BigEndian.Uint32(d.data), binary.BigEndian.Uint32(d.data[4:])
	body := d.data[headerSize:]
	e := &d.entropy
	if d.version >= versionRange {
		if offset > 3 || int(offset) > len(body) {
			return audiodec.ErrPacket
		}
		body = body[offset:]
	} else {
		if d.version > versionByteStart {
			offset = min(offset, math.MaxInt32/8) * 8
		}
		e.startBits(body, int(offset))
	}
	if samples == 0 || samples > mostSamples || d.version < versionJoined && samples > mostSamplesOld {
		return fmt.Errorf("%d samples in a packet: %w", samples, avutil.ErrInvalidData)
	}

	const largestHeader = 6
	var check uint32 // The check of the samples. The most significant bit has a different function.
	if d.version >= versionRange {
		if len(body) < largestHeader {
			return audiodec.ErrPacket
		}
		check, body = binary.BigEndian.Uint32(body), body[4:]
	} else {
		check = e.bits.Bits(32)
	}
	d.flags = 0
	if d.version > versionFlags && check&hasFlags != 0 {
		if len(body) < largestHeader {
			return audiodec.ErrPacket
		}
		d.flags, body = binary.BigEndian.Uint32(body), body[4:]
	}
	e.start(d.version, body)
	if d.version >= versionJoined { // The predictor for the other versions has its own long filters.
		d.filters = newFilters(d.filters, d.level, d.version >= versionAverage)
	}
	d.predictor = d.newPredictor()
	d.left = int(samples)
	return nil
}

// newPredictor returns the predictor for the version of the stream.
func (d *decoder) newPredictor() predictor {
	switch {
	case d.version < versionJoined:
		return newOldPredictor(d.version, d.level)
	case d.version < versionTwoStages:
		return newSimplePredictor()
	default:
		return newTwoStagePredictor(&d.isWide)
	}
}

// decodeSamples decodes the samples of a frame.
func (d *decoder) decodeSamples() bool {
	channels := d.samples[:]
	isMono := d.Channels() == 1 || d.flags&flagPseudoStereo != 0
	if d.flags&flagSilence == flagSilence || isMono && d.flags&flagSilence != 0 {
		clear(channels[0])
		clear(channels[1])
		return true
	}
	if isMono {
		channels = channels[:1]
	}
	if !d.entropy.read(channels) {
		return false
	}
	for i := range d.filters {
		for ch := range channels {
			d.filters[i][ch].apply(channels[ch])
		}
	}
	d.predictor.predict(channels)
	if isMono {
		if d.Channels() == 2 {
			copy(d.samples[1], d.samples[0])
		}
		return true
	}
	for i, difference := range channels[0] {
		left := channels[1][i] - difference/2
		channels[0][i], channels[1][i] = left, left+difference
	}
	return true
}

// store writes the samples to the frame.
//
// Parameters:
//   - frame: the frame.
func (d *decoder) store(frame *avutil.Frame) {
	for ch, data := range frame.Data {
		src := d.samples[ch]
		switch d.sampleSize {
		case 8:
			for i, v := range src {
				data[i] = byte(v + 0x80)
			}
		case 16:
			dst := avutil.View[int16](data)[:len(src)]
			for i, v := range src {
				dst[i] = int16(v)
			}
		default:
			dst := avutil.View[int32](data)[:len(src)]
			for i, v := range src {
				dst[i] = v << 8
			}
		}
	}
}
