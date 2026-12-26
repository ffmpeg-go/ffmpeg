// The videos of 4X Technologies and Interplay
// Copyright (c) 2003 The FFmpeg project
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

// Ported to Go from libavformat/4xm.c and ipmovie.c in FFmpeg 9.1.

package oldvideo

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "4xm", LongName: "4X Technologies"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "RIFF") && start.Has(8, "4XMV") {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openFourX)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "ipmovie", LongName: "Interplay MVE"},
	}, func(start audiofile.Head) int {
		if i := bytes.Index(start, []byte(mveMark)); i == 0 || i > 0 && i < len(start)-len(mveMark) {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openMVE)
}

// fourX reads the files of 4X Technologies.
type fourX struct {
	*file
	video  *avformat.Stream // It is nil if the file has no pictures.
	rate   avutil.Rational  // The number of frames in one second.
	tracks []fourXTrack
	frame  int64
}

// fourXTrack is an audio track. The stream is nil if the header does not describe the track.
type fourXTrack struct {
	stream     *avformat.Stream
	compressed bool
	time       int64 // The time of the next packet.
}

func openFourX(f *file) error {
	const vtrkSize, strkSize = 0x44, 0x28
	x := &fourX{file: f, rate: avutil.Rational{Num: 1, Den: 1}, frame: -1} // The first frame changes the number to zero.
	f.read = x.readPacket
	f.Skip(12)
	size, err := x.readList("HEAD")
	if err != nil {
		return err
	}
	header, err := f.exact(size - 4)
	if err != nil {
		return err
	}
	// The parts are at different depths, thus search all bytes.
	for i := 0; i < len(header)-8; i++ {
		part := header[i:]
		mark, size := string(part[:4]), int64(little.Uint32(part[4:]))
		switch mark {
		case "std_":
			if len(part) < 16 {
				return fmt.Errorf("the frame rate is not complete: %w", avutil.ErrInvalidData)
			}
			x.rate = avutil.FromFloat(float64(math.Float32frombits(little.Uint32(part[12:]))), 10000)
		case "vtrk", "strk":
			if want := map[string]int64{"vtrk": vtrkSize, "strk": strkSize}[mark]; size != want || int64(len(part)) < size+8 {
				return fmt.Errorf("the description of a stream has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			if mark == "vtrk" {
				x.video = f.addVideo("4xm", int(int32(little.Uint32(part[36:]))), int(int32(little.Uint32(part[40:]))), int64(x.rate.Den), int64(x.rate.Num))
				x.video.Extradata, x.video.WrapBits = slices.Clone(part[16:20]), 60
			} else if err := x.addTrack(part); err != nil {
				return err
			}
			i += int(size) + 8
		}
	}
	_, err = x.readList("MOVI")
	return err
}

// readList reads the header of a list and returns the size of the list.
//
// Parameters:
//   - want: the type that the list must have.
func (x *fourX) readList(want string) (int64, error) {
	mark, size, kind := x.Tag(), x.int32(), x.Tag()
	if mark != "LIST" || kind != want {
		return 0, fmt.Errorf("the list %s is not at its place: %w", want, avutil.ErrInvalidData)
	}
	return int64(size), nil
}

// addTrack adds the stream of an audio track.
//
// Parameters:
//   - part: the description of the track.
func (x *fourX) addTrack(part []byte) error {
	field := func(position int) int { return int(int32(little.Uint32(part[position:]))) }
	number, channels, rate, bits := field(8), field(36), field(40), field(44)
	if number < 0 || number >= x.in.StreamLimit() {
		return fmt.Errorf("the number %d of a track is not correct: %w", number, avutil.ErrInvalidData)
	}
	if missing := number + 1 - len(x.tracks); missing > 0 {
		x.tracks = append(x.tracks, make([]fourXTrack, missing)...)
	}
	t := &x.tracks[number]
	t.compressed = field(12) != 0
	const most = audiofile.MostChannels
	if t.stream != nil || channels <= 0 || channels > most || rate <= 0 || bits <= 0 || bits > math.MaxInt32/most || !t.compressed && bits < 8 {
		return fmt.Errorf("a track has %d channels, %d Hz and %d bits: %w", channels, rate, bits, avutil.ErrInvalidData)
	}
	id := pcm16
	if t.compressed {
		id = "adpcm_4xm"
	} else if bits == 8 {
		id = pcm8
	}
	s := x.addAudio(id, rate, 1, bits)
	s.Layout = avutil.ChannelLayout{Channels: channels}
	setBitRate(s)
	s.Code, s.WrapBits, s.BlockAlign = number, 60, channels*bits
	t.stream = s
	return nil
}

func (x *fourX) readPacket(p *avcodec.Packet) error {
	for {
		header := make([]byte, 8)
		if x.Read(header) == 0 {
			return io.EOF
		}
		if x.EOF() {
			return fmt.Errorf("a chunk is not complete: %w", avutil.ErrInvalidData)
		}
		mark, size := string(header[:4]), little.Uint32(header[4:])
		switch mark {
		case "LIST": // Each frame is a list.
			x.frame++
			x.Skip(4)
		case "ifrm", "pfrm", "cfrm", "ifr2", "pfr2", "cfr2":
			if size > math.MaxInt32-72 || x.video == nil {
				return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			position := x.Tell()
			p.SetBuffer(nil, header)
			if x.AppendPacket(p, int(size)) != nil {
				p.Release()
				continue
			}
			p.Stream, p.PTS, p.Position, p.Corrupt = x.video.Index, x.frame, position, false
			return nil
		case "snd_":
			number := x.Uint32(little)
			x.Skip(4)
			size -= 8
			if number >= uint32(len(x.tracks)) || x.tracks[number].stream == nil {
				x.Skip(int64(size))
				continue
			}
			return x.readAudio(p, &x.tracks[number], size)
		default:
			x.Skip(int64(size))
		}
	}
}

// readAudio reads an audio packet and calculates the time of the next packet.
//
// Parameters:
//   - p: receives the packet.
//   - t: the track.
//   - size: the size of the packet.
func (x *fourX) readAudio(p *avcodec.Packet, t *fourXTrack, size uint32) error {
	if err := x.ReadPacket(p, int(int32(size))); err != nil {
		return err
	}
	p.Stream, p.PTS = t.stream.Index, t.time
	channels, bytes := int64(t.stream.Layout.Channels), int64(t.stream.BitsPerCodedSample/8)
	if t.compressed {
		t.time += (int64(size) - 2*channels) / channels * 2 // Each channel starts with 2 bytes, and a sample has 4 bits.
	} else {
		t.time += int64(size) / channels / bytes
	}
	return nil
}

const mveMark = "Interplay MVE File\x1A\x00\x1A\x00"

// These are the types of the chunks in a file of Interplay.
const (
	mveInitAudio = iota
	mveAudio
	mveInitVideo
	mveVideo
	mveShutdown
	mveEnd
)

const interplayDPCM avcodec.ID = "interplay_dpcm"

// mve reads the files of Interplay. A chunk has a list of commands. The commands give the positions of the parts of a frame.
type mve struct {
	*file
	next int64 // The position of the next chunk.

	width, height, bits int
	changed             bool // The dimensions changed.
	palette             [256]uint32
	newPalette          bool
	time, duration      int64 // The time of the next frame and the duration of a frame, in microseconds.
	format              byte  // The type of the picture, or zero if there is no picture.
	send                byte  // This is one if the decoder must show the frame.
	picture, map1, map2 mvePart

	codec                          avcodec.ID // The codec of the audio, or empty.
	rate, channels, bitsPerSample  int
	samples                        uint32 // The time of the next audio packet.
	audio                          mvePart
	videoStream, audioStreamNumber int
}

// mvePart is the place of some data in the file.
type mvePart struct {
	position int64
	size     int
}

func openMVE(f *file) error {
	m := &mve{file: f}
	f.read = m.readPacket
	mark, err := f.exact(int64(len(mveMark)))
	if err != nil {
		return err
	}
	for string(mark) != mveMark {
		mark = append(mark[1:], f.Byte())
		if f.EOF() {
			return io.EOF
		}
	}
	m.next = f.Tell() + 4
	for i := range m.palette {
		m.palette[i] = 0xFF000000
	}
	if err := m.readFormat(mveInitVideo); err != nil {
		return err
	}
	header, err := f.exact(4)
	if err != nil {
		return err
	}
	f.Skip(-4)
	if little.Uint16(header[2:]) == mveVideo {
		m.codec = "" // There is no audio, or it starts later.
	} else if err := m.readFormat(mveInitAudio); err != nil {
		return err
	}
	s := f.addVideo("interplayvideo", m.width, m.height, 1, 1_000_000)
	s.WrapBits, s.BitsPerCodedSample = 63, m.bits
	if m.videoStream = s.Index; m.codec != "" {
		m.addSound()
	} else {
		f.in.NoHeader = true
	}
	return nil
}

// readFormat reads the first chunk of the audio or the video.
//
// Parameters:
//   - want: the type that the chunk must have.
func (m *mve) readFormat(want int) error {
	var p avcodec.Packet
	found, err := m.takePacket(&p)
	p.Release()
	if err != nil || found {
		return fmt.Errorf("a packet comes before the header: %w", avutil.ErrInvalidData)
	}
	if kind, err := m.readChunk(); err != nil || kind != want {
		return fmt.Errorf("a chunk is not at its place: %w", avutil.ErrInvalidData)
	}
	return nil
}

// addSound adds the audio stream.
func (m *mve) addSound() {
	s := m.addAudio(m.codec, m.rate, m.channels, m.bitsPerSample)
	setBitRate(s)
	if s.WrapBits, s.BlockAlign = 32, m.channels*m.bitsPerSample; m.codec == interplayDPCM {
		s.BitRate /= 2
	}
	m.audioStreamNumber = s.Index
}

func (m *mve) readPacket(p *avcodec.Packet) error {
	for {
		if found, err := m.takePacket(p); found || err != nil {
			return err
		}
		kind, err := m.readChunk()
		if len(m.in.Streams) == 1 && m.codec != "" {
			m.addSound()
		}
		switch {
		case err != nil:
			return err
		case kind == mveEnd || kind == mveShutdown:
			return io.EOF
		}
	}
}

// takePacket reads the packet that the commands of the last chunk describe. If there is none, it goes to the next chunk.
//
// Parameters:
//   - p: receives the packet.
func (m *mve) takePacket(p *avcodec.Packet) (found bool, err error) {
	switch {
	case m.audio.position != 0 && m.channels != 0:
		return true, m.takeAudio(p)
	case m.format != 0:
		return true, m.takePicture(p)
	}
	m.SeekTo(m.next)
	return false, nil
}

// takeAudio reads an audio packet.
//
// Parameters:
//   - p: receives the packet.
func (m *mve) takeAudio(p *avcodec.Packet) error {
	const header = 6 // Only the decoder for DPCM uses the header.
	part := m.audio
	m.audio.position = 0
	if m.codec != interplayDPCM {
		part.position, part.size = part.position+header, part.size-header
	}
	m.SeekTo(part.position)
	if err := m.ReadPacket(p, part.size); m.codec == "" || err != nil || len(p.Data) != part.size {
		p.Release()
		return fmt.Errorf("an audio packet is not correct: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.PTS = m.audioStreamNumber, int64(m.samples)
	size, channels := uint32(part.size), uint32(m.channels)
	if m.codec == interplayDPCM {
		m.samples += (size - header - channels) / channels
	} else {
		m.samples += size / channels / uint32(m.bitsPerSample/8)
	}
	return nil
}

// takePicture reads a video packet. It has a header with the sizes of its three parts.
//
// Parameters:
//   - p: receives the packet.
func (m *mve) takePicture(p *avcodec.Packet) error {
	parts := []*mvePart{&m.picture, &m.map1, &m.map2}
	data := []byte{m.format, m.send}
	for _, part := range parts {
		data = little.AppendUint16(data, uint16(part.size))
	}
	m.format, m.send = 0, 0
	for i, part := range parts {
		if i > 0 && part.size == 0 {
			continue
		}
		p.Position = part.position
		m.SeekTo(part.position)
		bytes, err := m.Bytes(int64(part.size))
		if err != nil {
			return fmt.Errorf("a picture is not complete: %w", avutil.ErrInvalidData)
		}
		data = append(data, bytes...)
		*part = mvePart{}
	}
	p.SetBuffer(nil, data)
	if m.newPalette {
		setPalette(p, &m.palette)
	}
	if m.changed {
		const newDimensions = 1 << 3
		change := little.AppendUint32(nil, newDimensions)
		change = little.AppendUint32(change, uint32(m.width))
		p.SideData.Set(avcodec.SideParameterChange, little.AppendUint32(change, uint32(m.height)))
	}
	m.newPalette, m.changed = false, false
	p.Stream, p.PTS = m.videoStream, m.time
	m.time += m.duration
	return nil
}

// readChunk reads the commands of the next chunk. It returns the type of the chunk.
func (m *mve) readChunk() (kind int, err error) {
	defer func() { m.next = m.Tell() }()
	header, err := m.exact(4)
	if err != nil {
		return 0, err
	}
	left := int(little.Uint16(header))
	if kind = int(little.Uint16(header[2:])); kind > mveEnd {
		return kind, fmt.Errorf("the type %d of a chunk is not known: %w", kind, avutil.ErrInvalidData)
	}
	for left > 0 {
		header, err := m.exact(4)
		if err != nil {
			return kind, err
		}
		size := int(little.Uint16(header))
		if left -= size + 4; left < 0 {
			return kind, fmt.Errorf("a command is longer than its chunk: %w", avutil.ErrInvalidData)
		}
		if err := m.command(header[2], header[3], size); err != nil {
			return kind, err
		}
	}
	return kind, nil
}

// command does one command.
//
// Parameters:
//   - code: the command.
//   - version: the version of its data.
//   - size: the size of its data.
func (m *mve) command(code, version byte, size int) error {
	const (
		createTimer, initAudio, initVideo = 0x02, 0x03, 0x05
		sendFrame, audioFrame, setPalette = 0x07, 0x08, 0x0C
		skipMap, decodingMap, mostCode    = 0x0E, 0x0F, 0x15
	)
	part := mvePart{m.Tell(), size}
	correct := true // The version and the size are correct.
	var use func(data []byte) error
	switch code {
	case createTimer:
		correct = version == 0 && size == 6
		use = func(data []byte) error {
			m.duration = int64(little.Uint32(data)) * int64(little.Uint16(data[4:]))
			return nil
		}
	case initAudio:
		correct = version <= 1 && size >= 6 && size <= 10
		use = func(data []byte) error { m.setAudio(data, version); return nil }
	case initVideo:
		correct = version <= 2 && size >= 4 && size <= 8 && (version < 2 || size == 8)
		use = func(data []byte) error { m.setVideo(data, version); return nil }
	case setPalette:
		correct = size >= 4 && size <= 4+3*256
		use = m.readPalette
	case 0x06, 0x10, 0x11:
		m.format, m.picture = code, part
	case sendFrame:
		m.send = 1
	case audioFrame:
		m.audio = part
	case skipMap:
		m.map2 = part
	case decodingMap:
		m.map1 = part
	default:
		correct = code <= mostCode
	}
	if !correct {
		return fmt.Errorf("the command %d has %d bytes: %w", code, size, avutil.ErrInvalidData)
	}
	if use == nil {
		m.Skip(int64(size))
		return nil
	}
	data, err := m.exact(int64(size))
	if err != nil {
		return err
	}
	return use(data)
}

// setAudio reads the format of the audio.
//
// Parameters:
//   - data: the data of the command.
//   - version: the version of the command.
func (m *mve) setAudio(data []byte, version byte) {
	const stereo, has16Bits, compressed = 1, 2, 4
	flags := little.Uint16(data[2:])
	m.rate, m.channels, m.bitsPerSample, m.codec = int(little.Uint16(data[4:])), 1, 8, pcm8
	if flags&stereo != 0 {
		m.channels = 2
	}
	if flags&has16Bits != 0 {
		m.bitsPerSample, m.codec = 16, pcm16
	}
	if version == 1 && flags&compressed != 0 {
		m.codec = interplayDPCM
	}
}

// setVideo reads the format of the video.
//
// Parameters:
//   - data: the data of the command.
//   - version: the version of the command.
func (m *mve) setVideo(data []byte, version byte) {
	width, height := int(little.Uint16(data))*8, int(little.Uint16(data[2:]))*8
	m.changed = m.changed || width != m.width || height != m.height
	if m.width, m.height, m.bits = width, height, 8; version >= 2 && little.Uint16(data[6:]) != 0 {
		m.bits = 16
	}
}

// readPalette reads a part of the palette. The values have 6 bits.
//
// Parameters:
//   - data: the data of the command.
func (m *mve) readPalette(data []byte) error {
	first, count := int(little.Uint16(data)), int(little.Uint16(data[2:]))
	if first > 0xFF || first+count > 0x100 || 3*count+4 > len(data) {
		return fmt.Errorf("the palette has %d colors from %d: %w", count, first, avutil.ErrInvalidData)
	}
	for i := range count {
		rgb := data[4+3*i:]
		color := 0xFF000000 | uint32(rgb[0]*4)<<16 | uint32(rgb[1]*4)<<8 | uint32(rgb[2]*4)
		m.palette[first+i] = color | color>>6&0x30303
	}
	m.newPalette = true
	return nil
}
