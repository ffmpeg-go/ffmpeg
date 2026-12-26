// RTP packetization of video
// Copyright (c) 2002 Fabrice Bellard
// Copyright (c) 2007 Luca Abeni
// Copyright (c) 2009 Martin Storsjo
// Copyright (c) 2009 Luca Abeni
// Copyright (c) 2010 Josh Allmann
// Copyright (c) 2012 Samuel Pitoiset
// Copyright (c) 2014 Dinu Gherman
// Copyright (c) 2016 Thomas Volkert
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

// Ported to Go from libavformat/rtpenc_mpv.c, rtpenc_h261.c, rtpenc_h263.c, rtpenc_h263_rfc2190.c, rtpenc_vp8.c and rtpenc_vp9.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// framePacker sends video frames. Each payload starts with the same header, except for some bits.
type framePacker struct {
	immediate
	*muxer
	header func() []byte        // It returns the header for the first payload of a frame.
	change func(header []byte)  // It changes the header after the first payload.
	last   func(payload []byte) // It changes the last payload. It can be nil.
}

// pack implements [packer].
func (f *framePacker) pack(p *avcodec.Packet) error {
	f.time = f.now
	header := f.header()
	f.pieces(header, p.Data, func(payload []byte, last bool) {
		if last && f.last != nil {
			f.last(payload)
		}
		f.send(payload, last)
		f.change(header)
	})
	return nil
}

// newVP8Packer makes a packer for VP8. Refer to RFC 7741.
//
// Parameters:
//   - m: the muxer.
func newVP8Packer(m *muxer) (packer, error) {
	const extended, isStart, hasPicture = 0x80, 0x10, 0x80
	picture := uint16(0)
	return &framePacker{
		muxer: m,
		header: func() []byte {
			number := picture | 0x8000 // The first bit tells that the number has 15 bits.
			picture++
			return []byte{extended | isStart, hasPicture, byte(number >> 8), byte(number)}
		},
		change: func(header []byte) { header[0] &^= isStart },
	}, nil
}

// newVP9Packer makes a packer for VP9. Refer to RFC 9628.
//
// Parameters:
//   - m: the muxer.
func newVP9Packer(m *muxer) (packer, error) {
	const isStart, isEnd = 8, 4
	return &framePacker{
		muxer:  m,
		header: func() []byte { return []byte{isStart} },
		change: func(header []byte) { header[0] &^= isStart },
		last:   func(payload []byte) { payload[0] |= isEnd },
	}, nil
}

// mpegVideoPacker sends MPEG-1 and MPEG-2 video. Refer to RFC 2250.
type mpegVideoPacker struct {
	immediate
	*muxer
}

// newMPEGVideoPacker makes a [mpegVideoPacker].
//
// Parameters:
//   - m: the muxer.
func newMPEGVideoPacker(m *muxer) (packer, error) { return &mpegVideoPacker{muxer: m}, nil }

// pack implements [packer]. A payload starts with a slice if possible.
func (v *mpegVideoPacker) pack(p *avcodec.Packet) error {
	const headerSize = 4
	most := v.limit - headerSize
	v.time = v.now
	startsSlice, kind, order := true, 0, 0
	for data := p.Data; len(data) > 0; {
		size, endsSlice, startsSequence := min(most, len(data)), len(data) <= most, false
		if !endsSlice {
			size, endsSlice = v.split(data, most, startsSlice, func(position int, code byte) {
				const picture, group = 0x00, 0xB8
				switch {
				case code == picture && position+6 <= len(data):
					kind, order = int(data[position+5]>>3&7), int(data[position+4])<<2|int(data[position+5]>>6)
				case code == group:
					startsSequence = true
				}
			})
		}
		header := uint32(order<<16 | kind<<8)
		for bit, set := range map[int]bool{13: startsSequence, 12: startsSlice, 11: endsSlice} {
			if set {
				header |= 1 << bit
			}
		}
		payload := append(binary.BigEndian.AppendUint32(v.buffer[:0], header), data[:size]...)
		v.send(payload, size == len(data))
		data, startsSlice = data[size:], endsSlice
	}
	return nil
}

// split returns the number of bytes for the next payload, and tells if a slice ends there.
//
// Parameters:
//   - data: the rest of the frame.
//   - most: the largest number of bytes.
//   - startsSlice: true if the data starts with a slice.
//   - examine: gets the position and the value of each start code in the payload.
func (v *mpegVideoPacker) split(data []byte, most int, startsSlice bool, examine func(position int, code byte)) (int, bool) {
	before := 0 // The position after the last start code that is in the payload.
	for position, code := range nal.StartCodes(data) {
		examine(position, code)
		after := position + 4
		if position <= most {
			if !startsSlice {
				return position, true // The payload has the end of a slice. The next slice starts in a new packet.
			}
			before = after
			continue
		}
		if before > 4 && after-before < v.limit {
			return before - 4, true
		}
		break
	}
	return most, false
}

// markerBefore returns the position of the last start of a group of blocks before a limit. If there is none, it returns the limit.
//
// Parameters:
//   - data: the data.
//   - limit: the limit. It is less than the size of the data.
//   - isMarker: tells if data starts with the marker of a group of blocks.
func markerBefore(data []byte, limit int, isMarker func(at []byte) bool) int {
	for i := limit - 1; i > 0; i-- {
		if isMarker(data[i:]) {
			return i
		}
	}
	return limit
}

// h261Packer sends H.261. Refer to RFC 4587. The header is only correct if a payload starts with a group of blocks.
type h261Packer struct {
	immediate
	*muxer
}

// newH261Packer makes a [h261Packer].
//
// Parameters:
//   - m: the muxer.
func newH261Packer(m *muxer) (packer, error) { return &h261Packer{muxer: m}, nil }

// pack implements [packer].
func (h *h261Packer) pack(p *avcodec.Packet) error {
	const headerSize = 4
	isMarker := func(at []byte) bool { return len(at) > 1 && at[0] == 0 && at[1] == 1 }
	h.time = h.now
	for data := p.Data; len(data) > 0; {
		if len(data) < 2 || !isMarker(data) {
			h.out.Warn("the packet does not start with a group of blocks, thus its RTP header is not correct")
		}
		size := min(h.limit-headerSize, len(data))
		if size < len(data) {
			size = markerBefore(data, size, isMarker)
		}
		const hasVectors = 1
		h.send(append(append(h.buffer[:0], hasVectors, 0, 0, 0), data[:size]...), size == len(data))
		data = data[size:]
	}
	return nil
}

// isH263Marker tells if data starts with the marker of a group of blocks or of a slice.
//
// Parameters:
//   - at: the data.
func isH263Marker(at []byte) bool { return len(at) > 2 && at[0] == 0 && at[1] == 0 && at[2] != 0 }

// h263Packer sends H.263. Refer to RFC 4629.
type h263Packer struct {
	immediate
	*muxer
}

// newH263Packer makes a packer for the format of H.263 that the user selected.
//
// Parameters:
//   - m: the muxer.
func newH263Packer(m *muxer) (packer, error) {
	if m.stream.ID == "h263" && m.flags&useRFC2190 != 0 {
		if m.limit <= longH263Header {
			return nil, fmt.Errorf("the maximum payload size %d is too low", m.limit)
		}
		return &oldH263Packer{muxer: m}, nil
	}
	return &h263Packer{muxer: m}, nil
}

// pack implements [packer].
func (h *h263Packer) pack(p *avcodec.Packet) error {
	h.time = h.now
	for data := p.Data; len(data) > 0; {
		const startsPicture = 4 // The packet does not contain the two zeros at the start of the marker.
		header := byte(0)
		if len(data) >= 2 && data[0] == 0 && data[1] == 0 {
			header, data = startsPicture, data[2:]
		}
		size := min(h.limit-2, len(data))
		if size < len(data) {
			size = markerBefore(data, size, isH263Marker)
		}
		h.send(append(append(h.buffer[:0], header, 0), data[:size]...), size == len(data))
		data = data[size:]
	}
	return nil
}

// oldH263Packer sends H.263 in the format of RFC 2190. If a payload does not start with a group of blocks, its header describes the
// first macroblock. The encoder gives this information.
type oldH263Packer struct {
	immediate
	*muxer
}

// longH263Header is the size of the header with the information about a macroblock.
const longH263Header = 8

// h263Picture is the information about a picture in the headers.
type h263Picture struct {
	source uint32 // The size of the picture.
	flags  uint32 // The bits for inter prediction, long vectors, arithmetic coding, and advanced prediction.
	time   uint32
}

// readH263Picture reads the header of a picture.
//
// Parameters:
//   - data: the picture.
func readH263Picture(data []byte) (h h263Picture) {
	r := bitio.NewReader(data)
	if r.Bits(22) != 0x20 {
		return h
	}
	h.time = r.Bits(8)
	r.Skip(5)
	h.source, h.flags = r.Bits(3), r.Bits(4)
	return h
}

// pack implements [packer].
func (h *oldH263Packer) pack(p *avcodec.Packet) error {
	const entry = 12 // The size of the information about one macroblock.
	picture := readH263Picture(p.Data)
	blocks := p.SideData.Get(avcodec.SideH263Macroblocks)
	blocks = blocks[:len(blocks)-len(blocks)%entry]
	place := func(at []byte) int { return int(binary.LittleEndian.Uint32(at)) } // In bits.
	most := h.limit - longH263Header
	h.time = h.now
	state := make([]byte, entry)
	for start, skip := 0, 0; start < len(p.Data); {
		data := p.Data[start:]
		first, size, unused := state, min(most, len(data)), 0
		if size < len(data) {
			if size = markerBefore(data, size, isH263Marker); size == most {
				// There is no marker. Thus split the data before a macroblock.
				for len(blocks) > 0 && place(blocks)/8 < start {
					blocks = blocks[entry:]
				}
				for len(blocks) > entry && place(blocks[entry:])/8 < start+size {
					blocks = blocks[entry:]
				}
				if len(blocks) == 0 {
					h.out.Warn(fmt.Sprintf("cannot split a packet of H.263, use the encoder option -mb_info %d or -ps 1", most))
				} else if end := (place(blocks) + 7) / 8; end <= start+size && end > start {
					state, unused, size = blocks[:entry], 8*end-place(blocks), end-start
					blocks = blocks[entry:]
				}
			}
		}
		w := bitio.NewWriter(h.buffer[:0])
		isShort := len(data) > 2 && data[0] == 0 && data[1] == 0
		w.Flag(!isShort)
		w.Bits(1, 0)
		w.Bits(3, uint32(skip))
		w.Bits(3, uint32(unused))
		w.Bits(3, picture.source)
		if isShort {
			w.Bits(4, picture.flags)
			w.Bits(9, 0)
			w.Bits(8, picture.time)
		} else {
			w.Bits(5, uint32(first[4]))
			w.Bits(5, uint32(first[5]))
			w.Bits(9, uint32(binary.LittleEndian.Uint16(first[6:])))
			w.Bits(2, 0)
			w.Bits(4, picture.flags)
			for _, vector := range first[8:12] {
				w.Bits(7, uint32(vector&0x7F))
			}
		}
		h.send(append(w.Bytes(), data[:size]...), size == len(data))
		start, skip = start+size, 0
		if unused > 0 {
			// The next payload starts with the same byte.
			start, skip = start-1, 8-unused
		}
	}
	return nil
}
