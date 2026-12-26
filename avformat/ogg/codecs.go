// Codecs in Ogg files
// Copyright (C) 2005  Matthieu CASTET
// Copyright (C) 2008  Reimar Döffinger
// Copyright (C) 2008, 2010  David Conrad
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

// Ported to Go from libavformat/oggdec.h, libavformat/oggparseflac.c, libavformat/oggparsespeex.c,
// libavformat/oggparsedirac.c and libavformat/oggparseskeleton.c in FFmpeg 9.1.

package ogg

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"iter"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/dirac"
	"github.com/avsuite-go/ffmpeg/avcodec/flac"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/vorbiscomment"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// mapping knows how a codec uses the packets and the times of an Ogg stream.
type mapping interface {
	// header examines a packet at the start of the stream. The result is false for the first packet with data.
	//
	// Parameters:
	//   - packet: the packet. It is valid only during the call.
	header(packet []byte) (bool, error)

	// data examines a packet with data, and sets its duration and its times. The result is true if the packet is a header
	// of a new part of the stream. The demuxer then discards the packet.
	//
	// Parameters:
	//   - packet: refer to header.
	data(packet []byte) (skip bool, err error)

	// times changes the time of a page to the times of a packet. The presentation time does not have a sign. The method
	// also marks the packet if it is a key frame.
	//
	// Parameters:
	//   - granule: the time of the page.
	times(granule uint64) (pts uint64, dts int64)
}

// codec describes a codec that can be in an Ogg file.
type codec struct {
	magic   string // The first bytes of the first packet.
	headers int    // The number of headers.

	timeAtStart   bool // The time of a page is the start of its last packet. If it is false, it is the end.
	endUnreliable bool // The last times of a stream are frequently incorrect.

	// new makes the mapping for a stream.
	new func(o *logical) mapping
}

// codecs lists all codecs. The first one that agrees has priority.
var codecs = []*codec{
	{magic: "fishead\x00", new: func(o *logical) mapping { return &skeleton{base{o}} }},
	{magic: "BBCD\x00", headers: 1, timeAtStart: true, new: func(o *logical) mapping { return &diracMapping{base{o}} }},
	{magic: "Speex   ", headers: 2, new: func(o *logical) mapping { return &speex{base: base{o}} }},
	{magic: "\x01vorbis", headers: 3, new: func(o *logical) mapping { return &vorbisMapping{base: base{o}, firstPage: -1} }},
	{magic: "\x80theora", headers: 3, new: func(o *logical) mapping { return &theora{base: base{o}} }},
	{magic: "\x7FFLAC", headers: 2, new: func(o *logical) mapping { return &flacMapping{base{o}} }},
	{magic: "OpusHead", headers: 1, new: func(o *logical) mapping { return &opusStream{base: base{o}} }},
	{magic: "OVP80", headers: 1, new: func(o *logical) mapping { return &vp8{base{o}} }},
	{magic: "KW-DIRAC", headers: 1, timeAtStart: true, new: func(o *logical) mapping { return &oldDirac{base{o}} }},
	{magic: "fLaC", new: func(o *logical) mapping { return &oldFLAC{base{o}} }},
	{magic: "\x01video", headers: 2, timeAtStart: true, endUnreliable: true, new: newOGM},
	{magic: "\x01audio", headers: 2, timeAtStart: true, new: newOGM},
	{magic: "\x01text", headers: 2, timeAtStart: true, new: newOGM},
	{
		magic: "\x01Direct Show Samples embedded in Ogg", headers: 1, timeAtStart: true,
		new: func(o *logical) mapping { return &oldOGM{ogm{base{o}}} },
	},
}

// findCodec returns the codec for the first packet of a stream, or nil.
//
// Parameters:
//   - start: the start of the stream.
func findCodec(start []byte) *codec {
	for _, c := range codecs {
		if len(start) >= len(c.magic) && string(start[:len(c.magic)]) == c.magic {
			return c
		}
	}
	return nil
}

// base contains the behavior that most codecs have. The other mappings embed it.
type base struct{ o *logical }

// data accepts each packet.
func (b base) data([]byte) (bool, error) { return false, nil }

// times returns the time of the page.
func (b base) times(granule uint64) (uint64, int64) { return granule, int64(granule) }

// readComments adds the metadata of a header to the stream.
//
// Parameters:
//   - data: the comments.
func (b base) readComments(data []byte) error {
	added, err := vorbiscomment.Read(&b.o.Metadata, data, vorbiscomment.Pictures(b.o.d.in))
	if added > 0 {
		b.o.MetadataUpdated = true
	}
	return err
}

// replaceComments replaces the metadata of the stream, and gives it to the next packet.
//
// Parameters:
//   - data: the comments.
func (b base) replaceComments(data []byte) error {
	b.o.Metadata = avutil.Dict{}
	if err := b.readComments(data); err != nil {
		return err
	}
	b.o.newMetadata = avcodec.PackStrings(&b.o.Metadata)
	return nil
}

// atUnknownTime tells if the mapping must calculate the time of the packet from the time of its page.
func (b base) atUnknownTime() bool {
	return (b.o.pts == 0 || b.o.pts == avutil.NoTimestamp) && b.o.flags&flagLast == 0
}

// setStart records the start of the stream if it is not known. The duration then does not include the time before it.
//
// Parameters:
//   - time: the start.
func (b base) setStart(time int64) {
	if b.o.Start == avutil.NoTimestamp && time != avutil.NoTimestamp {
		b.o.Start = time
		if b.o.Duration != avutil.NoTimestamp {
			b.o.Duration -= time
		}
	}
}

// setChannels records the number of channels. A new part of the stream cannot change it.
//
// Parameters:
//   - channels: the number of channels.
func (b base) setChannels(channels int) error {
	if present := b.o.Layout.Channels; present != 0 && present != channels {
		return fmt.Errorf("a change of the number of channels: %w", avutil.ErrUnsupported)
	}
	b.o.Layout = avutil.ChannelLayout{Channels: channels}
	return nil
}

// followingPackets returns the packets after the present packet that also end in the page. They can be empty.
func (o *logical) followingPackets() iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		start := o.start + o.size
		end := start
		for _, segment := range o.segments[o.next:o.count] {
			end += int(segment)
			if endsPacket(segment) {
				if !yield(o.data[start:end]) {
					return
				}
				start = end
			}
		}
	}
}

// packetsInPage returns the number of packets that end in the page.
func (o *logical) packetsInPage() (count int) {
	for _, segment := range o.segments[:o.count] {
		if endsPacket(segment) {
			count++
		}
	}
	return count
}

// invalid returns an error for a header.
//
// Parameters:
//   - what: the part that is not correct.
func invalid(what string) error {
	return fmt.Errorf("%s is not correct: %w", what, avutil.ErrInvalidData)
}

// flacMapping is the present format of FLAC in Ogg.
type flacMapping struct{ base }

// header implements mapping.
func (f *flacMapping) header(packet []byte) (bool, error) {
	if len(packet) == 0 {
		return true, nil
	}
	if packet[0] == 0xFF {
		return false, nil
	}
	switch packet[0] & 0x7F {
	case 0x7F:
		// The packet has the marker of the mapping, its version, the marker of FLAC and a metadata block.
		const start = 1 + 4 + 2 + 2 + 4 + 4
		if len(packet) < start+flac.StreamInfoSize {
			return false, invalid("the FLAC header")
		}
		if packet[5] != 1 {
			return false, fmt.Errorf("the version of the FLAC mapping: %w", avutil.ErrUnsupported)
		}
		if binary.BigEndian.Uint32(packet[start-4:]) != flac.StreamInfoSize {
			return false, invalid("the size of the FLAC header")
		}
		info := bytes.Clone(packet[start:][:flac.StreamInfoSize])
		rate := binary.BigEndian.Uint32(info[10:]) >> 12
		if rate == 0 {
			return false, invalid("the sample rate")
		}
		s := f.o
		s.Type, s.ID, s.Parsing, s.Extradata = avcodec.Audio, avcodec.FLAC, avformat.ParseHeaders, info
		s.SetTimeBase(64, 1, int64(rate))
	case byte(flac.BlockVorbisComment):
		if len(packet) >= 4 {
			// Damaged metadata does not stop the program.
			_ = f.readComments(packet[4:])
		}
	}
	return true, nil
}

// data implements mapping.
func (f *flacMapping) data(packet []byte) (bool, error) {
	if len(packet) > 5 && string(packet[:5]) == "\x7FFLAC" {
		return true, nil
	}
	if len(packet) > 0 && packet[0]&0x7F == byte(flac.BlockVorbisComment) {
		return true, f.replaceComments(packet[min(len(packet), 4):])
	}
	return false, nil
}

// oldFLAC is a native FLAC stream in Ogg.
type oldFLAC struct{ base }

// header implements mapping.
func (f *oldFLAC) header(packet []byte) (bool, error) {
	s := f.o
	s.Type, s.ID = avcodec.Audio, avcodec.FLAC
	parser := avcodec.NewParser(avcodec.FLAC)
	if parser == nil {
		return false, fmt.Errorf("the FLAC parser is not available: %w", avutil.ErrUnsupported)
	}
	parser.Complete = true
	parameters := s.Parameters
	parser.Parse(&parameters, packet, avutil.NoTimestamp, avutil.NoTimestamp, -1)
	if parameters.SampleRate == 0 {
		return true, nil
	}
	s.SetTimeBase(64, 1, int64(parameters.SampleRate))
	return false, nil
}

// speex is the format of Speex streams.
type speex struct {
	base
	packetSize int64 // The number of samples in a packet.
	lastSize   int64 // The number of samples in the last packet, or zero.
	seen       int   // The number of headers.
}

// header implements mapping.
func (x *speex) header(packet []byte) (bool, error) {
	if x.seen > 1 {
		return false, nil
	}
	if x.seen == 0 {
		if err := x.readFormat(packet); err != nil {
			return false, err
		}
	} else {
		_ = x.readComments(packet) // Damaged metadata does not stop the program.
	}
	x.seen++
	return true, nil
}

// readFormat reads the first header.
//
// Parameters:
//   - packet: the header.
func (x *speex) readFormat(packet []byte) error {
	s := x.o
	s.Type, s.ID = avcodec.Audio, avcodec.Speex
	if len(packet) < 68 {
		return invalid("the size of the Speex header")
	}
	number := func(at int) int { return int(int32(binary.LittleEndian.Uint32(packet[at:]))) }
	if s.SampleRate = number(36); s.SampleRate <= 0 {
		return invalid("the sample rate")
	}
	channels := number(48)
	if channels != 1 && channels != 2 {
		return invalid("the number of channels")
	}
	s.Layout = avutil.DefaultLayout(channels)
	size, frames := int64(number(56)), int64(number(64))
	if size < 0 || frames < 0 || size*frames > math.MaxInt32/256 {
		return invalid("the size of the Speex packets")
	}
	x.packetSize = size * max(frames, 1)
	s.Extradata = bytes.Clone(packet)
	s.SetTimeBase(64, 1, int64(s.SampleRate))
	return nil
}

// data implements mapping.
func (x *speex) data([]byte) (bool, error) {
	o := x.o
	last := o.flags&flagLast != 0
	if last && o.pts != avutil.NoTimestamp && o.granule > 0 {
		// Only here is the time before the last page available.
		x.lastSize = int64(o.granule) - o.pts - x.packetSize*int64(o.packetsInPage()-1)
	}
	if o.pts == 0 && o.granule > 0 {
		o.pts = int64(o.granule) - x.packetSize*int64(o.packetsInPage())
		o.dts = o.pts
	}
	o.duration = x.packetSize
	if last && o.next == o.count && x.lastSize != 0 {
		o.duration = x.lastSize
	}
	return false, nil
}

// diracMapping is the format of Dirac streams.
type diracMapping struct{ base }

// header implements mapping.
func (m *diracMapping) header(packet []byte) (bool, error) {
	s := m.o
	if s.ID == dirac.ID {
		return false, nil
	}
	const unitHeader = 13 // The size of the header that each data unit has.
	if len(packet) < unitHeader {
		return false, invalid("the Dirac header")
	}
	h, err := dirac.ReadSequenceHeader(packet[unitHeader:])
	if err != nil {
		return false, err
	}
	s.Type, s.ID = avcodec.Video, dirac.ID
	s.Width, s.Height, s.PixelFormat, s.Color = h.Width, h.Height, h.PixelFormat, h.Color
	s.Profile, s.Level = avcodec.KnownGrade(h.Profile), avcodec.KnownGrade(h.Level)
	if avutil.CheckAspect(h.Width, h.Height, h.Aspect) == nil {
		s.Aspect = h.Aspect
	}
	// The times are always the times of fields.
	s.SetTimeBase(64, int64(h.FrameRate.Den), 2*int64(h.FrameRate.Num))
	return true, nil
}

// times implements mapping. The time of a page has a sign only for this codec.
func (m *diracMapping) times(granule uint64) (uint64, int64) {
	g := int64(granule)
	if g>>14&0xFF00|g&0xFF == 0 {
		m.o.key = true
	}
	dts := g >> 31
	return uint64(dts + g>>9&0x1FFF), dts
}

// oldDirac is the first format of Dirac streams.
type oldDirac struct{ base }

// header implements mapping.
func (m *oldDirac) header(packet []byte) (bool, error) {
	if len(packet) < 16 || packet[0] != 'K' {
		return false, nil
	}
	m.o.Type, m.o.ID = avcodec.Video, dirac.ID
	m.o.SetTimeBase(64, int64(binary.BigEndian.Uint32(packet[12:])), int64(binary.BigEndian.Uint32(packet[8:])))
	return true, nil
}

// times implements mapping.
func (m *oldDirac) times(granule uint64) (uint64, int64) {
	key, distance := granule>>30, granule&(1<<30-1)
	if distance == 0 {
		m.o.key = true
	}
	return key + distance, avutil.NoTimestamp
}

// skeleton is a stream that describes the other streams.
type skeleton struct{ base }

// header implements mapping.
func (k *skeleton) header(packet []byte) (bool, error) {
	o := k.o
	o.Type = avcodec.Data
	if o.flags&flagLast != 0 && len(packet) == 0 {
		return true, nil
	}
	if len(packet) < 8 {
		return false, invalid("the skeleton stream")
	}
	switch marker, _, _ := strings.Cut(string(packet[:8]), "\x00"); marker {
	case "fishead":
		return true, k.readHead(packet)
	case "fisbone":
		if len(packet) < 52 {
			return false, invalid("the size of the skeleton stream")
		}
		target := o.d.find(binary.LittleEndian.Uint32(packet[12:]))
		if target < 0 {
			o.d.in.Warn("the skeleton stream describes a stream that does not exist")
		} else if described := o.d.streams[target]; described.startGranule != noGranule {
			o.d.in.Warn("the skeleton stream describes a stream two times")
		} else {
			described.startGranule = binary.LittleEndian.Uint64(packet[36:])
		}
	}
	return true, nil
}

// readHead reads the first packet of a skeleton stream.
//
// Parameters:
//   - packet: the packet.
func (k *skeleton) readHead(packet []byte) error {
	if len(packet) < 64 {
		return invalid("the size of the skeleton stream")
	}
	if major := binary.LittleEndian.Uint16(packet[8:]); major != 3 && major != 4 {
		return fmt.Errorf("version %d of the skeleton stream: %w", major, avutil.ErrUnsupported)
	}
	// This is the start of the full file. The skeleton stream has no time, but without a start the program uses zero.
	num, den := int64(binary.LittleEndian.Uint64(packet[12:])), int64(binary.LittleEndian.Uint64(packet[20:]))
	if num > 0 && den > 0 {
		start, _ := avutil.Reduce(num, den, math.MaxInt32)
		k.o.SetTimeBase(64, 1, int64(start.Den))
		k.o.Start = int64(start.Num)
		k.o.pts = k.o.Start
	}
	return nil
}
