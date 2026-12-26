// Theora and VP8 in Ogg files
// Copyright (C) 2005  Matthieu CASTET, Alex Beregszaszi
// Copyright (C) 2013 James Almer (VP8; the license of this part is the GNU Lesser General Public License, version 2.1 or later)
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

// Ported to Go from libavformat/oggparsetheora.c and libavformat/oggparsevp8.c in FFmpeg 9.1.

package ogg

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// theora is the format of Theora streams.
type theora struct {
	base
	version uint32
	shift   int // The number of bits for the distance from the last key frame in the time of a page.
}

// header implements mapping.
func (t *theora) header(packet []byte) (bool, error) {
	if len(packet) == 0 || packet[0]&0x80 == 0 {
		return false, nil
	}
	switch kind := packet[0]; {
	case kind == 0x80:
		if err := t.readFormat(packet); err != nil {
			return false, err
		}
	case kind > 0x82 || t.version == 0:
		return false, invalid("the type of a Theora header")
	case kind == 0x81 && len(packet) >= 7:
		_ = t.readComments(packet[7:]) // Damaged metadata does not stop the program.
	}
	s := t.o
	s.Extradata = binary.BigEndian.AppendUint16(s.Extradata, uint16(len(packet)))
	s.Extradata = append(s.Extradata, packet...)
	return true, nil
}

// readFormat reads the first header.
//
// Parameters:
//   - packet: the header.
func (t *theora) readFormat(packet []byte) error {
	s := t.o
	r := bitio.NewReader(packet)
	r.Skip(7 * 8) // The type and the name.
	if t.version = r.Bits(24); t.version < 0x030100 {
		return fmt.Errorf("version %x of Theora: %w", t.version, avutil.ErrUnsupported)
	}
	s.Width, s.Height = int(r.Bits(16))<<4, int(r.Bits(16))<<4
	if t.version >= 0x030400 {
		r.Skip(100)
	}
	if t.version >= 0x030200 {
		width, height := int(r.Bits(24)), int(r.Bits(24))
		if width <= s.Width && width > s.Width-16 && height <= s.Height && height > s.Height-16 {
			s.Width, s.Height = width, height
		}
		r.Skip(16)
	}
	den, num := int64(int32(r.Bits(32))), int64(int32(r.Bits(32)))
	if num <= 0 || den <= 0 {
		s.d.in.Warn("the frame rate of the Theora stream is not correct; the program uses 25 frames in one second")
		num, den = 1, 25
	}
	s.SetTimeBase(64, num, den)
	s.Aspect = avutil.Rational{Num: int(r.Bits(24)), Den: int(r.Bits(24))}
	if t.version >= 0x030200 {
		r.Skip(38)
	}
	if t.version >= 0x304000 {
		r.Skip(2)
	}
	t.shift = int(r.Bits(5))
	s.Type, s.ID, s.Parsing = avcodec.Video, avcodec.Theora, avformat.ParseHeaders
	return nil
}

// times implements mapping.
func (t *theora) times(granule uint64) (uint64, int64) {
	key, distance := granule>>t.shift, granule&(1<<t.shift-1)
	if t.version < 0x030201 {
		key++
	}
	if distance == 0 {
		t.o.key = true
	}
	return key + distance, int64(key + distance)
}

// data implements mapping.
func (t *theora) data(packet []byte) (bool, error) {
	o := t.o
	if t.atUnknownTime() {
		frames := int64(1)
		for range o.followingPackets() {
			frames++
		}
		if _, time := t.times(o.granule); time != avutil.NoTimestamp {
			o.pts = max(time, math.MinInt64+frames) - frames
		} else {
			o.pts = time
		}
		o.dts = o.pts
		t.setStart(o.pts)
	}
	if len(packet) > 0 {
		o.duration = 1
	}
	return false, nil
}

// vp8 is the format of VP8 streams.
type vp8 struct{ base }

// header implements mapping.
func (v *vp8) header(packet []byte) (bool, error) {
	if len(packet) < 7 || packet[0] != 0x4F {
		return false, nil
	}
	switch packet[5] {
	case 1:
		if len(packet) < vp8HeaderSize || packet[6] != 1 {
			return false, invalid("the VP8 header")
		}
		s := v.o
		number := func(at int) int { return int(binary.BigEndian.Uint32(packet[at:])) }
		s.Width, s.Height = number(6)&0xFFFF, number(8)&0xFFFF
		s.Aspect = avutil.Rational{Num: number(11) & 0xFFFFFF, Den: number(14) & 0xFFFFFF}
		s.SetTimeBase(64, int64(int32(number(22))), int64(int32(number(18))))
		s.Type, s.ID, s.Parsing = avcodec.Video, avcodec.VP8, avformat.ParseHeaders
	case 2:
		if packet[6] != 0x20 {
			return false, invalid("the VP8 metadata")
		}
		_ = v.readComments(packet[7:]) // Damaged metadata does not stop the program.
	default:
		return false, invalid("the type of a VP8 header")
	}
	return true, nil
}

// vp8HeaderSize is the size of the first header.
const vp8HeaderSize = 26

// times implements mapping.
func (v *vp8) times(granule uint64) (uint64, int64) {
	pts := granule >> 32
	if granule>>30&3 == 0 {
		pts-- // The frame is not visible, thus the time belongs to the visible frame after it.
	}
	if granule>>3&0x07FFFFFF == 0 {
		v.o.key = true
	}
	return pts, int64(pts)
}

// vp8Visible returns 1 if a frame is visible, or 0.
//
// Parameters:
//   - frame: the frame.
func vp8Visible(frame []byte) int64 {
	if len(frame) == 0 {
		return 0
	}
	return int64(frame[0] >> 4 & 1)
}

// data implements mapping.
func (v *vp8) data(packet []byte) (bool, error) {
	o := v.o
	if v.atUnknownTime() {
		duration := vp8Visible(packet)
		for next := range o.followingPackets() {
			duration += vp8Visible(next)
		}
		_, time := v.times(o.granule)
		o.pts, o.dts = time-duration, time-duration
		v.setStart(o.pts)
	}
	o.duration = vp8Visible(packet)
	return false, nil
}
