// Vorbis in Ogg files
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

// Ported to Go from libavformat/oggparsevorbis.c in FFmpeg 9.1.

package ogg

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/vorbis"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avformat/replaygain"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// vorbisMapping is the format of Vorbis streams.
type vorbisMapping struct {
	base
	headers  [3][]byte // The headers at the start of the stream.
	complete bool      // The extradata contains the headers.
	timing   *vorbis.Timing

	next [3][]byte // The headers of the next part of the stream.

	firstPage    int64 // The position of the page with the first data, or -1.
	delay        int64 // The number of samples that the encoder added at the start.
	lastGranule  int64 // The time of the page before the present page.
	lastDuration int64 // The number of samples in the last page before the present packet.
}

// header implements mapping.
func (v *vorbisMapping) header(packet []byte) (bool, error) {
	v.firstPage = -1
	kind := byte(0)
	if len(packet) > 0 {
		kind = packet[0]
	}
	i := int(kind >> 1)
	missing := kind&1 == 0 || kind <= 5 && (i > 0 && v.headers[0] == nil || i > 1 && v.headers[1] == nil)
	switch {
	case missing && v.timing != nil:
		return false, nil
	case missing:
		return false, invalid("the order of the Vorbis headers")
	case kind > 5:
		return true, nil // An unknown type of header.
	case v.headers[i] != nil:
		return false, invalid("the number of the Vorbis headers")
	}
	v.headers[i] = bytes.Clone(packet)
	switch i {
	case 0:
		return true, v.readFormat(packet)
	case 1:
		if v.updateComments(packet) {
			if len(packet) > 10 {
				replaygain.FromMetadata(&v.o.Metadata).Export(&v.o.Parameters)
			}
			v.shortenComments()
		}
		return true, nil
	}
	if v.timing != nil || v.complete {
		return false, invalid("the number of the Vorbis headers")
	}
	extradata := xiph.Join(v.headers)
	v.headers, v.complete = [3][]byte{}, true
	timing, err := vorbis.NewTiming(extradata)
	if err != nil {
		return false, err
	}
	v.o.Extradata, v.timing = extradata, timing
	return true, nil
}

// readFormat reads the first header.
//
// Parameters:
//   - header: the header.
func (v *vorbisMapping) readFormat(header []byte) error {
	if len(header) != vorbis.HeaderSize {
		return invalid("the size of the Vorbis header")
	}
	number := func(at int) uint32 { return binary.LittleEndian.Uint32(header[at:]) }
	if number(7) != 0 {
		return invalid("the version of the Vorbis stream")
	}
	s := v.o
	if err := v.setChannels(int(header[11])); err != nil {
		return err
	}
	s.BitRate = int64(number(20))
	small, large := header[28]&15, header[28]>>4
	if small > large || small < 6 || large > 13 || header[29] != 1 {
		return invalid("the block size of the Vorbis stream")
	}
	s.Type, s.ID = avcodec.Audio, avcodec.Vorbis
	if rate := int(int32(number(12))); rate > 0 {
		if s.SampleRate != 0 && s.SampleRate != rate {
			return fmt.Errorf("a change of the sample rate: %w", avutil.ErrUnsupported)
		}
		s.SampleRate = rate
		s.SetTimeBase(64, 1, int64(rate))
	}
	return nil
}

// updateComments replaces the metadata of the stream. The result is false if the header is damaged.
//
// Parameters:
//   - header: the second header.
func (v *vorbisMapping) updateComments(header []byte) bool {
	// The type of the header is before the comments, and a bit is after them.
	return len(header) <= 8 || v.replaceComments(header[7:len(header)-1]) == nil
}

// shortenComments removes the metadata from the second header, because the stream has it and a decoder does not use it.
func (v *vorbisMapping) shortenComments() {
	header := v.headers[1]
	if len(header) <= 11 {
		return
	}
	size := 7 + 4 + int64(binary.LittleEndian.Uint32(header[7:])) + 4 + 1
	if size >= 16 && size < int64(len(header)) {
		header = header[:size:size]
		binary.LittleEndian.PutUint32(header[size-5:], 0)
		header[size-1] = 1
		v.headers[1] = header
	}
}

// data implements mapping.
func (v *vorbisMapping) data(packet []byte) (bool, error) {
	o := v.o
	if len(packet) == 0 || v.timing == nil {
		return false, invalid("a Vorbis packet")
	}
	// The position identifies the first page also if the program reads the start of the stream again.
	if v.firstPage < 0 {
		v.firstPage = o.pagePosition
	}
	first := o.startsPage && o.pagePosition == v.firstPage
	if first || o.startsPage && o.pts == avutil.NoTimestamp {
		v.timing.Reset()
	}
	if first {
		v.lastGranule = 0
	}
	samples, kind, err := v.timing.Duration(packet)
	if err != nil || kind == vorbis.Unknown {
		o.corrupt = true
		return false, nil
	}
	o.duration = int64(samples)
	if v.delay == 0 {
		v.delay = o.duration
	}
	v.setTimes(packet, first)
	v.trimEnd()
	if kind == vorbis.Audio {
		return false, nil
	}
	return true, v.nextHeader(kind, packet)
}

// setTimes calculates the times of the packet.
//
// Parameters:
//   - packet: the packet.
//   - first: true for the first packet of the stream.
func (v *vorbisMapping) setTimes(packet []byte, first bool) {
	o := v.o
	if first {
		// The decoder removes the samples that the encoder added.
		if o.pts != avutil.NoTimestamp {
			v.setStart(o.pts)
			o.pts -= v.delay
		}
		if o.dts != avutil.NoTimestamp {
			o.dts -= v.delay
		}
	} else if o.startsPage && o.pts == avutil.NoTimestamp && o.flags&flagLast == 0 && int64(o.granule) >= 0 {
		// This is the first packet after a seek.
		total := o.duration
		for next := range o.followingPackets() {
			if len(next) == 0 {
				continue
			}
			samples, kind, err := v.timing.Duration(next)
			if err != nil || kind == vorbis.Unknown {
				total = int64(o.granule)
				break
			}
			total += int64(samples)
		}
		_, _, _ = v.timing.Duration(packet) // The next packet comes after this one.
		o.pts = int64(o.granule) - total
		o.dts = o.pts
	}
	if o.granule == 0 && o.duration != 0 {
		// A damaged file can have the time zero on pages with data. Then the times are not reliable.
		o.pts, o.dts = avutil.NoTimestamp, avutil.NoTimestamp
	}
}

// trimEnd finds the number of samples after the end of the stream.
func (v *vorbisMapping) trimEnd() {
	o := v.o
	if o.flags&flagLast == 0 {
		v.lastGranule = int64(o.granule)
		return
	}
	if o.startsPage {
		v.lastDuration = 0
	}
	if o.next != o.count {
		v.lastDuration += o.duration
	} else if extra := v.lastDuration + o.duration - (int64(o.granule) - v.lastGranule); extra > 0 {
		o.trimEnd = int(int32(extra))
	}
}

// nextHeader records a header of the next part of the stream. After the last header, the next packet gets all headers.
//
// Parameters:
//   - kind: the type of the header.
//   - packet: the header.
func (v *vorbisMapping) nextHeader(kind vorbis.PacketKind, packet []byte) error {
	switch kind {
	case vorbis.Identification:
		if err := v.readFormat(packet); err != nil {
			return err
		}
	case vorbis.Comment:
		if !v.updateComments(packet) {
			return invalid("the metadata")
		}
	}
	v.next[kind-vorbis.Identification] = bytes.Clone(packet)
	if v.next[0] == nil || v.next[1] == nil || v.next[2] == nil {
		return nil
	}
	var extradata []byte
	for _, header := range v.next {
		extradata = binary.BigEndian.AppendUint16(extradata, uint16(len(header)))
		extradata = append(extradata, header...)
	}
	v.next = [3][]byte{}
	v.o.newExtradata = extradata
	timing, err := vorbis.NewTiming(extradata)
	if err != nil {
		return err
	}
	v.timing, v.firstPage = timing, -1
	return nil
}
