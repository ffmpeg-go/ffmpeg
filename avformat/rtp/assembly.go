// Frames from several RTP packets
// Copyright (c) 2002 Fabrice Bellard
// Copyright (c) 2009 Ronald S. Bultje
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

// Ported to Go from libavformat/rtpdec.c and libavformat/rtpdec_dv.c in FFmpeg 9.1.

package rtp

import "errors"

// These are errors that occur with many codecs.
var (
	errShort   = errors.New("the packet is too short")
	errNoStart = errors.New("the program received a part of a frame, but not its start")
	errTimes   = errors.New("the parts of a frame have different times")
	errSize    = errors.New("the size of the frame is not correct")
)

// assembly collects the parts of a frame.
type assembly struct {
	data []byte
	time uint32
	open bool // The first part arrived.
}

// start removes the old data, and starts a frame.
//
// Parameters:
//   - moment: the time of the frame.
//   - parts: the first data.
func (a *assembly) start(moment uint32, parts ...[]byte) {
	a.data, a.time, a.open = a.data[:0], moment, true
	for _, part := range parts {
		a.data = append(a.data, part...)
	}
}

// add adds a part to the open frame. The frame is lost if the time is different.
//
// Parameters:
//   - moment: the time of the part.
//   - part: the data.
func (a *assembly) add(moment uint32, part []byte) error {
	if !a.open {
		return errNoStart
	}
	if a.time != moment {
		a.open = false
		return errTimes
	}
	a.data = append(a.data, part...)
	return nil
}

// close ends the frame and returns its data. The data is valid until the next frame starts.
func (a *assembly) close() []byte {
	a.open = false
	return a.data
}

// dropOld removes the open frame if it has a different time.
//
// Parameters:
//   - moment: the time of the new packet.
func (a *assembly) dropOld(moment uint32) {
	if a.time != moment {
		a.open = false
	}
}

// frameUnpacker is the unpacker for a codec such as DV, in which the marker shows the last part of each frame.
type frameUnpacker struct {
	*Receiver
	assembly
}

// newFrameUnpacker makes a [frameUnpacker].
//
// Parameters:
//   - r: the receiver.
func newFrameUnpacker(r *Receiver) (unpacker, error) { return &frameUnpacker{Receiver: r}, nil }

// unpack implements [unpacker].
func (f *frameUnpacker) unpack(a *arrival) error {
	if len(a.data) == 0 {
		return errShort
	}
	if f.dropOld(a.time); !f.open {
		f.start(a.time)
	}
	if err := f.add(a.time, a.data); err != nil {
		return err
	}
	if a.marker {
		f.emit(f.close())
	}
	return nil
}
