// Opus in Ogg files
// Copyright (c) 2012 Nicolas George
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

// Ported to Go from libavformat/oggparseopus.c in FFmpeg 9.1.

package ogg

import (
	"bytes"
	"encoding/binary"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

const (
	opusRate       = 48000 // The times always use this sample rate.
	opusPreroll    = opusRate * 80 / 1000
	opusHeaderSize = 19
	opusTagsMagic  = "OpusTags"
)

// opus is the format of Opus streams.
type opus struct {
	base
	needComments bool  // The next header contains the metadata.
	delay        int64 // The number of samples that the encoder added at the start.
	time         int64 // The time of the next packet.
}

// readFormat reads the first header.
//
// Parameters:
//   - header: the header.
func (u *opus) readFormat(header []byte) error {
	if len(header) < opusHeaderSize || header[8]&0xF0 != 0 {
		return invalid("the Opus header")
	}
	s := u.o
	s.Type, s.ID = avcodec.Audio, avcodec.Opus
	if err := u.setChannels(int(header[9])); err != nil {
		return err
	}
	padding := int(binary.LittleEndian.Uint16(header[10:]))
	u.delay = int64(padding)
	s.InitialPadding, s.trimStart = padding, padding
	s.Extradata, s.SampleRate, s.SeekPreroll = bytes.Clone(header), opusRate, opusPreroll
	s.SetTimeBase(64, 1, opusRate)
	u.needComments = true
	return nil
}

// header implements mapping.
func (u *opus) header(packet []byte) (bool, error) {
	if u.o.flags&flagFirst != 0 {
		return true, u.readFormat(packet)
	}
	if !u.needComments {
		return false, nil
	}
	if !bytes.HasPrefix(packet, []byte(opusTagsMagic)) {
		return false, invalid("the second Opus header")
	}
	_ = u.readComments(packet[len(opusTagsMagic):]) // Damaged metadata does not stop the program.
	u.needComments = false
	return true, nil
}

// opusDuration returns the number of samples in a packet. The second result is false if the packet is damaged.
//
// Parameters:
//   - packet: the packet.
func opusDuration(packet []byte) (samples int64, correct bool) {
	if len(packet) == 0 {
		return 0, false
	}
	mode, frames := packet[0]>>3, int64(1)
	switch {
	case mode < 12:
		samples = max(480, 960*int64(mode&3))
	case mode < 16:
		samples = 480 << (mode & 1)
	default:
		samples = 120 << (mode & 3)
	}
	switch packet[0] & 3 {
	case 1, 2:
		frames = 2
	case 3:
		if len(packet) < 2 {
			return 0, false
		}
		frames = int64(packet[1] & 0x3F)
	}
	return samples * frames, true
}

// data implements mapping.
func (u *opus) data(packet []byte) (bool, error) {
	o := u.o
	if len(packet) == 0 || o.granule > 1<<62 {
		return false, invalid("an Opus packet or its time")
	}
	if len(packet) > 8 {
		switch string(packet[:8]) {
		case "OpusHead":
			return true, u.readFormat(packet)
		case opusTagsMagic:
			if err := u.replaceComments(packet[8:]); err != nil {
				return false, err
			}
			u.needComments = false
			return true, nil
		}
	}
	samples, correct := opusDuration(packet)
	if u.atUnknownTime() {
		if !correct {
			o.corrupt = true
			return false, nil
		}
		total := samples
		for next := range o.followingPackets() {
			more, _ := opusDuration(next)
			total += more
		}
		o.pts = int64(o.granule) - total
		o.dts = o.pts
	}
	if !correct {
		return false, invalid("an Opus packet")
	}
	o.duration = samples
	if o.pts != avutil.NoTimestamp {
		if o.Start == avutil.NoTimestamp {
			o.Start = o.pts
		}
		o.pts -= u.delay
		o.dts, u.time = o.pts, o.pts
	}
	u.time += o.duration
	if o.flags&flagLast != 0 {
		if extra := min(u.time-int64(o.granule)+u.delay, o.duration); extra > 0 {
			o.duration = max(o.duration-extra, 1)
			o.trimEnd = int(extra)
		}
	}
	return false, nil
}
