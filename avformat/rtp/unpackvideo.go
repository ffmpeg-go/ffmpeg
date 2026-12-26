// RTP video input
// Copyright (c) 2010 Fabrice Bellard
// Copyright (c) 2010 Romain Degez
// Copyright (c) 2009 Martin Storsjo
// Copyright (c) 2015 Thomas Volkert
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

// Ported to Go from libavformat/rtpdec_h261.c, rtpdec_h263.c, rtpdec_h263_rfc2190.c,
// rtpdec_mpeg12.c and rtpdec_mpeg4.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"encoding/hex"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// mpeg4Unpacker receives MPEG-4 video. The parameter config has the headers of the stream. Refer to RFC 6416.
type mpeg4Unpacker struct{ wholeUnpacker }

// newMPEG4Unpacker makes an [mpeg4Unpacker].
//
// Parameters:
//   - r: the receiver.
func newMPEG4Unpacker(r *Receiver) (unpacker, error) { return &mpeg4Unpacker{wholeUnpacker{r}}, nil }

// parameter implements [configurable].
func (m *mpeg4Unpacker) parameter(name, value string) (err error) {
	if name == "config" {
		m.Stream.Extradata, err = hex.DecodeString(value)
	}
	return err
}

// configure implements [configurable].
func (*mpeg4Unpacker) configure() error { return nil }

// mpegUnpacker receives MPEG audio, and video of MPEG-1 and MPEG-2. Refer to RFC 2250.
type mpegUnpacker struct{ *Receiver }

// newMPEGUnpacker makes an [mpegUnpacker].
//
// Parameters:
//   - r: the receiver.
func newMPEGUnpacker(r *Receiver) (unpacker, error) { return &mpegUnpacker{r}, nil }

// unpack implements [unpacker].
func (m *mpegUnpacker) unpack(a *arrival) error {
	const headerSize, hasExtension = 4, 1 << 26
	size := headerSize
	if len(a.data) > size && m.Stream.Type == avcodec.Video && binary.BigEndian.Uint32(a.data)&hasExtension != 0 {
		size += headerSize
	}
	if len(a.data) <= size {
		return errShort
	}
	m.emit(a.data[size:])
	return nil
}

// bitAssembly collects a frame whose parts can start and end in the middle of a byte.
type bitAssembly struct {
	bits bitio.Writer
	time uint32
	open bool
}

// start starts a frame.
//
// Parameters:
//   - moment: the time of the frame.
func (b *bitAssembly) start(moment uint32) {
	b.bits, b.time, b.open = bitio.NewWriter(b.bits.Bytes()), moment, true
}

// add adds a part to the frame.
//
// Parameters:
//   - data: the bytes.
//   - before: the number of bits at the start of the first byte that do not belong to the part.
//   - after: the number of bits at the end of the last byte that do not belong to the part.
func (b *bitAssembly) add(data []byte, before, after int) error {
	r := bitio.NewReader(data)
	left := len(data)*8 - before - after
	if left < 0 {
		return errShort
	}
	r.Skip(before)
	next := func(n int) {
		b.bits.Bits(n, r.Bits(n))
		left -= n
	}
	if b.bits.Len()%8 == before {
		// This is the usual condition. The largest part of the data has full bytes.
		if before > 0 {
			next(min(8-before, left))
		}
		full := left / 8
		b.bits.Append(r.Rest()[:full])
		r.Skip(full * 8)
		left -= full * 8
	}
	for left > 0 {
		next(min(left, 8))
	}
	return nil
}

// close ends the frame and returns its data. The data is valid until the next frame starts.
func (b *bitAssembly) close() []byte {
	b.open = false
	return b.bits.Bytes()
}

// h261Unpacker receives H.261. Refer to RFC 4587.
type h261Unpacker struct {
	*Receiver
	bitAssembly
}

// newH261Unpacker makes an [h261Unpacker].
//
// Parameters:
//   - r: the receiver.
func newH261Unpacker(r *Receiver) (unpacker, error) { return &h261Unpacker{Receiver: r}, nil }

// unpack implements [unpacker].
func (h *h261Unpacker) unpack(a *arrival) error {
	const headerSize = 4
	if len(a.data) <= headerSize {
		return errShort
	}
	header, data := a.data[:headerSize], a.data[headerSize:]
	before, after := int(header[0]>>5), int(header[0]>>2&7)
	if h.open && h.time != a.time {
		h.open = false
	}
	if !h.open {
		// At the start of a frame, the numbers of the group, of the macroblock and of the quantizer are zero.
		if before != 0 || header[1] != 0 || header[2]&0xFC != 0 {
			return nil
		}
		h.start(a.time)
	}
	if err := h.add(data, before, after); err != nil {
		return err
	}
	if a.marker {
		h.emit(h.close())
	}
	return nil
}

// h263Unpacker receives H.263. Refer to RFC 4629.
type h263Unpacker struct{ *Receiver }

// newH263Unpacker makes an [h263Unpacker].
//
// Parameters:
//   - r: the receiver.
func newH263Unpacker(r *Receiver) (unpacker, error) { return &h263Unpacker{r}, nil }

// unpack implements [unpacker].
func (h *h263Unpacker) unpack(a *arrival) error {
	const hasStart, hasRedundancy = 0x0400, 0x0200
	if len(a.data) < 2 {
		return errShort
	}
	header := binary.BigEndian.Uint16(a.data)
	size := 2 + int(header>>3&0x3F) // The last part is the size of a copy of the picture header.
	if header&hasRedundancy != 0 {
		size++
	}
	if size > len(a.data) {
		return errShort
	}
	var start []byte
	if header&hasStart != 0 {
		start = []byte{0, 0} // The sender removed these bytes of the marker.
	}
	h.emit(start, a.data[size:])
	return nil
}

// oldH263Unpacker receives H.263 in the older format. Refer to RFC 2190.
type oldH263Unpacker struct {
	h263Unpacker
	bitAssembly
	isNew bool // The sender uses the format of RFC 4629, although it said that it uses the older format.
}

// newOldH263Unpacker makes an [oldH263Unpacker].
//
// Parameters:
//   - r: the receiver.
func newOldH263Unpacker(r *Receiver) (unpacker, error) {
	return &oldH263Unpacker{h263Unpacker: h263Unpacker{r}}, nil
}

// unpack implements [unpacker].
func (h *oldH263Unpacker) unpack(a *arrival) error {
	if h.isNew {
		return h.h263Unpacker.unpack(a)
	}
	if h.open && h.time != a.time {
		h.open = false
	}
	const hasMode, hasModeC = 0x80, 0x40
	data := a.data
	if len(data) < 4 {
		return errShort
	}
	headerSize := 4
	if data[0]&hasMode != 0 {
		if headerSize = 8; data[0]&hasModeC != 0 {
			headerSize = 12
		}
	}
	if len(data) <= headerSize {
		return errShort
	}
	// These bits are always zero in the older format.
	reserved, isInter := data[1]&1<<3|data[2]>>5, data[1]&0x10 != 0
	if headerSize > 4 {
		reserved, isInter = data[3]&3, data[4]&0x80 != 0
	}
	if format := data[1] >> 5; data[0]&0xF8 == 0 && (format == 0 || format >= 6) && reserved != 0 {
		h.warn("RTP: the sender uses the newer format for H.263 with the payload type of the older format")
		h.isNew = true
		return h.h263Unpacker.unpack(a)
	}
	before, after := int(data[0]>>3&7), int(data[0]&7)
	if data = data[headerSize:]; !h.open {
		if len(data) <= 4 || binary.BigEndian.Uint32(data)>>10 != 0x20 {
			return nil // This is not the start of a picture.
		}
		h.start(a.time)
	}
	if err := h.add(data, before, after); err != nil {
		return err
	}
	if a.marker {
		h.emit(h.close()).Key = !isInter
	}
	return nil
}
