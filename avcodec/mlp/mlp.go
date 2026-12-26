// MLP decoder
// Copyright (c) 2007-2008 Ian Caulfield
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

// Ported to Go from libavcodec/mlpdec.c and libavcodec/mlpdsp.c in FFmpeg 9.1.

// Package mlp contains the decoder, the parser and the bitstream filter for the lossless audio codecs MLP (Meridian Lossless
// Packing) and Dolby TrueHD.
//
// An access unit has 40 to 160 samples of all channels and up to 4 substreams. The first substream has two channels, and each of the
// next ones adds more channels. The decoder does these steps:
//
//  1. It reads the residual of each channel and applies the prediction filters. Refer to the type substream.
//  2. It applies the matrices of the last substream, which calculate the original channels.
//  3. It changes the samples to the output format.
package mlp

import (
	"encoding/binary"
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "mlp", LongName: "MLP (Meridian Lossless Packing)", Options: []string{"downmix"}, New: newDecoder},
		audiodec.Codec{Name: "truehd", LongName: "TrueHD", Options: []string{"downmix"}, New: newDecoder},
	)
}

const (
	maxChannels     = 8
	maxMatrices     = 8
	maxSubstreams   = 4
	mostDecoded     = 3 // The last substream is for Dolby Atmos.
	largestNoise    = 256
	largestRate     = 192000
	atmosProfile    = 30
	noiseChannels   = 2 // The matrices of some streams use two channels with noise.
	mostMLPChannels = 6
	mostMLPMatrices = 6
	mostMLPStreams  = 2
)

// decoder converts packets to frames.
type decoder struct {
	audiodec.Base
	isTrueHD bool
	downmix  uint64 // The mask of the channel layout that the user prefers, or zero.

	isValid       bool // The decoder has a major header.
	reorder       bool // The channels of an MLP stream are not in the usual order.
	unitSize      int
	noiseSize     int
	substreamInfo uint8
	count         int // The number of substreams.
	last          int // The index of the last substream to decode.
	substreams    [maxSubstreams]substream
	hasChecks     [mostDecoded]bool // The substream ends with two bytes to find errors.

	samples [maxChannels][maxUnitSize]int32
	lowBits [maxMatrices][maxUnitSize]uint8
	noise   [largestNoise]int8
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, stream.SampleFormat), isTrueHD: stream.ID == avcodec.TrueHD}
	name := options.String("downmix", "")
	if name == "" {
		return d, nil
	}
	layout, err := avutil.ParseLayout(name)
	if err != nil {
		return nil, err
	}
	d.downmix = layout.Mask
	switch layout.String() {
	case "downmix":
		layout = avutil.DefaultLayout(2)
	case "stereo", "5.0(side)", "5.1(side)":
	default:
		options.Warnings = append(options.Warnings, "the decoder ignores the option downmix, because the layout must be stereo, 5.0(side) or 5.1(side)")
		d.downmix = 0
		return d, nil
	}
	d.Stream.Layout = layout
	return d, nil
}

// Flush removes the effect of the packets before the next one.
func (d *decoder) Flush() {
	d.isValid = false
	for i := range d.substreams {
		d.substreams[i].lastEncoding = avutil.MatrixEncodingNone
	}
}

// Decode makes a frame from each access unit in a packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.decodeUnit)
}

// readHeader reads a major header.
//
// Parameters:
//   - data: the access unit after the first 4 bytes.
func (d *decoder) readHeader(data []byte) (*header, error) {
	h, err := parseHeader(data)
	if err != nil {
		return nil, err
	}
	expected := uint8(typeMLP)
	if d.isTrueHD {
		expected = typeTrueHD
	}
	switch {
	case h.sampleBits[0] == 0, h.sampleBits[1] > h.sampleBits[0], h.sampleRates[0] == 0, h.sampleRates[0] > largestRate,
		h.substreams == 0, !d.isTrueHD && h.substreams > mostMLPStreams:
		return nil, fmt.Errorf("incorrect MLP header: %w", avutil.ErrInvalidData)
	case h.sampleRates[1] != 0 && h.sampleRates[1] != h.sampleRates[0]:
		return nil, fmt.Errorf("MLP channels with different sample rates: %w", avutil.ErrUnsupported)
	case h.substreams > maxSubstreams, h.streamType != expected:
		return nil, fmt.Errorf("MLP type %#x with %d substreams: %w", h.streamType, h.substreams, avutil.ErrUnsupported)
	}
	d.unitSize, d.noiseSize, d.substreamInfo = h.unitSize, h.noiseSize, h.substreamInfo
	d.count, d.last = h.substreams, min(h.substreams, mostDecoded)-1
	d.reorder = h.arrangement >= 18 && h.arrangement <= 20
	if d.isTrueHD && h.substreams == maxSubstreams && h.substreamInfo>>7 != 0 {
		d.Stream.Profile = avcodec.KnownGrade(atmosProfile)
	}
	d.Stream.SampleRate, d.Stream.FrameSize = h.sampleRates[0], h.unitSize
	d.Stream.BitsPerRawSample, d.Stream.SampleFormat = h.sampleBits[0], sampleFormat(h)
	d.isValid = true
	d.setLayouts(h)
	return h, nil
}

// setLayouts sets the channel layout of each substream.
//
// Parameters:
//   - h: the major header.
func (d *decoder) setLayouts(h *header) {
	s := &d.substreams
	for i := range s {
		s[i].isStarted, s[i].encoding = false, avutil.MatrixEncodingNone
	}
	if h.substreams > 1 {
		s[0].mask = maskStereo
	}
	if !d.isTrueHD {
		s[h.substreams-1].mask = h.mask
		return
	}
	count := func(i int) int { return bits.OnesCount64(h.masks[i]) }
	s[1].mask = h.masks[0]
	if h.substreams == 1 && count(0) == 1 && count(1) == 1 {
		s[0].mask = maskMono
	} else if count(0) == 2 && count(1) == 2 {
		s[0].mask = maskStereo
	}
	if h.substreams > 2 {
		if s[2].mask = h.masks[1]; s[2].mask == 0 {
			s[2].mask = h.masks[0]
		}
	}
	if h.substreams == 2 && bits.OnesCount64(d.downmix) != 2 {
		s[1].mask = h.masks[1]
	}

	switch h.modifiers[0] {
	case modifierMatrix:
		s[0].encoding = avutil.MatrixEncodingDolby
	case modifierHeadphones:
		s[0].encoding = avutil.MatrixEncodingDolbyHeadphone
	}
	for i := 1; i < min(h.substreams, mostDecoded); i++ {
		if h.masks[i-1]&maskSide == maskSide && h.modifiers[i] == modifierBack {
			s[i].encoding = avutil.MatrixEncodingDolbyEX
		}
	}
}

// decodeUnit decodes an access unit. It does not make a frame before the first major header.
//
// Parameters:
//   - data: the access unit, and the ones after it.
func (d *decoder) decodeUnit(data []byte) (used int, err error) {
	const startSize = 4
	if len(data) < startSize {
		return 0, audiodec.ErrPacket
	}
	size := int(binary.BigEndian.Uint16(data)&0xFFF) * 2
	if size < startSize || size > len(data) {
		return 0, audiodec.ErrPacket
	}
	data = data[:size]
	position, hasHeader := startSize, false
	if size >= 2*startSize && isSync(binary.BigEndian.Uint32(data[startSize:])) {
		h, err := d.readHeader(data[startSize:])
		if err != nil {
			d.isValid = false
			return 0, err
		}
		position, hasHeader = position+h.size, true
	}
	if !d.isValid {
		return size, nil
	}
	parts, err := d.split(data, position, hasHeader)
	if err != nil {
		d.isValid = false
		return 0, err
	}
	for i := 0; i <= d.last; i++ { // The first header of a substream can change d.last.
		if err := d.substreams[i].decode(d, i, parts[i]); err != nil {
			return 0, err
		}
	}
	if err := d.write(&d.substreams[d.last], hasHeader); err != nil {
		return 0, err
	}
	for i := range d.substreams[:d.last+1] {
		if s := &d.substreams[i]; s.isEnd {
			s.isEnd, d.isValid = false, false
		}
	}
	return size, nil
}

// split reads the headers of the substreams and returns the data of each substream.
//
// Parameters:
//   - data: the access unit.
//   - position: the position of the first header.
//   - hasHeader: the access unit has a major header.
func (d *decoder) split(data []byte, position int, hasHeader bool) (parts [mostDecoded][]byte, err error) {
	const (
		flagExtraWord  = 0x8000
		flagNoRestart  = 0x4000 // The access unit does not have a major header.
		flagChecks     = 0x2000
		headerWordSize = 2
	)
	first := position
	var ends [mostDecoded]int
	previous := 0
	for i := range d.count {
		if position+headerWordSize > len(data) {
			return parts, audiodec.ErrPacket
		}
		word := int(binary.BigEndian.Uint16(data[position:]))
		position += headerWordSize
		if word&flagExtraWord != 0 {
			position += headerWordSize
		}
		if word&flagExtraWord != 0 && !d.isTrueHD || position > len(data) || word&flagNoRestart != 0 == hasHeader {
			return parts, audiodec.ErrPacket
		}
		end := min(word&0xFFF*2, len(data)-position)
		if end < previous {
			return parts, audiodec.ErrPacket
		}
		if i <= d.last {
			ends[i], previous = end, end
			d.hasChecks[i] = word&flagChecks != 0
		}
	}
	if parity(data[:4], data[first:position]) != 0xF {
		return parts, audiodec.ErrPacket
	}
	start := 0
	for i, end := range ends[:d.last+1] {
		parts[i] = data[position+start : min(position+end, len(data))]
		start = end
	}
	return parts, nil
}

// write applies the matrices and makes a frame.
//
// Parameters:
//   - s: the last substream.
//   - isKey: the access unit has a major header.
func (d *decoder) write(s *substream, isKey bool) error {
	channels := s.lastMatrixChannel + 1
	if d.Channels() != channels {
		return audiodec.ErrChannels
	}
	if s.position == 0 {
		return fmt.Errorf("the MLP access unit has no samples: %w", avutil.ErrInvalidData)
	}
	var noise []int8
	if s.hasNoiseTable {
		noise = d.noise[:d.noiseSize]
		s.fillNoise(noise)
	} else {
		s.fillNoiseChannels(d.samples[channels][:s.position], d.samples[channels+1][:s.position])
	}
	for i := range s.matrices[:s.matrixCount] {
		m := &s.matrices[i]
		m.apply(&d.samples, s.position, d.lowBits[i][:], noise, s.matrixCount-i, s.channels[m.output].mask())
	}

	f := d.NewFrame(s.position)
	f.Key = isKey
	is32 := f.SampleFormat == avutil.SampleS32
	for ch := range channels {
		source := s.assignment[ch]
		shift := s.outputShifts[source]
		src := d.samples[source][:s.position]
		if is32 {
			dst := avutil.View[int32](f.Data[0])[ch : len(src)*channels]
			for i, v := range src {
				dst[i*channels] = v << (shift + 8)
			}
		} else {
			dst := avutil.View[int16](f.Data[0])[ch : len(src)*channels]
			for i, v := range src {
				dst[i*channels] = int16(v << shift >> 8)
			}
		}
	}
	if s.encoding != s.lastEncoding {
		f.SideData = avutil.SetFrameData(f.SideData, s.encoding)
		s.lastEncoding = s.encoding
	}
	return nil
}
