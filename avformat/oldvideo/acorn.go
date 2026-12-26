// The videos of Acorn computers
// Copyright (c) 2007 Christian Ohm
// Copyright (c) 2008 Eli Friedman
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

// Ported to Go from libavformat/rpl.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rpl", LongName: "RPL / ARMovie"},
	}, isMark("ARMovie\x0A"), openRPL)
}

// rpl reads RPL files. The header has 21 lines of text. A chunk has pictures and then audio.
type rpl struct {
	*file
	isDamaged bool  // A line is not correct.
	perChunk  int64 // The number of pictures in a chunk.

	chunk  int // The number of the chunk.
	stream int // The next stream in the chunk.
	frame  int // The next picture in the chunk.
}

// rplSeveral is the code of the codec Escape 124. The chunks of this codec have more than one picture.
const rplSeveral = 124

// line reads a line of text.
func (r *rpl) line() string {
	const most = 255
	var text []byte
	for len(text) < most {
		b := r.Byte()
		if b == 0 {
			break
		}
		if b == '\n' {
			r.isDamaged = r.isDamaged || r.EOF()
			return string(text)
		}
		text = append(text, b)
	}
	r.isDamaged = true
	return string(text)
}

// skipLines reads lines that the program does not use.
//
// Parameters:
//   - count: the number of lines.
func (r *rpl) skipLines(count int) {
	for range count {
		r.line()
	}
}

// parse converts the first digits of a text. It also returns the text after the number.
//
// Parameters:
//   - text: the text.
func (r *rpl) parse(text string) (value int64, rest string) {
	result := uint64(0)
	i := 0
	for ; i < len(text) && text[i] >= '0' && text[i] <= '9'; i++ {
		r.isDamaged = r.isDamaged || result > (math.MaxInt32-9)/10
		result = 10*result + uint64(text[i]-'0')
	}
	return int64(int32(result)), text[i:]
}

// number reads a line that starts with a number.
func (r *rpl) number() int64 {
	value, _ := r.parse(r.line())
	return value
}

// frameRate reads a line with the number of frames in one second. The number can have a decimal point.
func (r *rpl) frameRate() avutil.Rational {
	num, rest := r.parse(r.line())
	den := int64(1)
	for _, digit := range []byte(strings.TrimPrefix(rest, ".")) {
		if digit < '0' || digit > '9' || num > (math.MaxInt64-9)/10 || den > math.MaxInt64/10 {
			break
		}
		num, den = 10*num+int64(digit-'0'), 10*den
	}
	r.isDamaged = r.isDamaged || num == 0
	rate, _ := avutil.Reduce(num, den, math.MaxInt32)
	return rate
}

func openRPL(f *file) error {
	r := &rpl{file: f}
	f.read = r.readPacket
	r.skipLines(1)
	for _, key := range []string{"title", "copyright", "author"} {
		f.in.Metadata.Set(key, r.line())
	}
	video := r.readVideoFormat()
	rate := r.frameRate()
	if video != nil {
		video.SetTimeBase(32, int64(rate.Den), int64(rate.Num))
	}
	audio, err := r.readAudioFormat()
	if err != nil {
		return err
	}
	if len(f.in.Streams) == 0 {
		return fmt.Errorf("the file has no streams: %w", avutil.ErrInvalidData)
	}
	r.perChunk = r.number()
	if video != nil && r.perChunk > 1 && video.Tag != rplSeveral {
		f.in.Warn("the program cannot divide the chunks into pictures for this codec")
	}
	chunks := r.number() + 1 // The file has the number of the last chunk.
	if chunks > math.MaxInt32 {
		return fmt.Errorf("the file has %d chunks: %w", chunks, avutil.ErrInvalidData)
	}
	r.skipLines(2)
	index := r.number()
	r.skipLines(2)
	if video != nil {
		r.skipLines(1)
		video.Duration = chunks * r.perChunk
	}
	f.SeekTo(index)
	return r.readIndex(chunks, video, audio)
}

// readVideoFormat reads the lines for the pictures. The result is nil if the file has no pictures.
func (r *rpl) readVideoFormat() *avformat.Stream {
	code := r.number()
	if code == 0 {
		r.skipLines(3)
		return nil
	}
	width, height, bits := r.number(), r.number(), r.number()
	s := r.addVideo(avcodec.None, int(width), int(height), 0, 0)
	s.Tag, s.BitsPerCodedSample = uint32(code), int(bits)
	switch code {
	case rplSeveral:
		s.ID, s.BitsPerCodedSample = "escape124", 16 // The number in the header is not always correct.
	case 130:
		s.ID = "escape130"
	default:
		r.in.Warn(fmt.Sprintf("the video format %d is not supported", code))
	}
	return s
}

// readAudioFormat reads the lines for the audio. The result is nil if the file has no audio.
func (r *rpl) readAudioFormat() (*avformat.Stream, error) {
	code, name := r.parse(r.line())
	if code == 0 {
		r.skipLines(3)
		return nil, nil
	}
	rate, channels := r.number(), r.number()
	bits, kind := r.parse(r.line())
	if bits == 0 {
		bits = 4 // This is the size for ADPCM.
	}
	if rate < 0 || channels <= 0 || rate*channels > math.MaxInt64/bits {
		return nil, fmt.Errorf("the audio has %d Hz and %d channels: %w", rate, channels, avutil.ErrInvalidData)
	}
	s := r.addAudio(rplAudioCodec(code, bits, strings.ToLower(name), strings.ToLower(kind)), int(rate), 1, int(bits))
	if s.ID == avcodec.None {
		r.in.Warn(fmt.Sprintf("the audio format %d (%s) is not supported", code, name))
	}
	s.Tag, s.Layout, s.BitRate = uint32(code), avutil.ChannelLayout{Channels: int(channels)}, rate*channels*bits
	s.TimeBase = avutil.Rational{Num: 1, Den: 90000}
	s.SetTimeBase(32, 1, int64(uint32(s.BitRate)))
	return s, nil
}

// rplAudioCodec returns the codec of the audio.
//
// Parameters:
//   - code: the number of the format.
//   - bits: the size of a sample.
//   - name: the text after the number of the format, in small letters.
//   - kind: the text after the size of a sample, in small letters.
func rplAudioCodec(code, bits int64, name, kind string) avcodec.ID {
	const pcm, acorn, escape = 1, 2, 101
	switch {
	case code == pcm && bits == 16:
		return pcm16
	case code == pcm && bits == 8 && strings.Contains(kind, "unsigned"), code == escape && bits == 8:
		return pcm8
	case code == pcm && bits == 8 && strings.Contains(kind, "linear"):
		return "pcm_s8"
	case code == pcm && bits == 8:
		return "pcm_vidc"
	case code == acorn && strings.Contains(name, "adpcm"):
		return "adpcm_ima_acorn"
	case code == escape && bits == 4:
		return "adpcm_ima_escape"
	}
	return avcodec.None
}

// rplEntry matches a line of the index: the position, the size of the pictures, and the size of the audio.
var rplEntry = regexp.MustCompile(`^\s*([+-]?\d+)\s*,\s*([+-]?\d+)\s*;\s*([+-]?\d+)`)

// readIndex reads the index of the chunks.
//
// Parameters:
//   - chunks: the number of chunks.
//   - video, audio: the streams. They are nil if the file does not have them.
func (r *rpl) readIndex(chunks int64, video, audio *avformat.Stream) error {
	total := int64(0) // The size of the audio in bits.
	for i := int64(0); i < chunks && !r.isDamaged; i++ {
		fields := rplEntry.FindStringSubmatch(r.line())
		if fields == nil || r.isDamaged {
			r.isDamaged = true
			break
		}
		position, _ := strconv.ParseInt(fields[1], 10, 64)
		pictures, _ := strconv.ParseInt(fields[2], 10, 64)
		sound, _ := strconv.ParseInt(fields[3], 10, 64)
		if pictures < 0 || position > math.MaxInt64-pictures || uint64(total/8)+uint64(sound) >= math.MaxInt64/8 {
			return fmt.Errorf("the entry %q of the index is not correct: %w", fields[0], avutil.ErrInvalidData)
		}
		if video != nil {
			time := int64(uint32(i * r.perChunk))
			video.AddEntry(avformat.IndexEntry{Position: position, Time: time, Size: int(pictures), Distance: int(r.perChunk)})
		}
		if audio != nil {
			audio.AddEntry(avformat.IndexEntry{Position: position + pictures, Time: total, Size: int(sound), Distance: int(int32(sound * 8))})
		}
		total += sound * 8
	}
	if r.isDamaged {
		return fmt.Errorf("the header or the index is not correct: %w", avutil.ErrInvalidData)
	}
	return nil
}

func (r *rpl) readPacket(p *avcodec.Packet) error {
	if r.stream == len(r.in.Streams) {
		r.chunk++
		r.stream = 0
	}
	s := r.in.Streams[r.stream]
	if r.chunk >= len(s.Entries) {
		return io.EOF
	}
	entry := s.Entries[r.chunk]
	if r.frame == 0 {
		if err := r.SeekTo(entry.Position); err != nil {
			return err
		}
	}
	size, isSeveral := entry.Size, s.Type == avcodec.Video && s.Tag == rplSeveral
	if isSeveral { // Each picture starts with its flags and its size.
		r.Uint32(little)
		if size = int(r.Uint32(little)); size == 0 || r.EOF() {
			return fmt.Errorf("a picture has no size: %w", avutil.ErrInvalidData)
		}
		r.Skip(-8)
	}
	if err := r.ReadPacket(p, size); err != nil {
		return err
	}
	if len(p.Data) != size {
		return fmt.Errorf("a packet is not complete: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.PTS = s.Index, entry.Time
	switch {
	case isSeveral:
		p.PTS, p.Duration = entry.Time+int64(r.frame), 1
		if r.frame++; int64(r.frame) == r.perChunk {
			r.frame = 0
			r.stream++
		}
	case s.Type == avcodec.Video:
		p.Duration = r.perChunk
		r.stream++
	default:
		p.Duration = int64(size) * 8
		r.stream++
	}
	p.Key = r.chunk == 0 && r.frame == 0
	return nil
}
