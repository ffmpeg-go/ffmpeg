// The conversion of packets to the form that a transport stream needs
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegtsenc.c in FFmpeg 9.1.

package mpegts

import (
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ac3"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avcodec/opus"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// convert changes the data of a packet to the form that a transport stream needs.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
//
// The results are the data and the number of samples of an Opus packet.
func (m *muxer) convert(s *muxStream, p *avcodec.Packet) (data []byte, samples int, err error) {
	switch s.ID {
	case avcodec.H264, avcodec.HEVC, avcodec.VVC:
		if len(p.Data) < 5 || !nal.HasStartCode(p.Data) {
			message := fmt.Sprintf("the %s packet has no start code", s.ID)
			if !s.started {
				return nil, 0, fmt.Errorf("%s. The bitstream filter %s_mp4toannexb can correct it: %w", message, s.ID, avutil.ErrInvalidData)
			}
			m.out.Warn(message)
		}
		return withDelimiter(s, p), 0, nil
	case avcodec.AAC:
		data, err = s.convertAAC(m, p)
		return data, 0, err
	case avcodec.Opus:
		return s.convertOpus(m, p)
	case avcodec.AC3:
		if s.ac3Descriptor == nil {
			s.ac3Descriptor = describeAC3(p.Data)
		}
	}
	return p.Data, 0, nil
}

// withDelimiter makes sure that a video frame starts with a delimiter unit, and that a key frame has the parameter sets. If
// they are not in the packet, the function uses those of the extradata.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func withDelimiter(s *muxStream, p *avcodec.Packet) []byte {
	data := p.Data
	var sets []byte
	if p.Key && nal.HasStartCode(s.Extradata) {
		sets = s.Extradata
	}
	start, end := 0, 0 // The position of the delimiter with its start code.
	var delimiter []byte
	kind, state := byte(0), uint32(0xFFFFFFFF)
	position := 0
	// next finds the next unit and tells if there is more data after its start code.
	next := func() bool {
		var used int
		used, state = avcodec.NextCode(data[position:], state)
		position += used
		return position < len(data)
	}
	switch s.ID {
	case avcodec.H264:
		for more := true; more; {
			more = next()
			switch kind = byte(state & 0x1F); kind {
			case nal.H264SPS:
				sets = nil
			case nal.H264Delimiter:
				start, end = max(position-4, 0), min(position+1, len(data))
			}
			if kind == nal.H264KeySlice || kind == nal.H264Slice || len(sets) == 0 && end > 0 {
				break
			}
		}
		if kind != nal.H264KeySlice {
			sets = nil
		}
		delimiter = []byte{nal.H264Delimiter, 0xF0}
	case avcodec.HEVC:
		for more := true; more; {
			more = next()
			if kind = byte(state >> 1 & 0x3F); kind == nal.HEVCVPS {
				sets = nil
			}
			if kind == nal.HEVCDelimiter || kind < nal.HEVCVPS {
				break
			}
		}
		if kind < nal.HEVCKeyFirst || kind > nal.HEVCKeyLast {
			sets = nil
		}
		if kind == nal.HEVCDelimiter {
			return data
		}
		delimiter = []byte{nal.HEVCDelimiter << 1, 1, 0x50}
	case avcodec.VVC:
		// FFmpeg does not find the type of the units. Thus it always adds the delimiter and the parameter sets.
		delimiter = []byte{0, nal.VVCDelimiter<<3 | 1, 0x28}
		if p.Key {
			delimiter[2] |= 0x80
		}
	}
	if end == 0 {
		return slices.Concat([]byte{0, 0, 0, 1}, delimiter, sets, data)
	}
	if len(sets) == 0 {
		return data
	}
	// The delimiter must be before the parameter sets.
	return slices.Concat([]byte{0}, data[start:end], sets, data[:start], data[end:])
}

// openAAC prepares the muxer that puts the headers before each AAC packet.
//
// Parameters:
//   - latm: true to use LATM headers, or false to use ADTS headers.
func (s *muxStream) openAAC(latm bool) error {
	name := "adts"
	if latm {
		name = "latm"
	}
	format, err := avformat.MuxerByName(name)
	if err != nil {
		return err
	}
	out := avformat.NewOutput(nil, format)
	out.Writer = avformat.NewMemoryWriter()
	out.AddStream(s.Parameters, s.TimeBase)
	if err := out.WriteHeader(nil); err != nil {
		return err
	}
	s.aac = out
	return nil
}

// convertAAC adds a header to an AAC packet if it has none.
//
// Parameters:
//   - m: the muxer.
//   - p: the packet.
func (s *muxStream) convertAAC(m *muxer, p *avcodec.Packet) ([]byte, error) {
	if len(p.Data) < 2 {
		return nil, fmt.Errorf("the AAC packet is too short: %w", avutil.ErrInvalidData)
	}
	if binary.BigEndian.Uint16(p.Data)&0xFFF0 == 0xFFF0 {
		return p.Data, nil
	}
	if s.aac == nil {
		m.out.Warn("AAC bitstream not in ADTS format and extradata missing")
		return p.Data, nil
	}
	s.aac.Writer.Reset()
	packet := p.Share()
	packet.Stream = 0
	packet.Rescale(s.TimeBase, s.aac.Streams[0].TimeBase)
	if err := s.aac.WritePacket(packet); err != nil {
		return nil, err
	}
	return s.aac.Writer.Contents(), nil
}

// convertOpus adds the header for a transport stream to an Opus packet.
//
// Parameters:
//   - m: the muxer.
//   - p: the packet.
func (s *muxStream) convertOpus(m *muxer, p *avcodec.Packet) (data []byte, samples int, err error) {
	if len(p.Data) < 2 {
		return nil, 0, fmt.Errorf("the Opus packet is too short: %w", avutil.ErrInvalidData)
	}
	const (
		prefix, prefixBits = 0x3FF, 11
		hasStart, hasEnd   = 0x10, 0x08
		mostSamples        = opusRate * 120 / 1000
	)
	if binary.BigEndian.Uint16(p.Data)>>(16-prefixBits) == prefix {
		m.out.Warn("Got MPEG-TS formatted Opus data, unhandled")
		return p.Data, 0, nil
	}
	if duration, correct := opus.PacketDuration(p.Data); correct && duration <= mostSamples {
		samples = int(duration)
	} else {
		m.out.Warn("The duration of an Opus packet is not correct")
	}
	skipEnd := 0
	if s.SampleRate > 0 {
		skipEnd = p.SkipEnd * opusRate / s.SampleRate
	}

	data = append(make([]byte, 0, len(p.Data)+len(p.Data)/255+7), 0x7F, 0xE0)
	size := len(p.Data)
	for ; size >= 255; size -= 255 {
		data = append(data, 255)
	}
	data = append(data, byte(size))
	skipStart := 0
	if s.opusSkip > 0 {
		data[1] |= hasStart
		skipStart = min(s.opusSkip, samples)
		data = binary.BigEndian.AppendUint16(data, uint16(skipStart))
		s.opusSkip -= skipStart
	}
	if skipEnd > 0 {
		data[1] |= hasEnd
		data = binary.BigEndian.AppendUint16(data, uint16(min(skipEnd, samples-skipStart)))
	}
	return append(data, p.Data...), samples, nil
}

// describeAC3 returns the contents of the descriptor for an AC-3 stream. It is nil if the packet is damaged.
//
// Parameters:
//   - packet: the first packet of the stream.
func describeAC3(packet []byte) []byte {
	h, err := ac3.ParseHeader(packet)
	if err != nil {
		return nil
	}
	const (
		mono, dualMono, stereo, surroundStereo, multichannel = 0, 1, 2, 3, 4
		hasComponent, hasVersion                             = 0x80, 0x40
		surroundOn                                           = 2
		fullService                                          = 0x40
	)
	channels := byte(multichannel)
	switch h.Mode {
	case ac3.ModeDualMono:
		channels = dualMono
	case ac3.ModeMono:
		channels = mono
	case ac3.ModeStereo:
		channels = stereo
		if h.Surround == surroundOn {
			channels = surroundStereo
		}
	}
	component := fullService | byte(h.Service)&7<<3 | channels
	if h.Service == 1 || h.Service == 4 || h.Service == 7 && channels == mono {
		component &^= fullService // The stream is only a part of the sound.
	}
	return []byte{hasComponent | hasVersion, component, byte(h.Version)}
}
