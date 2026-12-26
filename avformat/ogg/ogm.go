// OGM files
// Copyright (C) 2005  Michael Ahlberg, Måns Rullgård
//
// Permission is hereby granted, free of charge, to any person
// obtaining a copy of this software and associated documentation
// files (the "Software"), to deal in the Software without
// restriction, including without limitation the rights to use, copy,
// modify, merge, publish, distribute, sublicense, and/or sell copies
// of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be
// included in all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND,
// EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
// MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND
// NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT
// HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY,
// WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER
// DEALINGS IN THE SOFTWARE.

// Ported to Go from libavformat/oggparseogm.c in FFmpeg 9.1.

package ogg

import (
	"encoding/binary"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// ogmUnits is the number of units of time in one second.
const ogmUnits = 10000000

// ogm is the format of the streams in an OGM file. It permits the codecs of AVI files.
type ogm struct{ base }

// newOGM makes the mapping for a stream.
//
// Parameters:
//   - o: the stream.
func newOGM(o *logical) mapping { return &ogm{base{o}} }

// header implements mapping.
func (m *ogm) header(packet []byte) (bool, error) {
	if len(packet) == 0 || packet[0]&1 == 0 {
		return false, nil
	}
	switch packet[0] {
	case 1:
		return true, m.readFormat(packet)
	case 3:
		if len(packet) > 8 {
			_ = m.readComments(packet[7 : len(packet)-1]) // Damaged metadata does not stop the program.
		}
	}
	return true, nil
}

// readFormat reads the first header.
//
// Parameters:
//   - packet: the header.
func (m *ogm) readFormat(packet []byte) error {
	s := m.o
	r := avformat.NewMemoryReader(packet)
	le := binary.LittleEndian
	r.Skip(1)
	kind := r.Peek(1)
	r.Skip(8)
	switch {
	case string(kind) == "v":
		s.Type, s.Tag = avcodec.Video, r.Uint32(le)
		if s.ID = avformat.CodecFor(riff.VideoTags, s.Tag); s.ID == avcodec.MPEG4 {
			s.Parsing = avformat.ParseHeaders
		}
	case string(kind) == "t":
		s.Type, s.ID = avcodec.Subtitle, "text"
		r.Skip(4)
	default:
		// The code of the codec is a hexadecimal number in letters.
		text, _, _ := strings.Cut(r.Tag(), "\x00")
		tag, _ := strconv.ParseUint(text, 16, 32)
		s.Type, s.ID = avcodec.Audio, avformat.CodecFor(riff.AudioTags, uint32(tag))
		if s.ID != avcodec.AAC {
			s.Parsing = avformat.ParseFull
		}
	}
	size := min(int64(r.Uint32(le)), int64(len(packet)))
	unit, samples := r.Uint64(le), r.Uint64(le)
	if unit == 0 || samples == 0 {
		return invalid("the unit of the times")
	}
	r.Skip(4 + 8) // The usual size, the size of the buffer and the number of bits for each sample.
	if s.Type == avcodec.Video {
		s.Width, s.Height = int(int32(r.Uint32(le))), int(int32(r.Uint32(le)))
		s.SetTimeBase(64, int64(unit), int64(samples*ogmUnits))
	} else {
		s.Layout = avutil.ChannelLayout{Channels: int(r.Uint16(le))}
		r.Skip(2) // The size of a block.
		s.BitRate = int64(r.Uint32(le)) * 8
		s.SampleRate = int(int32(samples * ogmUnits / unit))
		s.SetTimeBase(64, 1, int64(s.SampleRate))
		if size >= 56 && s.ID == avcodec.AAC {
			r.Skip(4)
			size -= 4
		}
		if size -= 52; size > 0 {
			if s.Extradata = make([]byte, size); r.Read(s.Extradata) < len(s.Extradata) {
				return invalid("the size of the header")
			}
		}
	}
	s.Changed()
	return nil
}

// data implements mapping. The packet starts with flags and its duration.
func (m *ogm) data(packet []byte) (bool, error) {
	o := m.o
	if len(packet) == 0 {
		return false, invalid("an empty packet")
	}
	flags := packet[0]
	if flags&8 != 0 {
		o.key = true
	}
	size := int(flags&2<<1 | flags>>6&3)
	if len(packet) < size+1 {
		return false, invalid("the start of a packet")
	}
	var duration uint32
	for i, b := range packet[1:][:size] {
		if i < 4 {
			duration |= uint32(b) << (8 * i)
		}
	}
	o.duration = int64(duration)
	o.start, o.size = o.start+size+1, o.size-size-1
	return false, nil
}

// oldOGM is the first version of the format. Its headers are structures of DirectShow.
type oldOGM struct{ ogm }

// header implements mapping.
func (m *oldOGM) header(packet []byte) (bool, error) {
	if len(packet) == 0 || packet[0]&1 == 0 {
		return false, nil
	}
	if packet[0] != 1 {
		return true, nil
	}
	if len(packet) < 100 {
		return false, invalid("the size of the header")
	}
	s := m.o
	number := func(at int) uint32 { return binary.LittleEndian.Uint32(packet[at:]) }
	switch number(96) {
	case 0x05589F80:
		if len(packet) < 184 {
			return false, invalid("the size of the header")
		}
		s.Type, s.ID = avcodec.Video, avformat.CodecFor(riff.VideoTags, number(68))
		s.SetTimeBase(64, int64(binary.LittleEndian.Uint64(packet[164:])), ogmUnits)
		s.Width, s.Height = int(int32(number(176))), int(int32(number(180)))
	case 0x05589F81:
		if len(packet) < 136 {
			return false, invalid("the size of the header")
		}
		s.Type, s.ID = avcodec.Audio, avformat.CodecFor(riff.AudioTags, number(124)&0xFFFF)
		s.Layout = avutil.ChannelLayout{Channels: int(number(124) >> 16)}
		s.SampleRate, s.BitRate = int(int32(number(128))), int64(number(132))*8
	}
	return true, nil
}
