// IEC 61937 demuxer
// Copyright (c) 2010 Anssi Hannula <anssi.hannula at iki.fi>
// Copyright (c) 2009 Bartlomiej Wolowiec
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

// Ported to Go from libavformat/spdifdec.c, libavformat/spdif.c and libavformat/spdif.h in FFmpeg 9.1.

// Package spdif contains the demuxer and the muxer for IEC 61937. This format puts compressed audio in a stream that has the
// form of 16-bit stereo PCM audio. Thus an S/PDIF or HDMI cable can transmit it to a receiver.
//
// The stream is a sequence of bursts. A burst has a header with 4 words of 16 bits, one packet, and zeros up to the next
// burst. The distance between two bursts is the duration of the packet in the PCM stream.
package spdif

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/aac"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "spdif", LongName: "IEC 61937 (compressed data in S/PDIF)"},
		GenericIndex: true,
		Probe:        func(start []byte) int { score, _ := Probe(start); return score },
		Open: func(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
			in.NoHeader = true // The first packet gives the codec.
			return &demuxer{in}, nil
		},
	})
}

// These are the first two words and the size of the header of a burst.
const (
	firstSync  = 0xF872
	secondSync = 0x4E1F
	headerSize = 8

	// sync contains the bytes of the first two words in a little-endian stream.
	sync = 0x72F81F4E
)

// dataType tells which data a burst contains. The high byte depends on the type.
type dataType uint16

// These are the values of the low byte of [dataType].
const (
	typeAC3          dataType = 0x01
	typeMPEG1Layer1  dataType = 0x04
	typeMPEG1Layer23 dataType = 0x05 // Layer 2 or 3.
	typeMPEG2Ext     dataType = 0x06 // MPEG-2 with an extension.
	typeAAC          dataType = 0x07
	typeMPEG2Layer1  dataType = 0x08 // The low sample rates of MPEG-2.
	typeMPEG2Layer2  dataType = 0x09
	typeMPEG2Layer3  dataType = 0x0A
	typeDTS1         dataType = 0x0B // 512 samples.
	typeDTS2         dataType = 0x0C // 1024 samples.
	typeDTS3         dataType = 0x0D // 2048 samples.
	typeDTSHD        dataType = 0x11
	typeAACHalf      dataType = 0x13        // AAC with half of the sample rate.
	typeAACQuarter   dataType = 0x13 | 0x20 // AAC with a quarter of the sample rate.
	typeEAC3         dataType = 0x15
	typeTrueHD       dataType = 0x16
)

// These are the distances between two bursts in bytes. A sample of the PCM stream has 4 bytes.
const (
	periodAC3  = 1536 * 4
	periodEAC3 = 4 * periodAC3
	periodMPEG = 1152 * 4
	// longestPeriod is the largest distance that the demuxer can read. It is for AAC with 4096 samples.
	longestPeriod = 4096 * 4
)

// mpegPeriods contains the distances for MPEG audio. The first index is 1 for MPEG-1, the second one is the layer minus 1.
var mpegPeriods = [2][3]int{{768 * 4, 2304 * 4, 1152 * 4}, {384 * 4, 1152 * 4, 1152 * 4}}

// burstInfo returns the properties of a burst.
//
// Parameters:
//   - kind: the type of the data.
//   - data: the start of the packet.
//
// The result period is the distance between the start of this burst and the next one.
func burstInfo(kind dataType, data []byte) (id avcodec.ID, period int, err error) {
	switch kind & 0xFF {
	case typeAC3:
		return avcodec.AC3, periodAC3, nil
	case typeEAC3:
		return avcodec.EAC3, periodEAC3, nil
	case typeMPEG1Layer1:
		return avcodec.MP1, mpegPeriods[1][0], nil
	case typeMPEG1Layer23:
		// As in FFmpeg, this is the smallest distance. The search for the next burst goes past the other zeros.
		return avcodec.MP3, mpegPeriods[1][0], nil
	case typeMPEG2Ext:
		return avcodec.MP3, periodMPEG, nil
	case typeMPEG2Layer1:
		return avcodec.MP1, mpegPeriods[0][0], nil
	case typeMPEG2Layer2:
		return avcodec.MP2, mpegPeriods[0][1], nil
	case typeMPEG2Layer3:
		return avcodec.MP3, mpegPeriods[0][2], nil
	case typeAAC:
		h, err := aac.ParseADTSHeader(data)
		if err != nil {
			return "", 0, fmt.Errorf("invalid AAC packet in IEC 61937: %w", err)
		}
		return avcodec.AAC, h.Blocks * 1024 * 4, nil
	case typeDTS1, typeDTS2, typeDTS3:
		return avcodec.DTS, 2048 << (kind&0xFF - typeDTS1), nil
	}
	return "", 0, fmt.Errorf("data type %#04x in IEC 61937: %w", uint16(kind), avutil.ErrUnsupported)
}

// Probe examines the start of a stream. It gives a score as [avformat.DemuxerDescriptor], and the codec if it is known.
//
// Parameters:
//   - start: the first bytes of the stream.
func Probe(start []byte) (score int, id avcodec.ID) {
	const highestType = 0x37 // The high byte of the type is never larger.
	var state uint32
	total, sequence := 0, 0
	expected := headerSize - 1 // The position of the first byte after the next sync words, plus 3.
	end := min(2*longestPeriod, len(start)-1)
	for i := 0; i < end; i++ {
		state = state<<8 | uint32(start[i])
		if state != sync || start[i+1] >= highestType {
			continue
		}
		total++
		if i != expected {
			sequence = 0
		} else if sequence++; sequence >= 2 {
			return avformat.ProbeScoreMax, id
		}

		// Go directly to the next header.
		const dataOffset = headerSize - 3 // From the last byte of the sync words to the packet.
		if i+dataOffset+aac.ADTSHeaderSize > len(start) {
			break
		}
		end = min(i+longestPeriod, len(start)-1)
		found, period, err := burstInfo(dataType(start[i+2])<<8|dataType(start[i+1]), start[i+dataOffset:])
		if err == nil {
			id = found
			if i+period >= len(start) {
				break
			}
			expected = i + period
			i = expected - headerSize + 1
		}
	}
	switch {
	case total == 0:
		return 0, id
	case total >= 6: // There are many headers, but their distances are incorrect.
		return avformat.ProbeScoreExtension, id
	}
	return avformat.ProbeScoreExtension / 4, id
}

// demuxer reads a file that contains only bursts.
type demuxer struct{ in *avformat.Input }

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error { return ReadPacket(d.in, p) }

// ReadPacket reads the packet of the next burst. If the input has no stream, the function adds one.
//
// Parameters:
//   - in: the input.
//   - p: the packet.
func ReadPacket(in *avformat.Input, p *avcodec.Packet) error {
	r := in.Reader
	for state := uint32(0); state != sync; {
		state = state<<8 | uint32(r.Byte())
		if r.EOF() {
			return io.EOF
		}
	}
	kind, bits := dataType(r.Uint16(binary.LittleEndian)), int(r.Uint16(binary.LittleEndian))
	if kind&0xFF == typeEAC3 {
		bits *= 8 // The number is the number of bytes for this codec.
	}
	if bits%16 != 0 {
		in.Warn("the packet does not end at a 16-bit boundary")
	}
	size := (bits + 15) / 16 * 2
	if err := r.ReadPacket(p, size); err != nil {
		return err
	}
	if p.Position -= headerSize; len(p.Data) < size {
		p.Release()
		return io.EOF
	}
	swapWords(p.Data, p.Data)
	id, period, err := burstInfo(kind, p.Data)
	if err != nil {
		p.Release()
		return err
	}
	_ = r.Skip(int64(period - size - headerSize)) // If this is not possible, the next call finds the end of the file.

	if len(in.Streams) == 0 {
		s := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: id}, avutil.Rational{Num: 1, Den: 90000})
		if s.Parsing = avformat.ParseHeaders; id == avcodec.EAC3 {
			s.Parsing = avformat.ParseFull // A burst contains several frames.
		}
	} else if known := in.Streams[0].ID; id != known {
		p.Release()
		return fmt.Errorf("the codec in IEC 61937 changes from %s to %s: %w", known, id, avutil.ErrUnsupported)
	}
	if rate := in.Streams[0].SampleRate; in.BitRate() == 0 && rate > 0 {
		in.SetBitRate(2 * 16 * int64(rate)) // The bit rate of the PCM stream.
	}
	return nil
}

// swapWords exchanges the two bytes of each word. It ignores a single byte at the end.
//
// Parameters:
//   - dst: the function fills it. It can be the same slice as src.
//   - src: the bytes.
func swapWords(dst, src []byte) {
	for i := 0; i+1 < len(src); i += 2 {
		dst[i], dst[i+1] = src[i+1], src[i]
	}
}
