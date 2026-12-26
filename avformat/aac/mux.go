// Muxers for AAC
// Copyright (c) 2006 Baptiste Coudurier <baptiste.coudurier@smartjog.com>
// Copyright (c) 2011 Kieran Kunhya <kieran@kunhya.com>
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

// Ported to Go from libavformat/adtsenc.c and libavformat/latmenc.c in FFmpeg 9.1.

package aac

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/apetag"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "adts", LongName: "ADTS AAC (Advanced Audio Coding)", Extensions: []string{"aac", "adts"},
			Options: []string{"write_id3v2", "write_apetag", "write_mpeg2"},
		},
		AudioCodec: avcodec.AAC, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: newADTSMuxer,
	})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "latm", LongName: "LOAS/LATM", Extensions: []string{"latm", "loas"}, Options: []string{"smc-interval"},
		},
		AudioCodec: avcodec.AAC, OneStreamPerType: true, NoTimestamps: true, New: newLATMMuxer,
	})
}

// configured is the common part of the muxers. The configuration of the stream is in its extradata or in the first packet.
type configured struct {
	avformat.RawMuxer
	stream *avformat.Stream

	// setConfig gets the configuration.
	//
	// Parameters:
	//   - c: the configuration.
	//   - r: the stream of bits after the common part of the configuration.
	setConfig func(c mpeg4audio.Config, r *bitio.Reader) error
}

// readConfig reads a configuration.
//
// Parameters:
//   - data: the configuration.
func (m *configured) readConfig(data []byte) error {
	c, err := mpeg4audio.Parse(data, true)
	if err != nil {
		return err
	}
	r := bitio.NewReader(data)
	r.Skip(c.Size)
	return m.setConfig(c, &r)
}

// WriteHeader implements [avformat.Muxer].
func (m *configured) WriteHeader() error {
	if len(m.stream.Extradata) == 0 {
		return nil
	}
	return m.readConfig(m.stream.Extradata)
}

// findConfig reads the configuration in a packet if the stream does not have one.
//
// Parameters:
//   - p: the packet.
func (m *configured) findConfig(p *avcodec.Packet) error {
	data := p.SideData.Get(avcodec.SideNewExtradata)
	if len(m.stream.Extradata) > 0 || len(data) == 0 {
		return nil
	}
	if err := m.readConfig(data); err != nil {
		return err
	}
	m.stream.Extradata = data
	return nil
}

// adtsMuxer writes a header before each frame. If the stream has no configuration, the packets already have the header.
type adtsMuxer struct {
	configured
	writeTag, writeAPE, isMPEG2 bool

	header  []byte // It has no size. It is nil if the packets have headers.
	program []byte // The program configuration for the first frame, or nil.
	buffer  [headerSize]byte
}

// newADTSMuxer makes a muxer.
//
// Parameters:
//   - out: the output. It has one stream.
//   - options: the private options.
func newADTSMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &adtsMuxer{
		writeTag: options.Bool("write_id3v2", false), writeAPE: options.Bool("write_apetag", false), isMPEG2: options.Bool("write_mpeg2", false),
	}
	m.configured = configured{avformat.RawMuxer{Out: out}, out.Streams[0], m.setHeader}
	return m, nil
}

// setHeader makes the header from a configuration. Refer to configured.
func (m *adtsMuxer) setHeader(c mpeg4audio.Config, r *bitio.Reader) error {
	invalid := func(text string) error { return fmt.Errorf("%s in ADTS: %w", text, avutil.ErrInvalidData) }
	switch {
	case c.Object < mpeg4audio.AACMain || c.Object > mpeg4audio.AACLTP:
		return invalid(fmt.Sprintf("MPEG-4 AOT %d is not allowed", c.Object))
	case c.RateIndex == 15:
		return invalid("escape sample rate index is not allowed")
	case c.ChannelConfig > 7:
		return invalid("channelConfiguration > 7 is not supported")
	case r.Flag():
		return invalid("960/120 MDCT window is not allowed")
	case r.Flag():
		return invalid("scalable configurations are not allowed")
	case r.Flag():
		return invalid("extension flag is not allowed")
	}
	if c.ChannelConfig == 0 {
		w := bitio.Writer{}
		w.Bits(3, programElement)
		mpeg4audio.CopyProgramConfig(&w, r)
		m.program = w.Bytes()
	}
	w := bitio.Writer{}
	w.Bits(12, 0xFFF)
	w.Flag(m.isMPEG2)
	w.Bits(2, 0) // The layer.
	w.Bits(1, 1) // No checksum.
	w.Bits(2, uint32(c.Object-1))
	w.Bits(4, uint32(c.RateIndex))
	w.Bits(1, 0)
	w.Bits(3, uint32(c.ChannelConfig))
	w.Bits(4+13, 0)   // Information about the copyright, and the size.
	w.Bits(11, 0x7FF) // The state of the buffer is not known.
	w.Bits(2, 0)      // One block.
	m.header = w.Bytes()
	return nil
}

// programElement is the number of the element that contains a program configuration.
const programElement = 5

// WriteHeader implements [avformat.Muxer].
func (m *adtsMuxer) WriteHeader() error {
	if err := m.configured.WriteHeader(); err != nil {
		return err
	}
	if m.writeTag {
		tag := id3.NewWriter(4, "ID3")
		if err := tag.AddMetadata(m.Out); err != nil {
			return err
		}
		m.Out.Writer.Write(tag.Finish(m.Out.HeaderPadding))
	}
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *adtsMuxer) WritePacket(p *avcodec.Packet) error {
	if len(p.Data) == 0 {
		return nil
	}
	if err := m.findConfig(p); err != nil {
		return err
	}
	if m.header != nil {
		size := headerSize + len(p.Data) + len(m.program)
		if size > 1<<14-1 {
			return fmt.Errorf("frame size too large: %d (max %d): %w", size, 1<<14-1, avutil.ErrInvalidData)
		}
		copy(m.buffer[:], m.header)
		// The size has 13 bits after the first 30 bits.
		m.buffer[3] |= byte(size >> 11 & 3)
		m.buffer[4] = byte(size >> 3)
		m.buffer[5] |= byte(size << 5)
		m.Out.Writer.Write(m.buffer[:])
		m.Out.Writer.Write(m.program)
		m.program = nil
	}
	return m.RawMuxer.WritePacket(p)
}

// WriteTrailer implements [avformat.Muxer].
func (m *adtsMuxer) WriteTrailer() error {
	if m.writeAPE {
		apetag.Write(m.Out)
	}
	return nil
}

const (
	largestLATM   = 0x1FFF // The largest number of bytes in a frame.
	largestConfig = 1024   // The largest number of bytes in a configuration.
)

// latmMuxer writes LATM frames in an audio synchronization stream.
type latmMuxer struct {
	configured
	config   mpeg4audio.Config
	interval int // The number of frames for each configuration in the stream.
	counter  int // The number of frames after the last configuration.
	buffer   []byte
}

// newLATMMuxer makes a muxer.
//
// Parameters:
//   - out: the output. It has one stream.
//   - options: the private options.
func newLATMMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &latmMuxer{interval: options.Int("smc-interval", 0x14, 1, 0xFFFF)}
	m.configured = configured{avformat.RawMuxer{Out: out}, out.Streams[0], m.checkConfig}
	switch m.stream.ID {
	case avcodec.AAC, avcodec.AACLATM, mp4ALS:
		return m, nil
	}
	return nil, errors.New("only AAC, LATM and ALS are supported")
}

// mp4ALS is the codec MPEG-4 Audio Lossless Coding.
const mp4ALS avcodec.ID = "mp4als"

// checkConfig examines a configuration. Refer to configured.
func (m *latmMuxer) checkConfig(c mpeg4audio.Config, _ *bitio.Reader) error {
	if c.Object > mpeg4audio.SBR && c.Object != mpeg4audio.ALS {
		return fmt.Errorf("muxing MPEG-4 AOT %d in LATM is not supported: %w", c.Object, avutil.ErrInvalidData)
	}
	m.config = c
	return nil
}

// WriteHeader implements [avformat.Muxer].
func (m *latmMuxer) WriteHeader() error {
	if m.stream.ID == avcodec.AACLATM {
		return nil
	}
	if len(m.stream.Extradata) > largestConfig {
		return fmt.Errorf("extradata is larger than currently supported: %w", avutil.ErrInvalidData)
	}
	return m.configured.WriteHeader()
}

// CheckStream implements [avformat.StreamChecker].
func (m *latmMuxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	if s.ID == avcodec.AAC && len(p.Data) > 2 && p.Data[0] == 0xFF && p.Data[1]>>4 == 0xF {
		return true, m.Out.AddFilter(s, "aac_adtstoasc", nil)
	}
	return true, nil
}

// WritePacket implements [avformat.Muxer].
func (m *latmMuxer) WritePacket(p *avcodec.Packet) error {
	if m.stream.ID == avcodec.AACLATM {
		return m.RawMuxer.WritePacket(p)
	}
	d := p.Data
	if len(m.stream.Extradata) == 0 {
		if len(d) > 2 && d[0] == 0x56 && d[1]>>4 == 0xE && int(d[1]&0x1F)<<8|int(d[2])+loasHeaderSize == len(d) {
			return m.RawMuxer.WritePacket(p) // This is already a frame.
		}
		if err := m.findConfig(p); err != nil {
			return err
		}
		if len(m.stream.Extradata) == 0 {
			return fmt.Errorf("the stream has no configuration: %w", avutil.ErrInvalidData)
		}
	}
	w := bitio.NewWriter(m.buffer)
	if len(d) <= largestLATM {
		m.writeFrame(&w, d)
	}
	m.buffer = w.Bytes()
	size := len(m.buffer)
	if len(d) > largestLATM || size > largestLATM {
		return fmt.Errorf("the LATM packet is larger than the maximum size of %d bytes: %w", largestLATM, avutil.ErrInvalidData)
	}
	m.Out.Writer.Big24(loasSync<<13 | uint32(size))
	m.Out.Writer.Write(m.buffer)
	return nil
}

// writeFrame writes one frame without the header of the synchronization stream.
//
// Parameters:
//   - w: gets the frame.
//   - data: the AAC data.
func (m *latmMuxer) writeFrame(w *bitio.Writer, data []byte) {
	w.Flag(m.counter != 0) // Use the last configuration.
	if m.counter == 0 {
		m.writeConfig(w)
	}
	m.counter = (m.counter + 1) % m.interval
	left := len(data)
	for ; left >= 255; left -= 255 {
		w.Bits(8, 255)
	}
	w.Bits(8, uint32(left))
	if len(data) > 0 && data[0]&0xE1 == 0x81 {
		// This is a data element that aligns its data to a byte. The data is not aligned in LATM, thus remove the flag.
		w.Bits(8, uint32(data[0]&0xFE))
		data = data[1:]
	}
	w.Append(data)
}

// writeConfig writes the configuration of the stream.
//
// Parameters:
//   - w: gets the configuration.
func (m *latmMuxer) writeConfig(w *bitio.Writer) {
	w.Bits(1, 0) // The version.
	w.Bits(1, 1) // All streams have the same times.
	w.Bits(6, 0) // One frame.
	w.Bits(4, 0) // One program.
	w.Bits(3, 0) // One layer.
	r := bitio.NewReader(m.stream.Extradata)
	if m.config.Object == mpeg4audio.ALS {
		r.Skip(m.config.Size)
		w.Append(r.Rest())
	} else {
		// The configuration of the codec has 3 bits, because it is not scalable and has no core codec.
		for left := m.config.Size + 3; left > 0; left -= 16 {
			n := min(left, 16)
			w.Bits(n, r.Bits(n))
		}
		if m.config.ChannelConfig == 0 {
			mpeg4audio.CopyProgramConfig(w, &r)
		}
	}
	w.Bits(3, 0)    // The size of the frames can change.
	w.Bits(8, 0xFF) // The state of the buffer is not known.
	w.Bits(1, 0)    // No other data.
	w.Bits(1, 0)    // No checksum.
}
