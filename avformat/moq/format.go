// Media formats of Media over QUIC
// Copyright (c) 2026 The ffmpeg-go authors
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

package moq

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
)

// sizeBytes is the number of bytes of the size before each NAL unit.
const sizeBytes = 4

// unitFilters has the filter for each codec that puts start codes before the NAL units.
var unitFilters = map[avcodec.ID]string{avcodec.H264: "h264_mp4toannexb", avcodec.HEVC: "hevc_mp4toannexb"}

// startCodes changes the packets of H.264 and HEVC into the form with start codes. A packet can have start codes or sizes. Its parameter sets are
// in the packet or in a header.
type startCodes struct {
	header []byte // The configuration record for the filter.
	filter avcodec.BitstreamFilter
}

// setHeader makes the filter for a configuration record.
//
// Parameters:
//   - parameters: the format of the stream with the record. The function changes it to the format of the output.
func (s *startCodes) setHeader(parameters *avcodec.Parameters) error {
	format := &avcodec.BitstreamFormat{Parameters: *parameters}
	filter, err := avcodec.NewBitstreamFilter(unitFilters[parameters.ID], format, nil)
	if err != nil {
		return err
	}
	s.header, s.filter, *parameters = parameters.Extradata, filter, format.Parameters
	return nil
}

// convert changes a packet.
//
// Parameters:
//   - p: the packet.
//   - id: the codec.
//   - header: a new configuration record, or nil.
func (s *startCodes) convert(p *avcodec.Packet, id avcodec.ID, header []byte) error {
	startCode := []byte{0, 0, 0, 1}
	if bytes.HasPrefix(p.Data, startCode) {
		return nil
	}
	if header != nil && !bytes.Equal(header, s.header) {
		if err := s.setHeader(&avcodec.Parameters{Type: avcodec.Video, ID: id, Extradata: header}); err != nil {
			return err
		}
	}
	if s.filter != nil {
		result := avcodec.Packet{}
		err := s.filter.Filter(p, func(changed *avcodec.Packet) error {
			result = *changed.Take()
			return nil
		})
		*p = result
		return err
	}
	for rest := p.Data; len(rest) > 0; {
		if len(rest) < sizeBytes {
			return errors.New("the end of a video frame is not correct")
		}
		size := uint64(binary.BigEndian.Uint32(rest)) + sizeBytes
		if size > uint64(len(rest)) {
			return errors.New("the size of a NAL unit is not correct")
		}
		copy(rest, startCode)
		rest = rest[size:]
	}
	return nil
}

// startsSequence tells if a decoder can start with a packet of H.264 or HEVC.
//
// Parameters:
//   - id: the codec.
//   - data: the packet, with start codes.
func startsSequence(id avcodec.ID, data []byte) bool {
	family, firstKey, lastKey, lastSlice := nal.H264, byte(nal.H264KeySlice), byte(nal.H264KeySlice), byte(nal.H264KeySlice)
	if id == avcodec.HEVC {
		family, firstKey, lastKey, lastSlice = nal.HEVC, nal.HEVCKeyFirst, nal.HEVCKeyLast, nal.HEVCSliceLast
	}
	for unit := range nal.Units(data) {
		if kind, ok := family.Type(unit); ok && kind <= lastSlice {
			return kind >= firstKey && kind <= lastKey
		}
	}
	return false
}

// contents makes the payload of the objects from packets.
type contents struct {
	id     avcodec.ID
	filter avcodec.BitstreamFilter // It puts start codes and parameter sets into the packets, or nil.
	buffer []byte
}

// newContents prepares the format of a stream for the catalog. The packets of H.264 and HEVC must contain the parameter sets, because a viewer
// can start at each group.
//
// Parameters:
//   - s: the stream. The function does not change it.
//
// The results are the object, a copy of the stream with the format of the filter, and the extradata for the player.
func newContents(s *avformat.Stream) (*contents, *avformat.Stream, []byte, error) {
	const usualOpusChannels = 2 // The players know the format of these streams.
	c, view, header := &contents{id: s.ID}, *s, []byte(nil)
	var err error
	switch data := s.Extradata; s.ID {
	case avcodec.H264, avcodec.HEVC:
		if len(data) == 0 {
			break
		}
		if !nal.HasStartCode(data) {
			format := &avcodec.BitstreamFormat{Parameters: s.Parameters, TimeBase: s.TimeBase}
			if c.filter, err = avcodec.NewBitstreamFilter(unitFilters[s.ID], format, nil); err != nil {
				return nil, nil, nil, err
			}
			view.Parameters = format.Parameters
		}
		if s.ID == avcodec.H264 {
			header, err = isom.AppendAVC(nil, view.Extradata)
		} else {
			header, err = isom.AppendHEVC(nil, view.Extradata, false)
		}
	case avcodec.AV1:
		if len(data) > 0 {
			header, err = isom.AppendAV1(nil, data, true)
		}
	case avcodec.FLAC:
		if len(data) > 0 {
			header = append([]byte{'f', 'L', 'a', 'C', 0x80, 0, 0, byte(len(data))}, data...) // The block is the last one.
		}
	case avcodec.Opus:
		if s.Layout.Channels > usualOpusChannels {
			header = data
		}
	case avcodec.AAC, avcodec.Vorbis:
		header = data
	}
	return c, &view, header, err
}

// convert returns the payload for a packet. The result is valid until the next call.
//
// Parameters:
//   - p: the packet.
func (c *contents) convert(p *avcodec.Packet) ([]byte, error) {
	switch c.id {
	case avcodec.H264, avcodec.HEVC:
		c.buffer = c.buffer[:0]
		addUnits := func(p *avcodec.Packet) error {
			c.buffer = nal.AppendWithSizes(c.buffer, p.Data)
			return nil
		}
		if c.filter == nil {
			err := addUnits(p)
			return c.buffer, err
		}
		err := c.filter.Filter(p.Share(), addUnits)
		return c.buffer, err
	case avcodec.AV1:
		c.buffer = c.buffer[:0]
		for u, err := range av1.Units(p.Data) {
			if err != nil {
				return nil, err
			}
			if u.Type != av1.TemporalDelimiter {
				c.buffer = append(c.buffer, u.Data...)
			}
		}
		return c.buffer, nil
	}
	return p.Data, nil
}

// configOf returns the extradata in the properties of an object, or nil.
//
// Parameters:
//   - p: the properties.
func configOf(p properties) []byte {
	for _, kind := range []uint64{videoConfigProperty, audioConfigProperty} {
		if found := p.find(kind); found != nil {
			return slices.Clip(found.data)
		}
	}
	return nil
}
