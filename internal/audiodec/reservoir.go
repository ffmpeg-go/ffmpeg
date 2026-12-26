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

package audiodec

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Reservoir collects the data of the packets for a codec whose frames start at any bit of the stream. The size of such a frame is
// known only after it is decoded. Thus the decoder waits until there is sufficient data for the largest possible frame.
type Reservoir struct {
	Size  int  // The maximum number of bytes that a frame needs.
	IsEnd bool // No more data follows. The last frames can have less data than Size.
	Keep  bool // The data stays after an error. The decoder then tries to decode the same frame again.

	data []byte
	skip int // The number of bits of the first byte that the last frame used.
}

// FrameAtFunc decodes the frame that starts at a bit of the data. It returns the position of the first bit after the frame, and
// calls [Base.NewFrame] if there are samples.
type FrameAtFunc func(data []byte, start int) (position int, err error)

// Reset removes the data. The next frame starts at the start of the next packet.
func (r *Reservoir) Reset() { r.data, r.skip = r.data[:0], 0 }

// Decode implements [avcodec.Decoder].
//
// Parameters:
//   - b: the part that the decoders have in common.
//   - packet, emit: refer to [avcodec.Decoder].
//   - decode: the function that decodes a frame.
func (r *Reservoir) Decode(b *Base, packet *avcodec.Packet, emit func(*avutil.Frame) error, decode FrameAtFunc) error {
	if r.IsEnd = packet == nil; r.IsEnd {
		return r.drain(b, emit, decode)
	}
	return b.Run(packet, emit, func(data []byte) (used int, err error) {
		// A frame can use less than a byte. If there is then no space for more data, there must be a next frame.
		for used == 0 && b.Frame() == nil {
			used = min(len(data), r.Size-len(r.data))
			r.data = append(r.data, data[:used]...)
			if len(r.data) < r.Size {
				break
			}
			size, skip := len(r.data), r.skip
			if err := r.next(decode); err != nil {
				return 0, err
			}
			if used == 0 && b.Frame() == nil && size == len(r.data) && skip == r.skip {
				return 0, ErrPacket // The loop must come to an end.
			}
		}
		return used, nil
	})
}

// drain decodes the last frames.
//
// Parameters:
//   - b, emit, decode: refer to [Reservoir.Decode].
func (r *Reservoir) drain(b *Base, emit func(*avutil.Frame) error, decode FrameAtFunc) error {
	defer b.Discard()
	for len(r.data) > 0 {
		if err := r.next(decode); err != nil || b.Frame() == nil {
			return err
		}
		if err := b.Send(emit, avutil.NoTimestamp, 0); err != nil {
			return err
		}
	}
	return nil
}

// next decodes a frame and removes its data. After an error, it removes all data, unless the decoder must keep it.
//
// Parameters:
//   - decode: the function that decodes a frame.
func (r *Reservoir) next(decode FrameAtFunc) error {
	position, err := decode(r.data, r.skip)
	if err != nil {
		if !r.Keep {
			r.data = r.data[:0]
		}
		return err
	}
	if position/8 > len(r.data) {
		r.Reset()
		return ErrPacket
	}
	r.data, r.skip = r.data[:copy(r.data, r.data[position/8:])], position&7
	return nil
}
