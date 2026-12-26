// The videos of Electronic Arts
// Copyright (c) 2004 The FFmpeg project
// Copyright (c) 2006-2008 Peter Ross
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

// Ported to Go from libavformat/electronicarts.c and eacdata.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"io"
	"math"
	"math/bits"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

// These are the codecs of the audio.
const (
	eaADPCM   avcodec.ID = "adpcm_ea"
	eaR1      avcodec.ID = "adpcm_ea_r1"
	eaR2      avcodec.ID = "adpcm_ea_r2"
	eaR3      avcodec.ID = "adpcm_ea_r3"
	eaEACS    avcodec.ID = "adpcm_ima_ea_eacs"
	eaSEAD    avcodec.ID = "adpcm_ima_ea_sead"
	eaPlanar  avcodec.ID = "pcm_s16le_planar"
	eaPSX     avcodec.ID = "adpcm_psx"
	eaVP6A    avcodec.ID = "vp6a"
	eaChunkAt            = 8 // The size of the header of a chunk.
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "ea", LongName: "Electronic Arts Multimedia", Options: []string{"merge_alpha"}},
	}, probeEA, openEA)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "ea_cdata", LongName: "Electronic Arts cdata", Extensions: []string{"cdata"}},
	}, func(start audiofile.Head) int {
		if start.Number(big, 0)>>24 == 4 && strings.IndexByte("\x00\x04\x0C\x14", start[1]) >= 0 {
			return avformat.ProbeScoreMax / 8
		}
		return 0
	}, openCdata)
}

func probeEA(start audiofile.Head) int {
	const most = 0xFFFFF
	switch string(start[:min(4, len(start))]) {
	case "1SNh", "SCHl", "SEAD", "SHEN", "kVGT", "MADk", "MPCh", "MVhd", "MVIh", "AVP6":
	default:
		return 0
	}
	size := start.Number(little, 4)
	if size > most {
		size = bits.ReverseBytes32(size)
	}
	if size > most || size < eaChunkAt {
		return 0
	}
	return avformat.ProbeScoreMax
}

// electronicArts reads the files of Electronic Arts.
type electronicArts struct {
	*file
	bigEndian    bool // The sizes of the chunks start with the high byte.
	mergeAlpha   bool // The packets of VP6 contain the picture and its transparency.
	video, alpha eaVideo
	audio        eaAudio
}

// eaVideo is the format of the pictures or of their transparency. The codec is empty if the file has none.
type eaVideo struct {
	id         avcodec.ID
	num, den   uint32 // The time base.
	frames     int64
	stream     int
	dimensions [2]int
}

// setRate sets the usual duration of a frame if the file did not give one.
func (v *eaVideo) setRate() {
	if v.num == 0 {
		v.num, v.den = 1, 15
	}
}

// eaAudio is the format of the audio. The codec is empty if the file has none.
type eaAudio struct {
	id                    avcodec.ID
	rate, channels, bytes int
	platform              byte // The type of the console.
	stream                int
}

func openEA(f *file) error {
	e := &electronicArts{file: f, mergeAlpha: f.options.Bool("merge_alpha", false)}
	f.read = e.readPacket
	if err := e.readHeader(); err != nil {
		return err
	}
	e.addPictures(&e.video)
	e.addPictures(&e.alpha)
	if a := &e.audio; a.id != "" {
		if a.channels > 0 && a.channels <= 2 && a.rate > 0 && a.bytes > 0 && a.bytes <= 2 {
			s := f.addAudio(a.id, a.rate, 1, 8*a.bytes)
			s.Layout = avutil.ChannelLayout{Channels: a.channels}
			s.BitRate = int64(a.channels) * int64(a.rate) * int64(s.BitsPerCodedSample) / 4
			s.BlockAlign, s.WrapBits, s.Start = a.channels*s.BitsPerCodedSample, 33, 0
			a.stream = s.Index
			return nil
		}
		f.in.Warn(fmt.Sprintf("the audio with %d channels, %d Hz and %d bytes is not supported", a.channels, a.rate, a.bytes))
	}
	e.audio.id = ""
	if e.video.id == "" {
		return fmt.Errorf("the file has no streams: %w", avutil.ErrInvalidData)
	}
	return nil
}

// addPictures adds a video stream if the file has it.
//
// Parameters:
//   - v: the format of the stream.
func (e *electronicArts) addPictures(v *eaVideo) {
	if v.id == "" {
		return
	}
	s := e.file.addVideo(v.id, v.dimensions[0], v.dimensions[1], int64(v.num), int64(v.den))
	if v.stream = s.Index; v.id == avcodec.MPEG2Video {
		s.Parsing = avformat.ParseHeaders // The parser finds the times.
	}
	s.Duration, s.Frames = v.frames, v.frames
	s.AverageRate = avutil.Rational{Num: int(int32(v.den)), Den: int(int32(v.num))}
	s.BaseRate = s.AverageRate
}

// size reads the size of a chunk.
func (e *electronicArts) size() uint32 {
	if e.bigEndian {
		return e.Big32()
	}
	return e.Uint32(little)
}

// readHeader examines the first chunks until it finds the formats of the audio and the video.
func (e *electronicArts) readHeader() error {
	const most = 5
	for i := 0; i < most && (e.audio.id == "" || e.video.id == ""); i++ {
		start, mark := e.Tell(), e.Tag()
		if i == 0 {
			size := e.Uint32(little)
			e.bigEndian = size > bits.ReverseBytes32(size)
			e.Skip(-4)
		}
		size := e.size()
		if size < eaChunkAt {
			return fmt.Errorf("a chunk has only %d bytes: %w", size, avutil.ErrInvalidData)
		}
		if err := e.readFormat(mark); err != nil {
			return err
		}
		e.SeekTo(start + int64(size))
	}
	e.SeekTo(0)
	return nil
}

// readFormat reads the format of a stream from a chunk.
//
// Parameters:
//   - mark: the type of the chunk.
func (e *electronicArts) readFormat(mark string) error {
	f, v := e.file, &e.video
	switch mark {
	case "1SNh":
		if part := f.Tag(); part != "EACS" {
			return fmt.Errorf("the audio header %q is not supported: %w", part, avutil.ErrInvalidData)
		}
		e.readEACS()
	case "SCHl", "SHEN":
		part := f.Uint32(little)
		if part == avformat.MakeTag("GSTR") {
			f.Skip(4)
		} else if part&0xFF != 'P' {
			part = f.Uint32(little)
		}
		e.audio.platform = byte(part >> 16)
		e.readElements()
	case "SEAD":
		e.audio.id, e.audio.rate, e.audio.bytes, e.audio.channels = eaSEAD, f.int32(), f.int32(), f.int32()
	case "MVIh":
		v.id = "cmv"
		f.Skip(10)
		if rate := f.Uint16(little); rate != 0 {
			v.num, v.den = 1, uint32(rate)
		}
	case "kVGT":
		v.id = "tgv"
	case "mTCD":
		v.id = "mdec"
		f.Skip(4)
		v.dimensions = [2]int{f.half(), f.half()}
		v.setRate()
	case "MPCh":
		v.id = avcodec.MPEG2Video
	case "pQGT", "TGQs":
		v.id = "tgq"
		v.setRate()
	case "pIQT":
		v.id = "tqi"
		v.setRate()
	case "MADk":
		v.id = "mad"
		f.Skip(6)
		v.num, v.den = uint32(f.Uint16(little)), 1000
	case "MVhd":
		return e.readVP6(v)
	case "AVhd":
		if err := e.readVP6(&e.alpha); err != nil {
			return err
		}
		if v.id == "vp6" && e.mergeAlpha {
			v.id, e.alpha.id = eaVP6A, ""
		}
	}
	return nil
}

// readVP6 reads the number of frames and the frame rate.
//
// Parameters:
//   - v: receives the results.
func (e *electronicArts) readVP6(v *eaVideo) error {
	e.Skip(8)
	v.frames = int64(e.int32())
	e.Skip(4)
	v.den, v.num = e.Uint32(little), e.Uint32(little)
	if int32(v.den) <= 0 || int32(v.num) <= 0 {
		return fmt.Errorf("the frame rate %d/%d is not correct: %w", v.den, v.num, avutil.ErrInvalidData)
	}
	v.id = "vp6"
	return nil
}

// readEACS reads the audio header of old files.
func (e *electronicArts) readEACS() {
	a := &e.audio
	a.rate, a.bytes, a.channels = int(int32(e.size())), int(e.Byte()), int(e.Byte())
	compression := e.Byte()
	e.Skip(13)
	switch {
	case compression == 0 && a.bytes == 1:
		a.id = "pcm_s8"
	case compression == 0 && a.bytes == 2:
		a.id = pcm16
	case compression == 1:
		a.id, a.bytes = "pcm_mulaw", 1
	case compression == 2:
		a.id = eaEACS
	case compression > 2:
		e.in.Warn(fmt.Sprintf("the audio compression %d is not supported", compression))
	}
}

// These are the elements of the audio header of new files.
const (
	eaRate        = 0x1B // The number of frames in one second.
	eaStart       = 0xFD // The start of the elements of the audio.
	eaEnd         = 0xFF
	eaRevision    = 0x80
	eaChannels    = 0x82
	eaCompression = 0x83
	eaSampleRate  = 0x84
	eaAudioEnd    = 0x8A
	eaRevision2   = 0xA0
)

// readElements reads the audio header of new files. It is a list of elements with a number and a value.
func (e *electronicArts) readElements() {
	value := func() (value uint32) {
		for range e.Byte() {
			value = value<<8 | uint32(e.Byte())
		}
		return value
	}
	// The value of an element is -1 if the header does not have the element.
	compression, revision, revision2 := -1, -1, -1
	a := &e.audio
	a.bytes, a.rate, a.channels = 2, -1, 1
	for audio := false; !e.EOF(); {
		element := e.Byte()
		if element == eaEnd {
			break
		}
		if !audio && element == eaStart {
			audio = true
			continue
		}
		number := value()
		signed := int(int32(number))
		if !audio {
			if element == eaRate {
				e.video.num, e.video.den = 1, number
			}
			continue
		}
		switch element {
		case eaRevision:
			revision = signed
		case eaChannels:
			a.channels = signed
		case eaCompression:
			compression = signed
		case eaSampleRate:
			a.rate = signed
		case eaRevision2:
			revision2 = signed
		case eaAudioEnd:
			audio = false
		}
	}
	id, known := eaCodec(a.id, compression, revision, revision2)
	if a.id = id; !known {
		e.in.Warn(fmt.Sprintf("the audio with the compression %d and the revisions %d and %d is not supported", compression, revision, revision2))
		return
	}
	if a.id == "" && a.platform == 1 {
		a.id = eaPSX
	}
	if a.rate == -1 {
		if a.rate = 22050; revision == 3 {
			a.rate = 48000
		}
	}
}

// eaCodec returns the codec for the values in the audio header. The second result is false if the values are not known.
//
// Parameters:
//   - id: the codec if the values do not give one.
//   - compression, revision, revision2: the values, or -1.
func eaCodec(id avcodec.ID, compression, revision, revision2 int) (avcodec.ID, bool) {
	switch compression {
	case 0:
		return pcm16, true
	case 7:
		return eaADPCM, true
	case -1:
	default:
		return id, false
	}
	switch revision {
	case 1:
		id = eaR1
	case 2:
		id = eaR2
	case 3:
		id = eaR3
	case -1:
	default:
		return id, false
	}
	switch revision2 {
	case 8:
		return eaPlanar, true
	case 10:
		switch revision {
		case -1, 2:
			return eaR1, true
		case 3:
			return eaR2, true
		}
		return id, false
	case 15, 16:
		return avcodec.MP3, true
	case -1:
		return id, true
	}
	return "", false
}

func (e *electronicArts) readPacket(p *avcodec.Packet) error {
	partial := false // The next chunk also belongs to the packet.
	key := false
	for {
		mark := e.Tag()
		if e.EOF() {
			return io.EOF
		}
		size := int64(e.size()) - eaChunkAt
		if size < 0 {
			return fmt.Errorf("a chunk has less than 8 bytes: %w", avutil.ErrInvalidData)
		}
		var err error
		before := int64(0) // The number of bytes before the chunk data that the packet also contains.
		switch mark {
		case "1SNh", "1SNd", "SCDl", "SNDC", "SDEN":
			if mark == "1SNh" { // The header of the audio is in the same chunk.
				const header = 32
				if size < header {
					return fmt.Errorf("the audio header is not complete: %w", avutil.ErrInvalidData)
				}
				e.Skip(header)
				size -= header
			}
			if partial && e.audio.id != "" {
				p.Release()
				partial = false
			}
			found, err := e.readAudio(p, size)
			if found && !partial || err != nil {
				return err
			}
			continue
		case "\x00\x00\x00\x00", "1SNe", "SCEl", "SEND", "SEEN":
			if err := e.findNextPart(); err != nil && !partial {
				return err
			}
			if !partial {
				return avformat.ErrAgain
			}
			continue
		case "MVIh", "kVGT", "pQGT", "TGQs", "MADk":
			key, before = true, eaChunkAt
		case "MVIf", "fVGT", "MADm", "MADe":
			before = eaChunkAt
		case "mTCD":
			const header = 8
			if size < header {
				return fmt.Errorf("a picture is not complete: %w", avutil.ErrInvalidData)
			}
			e.Skip(header)
			size -= header
		case "MV0K", "AV0K", "MPCh", "pIQT":
			key = true
		case "MV0F", "AV0F":
		default:
			e.Skip(size)
			continue
		}
		e.Skip(-before)
		if size += before; size == 0 {
			continue
		}
		if size > math.MaxInt32-3 {
			return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		merged := e.video.id == eaVP6A && (mark == "MV0F" || mark == "MV0K")
		switch {
		case partial:
			err = e.AppendPacket(p, int(size))
		case merged: // The packet starts with the size of the picture. The transparency comes after the picture.
			e.Skip(-3)
			if err = e.ReadPacket(p, int(size)+3); err == nil {
				copy(p.Data, []byte{byte(size >> 16), byte(size >> 8), byte(size)})
			}
		default:
			err = e.ReadPacket(p, int(size))
		}
		if err != nil {
			return err
		}
		if p.Stream = e.video.stream; e.alpha.id != "" && (mark == "AV0K" || mark == "AV0F") {
			p.Stream = e.alpha.stream
		}
		p.Key = p.Key || key
		if partial = merged || mark == "MVIh"; !partial {
			return nil
		}
	}
}

// readAudio reads an audio packet. The first result is false if the chunk contains no audio.
//
// Parameters:
//   - p: receives the packet.
//   - size: the size of the chunk.
func (e *electronicArts) readAudio(p *avcodec.Packet, size int64) (found bool, err error) {
	a := &e.audio
	samples := int64(0)
	header := map[avcodec.ID]int64{eaPlanar: 12, avcodec.MP3: 12, eaPSX: 8}[a.id]
	switch {
	case a.id == "":
		e.Skip(size)
		return false, nil
	case size < header:
		return false, fmt.Errorf("an audio packet is not complete: %w", avutil.ErrInvalidData)
	case header == 12:
		samples = int64(e.int32())
		e.Skip(8)
	case header == 8:
		e.Skip(8)
	}
	if size -= header; size == 0 {
		return false, nil
	}
	if err := e.ReadPacket(p, int(int32(size))); err != nil {
		return false, err
	}
	p.Stream = a.stream
	switch a.id {
	case eaADPCM, eaR1, eaR2, eaR3, eaEACS:
		if len(p.Data) < 4 {
			return false, fmt.Errorf("an audio packet is too short: %w", avutil.ErrInvalidData)
		}
		if a.id == eaR3 {
			p.Duration = int64(big.Uint32(p.Data))
		} else {
			p.Duration = int64(little.Uint32(p.Data))
		}
	case eaSEAD:
		p.Duration = int64(len(p.Data) * 2 / a.channels)
	case eaPlanar, avcodec.MP3:
		p.Duration = samples
	case eaPSX:
		p.Duration = size / int64(16*a.channels) * 28
	default:
		p.Duration = size / int64(a.bytes*a.channels)
	}
	return true, nil
}

// findNextPart goes to the next audio header. A file can have more than one part.
func (e *electronicArts) findNextPart() error {
	for !e.EOF() {
		switch e.Tag() {
		case "1SNh", "SCHl", "SEAD", "SHEN":
			return e.Skip(-4)
		}
	}
	return io.EOF
}

// openCdata reads the header of an audio file with the extension "cdata".
func openCdata(f *file) error {
	const (
		block   = 76   // The size of a block for one channel.
		hasMore = 0x20 // The header has 4 more bytes.
	)
	var layout avutil.ChannelLayout
	switch header := f.Big16(); header {
	case 0x0400:
		layout.Channels = 1
	case 0x0404:
		layout.Channels = 2
	case 0x040C:
		layout, _ = avutil.ParseLayout("quad")
	case 0x0414:
		layout, _ = avutil.ParseLayout("5.1")
	default:
		return fmt.Errorf("the header %#04x is not known: %w", header, avutil.ErrInvalidData)
	}
	rate, rest := int(f.Big16()), int64(11)
	if f.Byte()&hasMore != 0 {
		rest += 4
	}
	f.Skip(rest)
	f.addAudio("adpcm_ea_xas", rate, 1, 0).Layout = layout
	blocks := int64(0)
	f.read = func(p *avcodec.Packet) error {
		if err := f.ReadPacket(p, block*layout.Channels); err != nil {
			return err
		}
		p.PTS = blocks
		blocks++
		return nil
	}
	return nil
}
