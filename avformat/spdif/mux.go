// IEC 61937 muxer
// Copyright (c) 2009 Bartlomiej Wolowiec
// Copyright (c) 2010, 2020 Anssi Hannula
// Copyright (c) 2010 Carl Eugen Hoyos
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

// Ported to Go from libavformat/spdifenc.c in FFmpeg 9.1.

package spdif

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/aac"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "spdif", LongName: "IEC 61937 (used on S/PDIF - IEC958)", Extensions: []string{"spdif"},
			Options: []string{"spdif_flags", "dtshd_rate", "dtshd_fallback_time"},
		},
		AudioCodec: avcodec.AC3, OneStreamPerType: true, NoTimestamps: true, New: newMuxer,
	})
}

// burst is the data between two headers.
type burst struct {
	kind     dataType
	period   int // The distance to the next burst in bytes. If it is zero, there is no burst yet.
	data     []byte
	length   int  // The number for the header. For most types it is the number of bits, but for some types the number of bytes.
	noHeader bool // The data fills the full distance.
	swapped  bool // The data is already in the little-endian order.
}

// burstMaker converts the packets of a codec to bursts.
type burstMaker interface {
	// make sets the fields of a burst.
	//
	// Parameters:
	//   - b: the burst. It already contains the packet as its data.
	make(b *burst) error
}

// makerFunc is a [burstMaker] without a state.
type makerFunc func(b *burst) error

func (f makerFunc) make(b *burst) error { return f(b) }

// flags contains the values of the option "spdif_flags".
type flags int

// bigEndian makes a stream for a device that uses big-endian samples.
const bigEndian flags = 1

// muxer writes the bursts.
type muxer struct {
	avformat.RawMuxer
	maker       burstMaker
	order       binary.AppendByteOrder
	isBigEndian bool
	buffer      []byte
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{RawMuxer: avformat.RawMuxer{Out: out}, order: binary.LittleEndian}
	if avutil.Flags(options, "spdif_flags", 0, map[string]flags{"be": bigEndian}) != 0 {
		m.order, m.isBigEndian = binary.BigEndian, true
	}
	hdRate := options.Int("dtshd_rate", 0, 0, 768000)
	fallback := options.Int("dtshd_fallback_time", 60, -1, math.MaxInt32)

	switch id := out.Streams[0].ID; id {
	case avcodec.AC3:
		m.maker = makerFunc(makeAC3)
	case avcodec.EAC3:
		m.maker = &enhancedMaker{}
	case avcodec.MP1, avcodec.MP2, avcodec.MP3:
		m.maker = makerFunc(makeMPEG)
	case avcodec.AAC:
		m.maker = makerFunc(makeAAC)
	case avcodec.DTS:
		m.maker = &dtsMaker{hdRate: hdRate, fallback: fallback, warn: out.Warn}
	case avcodec.TrueHD, avcodec.MLP:
		m.maker = &losslessMaker{warn: out.Warn}
	default:
		return nil, fmt.Errorf("codec %s in IEC 61937: %w", id, avutil.ErrUnsupported)
	}
	return m, nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	b := burst{data: p.Data, length: (len(p.Data) + 1) &^ 1 * 8}
	if err := m.maker.make(&b); err != nil || b.period == 0 {
		return err
	}
	w, header := m.Out.Writer, headerSize
	if b.noHeader {
		header = 0
	}
	padding := (b.period - header - len(b.data)) &^ 1
	if padding < 0 {
		return fmt.Errorf("the bit rate is too high for IEC 61937: %w", avutil.ErrInvalidData)
	}
	m.buffer = m.buffer[:0]
	if !b.noHeader {
		for _, word := range [4]uint16{firstSync, secondSync, uint16(b.kind), uint16(b.length)} {
			m.buffer = m.order.AppendUint16(m.buffer, word)
		}
	}
	start, even := len(m.buffer), len(b.data)&^1
	m.buffer = append(m.buffer, b.data[:even]...)
	if b.swapped == m.isBigEndian {
		swapWords(m.buffer[start:], m.buffer[start:])
	}
	if even < len(b.data) {
		m.buffer = m.order.AppendUint16(m.buffer, uint16(b.data[even])<<8)
	}
	w.Write(m.buffer)
	w.Zeros(padding)
	return nil
}

// errShort is the error for a packet that does not contain its header.
var errShort = fmt.Errorf("the packet is too short for IEC 61937: %w", avutil.ErrInvalidData)

// makeAC3 implements burstMaker for AC-3.
func makeAC3(b *burst) error {
	if len(b.data) < 6 {
		return errShort
	}
	mode := dataType(b.data[5] & 7) // The type of the service, for example music or a commentary.
	b.kind, b.period = typeAC3|mode<<8, periodAC3
	return nil
}

// makeMPEG implements burstMaker for MPEG audio.
func makeMPEG(b *burst) error {
	if len(b.data) < 3 {
		return errShort
	}
	version, layer, hasExtension := b.data[1]>>3&3, 3-b.data[1]>>1&3, b.data[2]&1 != 0
	if layer == 3 || version == 1 {
		return fmt.Errorf("wrong MPEG audio header: %w", avutil.ErrInvalidData)
	}
	if version == 2 && hasExtension {
		b.kind, b.period = typeMPEG2Ext, periodMPEG
		return nil
	}
	b.kind = [2][3]dataType{
		{typeMPEG2Layer1, typeMPEG2Layer2, typeMPEG2Layer3}, {typeMPEG1Layer1, typeMPEG1Layer23, typeMPEG1Layer23},
	}[version&1][layer]
	b.period = mpegPeriods[version&1][layer]
	return nil
}

// makeAAC implements burstMaker for AAC with ADTS headers.
func makeAAC(b *burst) error {
	h, err := aac.ParseADTSHeader(b.data)
	if err != nil {
		return err
	}
	b.period = h.Blocks * 1024 * 4
	switch h.Blocks {
	case 1:
		b.kind = typeAAC
	case 2:
		b.kind = typeAACHalf
	case 4:
		b.kind = typeAACQuarter
	default:
		return fmt.Errorf("an AAC frame with %d samples in IEC 61937: %w", h.Blocks*1024, avutil.ErrUnsupported)
	}
	return nil
}

// enhancedMaker makes bursts for E-AC-3. A burst contains 6 blocks of audio. This can be more than one frame.
type enhancedMaker struct {
	buffer []byte
	count  int // The number of frames in the buffer.
}

// make implements burstMaker.
func (m *enhancedMaker) make(b *burst) error {
	if len(b.data) < 6 {
		return errShort
	}
	needed := 1
	if version, rate := b.data[5]>>3, b.data[4]>>6; version > 10 && rate != 3 {
		needed = [4]int{6, 3, 2, 1}[b.data[4]>>4&3]
	}
	if m.count == 0 {
		m.buffer = m.buffer[:0]
	}
	m.buffer = append(m.buffer, b.data...)
	if m.count++; m.count < needed {
		return nil
	}
	m.count = 0
	b.kind, b.period, b.data, b.length = typeEAC3, periodEAC3, m.buffer, len(m.buffer)
	return nil
}

// dtsMaker makes bursts for DTS.
type dtsMaker struct {
	hdRate   int // The sample rate of the PCM stream for DTS-HD, or zero for the usual DTS.
	fallback int // The number of seconds without the DTS-HD part after a frame that is too large, or -1 for all other frames.
	skip     int // The number of frames without the DTS-HD part.
	buffer   []byte
	warn     func(string)
}

// dtsRates contains the sample rates for the numbers in the header of a DTS frame.
var dtsRates = [16]int{0, 8000, 16000, 32000, 0, 0, 11025, 22050, 44100, 0, 0, 12000, 24000, 48000, 96000, 192000}

// make implements burstMaker.
func (m *dtsMaker) make(b *burst) error {
	data := b.data
	if len(data) < 9 {
		return errShort
	}
	var blocks, coreSize, rate int // A block has 32 samples.
	switch word := binary.BigEndian.Uint32(data); word {
	case 0x7FFE8001:
		blocks = int(binary.BigEndian.Uint16(data[4:])) >> 2 & 0x7F
		coreSize = int(binary.BigEndian.Uint32(data[4:])&0xFFFFFF)>>4&0x3FFF + 1
		rate = dtsRates[data[8]>>2&15]
	case 0xFE7F0180: // The little-endian order.
		blocks = int(binary.LittleEndian.Uint16(data[4:])) >> 2 & 0x7F
		b.swapped = true
	case 0x1FFFE800: // Each word contains 14 bits.
		blocks = int(data[5]&7)<<4 | int(data[6]&0x3F)>>2
	case 0xFF1F00E8: // 14 bits and the little-endian order.
		blocks = int(data[4]&7)<<4 | int(data[7]&0x3F)>>2
		b.swapped = true
	case 0x64582025:
		return fmt.Errorf("a DTS-HD frame without a DTS core: %w", avutil.ErrInvalidData)
	default:
		return fmt.Errorf("bad DTS sync word %#x: %w", word, avutil.ErrInvalidData)
	}
	blocks++
	if m.hdRate > 0 {
		return m.makeHD(b, coreSize, rate, blocks)
	}

	switch blocks {
	case 16:
		b.kind = typeDTS1
	case 32:
		b.kind = typeDTS2
	case 64:
		b.kind = typeDTS3
	default:
		return fmt.Errorf("a DTS frame with %d samples in IEC 61937: %w", blocks*32, avutil.ErrUnsupported)
	}
	if coreSize > 0 && coreSize < len(data) {
		b.data, b.length = data[:coreSize], coreSize*8
	}
	b.period = blocks * 32 * 4
	b.noHeader = len(b.data) == b.period // This is usual for DTS on an audio CD.
	return nil
}

// hdStart is the start of the data of a DTS-HD burst. The size of the packet follows.
const hdStart = "\x01\x00\x00\x00\x00\x00\x00\x00\xFE\xFE"

// makeHD makes a burst for DTS-HD. A longer distance between the bursts gives a higher bit rate.
//
// Parameters:
//   - b: the burst.
//   - coreSize: the number of bytes of the usual DTS frame at the start of the packet.
//   - rate: the sample rate.
//   - blocks: the number of blocks in the frame.
func (m *dtsMaker) makeHD(b *burst, coreSize, rate, blocks int) error {
	if coreSize == 0 {
		return fmt.Errorf("DTS-HD in IEC 61937 is not possible for this type of frames: %w", avutil.ErrUnsupported)
	}
	if rate == 0 {
		return fmt.Errorf("the DTS frame has no sample rate: %w", avutil.ErrInvalidData)
	}
	period, subtype := m.hdRate*blocks*32/rate, dataType(0)
	for 512<<subtype < period {
		subtype++
	}
	if 512<<subtype != period || subtype > 5 {
		return fmt.Errorf("a rate of %d Hz would require an impossible distance of %d between the DTS-HD bursts: %w", m.hdRate, period, avutil.ErrUnsupported)
	}
	b.period, b.kind = period*4, typeDTSHD|subtype<<8

	const start = len(hdStart) + 2
	if start+len(b.data) > b.period-headerSize {
		if m.skip == 0 {
			m.warn("the bit rate of DTS-HD is too high; the output temporarily contains only the DTS core")
		}
		if m.skip = 1; m.fallback > 0 {
			m.skip = rate * m.fallback / (blocks * 32)
		}
	}
	data := b.data
	if m.skip > 0 && coreSize <= len(data) {
		data = data[:coreSize]
		if m.fallback >= 0 {
			m.skip--
		}
	}
	m.buffer = append(m.buffer[:0], hdStart...)
	m.buffer = binary.BigEndian.AppendUint16(m.buffer, uint16(len(data)))
	m.buffer = append(m.buffer, data...)
	b.data = m.buffer
	b.length = (len(b.data)+headerSize+15)&^15 - headerSize // Some receivers need this form of the number.
	return nil
}
