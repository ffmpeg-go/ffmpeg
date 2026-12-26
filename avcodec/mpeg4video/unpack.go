// Bitstream filter mpeg4_unpack_bframes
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

// Ported to Go from libavcodec/bsf/mpeg4_unpack_bframes.c in FFmpeg 9.1.

package mpeg4video

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "mpeg4_unpack_bframes", Codecs: []avcodec.ID{avcodec.MPEG4}, New: newUnpacker,
	})
}

// contents describes the units of a packet.
type contents struct {
	packed   int // The position of the letter "p" that shows packed pictures. It is negative if there is no such letter.
	pictures int
	second   int // The position of the second picture.
}

// scan finds the pictures in a packet, and the text that tells if there are several pictures in one packet.
//
// Parameters:
//   - data: the packet or the extradata.
func scan(data []byte) contents {
	const mostText = 256
	c := contents{packed: -1}
	for position, kind := range nal.StartCodes(data) {
		switch 1<<8 | uint32(kind) {
		case codeUserData:
			start := position + 4
			if i := bytes.Index(data[start:min(start+mostText, len(data))], []byte("p\x00")); i >= 0 {
				c.packed = start + i
			}
		case codePicture:
			if c.pictures++; c.pictures == 2 {
				c.second = position
			}
		}
	}
	return c
}

// unpacker moves the second picture of a packet to the next packet, which has no picture of its own. DivX writes such packets.
type unpacker struct {
	waiting []byte // The second picture of an earlier packet. It is nil if there is none.
	warn    func(string)
}

// newUnpacker makes the filter mpeg4_unpack_bframes.
//
// Parameters:
//   - format: refer to [avcodec.BitstreamFilterDescriptor].
func newUnpacker(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
	if i := scan(format.Extradata).packed; i >= 0 {
		format.Extradata = slices.Clone(format.Extradata)
		format.Extradata[i] = 0
	}
	u := &unpacker{warn: format.Warn}
	return u, nil
}

// Flush implements [avcodec.Flusher].
func (u *unpacker) Flush() { u.waiting = nil }

// Filter implements [avcodec.BitstreamFilter].
func (u *unpacker) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	const mostEmpty = 19 // The largest size of a picture without contents.
	if p == nil {
		return nil
	}
	c := scan(p.Data)
	if c.pictures > 2 {
		u.warn(fmt.Sprintf("Found %d VOP headers in one packet, only unpacking one.", c.pictures))
	}
	switch {
	case c.pictures >= 2:
		if u.waiting != nil {
			u.warn("Missing one N-VOP packet, discarding one B-frame.")
		}
		u.waiting = slices.Clone(p.Data[c.second:])
		p.Data = p.Data[:c.second]
	case c.pictures == 1 && u.waiting != nil:
		data := u.waiting
		u.waiting = nil
		if len(p.Data) > mostEmpty {
			u.waiting = slices.Clone(p.Data) // The packet has a real picture, which must also wait.
		}
		p.SetBuffer(nil, data)
	case c.packed >= 0:
		data := slices.Clone(p.Data)
		data[c.packed] = 0
		p.SetBuffer(nil, data)
	}
	return emit(p)
}
