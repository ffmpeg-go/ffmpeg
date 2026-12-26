// Codecs in the Ogg muxer
// Copyright (c) 2007 Baptiste Coudurier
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

// Ported to Go from libavformat/oggenc.c in FFmpeg 9.1.

package ogg

import (
	"bytes"
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/flac"
	"github.com/avsuite-go/ffmpeg/avcodec/vorbis"
	"github.com/avsuite-go/ffmpeg/avcodec/vp3"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// granules calculates the time that a page has in the file. The meaning of this number depends on the codec.
type granules interface {
	// packet returns the time for the end of a packet.
	//
	// Parameters:
	//   - p: the packet.
	packet(p *avcodec.Packet) int64

	// time changes the time of a page to the time base of the stream.
	//
	// Parameters:
	//   - granule: the time of the page.
	time(granule int64) int64

	// isKey tells if the time marks a key frame.
	//
	// Parameters:
	//   - granule: the time of the page.
	isKey(granule int64) bool
}

// audioGranules is for codecs that use the number of samples.
type audioGranules struct {
	padding int64 // The number of samples before the time zero.
}

func (g *audioGranules) packet(p *avcodec.Packet) int64 { return p.PTS + p.Duration + g.padding }
func (g *audioGranules) time(granule int64) int64       { return granule }
func (g *audioGranules) isKey(int64) bool               { return false }

// theoraGranules contains the number of the last key frame and the distance from it.
type theoraGranules struct {
	shift    int   // The number of bits for the distance.
	atEnd    bool  // The time is the end of the frame. Old versions use the start.
	lastFrom int64 // The time of the last key frame.
}

func (g *theoraGranules) packet(p *avcodec.Packet) int64 {
	time := p.PTS
	if g.atEnd {
		time += p.Duration
	}
	if p.Key {
		g.lastFrom = time
	}
	distance := int64(int32(time - g.lastFrom))
	if distance >= 1<<g.shift {
		// The packets do not have key frames. Thus start again to stay in the available bits.
		g.lastFrom += distance
		distance = 0
	}
	return g.lastFrom<<g.shift | distance
}

func (g *theoraGranules) time(granule int64) int64 {
	if g.shift == 0 {
		return granule
	}
	return granule>>g.shift + granule&(1<<g.shift-1)
}

func (g *theoraGranules) isKey(granule int64) bool {
	return g.shift != 0 && granule&(1<<g.shift-1) == 0
}

// vp8Granules contains the time, the number of frames that are not visible, and the distance from the last key frame.
type vp8Granules struct{ last int64 }

func (g *vp8Granules) packet(p *avcodec.Packet) int64 {
	hidden := g.last >> 30 & 3
	switch {
	case vp8Visible(p.Data) != 0:
		hidden = 3
	case hidden == 3:
		hidden = 0
	default:
		hidden++
	}
	distance := int64(0)
	if !p.Key {
		distance = g.last>>3&0x07FFFFFF + 1
	}
	g.last = (p.PTS+p.Duration)<<32 | hidden<<30 | distance<<3
	return g.last
}

func (g *vp8Granules) time(granule int64) int64 { return granule >> 32 }
func (g *vp8Granules) isKey(granule int64) bool { return granule>>3&0x07FFFFFF == 0 }

// headerBuilders gives the function that makes the headers for each codec. It also selects the type of the times.
var headerBuilders = map[avcodec.ID]func(m *muxer, o *outputStream) error{
	avcodec.FLAC:   buildFLAC,
	avcodec.Speex:  buildSpeex,
	avcodec.Opus:   buildOpus,
	avcodec.Vorbis: buildVorbis,
	avcodec.Theora: buildTheora,
	avcodec.VP8:    buildVP8,
}

// buildFLAC makes the headers for FLAC.
//
// Parameters:
//   - m: the muxer.
//   - o: the stream.
func buildFLAC(m *muxer, o *outputStream) error {
	if len(o.Extradata) < flac.StreamInfoSize {
		return invalid("the size of the extradata")
	}
	o.granules = &audioGranules{}
	// The version is 1.0, and one header follows.
	first := []byte("\x7FFLAC\x01\x00\x00\x01fLaC\x00\x00\x00\x22")
	o.headers[0] = append(first, o.Extradata[:flac.StreamInfoSize]...)
	comments := m.comments(o, "\x00\x00\x00\x00")
	binary.BigEndian.PutUint32(comments, uint32(len(comments)-4))
	comments[0] = 0x80 | byte(flac.BlockVorbisComment) // The last metadata block.
	o.headers[1] = comments
	return nil
}

// buildSpeex makes the headers for Speex. For the parameters, refer to buildFLAC.
func buildSpeex(m *muxer, o *outputStream) error {
	const size = 80
	if len(o.Extradata) < size {
		return invalid("the size of the extradata")
	}
	o.granules = &audioGranules{}
	o.headers[0] = bytes.Clone(o.Extradata[:size])
	binary.LittleEndian.PutUint32(o.headers[0][68:], 0) // No more headers.
	o.headers[1] = m.comments(o, "")
	return nil
}

// buildOpus makes the headers for Opus. For the parameters, refer to buildFLAC.
func buildOpus(m *muxer, o *outputStream) error {
	if len(o.Extradata) < opusHeaderSize {
		return invalid("the size of the extradata")
	}
	padding := avutil.RescaleTime(int64(o.InitialPadding), avutil.Rational{Num: 1, Den: o.SampleRate}, o.TimeBase)
	o.granules = &audioGranules{padding: padding}
	o.headers[0] = o.Extradata
	o.headers[1] = m.comments(o, opusTagsMagic, m.out.Chapters...)
	return nil
}

// buildVorbis makes the headers for Vorbis. For the parameters, refer to buildFLAC.
func buildVorbis(m *muxer, o *outputStream) (err error) {
	if o.headers, err = xiph.Split(o.Extradata, vorbis.HeaderSize); err != nil {
		return err
	}
	o.granules = &audioGranules{}
	o.headers[1] = append(m.comments(o, "\x03vorbis"), 1)
	return nil
}

// buildTheora makes the headers for Theora. For the parameters, refer to buildFLAC.
func buildTheora(m *muxer, o *outputStream) (err error) {
	if o.headers, err = xiph.Split(o.Extradata, vp3.TheoraHeaderSize); err != nil {
		return err
	}
	first := o.headers[0]
	if len(first) < vp3.TheoraHeaderSize {
		return invalid("the size of the extradata")
	}
	o.headers[1] = m.comments(o, "\x81theora")
	den, num := binary.BigEndian.Uint32(first[22:]), binary.BigEndian.Uint32(first[26:])
	o.SetTimeBase(64, int64(int32(num)), int64(int32(den)))
	o.granules = &theoraGranules{shift: int(first[40]&3)<<3 | int(first[41]>>5), atEnd: first[9] >= 1}
	return nil
}

// buildVP8 makes the headers for VP8. For the parameters, refer to buildFLAC.
func buildVP8(m *muxer, o *outputStream) error {
	if o.BaseRate.Num > 0 && o.BaseRate.Den > 0 {
		// The time must increase by 1 for each visible frame.
		o.SetTimeBase(64, int64(o.BaseRate.Den), int64(o.BaseRate.Num))
	}
	be := binary.BigEndian
	h := []byte("OVP80\x01\x01\x00") // The type of the header and the version.
	h = be.AppendUint16(h, uint16(o.Width))
	h = be.AppendUint16(h, uint16(o.Height))
	for _, v := range []int{o.SampleAspect.Num, max(o.SampleAspect.Den, 1)} {
		h = append(h, byte(v>>16), byte(v>>8), byte(v))
	}
	h = be.AppendUint32(h, uint32(o.TimeBase.Den))
	h = be.AppendUint32(h, uint32(o.TimeBase.Num))
	o.headers[0] = h
	if o.Metadata.Len() > 0 {
		o.headers[1] = m.comments(o, "OVP80\x02\x20")
	}
	o.granules = &vp8Granules{}
	return nil
}
