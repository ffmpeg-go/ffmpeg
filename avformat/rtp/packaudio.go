// RTP packetization of audio
// Copyright (c) 2002 Fabrice Bellard
// Copyright (c) 2007 Luca Abeni
// Copyright (c) 2007 Martin Storsjo
// Copyright (c) 2010 Josh Allmann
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

// Ported to Go from libavformat/rtpenc.c, rtpenc_aac.c, rtpenc_latm.c, rtpenc_amr.c and rtpenc_xiph.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// samplePacker sends audio in which each part of a packet has a known duration.
type samplePacker struct {
	immediate
	*muxer
	bits  int // The number of bits for one time unit.
	whole int // The smallest number of bytes that contains full time units.
}

// newSamplePacker returns the function that makes a [samplePacker].
//
// Parameters:
//   - bits: the number of bits in a sample, or zero if the stream gives it.
func newSamplePacker(bits int) func(m *muxer) (packer, error) {
	return func(m *muxer) (packer, error) {
		bits, channels := bits, m.stream.Layout.Channels
		if bits == 0 {
			bits = m.stream.BitsPerCodedSample
		}
		if bits <= 0 || channels <= 0 {
			return nil, fmt.Errorf("the sample size %d or the number of channels %d is not correct", bits, channels)
		}
		bits *= channels
		whole := bits / int(avutil.GCD(int64(bits), 8))
		if m.limit < whole {
			return nil, fmt.Errorf("the maximum packet size is too low for samples of %d bytes", whole)
		}
		return &samplePacker{muxer: m, bits: bits, whole: whole}, nil
	}
}

// pack implements [packer].
func (s *samplePacker) pack(p *avcodec.Packet) error {
	if s.bits%8 == 0 && len(p.Data)*8%s.bits != 0 {
		return fmt.Errorf("the packet does not have full samples: %w", avutil.ErrInvalidData)
	}
	position := 0
	for part := range slices.Chunk(p.Data, s.limit/s.whole*s.whole) {
		s.time = s.now + uint32(position*8/s.bits)
		s.send(part, false)
		position += len(part)
	}
	return nil
}

// rawPacker sends the data without a header.
type rawPacker struct {
	immediate
	*muxer
}

// newRawPacker makes a [rawPacker].
//
// Parameters:
//   - m: the muxer.
func newRawPacker(m *muxer) (packer, error) { return &rawPacker{muxer: m}, nil }

// pack implements [packer].
func (r *rawPacker) pack(p *avcodec.Packet) error {
	r.time = r.now
	r.pieces(nil, p.Data, r.send)
	return nil
}

// opusPacker sends Opus. A packet of Opus must be in one RTP packet.
type opusPacker struct{ rawPacker }

// newOpusPacker makes an [opusPacker].
//
// Parameters:
//   - m: the muxer.
func newOpusPacker(m *muxer) (packer, error) {
	if m.stream.Layout.Channels > 2 {
		return nil, errors.New("RTP does not support Opus with more than two channels")
	}
	return &opusPacker{rawPacker{muxer: m}}, nil
}

// pack implements [packer].
func (o *opusPacker) pack(p *avcodec.Packet) error {
	if len(p.Data) > o.limit {
		return fmt.Errorf("a packet of %d bytes is too large for the maximum payload size of %d", len(p.Data), o.limit)
	}
	return o.rawPacker.pack(p)
}

// transportPacker sends the packets of a transport stream. It fills each RTP packet.
type transportPacker struct{ *muxer }

// transportSize is the size of a packet in a transport stream.
const transportSize = 188

// newTransportPacker makes a [transportPacker].
//
// Parameters:
//   - m: the muxer.
func newTransportPacker(m *muxer) (packer, error) {
	if m.limit < transportSize {
		return nil, fmt.Errorf("the maximum payload size %d is less than the %d bytes of a packet of MPEG-TS", m.limit, transportSize)
	}
	m.limit -= m.limit % transportSize
	return &transportPacker{m}, nil
}

// pack implements [packer].
func (t *transportPacker) pack(p *avcodec.Packet) error {
	t.time = t.now
	for data := p.Data[:len(p.Data)-len(p.Data)%transportSize]; len(data) > 0; {
		n := min(len(data), t.limit-len(t.buffer))
		t.buffer = append(t.buffer, data[:n]...)
		data = data[n:]
		if len(t.buffer) == t.limit {
			t.flush()
		}
	}
	return nil
}

// flush implements [packer].
func (t *transportPacker) flush() {
	if len(t.buffer) > 0 {
		t.send(t.buffer, false)
		t.buffer = t.buffer[:0]
	}
}

// collector puts some audio frames in one payload. The payload starts with a header that depends on the frames.
type collector struct {
	*muxer
	most     int                        // The largest number of frames in a payload.
	reserved int                        // The size of the largest header.
	marker   bool                       // The marker of the RTP packets.
	patient  bool                       // The frames can wait for a time without a limit.
	complete func(frames []byte) []byte // It returns the header from the information about the frames.

	count int
	info  []byte // The information about each frame that goes into the header.
	data  []byte
}

// add adds a frame. If there is not sufficient space, it first sends the frames that wait.
//
// Parameters:
//   - info: the information for the header.
//   - frame: the frame.
func (c *collector) add(info, frame []byte) {
	if c.count > 0 && (c.count == c.most || c.reserved+len(c.data)+len(frame) > c.limit || !c.patient && c.isLate()) {
		c.flush()
	}
	if c.count == 0 {
		c.time = c.now
	}
	c.info, c.data = append(c.info, info...), append(c.data, frame...)
	c.count++
}

// flush implements [packer].
func (c *collector) flush() {
	if c.count == 0 {
		return
	}
	payload := append(c.buffer[:0], c.complete(c.info)...)
	c.send(append(payload, c.data...), c.marker)
	c.count, c.info, c.data = 0, c.info[:0], c.data[:0]
}

// aacPacker sends AAC in the format MPEG4-GENERIC of RFC 3640.
type aacPacker struct{ collector }

// newAACPacker makes a packer for AAC in the format that the user selected.
//
// Parameters:
//   - m: the muxer.
func newAACPacker(m *muxer) (packer, error) {
	if m.flags&useLATM != 0 {
		return &latmPacker{muxer: m}, nil
	}
	const most = 50
	return &aacPacker{collector{muxer: m, most: most, reserved: 2 + 2*most, marker: true, complete: func(sizes []byte) []byte {
		return append(binary.BigEndian.AppendUint16(nil, uint16(len(sizes)*8)), sizes...)
	}}}, nil
}

// withoutADTS removes the header of the format ADTS. A stream has this header if it has no extradata.
//
// Parameters:
//   - data: the packet.
func (m *muxer) withoutADTS(data []byte) []byte {
	const size = 7
	if len(m.stream.Extradata) > 0 {
		return data
	}
	return data[min(size, len(data)):]
}

// pack implements [packer].
func (a *aacPacker) pack(p *avcodec.Packet) error {
	frame := a.withoutADTS(p.Data)
	size := binary.BigEndian.AppendUint16(nil, uint16(len(frame)*8))
	if len(frame) <= a.limit-a.reserved {
		a.add(size, frame)
		return nil
	}
	a.flush()
	a.time = a.now
	a.pieces(append([]byte{0, 16}, size...), frame, a.send)
	return nil
}

// latmPacker sends AAC in the format LATM of RFC 3016.
type latmPacker struct {
	immediate
	*muxer
}

// pack implements [packer].
func (l *latmPacker) pack(p *avcodec.Packet) error {
	frame := l.withoutADTS(p.Data)
	size := append(slices.Repeat([]byte{0xFF}, len(frame)/0xFF), byte(len(frame)%0xFF))
	if len(size) >= l.limit {
		return fmt.Errorf("the size of a LATM frame does not fit in a payload of %d bytes", l.limit)
	}
	l.time = l.now
	l.pieces(nil, append(size, frame...), l.send)
	return nil
}

// amrPacker sends AMR in the octet-aligned mode of RFC 3267.
type amrPacker struct {
	collector
	largest int // The size of the largest frame without its first byte.
}

// newAMRPacker returns the function that makes an [amrPacker].
//
// Parameters:
//   - largest: refer to [amrPacker].
func newAMRPacker(largest int) func(m *muxer) (packer, error) {
	return func(m *muxer) (packer, error) {
		const most = 50
		if 1+most+largest > m.limit {
			return nil, fmt.Errorf("the maximum payload size %d is too low for AMR", m.limit)
		}
		if m.stream.Layout.Channels != 1 {
			return nil, errors.New("RTP supports only AMR with one channel")
		}
		return &amrPacker{collector{muxer: m, most: most, reserved: 1 + most, marker: true, complete: func(kinds []byte) []byte {
			for i := range kinds[:len(kinds)-1] {
				kinds[i] |= 0x80 // More frames follow.
			}
			return append([]byte{0xF0}, kinds...)
		}}, largest}, nil
	}
}

// pack implements [packer].
func (a *amrPacker) pack(p *avcodec.Packet) error {
	if size := len(p.Data); size < 1 || size > a.largest+1 {
		return fmt.Errorf("the size %d of an AMR frame is not correct: %w", size, avutil.ErrInvalidData)
	}
	a.add([]byte{p.Data[0] & 0x7C}, p.Data[1:])
	return nil
}

// mpegAudioPacker sends the layers of MPEG audio. Refer to RFC 2250, section 3.5.
type mpegAudioPacker struct{ collector }

// newMPEGAudioPacker makes a [mpegAudioPacker].
//
// Parameters:
//   - m: the muxer.
func newMPEGAudioPacker(m *muxer) (packer, error) {
	return &mpegAudioPacker{collector{
		muxer: m, most: 1 << 16, reserved: 4, patient: true, complete: func([]byte) []byte { return make([]byte, 4) },
	}}, nil
}

// pack implements [packer].
func (a *mpegAudioPacker) pack(p *avcodec.Packet) error {
	if len(p.Data) <= a.limit-a.reserved {
		a.add(nil, p.Data)
		return nil
	}
	a.flush()
	a.time = a.now
	header := make([]byte, a.reserved)
	position := 0
	a.pieces(header, p.Data, func(payload []byte, last bool) {
		a.send(payload, false)
		position += len(payload) - len(header)
		binary.BigEndian.PutUint16(header[2:], uint16(position))
	})
	return nil
}

// ilbcPacker sends iLBC. Refer to RFC 3952.
type ilbcPacker struct{ collector }

// newILBCPacker makes an [ilbcPacker].
//
// Parameters:
//   - m: the muxer.
func newILBCPacker(m *muxer) (packer, error) {
	block := m.stream.BlockAlign
	if block != 38 && block != 50 {
		return nil, fmt.Errorf("the size %d of the iLBC blocks is not correct", block)
	}
	if m.limit < block {
		return nil, fmt.Errorf("the maximum payload size %d is too low for iLBC", m.limit)
	}
	return &ilbcPacker{collector{muxer: m, most: m.limit / block, marker: true, complete: func([]byte) []byte { return nil }}}, nil
}

// pack implements [packer].
func (l *ilbcPacker) pack(p *avcodec.Packet) error {
	block := l.stream.BlockAlign
	samples := uint32(160)
	if block == 50 {
		samples = 240
	}
	for data := p.Data; len(data) >= block; data = data[block:] {
		l.add(nil, data[:block])
		if l.now += samples; l.count == l.most {
			l.flush()
		}
	}
	return nil
}

// xiphPacker sends Vorbis and Theora. Refer to RFC 5215.
type xiphPacker struct{ collector }

// xiphIdentifier identifies the headers of the codec. The description of the session has the same number.
const xiphIdentifier = 0xFECDBA

// These are the types of data in the packets of Vorbis and Theora.
const (
	xiphMedia    = 0
	xiphSetup    = 1
	xiphComments = 2
)

// newXiphPacker makes a [xiphPacker].
//
// Parameters:
//   - m: the muxer.
func newXiphPacker(m *muxer) (packer, error) {
	const header = 6
	if m.limit <= header {
		return nil, fmt.Errorf("the maximum payload size %d is too low", m.limit)
	}
	x := &xiphPacker{collector{muxer: m, most: 15, reserved: 4}}
	x.complete = func([]byte) []byte { return x.header(byte(x.count)) }
	return x, nil
}

// header returns the start of a payload.
//
// Parameters:
//   - kind: the byte with the type of the data, the position in a frame, and the number of frames.
func (*xiphPacker) header(kind byte) []byte {
	return []byte{xiphIdentifier >> 16, xiphIdentifier >> 8 & 0xFF, xiphIdentifier & 0xFF, kind}
}

// pack implements [packer].
func (x *xiphPacker) pack(p *avcodec.Packet) error {
	if len(p.Data) == 0 {
		return nil
	}
	kind := byte(xiphMedia)
	switch p.Data[0] {
	case 0x01, 0x05, 0x80, 0x82: // The first header and the last header of Vorbis and of Theora.
		kind = xiphSetup
	case 0x03, 0x81:
		kind = xiphComments
	}
	size := func(n int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(n)) }
	most := x.limit - x.reserved - 2
	if len(p.Data) <= most && kind == xiphMedia {
		x.add(nil, append(size(len(p.Data)), p.Data...))
		return nil
	}
	x.flush()
	x.time = x.now
	const (
		whole = iota << 6
		first
		middle
		last
	)
	place := byte(first)
	if len(p.Data) <= most {
		place = whole
	}
	for data := p.Data; len(data) > 0; {
		if place != whole && place != first && len(data) <= most {
			place = last
		}
		n := min(len(data), most)
		payload := append(append(x.buffer[:0], x.header(place|kind<<4)...), size(n)...)
		x.send(append(payload, data[:n]...), false)
		data, place = data[n:], middle
	}
	return nil
}
