// The videos of handheld devices: Nintendo 3DS, PlayStation Portable, and MP4 players
// Copyright (c) 2006 Reynaldo H. Verdejo Pinochet
// Copyright (c) 2008-2009 Reimar Doeffinger
// Copyright (c) 2015-2021 Florian Nouwt, Adib Surani, and Paul B Mahol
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

// Ported to Go from libavformat/moflex.c, mtv.c and pmpdec.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "moflex", LongName: "MobiClip MOFLEX", Extensions: []string{"moflex"}},
		GenericIndex: true,
	}, probeMoflex, openMoflex)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mtv", LongName: "MTV"},
	}, probeMTV, openMTV)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "pmp", LongName: "Playstation Portable PMP"},
	}, isMark("pmpm\x01\x00\x00\x00"), openPMP)
}

// These are the values in MOFLEX files.
const (
	moflexMark = 0x4C32 // The start of a block.

	moflexEnd    = 0 // The last part of the header of a block.
	moflexVideo  = 1
	moflexAudio  = 2
	moflexVideo2 = 3
	moflexData   = 4
)

func probeMoflex(start audiofile.Head) int {
	if start.Half(big, 0) != moflexMark || start.Half(big, 12) == 0 {
		return 0
	}
	score := 15
	sizes := map[byte]byte{moflexVideo: 12, moflexAudio: 6, moflexVideo2: 13, moflexData: 2}
	for i := 14; i < len(start); {
		kind, size := start[i], byte(0)
		if i+1 < len(start) {
			size = start[i+1]
		}
		if kind == moflexEnd {
			if size == 0 {
				score += 5
			}
			break
		}
		if sizes[kind] == size && size > 0 {
			score += 20
		}
		i += 2 + int(size)
	}
	return min(score, avformat.ProbeScoreMax)
}

// moflex reads MOFLEX files. A block has parts of the packets of all streams.
type moflex struct {
	*file
	position int64 // The position of the block.
	size     int64 // The size of the block.
	flags    byte
	inBlock  bool             // The next part is in the same block.
	pending  []avcodec.Packet // The incomplete packet of each stream.

	bits  byte // The bits that the program did not use.
	count int  // The number of these bits.
}

func openMoflex(f *file) error {
	m := &moflex{file: f}
	f.read = m.readPacket
	f.seek = func(*avformat.Stream, int64, avformat.SeekFlags) error {
		m.inBlock = false
		return avutil.ErrUnsupported // The generic method finds the time.
	}
	if err := m.readBlockHeader(); err != nil {
		return err
	}
	f.in.NoHeader = true
	return f.SeekTo(0)
}

// variable reads a number with 1 to 4 bytes. The high bit of a byte shows that there is one more byte.
func (m *moflex) variable() (value uint32) {
	for range 3 {
		b := uint32(m.Byte())
		value = value<<7 | b&0x7F
		if b < 0x80 {
			return value
		}
	}
	return value<<7 | uint32(m.Byte())
}

// readBlockHeader reads the header of a block and adds the streams that it describes. A block can be without a header.
func (m *moflex) readBlockHeader() error {
	if m.Big16() != moflexMark {
		if m.EOF() {
			return io.EOF
		}
		return m.Skip(-2)
	}
	m.Skip(10) // The check sum and the time.
	m.size = int64(m.Big16()) + 1
	for !m.EOF() {
		kind, size := m.variable(), m.variable()
		switch kind {
		case moflexEnd:
			return m.Skip(int64(size))
		case moflexAudio:
			number, code := int(m.Byte()), m.Byte()
			codecs := []avcodec.ID{"fastaudio", "adpcm_ima_moflex", pcm16}
			if int(code) >= len(codecs) {
				return fmt.Errorf("the audio codec %d is not supported: %w", code, avutil.ErrUnsupported)
			}
			rate, channels := int(m.Big24())+1, int(m.Byte())+1
			if m.isNew(number) {
				s := m.addAudio(codecs[code], rate, 1, 0)
				s.Layout, s.WrapBits = avutil.ChannelLayout{Channels: channels}, 63
			}
		case moflexVideo, moflexVideo2:
			number, code := int(m.Byte()), m.Byte()
			if code != 0 {
				return fmt.Errorf("the video codec %d is not supported: %w", code, avutil.ErrUnsupported)
			}
			den, num, width, height := m.Big16(), m.Big16(), m.Big16(), m.Big16()
			m.Big16()
			if kind == moflexVideo2 {
				m.Byte()
			}
			if m.isNew(number) {
				s := m.addVideo("mobiclip", int(width), int(height), int64(num), int64(den))
				if num != 0 {
					s.WrapBits = 63
				}
			}
		case moflexData:
			number := int(m.Byte())
			m.Byte()
			if m.isNew(number) {
				m.in.AddStream(avcodec.Parameters{Type: avcodec.Data}, avutil.Rational{Num: 1, Den: 90000})
			}
		}
	}
	return nil
}

// isNew reports whether the header describes a new stream. The function also adds the place for its packet.
//
// Parameters:
//   - number: the number of the stream.
func (m *moflex) isNew(number int) bool {
	if number != len(m.in.Streams) {
		return false
	}
	m.pending = append(m.pending, avcodec.Packet{})
	return true
}

// bit reads one bit.
func (m *moflex) bit() (int, error) {
	if m.EOF() {
		return 0, io.EOF
	}
	if m.count == 0 {
		m.bits, m.count = m.Byte(), 8
	}
	bit := int(m.bits >> 7)
	m.bits <<= 1
	m.count--
	return bit, nil
}

// length counts the bits before the first bit that is one. The result includes this bit.
func (m *moflex) length() (int, error) {
	for n := 1; ; n++ {
		if bit, err := m.bit(); bit != 0 || err != nil {
			return n, err
		}
	}
}

// number reads a number.
//
// Parameters:
//   - bits: the number of bits. The value must not have more than 31 bits.
func (m *moflex) number(bits int) (value int, err error) {
	for range bits {
		bit, err := m.bit()
		if err != nil {
			return 0, err
		}
		if value = 2*value + bit; value > math.MaxInt32 {
			return 0, fmt.Errorf("a number is too large: %w", avutil.ErrInvalidData)
		}
	}
	return value, nil
}

// readPart reads the header of a part of a packet.
func (m *moflex) readPart() (stream, size int, isLast bool, err error) {
	m.count = 0
	length, err := m.length()
	if err == nil {
		stream, err = m.number(length)
	}
	if err != nil {
		return 0, 0, false, err
	}
	if stream >= len(m.in.Streams) {
		return 0, 0, false, fmt.Errorf("the stream %d is not in the header: %w", stream, avutil.ErrInvalidData)
	}
	last, err := m.bit()
	if last != 0 { // The part has the type and the time of the packet. The program does not use them.
		if length, err = m.length(); err == nil {
			m.number(length)
			m.bit()
			length, err = m.length()
			m.number(length*2 + 26)
		}
	}
	if err != nil {
		return 0, 0, false, err
	}
	if size, err = m.number(13); err != nil || int64(size) >= m.size {
		return 0, 0, false, fmt.Errorf("the size of a part is not correct: %w", avutil.ErrInvalidData)
	}
	return stream, size + 1, last != 0, nil
}

func (m *moflex) readPacket(p *avcodec.Packet) error {
	const hasMore, isJoined = 2, 1
	for !m.EOF() {
		if !m.inBlock {
			m.position = m.Tell()
			if err := m.readBlockHeader(); err != nil {
				return err
			}
			if m.flags = m.Byte(); m.flags&hasMore != 0 {
				m.Big16()
			}
		}
		for m.Tell() < m.position+m.size && !m.EOF() && m.Byte() != 0 {
			m.inBlock = true
			m.Skip(-1)
			number, size, isLast, err := m.readPart()
			if err != nil {
				return err
			}
			pending := &m.pending[number]
			if err := m.AppendPacket(pending, size); err != nil {
				return err
			}
			if !isLast {
				continue
			}
			p.SetBuffer(nil, pending.Data)
			p.Stream, p.Position, p.Corrupt, p.Key = number, m.position, pending.Corrupt, true
			*pending = avcodec.Packet{}
			if m.in.Streams[number].Type == avcodec.Video {
				p.Duration, p.Key = 1, p.Data[0]&0x80 != 0
			}
			return nil
		}
		if m.inBlock = false; m.flags&isJoined == 0 {
			if m.size <= 0 {
				return fmt.Errorf("the file has no block header: %w", avutil.ErrInvalidData)
			}
			m.SeekTo(m.position + m.size)
		}
	}
	return io.EOF
}

// These are the sizes in MTV files.
const (
	mtvHeader  = 512
	mtvPadding = 12 // The bytes before each audio packet that have no use.
	mtvAudio   = 500
	mtvBits    = 16 // The usual size of a pixel.
)

func probeMTV(start audiofile.Head) int {
	width, height := start.Half(little, 52), start.Half(little, 54)
	switch {
	case len(start) < 57 || !start.Has(0, "AMV") || !start.Has(43, "MP3") || start[51] == 0 || width|height == 0:
		return 0
	case width == 0 || height == 0:
		if start.Half(little, 56) == 0 {
			return 0
		}
		return avformat.ProbeScoreExtension
	case start[51] != mtvBits:
		return avformat.ProbeScoreExtension / 2
	case len(start) < mtvHeader:
		return avformat.ProbeScoreExtension
	}
	return avformat.ProbeScoreMax
}

func openMTV(f *file) error {
	f.Skip(46)
	bitRate := f.half()
	f.Skip(3)
	if bits := f.Byte(); bits != mtvBits {
		f.in.Warn(fmt.Sprintf("Header claims %dbpp (!= 16). Ignoring", bits))
	}
	width, height, picture := f.half(), f.half(), f.half()
	if pixels := picture / (mtvBits / 8); width == 0 && height > 0 {
		width = pixels / height
	} else if height == 0 && width > 0 {
		height = pixels / width
	}
	if width == 0 || height == 0 || picture == 0 {
		return fmt.Errorf("the dimensions are not correct: %w", avutil.ErrInvalidData)
	}
	f.Skip(4)
	parts := f.half()
	if parts == 0 {
		return fmt.Errorf("a file without audio is not supported: %w", avutil.ErrUnsupported)
	}
	rate := bitRate / 4 / parts
	if rate == 0 {
		return fmt.Errorf("the frame rate is zero: %w", avutil.ErrInvalidData)
	}
	s := f.addVideo(avcodec.RawVideo, width, height, 1, int64(rate))
	s.PixelFormat, s.Extradata = avutil.PixelFormatRGB565BE, []byte("BottomUp\x00")
	audio := f.in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.MP3, BitRate: int64(bitRate)}, avutil.Rational{Num: 1, Den: 44100})
	audio.Parsing = avformat.ParseFull
	segment := int64(parts*(mtvPadding+mtvAudio) + picture)
	f.read = func(p *avcodec.Packet) error {
		if (f.Tell()-f.in.DataStart()+int64(picture))%segment == 0 {
			return f.ReadPacket(p, picture)
		}
		f.Skip(mtvPadding)
		if err := f.ReadPacket(p, mtvAudio); err != nil {
			return err
		}
		p.Position -= mtvPadding
		p.Stream = 1
		return nil
	}
	return f.SeekTo(mtvHeader)
}

// pmp reads PMP files. A frame has a picture and some audio packets of each audio stream.
type pmp struct {
	*file
	stream   int      // The stream of the next packet.
	perTrack int      // The number of audio packets of each stream in the frame.
	sizes    []uint32 // The sizes of the packets in the frame.
	packet   int      // The number of the next packet in the frame.
}

func openPMP(f *file) error {
	m := &pmp{file: f}
	f.read = m.readPacket
	f.seek = func(*avformat.Stream, int64, avformat.SeekFlags) error {
		m.stream = 0
		return avutil.ErrUnsupported // The generic method finds the time.
	}
	// takeCodec reads the number of a codec.
	takeCodec := func(codecs ...avcodec.ID) avcodec.ID {
		if code := f.Uint32(little); code < uint32(len(codecs)) {
			return codecs[code]
		}
		f.in.Warn("the codec is not supported")
		return avcodec.None
	}
	f.Skip(8)
	video, count := takeCodec(avcodec.MPEG4, avcodec.H264), f.Uint32(little)
	width, height := f.int32(), f.int32()
	num, den := f.int32(), f.int32()
	s := f.addVideo(video, width, height, int64(num), int64(den))
	s.WrapBits, s.Frames, s.Duration = 32, int64(count), int64(count)
	id := takeCodec(avcodec.MP3, avcodec.AAC)
	streams := f.half() + 1
	f.Skip(10)
	rate, channels := f.int32(), int(int32(f.Uint32(little)+1))
	position := f.Tell() + 4*int64(count)
	for i := range count {
		value := f.Uint32(little)
		size := value >> 1
		if f.EOF() || size < uint32(9+4*streams) {
			return fmt.Errorf("the index is not correct: %w", avutil.ErrInvalidData)
		}
		s.AddEntry(avformat.IndexEntry{Position: position, Time: int64(i), Size: int(size), Key: value&1 != 0})
		position += int64(size)
		if total := f.Size(); i == 0 && total > 0 && position > total {
			return fmt.Errorf("the file ends before the end of the first frame: %w", avutil.ErrInvalidData)
		}
	}
	if streams > f.in.StreamLimit() {
		return fmt.Errorf("the file has %d streams: %w", streams, avutil.ErrInvalidData)
	}
	for range streams - 1 {
		audio := f.addAudio(id, rate, 1, 0)
		audio.Layout, audio.WrapBits = avutil.ChannelLayout{Channels: channels}, 32
	}
	return nil
}

func (m *pmp) readPacket(p *avcodec.Packet) error {
	if m.EOF() {
		return io.EOF
	}
	streams := len(m.in.Streams)
	if m.stream == 0 {
		if m.perTrack = int(m.Byte()); m.perTrack == 0 {
			return fmt.Errorf("a frame has no audio packets: %w", avutil.ErrInvalidData)
		}
		m.Skip(8)
		m.packet, m.sizes = 0, m.sizes[:0]
		for range (streams-1)*m.perTrack + 1 {
			m.sizes = append(m.sizes, m.Uint32(little))
		}
	}
	err := m.ReadPacket(p, int(int32(m.sizes[m.packet])))
	p.Stream = m.stream
	if m.packet%m.perTrack == 0 {
		m.stream = (m.stream + 1) % streams
	}
	m.packet++
	return err
}
