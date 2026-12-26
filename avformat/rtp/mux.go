// RTP output format
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtpenc.c in FFmpeg 9.1.

// Package rtp sends and receives media with the Real-time Transport Protocol. Each packet of the network has a header with a number and
// a time, and a payload whose format depends on the codec.
package rtp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rtp", LongName: "RTP output", Options: avformat.OptionNames(new(muxOptions).read)},
		AudioCodec: avcodec.PCMMulaw, VideoCodec: avcodec.MPEG4,
		NoDimensions: true, EqualTimes: true, New: newMuxer,
	})
}

// muxFlags select parts of the operation of the muxer.
type muxFlags int

const (
	useLATM         muxFlags = 1 << iota // Send AAC in the format LATM.
	useRFC2190                           // Send H.263 in the older format.
	skipReports                          // Do not send reports.
	singleNALUnits                       // Send each NAL unit of H.264 in its own packet.
	sendEnd                              // Tell the receiver when the stream ends.
	defaultMuxFlags muxFlags = 0
)

// muxOptions has the options of the muxer.
type muxOptions struct {
	flags    muxFlags
	payload  int // The payload type, or -1.
	source   int // The number that identifies the stream, or zero for a random number.
	name     string
	sequence int // The number of the first packet, or -1 for a random number.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (m *muxOptions) read(o *avutil.Options) {
	m.flags = avutil.Flags(o, "rtpflags", defaultMuxFlags, map[string]muxFlags{
		"latm": useLATM, "rfc2190": useRFC2190, "skip_rtcp": skipReports, "h264_mode0": singleNALUnits, "send_bye": sendEnd,
	})
	m.payload = o.Int("payload_type", -1, -1, 127)
	m.source = o.Int("ssrc", 0, 0, math.MaxUint32)
	m.name = o.String("cname", "")
	m.sequence = o.Int("seq", -1, -1, math.MaxUint16)
}

// headerSize is the size of the header of a packet.
const headerSize = 12

// version is the value of the first byte of each packet.
const version = 2 << 6

// packer divides the packets of a codec into the payloads of RTP packets.
type packer interface {
	// pack sends the data of a packet. It can keep the last part and send it together with the next packets.
	pack(p *avcodec.Packet) error

	// flush sends the data that the packer kept.
	flush()
}

// immediate is a part of the packers that do not keep data.
type immediate struct{}

// flush implements [packer].
func (immediate) flush() {}

// muxer sends one stream.
type muxer struct {
	muxOptions
	out    *avformat.Output
	stream *avformat.Stream
	packer packer
	limit  int    // The largest size of a payload.
	buffer []byte // The memory for the payload of a packet.

	start    uint32 // The time in the packets for the time zero. It is a random number.
	now      uint32 // The time of the packet from the user.
	time     uint32 // The time of the next RTP packet.
	next     uint16 // The number of the next RTP packet.
	overflow uint16 // The number of times that the number of the packets started at zero again.

	packets, octets uint32 // The number of packets and the number of bytes in their payloads.
	reported        uint32 // The number of bytes at the last report.
	started         bool   // The muxer sent the first report.
	startDate       int64  // The date of the first packet in microseconds since 1900.
	reportDate      int64  // The date of the last report.
}

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out}
	if m.read(options); len(out.Streams) != 1 {
		return nil, errors.New("the RTP muxer supports only one stream")
	}
	m.stream = out.Streams[0]
	size := out.PacketSize
	if most := out.Writer.PacketSize(); most > 0 && (size == 0 || size > most) {
		size = most
	}
	if m.limit = size - headerSize; m.limit <= 0 {
		return nil, fmt.Errorf("the maximum packet size %d is too low", size)
	}
	if m.payload < 0 {
		if m.stream.Code < FirstDynamic {
			m.stream.Code = payloadNumber(&m.stream.Parameters, m.flags&useRFC2190 != 0, -1)
		}
		m.payload = m.stream.Code
	}
	m.stream.Code = m.payload
	if err := m.choosePacker(); err != nil {
		return nil, err
	}
	m.buffer = make([]byte, 0, m.limit)

	m.start = rand.Uint32()
	if m.source == 0 {
		m.source = int(rand.Uint32())
	}
	m.next = uint16(m.sequence)
	if m.sequence < 0 {
		// The number is small, because the encryption of SRTP cannot start directly before an overflow.
		if m.next = uint16(rand.Uint32() & 0xFFF); out.BitExact {
			m.next = 0
		}
	}
	m.startDate = networkDate(time.Now())
	if out.RealStart != 0 && out.RealStart != avutil.NoTimestamp {
		m.startDate = networkDate(time.UnixMilli(out.RealStart / 1000))
	}
	return m, nil
}

// from1900 is the number of seconds from 1900 to 1970.
const from1900 = 2208988800

// networkDate returns a date in microseconds since 1900, with an accuracy of one millisecond.
//
// Parameters:
//   - t: the date.
func networkDate(t time.Time) int64 {
	return (t.UnixMilli() + from1900*1000) * 1000
}

// packing tells how to send a codec.
type packing struct {
	header       int // The size of the header in each payload.
	clock        int // The time units in one second. If it is zero, it is the sample rate, or 90000 for a video.
	experimental bool
	make         func(m *muxer) (packer, error)
}

// packings lists the codecs.
var packings = map[avcodec.ID]packing{
	"aac":          {header: 4, make: newAACPacker},
	"adpcm_g722":   {clock: 8000, make: newSamplePacker(8)}, // The clock has half of the sample rate, thus each unit has 8 bits.
	"adpcm_g726":   {make: newSamplePacker(0)},
	"adpcm_g726le": {make: newSamplePacker(0)},
	"amr_nb":       {make: newAMRPacker(31)},
	"amr_wb":       {make: newAMRPacker(61)},
	"av1":          {header: 3, experimental: true, make: newAV1Packer},
	"bitpacked":    {make: newLinePacker},
	"dirac":        {header: 20, experimental: true, make: newVC2Packer},
	"g728":         {make: newRawPacker},
	"h261":         {header: 4, experimental: true, make: newH261Packer},
	"h263":         {header: 2, make: newH263Packer},
	"h263p":        {header: 2, make: newH263Packer},
	"h264":         {header: 2, make: newNALPacker},
	"hevc":         {header: 3, make: newNALPacker},
	"ilbc":         {make: newILBCPacker},
	"mjpeg":        {make: newJPEGPacker},
	"mp2":          {header: 4, clock: 90000, make: newMPEGAudioPacker},
	"mp3":          {header: 4, clock: 90000, make: newMPEGAudioPacker},
	"mpeg1video":   {header: 4, make: newMPEGVideoPacker},
	"mpeg2video":   {header: 4, make: newMPEGVideoPacker},
	"mpeg4":        {make: newRawPacker},
	"mpegts":       {clock: 90000, make: newTransportPacker},
	"opus":         {clock: 48000, make: newOpusPacker},
	"pcm_alaw":     {make: newSamplePacker(8)},
	"pcm_mulaw":    {make: newSamplePacker(8)},
	"pcm_s16be":    {make: newSamplePacker(16)},
	"pcm_s16le":    {make: newSamplePacker(16)},
	"pcm_s24be":    {make: newSamplePacker(24)},
	"pcm_s8":       {make: newSamplePacker(8)},
	"pcm_u16be":    {make: newSamplePacker(16)},
	"pcm_u16le":    {make: newSamplePacker(16)},
	"pcm_u8":       {make: newSamplePacker(8)},
	"rawvideo":     {make: newLinePacker},
	"speex":        {make: newRawPacker},
	"theora":       {make: newXiphPacker},
	"vorbis":       {make: newXiphPacker},
	"vp8":          {header: 4, make: newVP8Packer},
	"vp9":          {header: 1, experimental: true, make: newVP9Packer},
}

// choosePacker selects the format of the payloads and the time base.
func (m *muxer) choosePacker() error {
	id := m.stream.ID
	how, known := packings[id]
	switch {
	case !known:
		return fmt.Errorf("RTP does not support the codec %s", id)
	case how.experimental && m.out.Strict > avutil.ComplianceExperimental:
		return fmt.Errorf("the RTP format for %s is experimental: to use it, add the option -strict experimental", id)
	case m.limit <= how.header:
		return fmt.Errorf("the maximum packet size %d is too low for a header of %d bytes", m.limit+headerSize, how.header)
	}
	clock := how.clock
	if clock == 0 {
		if clock = 90000; m.stream.Type == avcodec.Audio {
			clock = m.stream.SampleRate
		}
	}
	m.stream.SetTimeBase(32, 1, int64(clock))
	var err error
	m.packer, err = how.make(m)
	return err
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error { return nil }

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	const (
		reportSize     = 28
		reportInterval = 5_000_000 // In microseconds.
	)
	if m.flags&skipReports == 0 {
		// The reports can use 0.5 % of the data rate.
		allowed := (m.octets - m.reported) * 5 / 1000
		if date := networkDate(time.Now()); !m.started || allowed >= reportSize && date-m.reportDate > reportInterval {
			m.report(date, false)
			m.reported, m.started = m.octets, true
		}
	}
	m.now = m.start + uint32(p.PTS)
	if err := m.packer.pack(p); err != nil {
		return err
	}
	return m.out.Writer.Err()
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	m.packer.flush()
	if m.flags&sendEnd != 0 {
		m.report(networkDate(time.Now()), true)
	}
	return m.out.Writer.Err()
}

// These are the types of RTCP packets.
const (
	senderReport      = 200
	receiverReport    = 201
	sourceDescription = 202
	sourceEnd         = 203
)

// report sends a report about the stream. A receiver uses it to put the audio and the video at the same time.
//
// Parameters:
//   - date: the present date in microseconds since 1900.
//   - end: true if the stream ends.
func (m *muxer) report(date int64, end bool) {
	m.reportDate = date
	time := uint32(avutil.RescaleTime(date-m.startDate, avutil.Microseconds, m.stream.TimeBase)) + m.start
	source := uint32(m.source)
	b := binary.BigEndian.AppendUint32([]byte{version, senderReport, 0, 6}, source)
	b = binary.BigEndian.AppendUint32(b, uint32(date/1_000_000))
	b = binary.BigEndian.AppendUint32(b, uint32(date%1_000_000<<32/1_000_000))
	b = binary.BigEndian.AppendUint32(b, time)
	b = binary.BigEndian.AppendUint32(b, m.packets)
	b = binary.BigEndian.AppendUint32(b, m.octets)
	if m.name != "" {
		b = appendName(b, source, m.name)
	}
	if end {
		b = binary.BigEndian.AppendUint32(append(b, version|1, sourceEnd, 0, 1), source)
	}
	m.out.Writer.Write(b)
	m.out.Writer.Flush()
}

// appendName adds the name of a program to a report.
//
// Parameters:
//   - b: the report.
//   - source: the number that identifies the program.
//   - name: the name.
func appendName(b []byte, source uint32, name string) []byte {
	const canonicalName = 1
	name = name[:min(len(name), math.MaxUint8)]
	words := (7 + len(name) + 3) / 4
	b = append(b, version|1, sourceDescription, byte(words>>8), byte(words))
	b = binary.BigEndian.AppendUint32(b, source)
	b = append(b, canonicalName, byte(len(name)))
	b = append(append(b, name...), 0)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

// send sends one packet.
//
// Parameters:
//   - payload: the data after the header.
//   - marker: true for the last packet of a video frame. Other codecs use it for a different purpose.
func (m *muxer) send(payload []byte, marker bool) {
	var header [headerSize]byte
	header[0], header[1] = version, byte(m.payload&0x7F)
	if marker {
		header[1] |= 0x80
	}
	binary.BigEndian.PutUint16(header[2:], m.next)
	binary.BigEndian.PutUint32(header[4:], m.time)
	binary.BigEndian.PutUint32(header[8:], uint32(m.source))
	m.out.Writer.Write(header[:])
	m.out.Writer.Write(payload)
	m.out.Writer.Flush()
	if m.next++; m.next == 0 {
		m.overflow++
	}
	m.octets += uint32(len(payload))
	m.packets++
}

// isLate tells if the data that a packer keeps must not wait for more data.
func (m *muxer) isLate() bool {
	return avutil.CompareTimes(int64(m.now-m.time), m.stream.TimeBase, m.out.MaxDelay, avutil.Microseconds) >= 0
}

// pieces divides data into payloads with a header.
//
// Parameters:
//   - header: the header. The function yield can change it for the next payload.
//   - data: the data.
//   - yield: sends one payload. The parameter last is true for the last one.
func (m *muxer) pieces(header, data []byte, yield func(payload []byte, last bool)) {
	for len(data) > 0 {
		n := min(len(data), m.limit-len(header))
		payload := append(append(m.buffer[:0], header...), data[:n]...)
		data = data[n:]
		yield(payload, len(data) == 0)
	}
}
