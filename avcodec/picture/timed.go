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

// Ported to Go from libavcodec/decode.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Timed is a picture that the decoder can show after subsequent packets, with the information from its packet. A codec with
// B-pictures embeds it in its references.
type Timed struct {
	Frame *avutil.Frame // It is nil if there is no picture.

	time, duration int64
	isDiscarded    bool // The user does not want the picture.
}

// Set replaces the picture.
//
// Parameters:
//   - f: the new picture, or nil. The function takes the reference of the caller.
//   - packet: the packet of the picture. It is nil for a picture that is not in the stream.
func (t *Timed) Set(f *avutil.Frame, packet *avcodec.Packet) {
	if t.Frame != nil {
		t.Frame.Release()
	}
	*t = Timed{Frame: f, time: avutil.NoTimestamp}
	if packet != nil {
		t.time, t.duration, t.isDiscarded = packet.PTS, packet.Duration, packet.Discard
	}
}

// SetTime changes the presentation time of the picture.
//
// Parameters:
//   - time: the time in units of the stream.
func (t *Timed) SetTime(time int64) { t.time = time }

// Show gives a picture to the user, if there is one.
//
// Parameters:
//   - t: the picture.
//   - time: the decoding time of the packet that completed the output of the picture, or [avutil.NoTimestamp].
//   - emit: refer to [avcodec.Decoder].
func (b *Base) Show(t *Timed, time int64, emit func(*avutil.Frame) error) error {
	if t.Frame == nil || t.isDiscarded {
		return nil
	}
	f := t.Frame.Share()
	defer f.Release()
	f.Width, f.Height = b.Stream.Width, b.Stream.Height
	f.PTS, f.Duration = b.times.Guess(t.time, time), t.duration
	return emit(f)
}
