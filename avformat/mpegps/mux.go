// MPEG-1/2 muxer
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/mpegenc.c in FFmpeg 9.1.

package mpegps

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// variant is a kind of program stream.
type variant struct {
	mpeg2     bool // The headers have the format of MPEG-2.
	vcd, svcd bool
	dvd       bool // Write the empty navigation packs that a DVD needs.
}

// clockRate is the number of clock units in a second.
const clockRate = 90000

// These are the first numbers of the streams. The numbers less than startAudio are in the first byte of private data.
const (
	firstSubtitle = 0x20
	firstAC3      = 0x80
	firstDTS      = 0x88
	firstPCM      = 0xA0
	firstH264     = 0xE2
)

func init() {
	for _, d := range []struct {
		name, title string
		extensions  []string
		video       avcodec.ID
		variant
	}{
		{"mpeg", "MPEG-1 Systems / MPEG program stream", []string{"mpg", "mpeg"}, avcodec.MPEG1Video, variant{}},
		{"vcd", "MPEG-1 Systems / MPEG program stream (VCD)", nil, avcodec.MPEG1Video, variant{vcd: true}},
		{"vob", "MPEG-2 PS (VOB)", []string{"vob"}, avcodec.MPEG2Video, variant{mpeg2: true}},
		{"svcd", "MPEG-2 PS (SVCD)", []string{"vob"}, avcodec.MPEG2Video, variant{mpeg2: true, svcd: true}},
		{"dvd", "MPEG-2 PS (DVD VOB)", []string{"dvd"}, avcodec.MPEG2Video, variant{mpeg2: true, dvd: true}},
	} {
		avformat.RegisterMuxer(&avformat.MuxerDescriptor{
			Descriptor: avformat.Descriptor{
				Name: d.name, LongName: d.title, Extensions: d.extensions, Options: []string{"muxrate", "preload"},
			},
			AudioCodec: avcodec.MP2, VideoCodec: d.video,
			New: func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
				return newMuxer(out, options, d.variant)
			},
		})
	}
}

// unit is a packet that waits, or that is in the buffer of the decoder.
type unit struct {
	pts, dts int64
	size     int
	left     int // The number of bytes that are not in the file.
}

// writtenStream is the state of a stream that the muxer writes.
type writtenStream struct {
	*avformat.Stream
	id    int
	packs int // The number of packs with data of this stream.

	units []unit // The packets that the decoder did not remove from its buffer.
	next  int    // The first unit with bytes that are not in the file.
	data  bytes.Buffer

	bufferSize int // The size of the buffer of the decoder.
	used       int // The number of bytes in this buffer.

	pcmHeader [3]byte
	pcmBlock  int // The number of bytes of a sample for all channels.

	// These fields are only for DVDs. A key frame starts a new pack.
	alignKey   bool
	bytesToKey int
	lastKey    int64 // The time of the last key frame that started a pack.
}

// muxer writes MPEG program streams.
type muxer struct {
	variant
	out     *avformat.Output
	streams []*writtenStream

	packetSize     int
	packs          int
	packInterval   int // The number of packs from one pack header to the next.
	systemInterval int // The number of packs from one system header to the next.
	rate           int // In units of 50 bytes in a second.
	audios, videos int
	clock          int64 // The time of the last pack, or avutil.NoTimestamp.
	preload        int64 // The time between the first pack and the first decoding time, in microseconds.
	maxDelay       int64 // The largest time that the data can be in the buffer, in units of the clock.

	// These fields are only for VCDs. The muxer adds empty packs to get a constant bit rate.
	paddingRate int64 // In units of 1/paddingUnit bits in a second.
	padding     int64 // The number of bytes of the empty packs.
}

const (
	vcdPackSize  = 2324
	vcdAudioData = 2279 // The number of bytes with data in an audio pack.
	vcdVideoData = 2294 // The number of bytes with data in a video pack.
	paddingUnit  = vcdAudioData * vcdVideoData
	vcdTrailer   = 20 // The number of zeros after an audio pack.
)

// newMuxer implements the function New of the descriptors.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
//   - kind: the kind of program stream.
func newMuxer(out *avformat.Output, options *avutil.Options, kind variant) (avformat.Muxer, error) {
	const largestRate = 1<<22 - 1
	m := &muxer{variant: kind, out: out, packetSize: 2048, clock: avutil.NoTimestamp}
	userRate := options.Int("muxrate", 0, 0, largestRate*8*50)
	m.preload = int64(options.Int("preload", 500_000, 0, math.MaxInt32))
	if size := out.PacketSize; size != 0 {
		if size < 20 || size > 1<<23+10 {
			return nil, fmt.Errorf("invalid packet size %d", size)
		}
		m.packetSize = size
	}
	if out.MaxDelay < 0 {
		out.MaxDelay = 700_000
	}
	m.maxDelay = avutil.Rescale(out.MaxDelay, clockRate, 1_000_000, avutil.RoundNearest)
	next := map[int]int{}
	for _, s := range out.Streams {
		s.SetTimeBase(64, 1, clockRate)
		w := &writtenStream{Stream: s}
		if err := m.describe(w, next); err != nil {
			return nil, fmt.Errorf("stream %d: %w", s.Index, err)
		}
		m.streams = append(m.streams, w)
	}
	const mostHeader = 128 - 14
	if len(m.systemHeader(0)) > mostHeader {
		return nil, errors.New("too many streams to fit the MPEG program stream system header")
	}

	total := m.findRates()
	if userRate != 0 {
		m.rate = (userRate + 8*50 - 1) / (8 * 50)
	} else {
		total += total/20 + 10000 // This is for the headers.
		if m.rate = (total + 8*50 - 1) / (8 * 50); m.rate > largestRate {
			out.Warn(fmt.Sprintf("mux rate %d is too large", m.rate))
			m.rate = largestRate
		}
	}
	if m.vcd {
		m.paddingRate += (vcdPackSize*75*8 - int64(total)) * paddingUnit
	}
	m.packInterval = 1
	if !m.vcd && !m.mpeg2 {
		m.packInterval = max(2*total/m.packetSize/8, 1) // One header in 2 seconds.
	}
	switch {
	case m.mpeg2:
		m.systemInterval = m.packInterval * 40
	case m.vcd:
		m.systemInterval = math.MaxInt32 // Only the first pack of each stream has a system header.
	default:
		m.systemInterval = m.packInterval * 5
	}
	return m, nil
}

// describe finds the number of a stream and the size of its buffer.
//
// Parameters:
//   - s: the stream.
//   - next: the next number for each kind of stream. The keys are the first numbers.
func (m *muxer) describe(s *writtenStream, next map[int]int) error {
	first := 0
	switch s.Type {
	case avcodec.Audio:
		if first = map[avcodec.ID]int{
			avcodec.AC3: firstAC3, avcodec.DTS: firstDTS, "pcm_s16be": firstPCM, pcmDVD: firstPCM,
			avcodec.MP1: startAudio, avcodec.MP2: startAudio, avcodec.MP3: startAudio,
		}[s.ID]; first == 0 {
			return fmt.Errorf("the codec %s is not possible. The codec must be mp1, mp2, mp3, pcm_dvd, pcm_s16be, ac3 or dts", s.ID)
		}
		if !m.mpeg2 && first < startAudio {
			m.out.Warn(fmt.Sprintf("%s in MPEG-1 system streams is not widely supported, "+
				"consider using the vob or the dvd muxer to force a MPEG-2 program stream.", s.ID))
		}
		if first == firstPCM {
			if err := s.describePCM(); err != nil {
				return err
			}
		}
		s.bufferSize = 4 * 1024 // The VCD standard gives this value.
		m.audios++
	case avcodec.Video:
		if first = startVideo; s.ID == avcodec.H264 {
			first = firstH264
		}
		if limits, known := s.limits(); known && limits.BufferSize != 0 {
			s.bufferSize = 6*1024 + int(limits.BufferSize/8)
		} else {
			m.out.Warn("VBV buffer size not set, using default size of 230KB\n" +
				"If you want the mpeg file to be compliant to some specification\n" +
				"Like DVD, VCD or others, make sure you set the correct buffer size")
			s.bufferSize = 230 * 1024
		}
		const largest = 1024 * 8191
		if s.bufferSize > largest {
			m.out.Warn(fmt.Sprintf("buffer size %d, too large", s.bufferSize))
			s.bufferSize = largest
		}
		m.videos++
	case avcodec.Subtitle:
		first, s.bufferSize = firstSubtitle, 16*1024
	default:
		return fmt.Errorf("the type %s is not possible in this format", s.Type)
	}
	s.id = first + next[first]
	next[first]++
	return nil
}

// limits returns the limits of the bit rate that the encoder or the file gives.
func (s *writtenStream) limits() (avcodec.CodedPicture, bool) {
	return avcodec.UnpackSideData[avcodec.CodedPicture](s.SideData.Get(avcodec.SideCPBProperties))
}

// pcmDVD is the codec for sound without compression on a DVD.
const pcmDVD = avcodec.ID("pcm_dvd")

// describePCM makes the header of a stream with sound that has no compression.
func (s *writtenStream) describePCM() error {
	rate := slices.Index([]int{48000, 96000, 44100, 32000}, s.SampleRate)
	if rate < 0 {
		return fmt.Errorf("invalid sampling rate %d for PCM stream", s.SampleRate)
	}
	channels, bits := s.Layout.Channels, 16
	if s.ID == pcmDVD {
		bits = s.BitsPerCodedSample
	} else if channels > 8 {
		return errors.New("at most 8 channels allowed for LPCM streams")
	}
	s.pcmHeader = [3]byte{0x0C, byte(rate<<4 | (bits-16)/4<<6 | channels - 1), 0x80}
	if s.pcmBlock = channels * bits / 8; s.pcmBlock <= 0 {
		return errors.New("the format of the PCM stream is not correct")
	}
	return nil
}

// findRates returns the sum of the bit rates. For VCDs it also calculates the part of the padding that depends on the headers.
func (m *muxer) findRates() (total int) {
	for _, s := range m.streams {
		rate := s.BitRate
		if limits, known := s.limits(); known {
			rate = limits.MaxRate
		}
		if rate = int64(int32(rate)); rate <= 0 {
			rate = int64((1 << 21) * 8 * 50 / len(m.streams))
		}
		total += int(rate)
		if isAudio(byte(s.id)) {
			m.paddingRate -= rate * vcdVideoData * (vcdPackSize - vcdAudioData)
		} else if s.Type == avcodec.Video {
			m.paddingRate -= rate * vcdAudioData * (vcdPackSize - vcdVideoData)
		}
	}
	return total
}

// WriteHeader implements [avformat.Muxer]. The headers are in the packs.
func (m *muxer) WriteHeader() error { return nil }

// packHeader returns the header of a pack.
//
// Parameters:
//   - clock: the time of the pack.
func (m *muxer) packHeader(clock int64) []byte {
	var w bitio.Writer
	w.Bits(32, startCodes|startPack)
	if m.mpeg2 {
		w.Bits(2, 1)
	} else {
		w.Bits(4, 2)
	}
	w.Bits(3, uint32(clock>>30)&7)
	w.Bits(1, 1)
	w.Bits(15, uint32(clock>>15)&0x7FFF)
	w.Bits(1, 1)
	w.Bits(15, uint32(clock)&0x7FFF)
	w.Bits(1, 1)
	if m.mpeg2 {
		w.Bits(9, 0) // The remaining part of the clock.
	}
	w.Bits(1, 1)
	w.Bits(22, uint32(m.rate))
	w.Bits(1, 1)
	if m.mpeg2 {
		w.Bits(1, 1)
		w.Bits(5, 0x1F)
		w.Bits(3, 0) // The number of stuffing bytes.
	}
	return w.Bytes()
}

// systemHeader returns a system header.
//
// Parameters:
//   - only: the number of the stream that the header describes, or zero for all streams. Only VCDs use it.
func (m *muxer) systemHeader(only int) []byte {
	var w bitio.Writer
	audios, videos := m.audios, m.videos
	if m.vcd && only == startVideo {
		audios = 0
	} else if m.vcd && isAudio(byte(only)) {
		videos = 0
	}
	w.Bits(32, startCodes|startSystem)
	w.Bits(16, 0) // The size.
	w.Bits(1, 1)
	w.Bits(22, uint32(m.rate))
	w.Bits(1, 1)
	w.Bits(6, uint32(audios))
	w.Bits(1, 0) // The bit rate changes.
	w.Flag(m.vcd)
	w.Flag(m.vcd || m.dvd) // The audio is synchronous to the clock.
	w.Flag(m.vcd || m.dvd) // The video is synchronous to the clock.
	w.Bits(1, 1)
	w.Bits(5, uint32(videos))
	if m.dvd {
		w.Bits(8, 0x7F)
	} else {
		w.Bits(8, 0xFF)
	}

	// buffer writes the size of the buffer for one stream.
	buffer := func(id, size int, large bool) {
		unit := 128
		if large {
			unit = 1024
		}
		w.Bits(8, uint32(id))
		w.Bits(2, 3)
		w.Flag(large)
		w.Bits(13, uint32(size/unit))
	}
	if m.dvd {
		video, audio, private := m.largestBuffers()
		const allAudio, allVideo = 0xB8, 0xB9
		buffer(allVideo, video, true)
		buffer(allAudio, audio, false)
		buffer(startPrivate1, private, false)
		buffer(startPrivate2, 2*1024, true)
	} else {
		private := false
		for _, s := range m.streams {
			id := s.id
			if m.vcd && only != 0 && id != only {
				continue
			}
			if id < startAudio {
				if private {
					continue // One entry is for all private streams.
				}
				private, id = true, startPrivate1
			}
			buffer(id, s.bufferSize, id >= startVideo)
		}
	}
	b := w.Bytes()
	const start = 6
	binary.BigEndian.PutUint16(b[4:], uint16(len(b)-start))
	return b
}

// largestBuffers returns the sizes of the buffers in the system header of a DVD.
func (m *muxer) largestBuffers() (video, audio, private int) {
	const firstAudios = 8
	for _, s := range m.streams {
		switch {
		case s.id == startPrivate1:
			private = max(private, s.bufferSize)
		case s.id >= startAudio && s.id < startAudio+firstAudios:
			audio = max(audio, s.bufferSize)
		case s.id == startVideo:
			video = max(video, s.bufferSize)
		}
	}
	if audio == 0 {
		audio = 4096
	}
	return video, audio, private
}

// advance adds the duration of one pack to the clock.
//
// Parameters:
//   - clock: the time.
func (m *muxer) advance(clock int64) int64 {
	return clock + int64(m.packetSize)*clockRate/(int64(m.rate)*50)
}

// startPack writes the headers at the start of a pack.
//
// Parameters:
//   - s: the stream with the data for the pack.
//   - pts, dts: the times of the data. Without a time, they are avutil.NoTimestamp.
//   - clock: the time of the pack.
//
// The results are the size of the headers and the number of padding bytes that the pack needs before a key frame.
func (m *muxer) startPack(s *writtenStream, pts, dts, clock int64) (size, padding int) {
	w := m.out.Writer
	header := m.packHeader(clock)
	m.clock = clock
	switch {
	case m.vcd:
		if s.packs == 0 {
			header = append(header, m.systemHeader(s.id)...)
		}
	case m.dvd:
		if !s.alignKey && m.packs != 0 {
			break
		}
		if s.bytesToKey == 0 || m.packs == 0 {
			// A group of pictures starts here. An empty navigation pack comes before it.
			w.Write(header)
			w.Write(m.systemHeader(0))
			for kind, size := range []int{979, 1017} {
				w.Big32(startCodes | startPrivate2)
				w.Big16(uint16(size + 1))
				w.Byte(byte(kind))
				w.Zeros(size)
			}
			m.packs++
			s.alignKey = false
			m.clock = m.advance(clock)
			header = m.packHeader(m.clock)
			break
		}
		const usualHeader = 10
		space := m.packetSize - len(header) - usualHeader - timesSize(pts, dts)
		if s.bytesToKey < space {
			padding = space - s.bytesToKey
		}
	case m.packs%m.systemInterval == 0:
		header = append(header, m.systemHeader(0)...)
	}
	w.Write(header)
	return len(header), padding
}

// timesSize returns the size of the times in a packet header.
//
// Parameters:
//   - pts, dts: the times.
func timesSize(pts, dts int64) int {
	switch pts {
	case avutil.NoTimestamp:
		return 0
	case dts:
		return 5
	}
	return 10
}

// writePack writes one pack.
//
// Parameters:
//   - s: the stream with the data for the pack.
//   - pts, dts: the times of the first packet that starts in the pack, or avutil.NoTimestamp.
//   - clock: the time of the pack.
//   - remainder: the number of bytes before the first packet that starts in the pack.
//
// The result is the number of bytes of the stream that are in the pack.
func (m *muxer) writePack(s *writtenStream, pts, dts, clock int64, remainder int) (int, error) {
	w := m.out.Writer
	size, padding, zeros, general := m.packetSize, 0, 0, false
	if m.packs%m.packInterval == 0 || m.clock != clock {
		var used int
		used, padding = m.startPack(s, pts, dts, clock)
		size -= used
	}
	if m.vcd && isAudio(byte(s.id)) {
		zeros = vcdTrailer
	}
	if m.vcd && s.packs == 0 || m.svcd && m.packs == 0 {
		// The first pack contains only headers and padding.
		general = m.svcd
		padding = size - zeros
	}
	written := 0
	if size -= padding + zeros; size > 0 {
		var err error
		if written, padding, err = m.writeData(s, pts, dts, size, padding, remainder); err != nil {
			return 0, err
		}
	}
	if padding > 0 {
		m.writePadding(padding)
	}
	w.Zeros(zeros)
	m.packs++
	if !general {
		s.packs++
	}
	return written, w.Err()
}

// writePadding writes a packet without data.
//
// Parameters:
//   - size: the number of bytes.
func (m *muxer) writePadding(size int) {
	const headerSize = 6
	w := m.out.Writer
	w.Big32(startCodes | startPadding)
	w.Big16(uint16(size - headerSize))
	size -= headerSize
	if !m.mpeg2 {
		w.Byte(0x0F)
		size--
	}
	fill(w, size)
}

// fill writes stuffing bytes.
//
// Parameters:
//   - w: the writer.
//   - n: the number of bytes.
func fill(w *avformat.Writer, n int) { w.Write(bytes.Repeat([]byte{0xFF}, max(n, 0))) }

// writeData writes the packet with the data.
//
// Parameters:
//   - s: the stream.
//   - pts, dts: the times, or avutil.NoTimestamp.
//   - size: the number of bytes for the packet with its header.
//   - padding: the number of bytes for a padding packet.
//   - remainder: refer to [muxer.writePack].
//
// The results are the number of bytes of the stream and the new number of padding bytes.
func (m *muxer) writeData(s *writtenStream, pts, dts int64, size, padding, remainder int) (written, newPadding int, err error) {
	size -= 6 // The start code and the size.
	header := timesSize(pts, dts)
	if m.mpeg2 {
		header += 4 // The flags, the size and one stuffing byte.
		if s.packs == 0 {
			header += 3 // The size of the buffer.
		}
	} else if header == 0 {
		header = 1
	}
	payload, code := size-header, s.id
	if s.id < startAudio {
		code = startPrivate1
		payload -= m.privateHeaderSize(s)
	}
	stuffing := payload - s.data.Len()

	if payload <= remainder && pts != avutil.NoTimestamp {
		// No packet starts in this pack. Use the space of the times.
		free := timesSize(pts, dts)
		if !m.mpeg2 {
			free--
		}
		pts, dts = avutil.NoTimestamp, avutil.NoTimestamp
		header -= free
		if m.dvd && s.alignKey {
			padding += free
			size -= free
		} else {
			payload += free
		}
		stuffing += free
		if payload > remainder {
			stuffing += payload - remainder
		}
	}
	const mostStuffing = 16
	if padding > 0 && padding <= 7 {
		// The space is too small for a padding packet.
		size += padding
		payload += padding
		stuffing = max(stuffing, 0) + padding
		padding = 0
	}
	stuffing = max(stuffing, 0)
	if s.pcmBlock != 0 && payload < s.data.Len() {
		stuffing += payload % s.pcmBlock
	}
	if stuffing > mostStuffing {
		padding += stuffing
		size -= stuffing
		payload -= stuffing
		stuffing = 0
	}
	if written = payload - stuffing; written < 0 || written > s.data.Len() {
		return 0, 0, fmt.Errorf("the packet size %d is too small", m.packetSize)
	}

	w := m.out.Writer
	w.Big32(uint32(startCodes | code))
	w.Big16(uint16(size))
	m.writePacketHeader(s, pts, dts, header, stuffing)
	if s.id < startAudio {
		m.writePrivateHeader(s, remainder, s.starts(written))
	}
	w.Write(s.data.Next(written))
	s.bytesToKey -= written
	return written, padding, nil
}

// writePacketHeader writes the header of a packet after its size.
//
// Parameters:
//   - s: the stream.
//   - pts, dts: the times, or avutil.NoTimestamp.
//   - size: the number of bytes without the stuffing.
//   - stuffing: the number of stuffing bytes.
func (m *muxer) writePacketHeader(s *writtenStream, pts, dts int64, size, stuffing int) {
	w := m.out.Writer
	hasPTS := pts != avutil.NoTimestamp
	hasDTS := hasPTS && pts != dts
	if m.mpeg2 {
		const fixed = 3
		flags := byte(0)
		if hasPTS {
			flags |= 0x80
		}
		if hasDTS {
			flags |= 0x40
		}
		if s.packs == 0 {
			flags |= 0x01
		}
		w.Byte(0x80)
		w.Byte(flags)
		w.Byte(byte(size - fixed + stuffing))
	} else {
		fill(w, stuffing)
	}
	if hasPTS {
		mark := byte(2)
		if hasDTS {
			mark = 3
		}
		writeTime(w, mark, pts)
		if hasDTS {
			writeTime(w, 1, dts)
		}
	} else if !m.mpeg2 {
		w.Byte(0x0F)
	}
	if !m.mpeg2 {
		return
	}
	if s.packs == 0 {
		w.Byte(0x10)
		if isAudio(byte(s.id)) {
			w.Big16(uint16(0x4000 | s.bufferSize/128))
		} else {
			w.Big16(uint16(0x6000 | s.bufferSize/1024))
		}
	}
	fill(w, 1+stuffing) // The first byte prevents incorrect start codes.
}

// writeTime writes a time.
//
// Parameters:
//   - w: the writer.
//   - mark: the first 4 bits.
//   - time: the time.
func writeTime(w *avformat.Writer, mark byte, time int64) {
	w.Byte(mark<<4 | byte(time>>30)&7<<1 | 1)
	w.Big16(uint16(time>>15)<<1 | 1)
	w.Big16(uint16(time)<<1 | 1)
}

// privateHeaderSize returns the size of the header in the data of a private stream.
//
// Parameters:
//   - s: the stream.
func (m *muxer) privateHeaderSize(s *writtenStream) int {
	switch {
	case s.id >= firstPCM:
		return 7
	case s.id >= 0x40:
		return 4
	}
	return 1
}

// writePrivateHeader writes the header in the data of a private stream.
//
// Parameters:
//   - s: the stream.
//   - remainder: the number of bytes before the first audio frame.
//   - frames: the number of audio frames that start in the packet.
func (m *muxer) writePrivateHeader(s *writtenStream, remainder, frames int) {
	w := m.out.Writer
	w.Byte(byte(s.id))
	switch m.privateHeaderSize(s) {
	case 7:
		w.Byte(7) // The number of frames.
		w.Big16(4)
		w.Write(s.pcmHeader[:])
	case 4:
		w.Byte(byte(frames))
		w.Big16(uint16(remainder + 1))
	}
}

// starts returns the number of packets that start in the next bytes.
//
// Parameters:
//   - size: the number of bytes.
func (s *writtenStream) starts(size int) (count int) {
	for i := s.next; i < len(s.units) && size > 0; i++ {
		if s.units[i].left == s.units[i].size {
			count++
		}
		size -= s.units[i].left
	}
	return count
}

// decode removes the packets that a decoder has read at a time from its buffer.
//
// Parameters:
//   - clock: the time.
func (m *muxer) decode(clock int64) {
	for _, s := range m.streams {
		for len(s.units) > 0 && clock > s.units[0].dts {
			if size := s.units[0].size; s.used < size || s.next == 0 {
				m.out.Warn(fmt.Sprintf("buffer underflow st=%d bufi=%d size=%d", s.Index, s.used, size))
				break
			}
			s.used -= s.units[0].size
			s.units = s.units[1:]
			s.next--
		}
	}
}

// choice is the result of [muxer.choose].
type choice struct {
	stream *writtenStream // Nil if no stream can write a pack.
	wait   bool           // A stream does not have sufficient data.
}

// choose finds the stream for the next pack. This is the stream with the largest free part of its buffer.
//
// Parameters:
//   - clock: the time of the pack.
//   - flush: write packs that are not full.
//   - anySpace: ignore the sizes of the buffers.
//   - anyDelay: ignore the largest delay.
func (m *muxer) choose(clock int64, flush, anySpace, anyDelay bool) (c choice) {
	best := math.MinInt
	for _, s := range m.streams {
		if s.data.Len() < m.packetSize && !flush && s.Type != avcodec.Subtitle {
			return choice{wait: true}
		}
		if s.data.Len() == 0 {
			continue
		}
		space := s.bufferSize - s.used
		if space < m.packetSize && !anySpace {
			continue
		}
		if s.next < len(s.units) && s.units[s.next].dts-clock > m.maxDelay && !anyDelay {
			continue
		}
		score := 1024 * space / s.bufferSize
		if len(s.units) > 0 && s.units[0].size > s.used {
			score += 1 << 28 // The decoder waits for this data.
		}
		if score > best {
			best, c.stream = score, s
		}
	}
	return c
}

// writeNext writes the next pack if there is sufficient data.
//
// Parameters:
//   - flush: write packs that are not full.
//
// The result is false if the program must wait for more packets.
func (m *muxer) writeNext(flush bool) (bool, error) {
	clock, anySpace, anyDelay := m.clock, false, false
	var s *writtenStream
	for s == nil {
		c := m.choose(clock, flush, anySpace, anyDelay)
		if c.wait {
			return false, nil
		}
		if s = c.stream; s != nil {
			break
		}
		first, waiting := int64(math.MaxInt64), false
		for _, s := range m.streams {
			if len(s.units) > 0 {
				first = min(first, s.units[0].dts)
			}
			waiting = waiting || s.next < len(s.units)
		}
		switch {
		case first < math.MaxInt64:
			if clock >= first+1 && !anySpace {
				m.out.Warn("packet too large, ignoring buffer limits to mux it")
				anySpace = true
			}
			clock = max(first+1, clock)
			m.decode(clock)
		case waiting && flush:
			m.out.Warn("delay too large, ignoring ...")
			anyDelay, anySpace = true, true
		default:
			return false, nil
		}
	}

	pts, dts, remainder, index := int64(avutil.NoTimestamp), int64(avutil.NoTimestamp), 0, s.next
	if u := s.units[index]; u.left != u.size {
		remainder = u.left
		index++
	}
	if index < len(s.units) {
		pts, dts = s.units[index].pts, s.units[index].dts
	}
	written, err := m.writePack(s, pts, dts, clock, remainder)
	if err != nil {
		return false, err
	}
	if m.vcd {
		m.padSectors(s.units[s.next].pts)
	}
	s.used += written
	m.clock = m.advance(m.clock)
	for s.next < len(s.units) && s.units[s.next].left <= written {
		written -= s.units[s.next].left
		s.next++
	}
	if written > 0 {
		s.units[s.next].left -= written
	}
	m.decode(m.clock)
	return true, nil
}

// padSectors writes empty packs until a VCD has the correct bit rate.
//
// Parameters:
//   - time: the time of the data, or avutil.NoTimestamp.
func (m *muxer) padSectors(time int64) {
	if m.paddingRate <= 0 || time == avutil.NoTimestamp {
		return
	}
	wanted := avutil.Rescale(m.paddingRate, time, clockRate*8*paddingUnit, avutil.RoundNearest)
	for wanted-m.padding >= int64(m.packetSize) && m.out.Writer.Err() == nil {
		m.out.Writer.Zeros(m.packetSize)
		m.padding += int64(m.packetSize)
		m.packs++
		m.clock = m.advance(m.clock)
	}
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s, data := m.streams[p.Stream], p.Data
	toClock := func(microseconds int64) int64 {
		return avutil.Rescale(microseconds, clockRate, 1_000_000, avutil.RoundNearest)
	}
	pts, dts := p.PTS, p.DTS
	if m.clock == avutil.NoTimestamp {
		m.clock = 0
		if dts == avutil.NoTimestamp || dts < toClock(m.preload) && m.out.Avoid != avformat.AvoidNothing || m.dvd {
			if dts != avutil.NoTimestamp {
				m.preload += avutil.Rescale(-dts, 1_000_000, clockRate, avutil.RoundNearest)
			}
		} else {
			m.clock = dts - toClock(m.preload)
			m.preload = 0
		}
	}
	preload := toClock(m.preload)
	if dts != avutil.NoTimestamp {
		dts += preload
	}
	if pts != avutil.NoTimestamp {
		pts += preload
	}
	if s.ID == pcmDVD {
		const header = 3 // The muxer makes a new header.
		if len(data) < header {
			return fmt.Errorf("invalid packet size %d", len(data))
		}
		data = data[header:]
	}
	const shortestGroup = clockRate * 2 / 5
	if m.dvd && s.Type == avcodec.Video && p.Key && (m.packs == 0 || pts != avutil.NoTimestamp && pts-s.lastKey >= shortestGroup) {
		s.bytesToKey, s.alignKey, s.lastKey = s.data.Len(), true, pts
	}
	s.units = append(s.units, unit{pts: pts, dts: dts, size: len(data), left: len(data)})
	s.data.Write(data)
	return m.writeAll(false)
}

// writeAll writes all packs that are possible.
//
// Parameters:
//   - flush: write packs that are not full.
func (m *muxer) writeAll(flush bool) error {
	for {
		if more, err := m.writeNext(flush); err != nil || !more {
			return err
		}
	}
}

// WriteTrailer implements [avformat.Muxer]. The file has no end code, because it is then easy to join files.
func (m *muxer) WriteTrailer() error { return m.writeAll(true) }
