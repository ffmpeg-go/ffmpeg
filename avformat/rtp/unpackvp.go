// RTP input of VP8 and VP9
// Copyright (c) 2010 Josh Allmann
// Copyright (c) 2012 Martin Storsjo
// Copyright (c) 2015 Thomas Volkert <thomas@homer-conferencing.com>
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

// Ported to Go from libavformat/rtpdec_vp8.c and libavformat/rtpdec_vp9.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// vp8Unpacker receives VP8. Refer to RFC 7741.
//
// The first partition of a frame has its most important data. If only data after it is missing, the frame is still useful.
type vp8Unpacker struct {
	*Receiver
	assembly
	firstSize int // The size of the first partition.
	isKey     bool
	truncated bool // A part of the open frame is missing. Ignore its other parts.

	next    uint16 // The number of the next packet.
	picture int    // The number of the picture, or -1 if the sender does not give it.

	broken  bool // Important data is missing. The program must wait for the next key frame.
	damaged bool // Data is missing, thus the frames until the next key frame have errors.
	hasKey  bool
}

// newVP8Unpacker makes a [vp8Unpacker].
//
// Parameters:
//   - r: the receiver.
func newVP8Unpacker(r *Receiver) (unpacker, error) { return &vp8Unpacker{Receiver: r}, nil }

// needsKeyFrame implements [keyFrameUser].
func (v *vp8Unpacker) needsKeyFrame() bool { return v.damaged || v.broken }

// lose removes the frame, and waits for the next key frame.
//
// Parameters:
//   - reason: tells the user what is missing.
func (v *vp8Unpacker) lose(reason string) error {
	v.broken, v.open = true, false
	return errors.New("VP8: " + reason)
}

// vp8Header is the header in each payload.
type vp8Header struct {
	starts  bool // A partition starts.
	index   int  // The number of the partition.
	picture int  // The number of the picture, or -1.
	limit   int  // The largest number of a picture.
}

// readVP8Header reads the header of a payload.
//
// Parameters:
//   - data: the payload.
//
// The second result is the data after the header.
func readVP8Header(data []byte) (h vp8Header, rest []byte, err error) {
	const (
		isExtended, isStart                     = 0x80, 0x10
		hasPicture, hasLayer, hasTime, hasKeyID = 0x80, 0x40, 0x20, 0x10
		isLong                                  = 0x80
	)
	if len(data) == 0 {
		return h, nil, errShort
	}
	h = vp8Header{starts: data[0]&isStart != 0, index: int(data[0] & 15), picture: -1}
	size := 1
	if data[0]&isExtended != 0 && len(data) > 1 {
		flags := data[1]
		size++
		if flags&hasPicture != 0 {
			if len(data) < size+2 {
				return h, nil, errShort
			}
			if h.picture, h.limit = int(data[size]), 0x7F; data[size]&isLong != 0 {
				h.picture, h.limit = int(binary.BigEndian.Uint16(data[size:])&0x7FFF), 0x7FFF
				size++
			}
			size++
		}
		if flags&hasLayer != 0 {
			size++
		}
		if flags&(hasTime|hasKeyID) != 0 {
			size++
		}
	}
	if size >= len(data) {
		return h, nil, errShort
	}
	return h, data[size:], nil
}

// unpack implements [unpacker].
func (v *vp8Unpacker) unpack(a *arrival) error {
	h, data, err := readVP8Header(a.data)
	if err != nil {
		return err
	}
	missing := a.number - v.next
	if h.starts && h.index == 0 && len(data) >= 3 {
		isKey := data[0]&1 == 0
		if isKey {
			v.open, v.broken, v.damaged, v.hasKey = false, false, false, true
		} else if err := v.continueWith(&h, missing); err != nil || v.broken {
			return err
		}
		v.firstSize = int(binary.LittleEndian.Uint16(data[1:]))<<3 | int(data[0]>>5)
		v.firstSize += 3
		v.start(a.time)
		v.truncated, v.picture, v.isKey = false, h.picture, isKey
	} else {
		switch {
		case v.broken:
			return nil
		case !v.open:
			return v.lose("the start of a frame is missing")
		case v.time != a.time:
			return v.lose("the start of the new frame is missing")
		case missing == 0:
		case v.isKey:
			return v.lose("a part of a key frame is missing")
		case len(v.data) < v.firstSize:
			return v.lose("a part of the first partition is missing")
		default:
			v.truncated, v.damaged = true, true
		}
	}
	v.next = a.number + 1
	if !v.truncated {
		v.data = append(v.data, data...)
	}
	if a.marker {
		v.endFrame()
	}
	return nil
}

// continueWith examines if the decoder can use a frame that is not a key frame.
//
// Parameters:
//   - h: the header of the first packet of the frame.
//   - missing: the number of packets that did not arrive before it.
func (v *vp8Unpacker) continueWith(h *vp8Header, missing uint16) error {
	// The frame before can stay open if its last packet is missing.
	useful := v.open && !v.isKey && len(v.data) >= v.firstSize
	switch {
	case v.broken:
		return nil
	case !v.hasKey:
		return v.lose("the key frame is missing")
	case v.open && !useful:
		return v.lose("the end of a frame is missing")
	case h.picture >= 0:
		if h.picture != (v.picture+1)&h.limit {
			return v.lose("a frame is missing")
		}
	case v.open && missing > 1, !v.open && missing != 0:
		// The missing packets can contain a full frame.
		return v.lose("too many packets are missing")
	}
	if v.open {
		v.damaged = true
		v.endFrame()
	}
	return nil
}

// endFrame makes a media packet from the open frame.
func (v *vp8Unpacker) endFrame() {
	p := v.emitAt(v.time, true, v.close())
	p.Corrupt, p.Key = v.damaged, v.isKey
}

// vp9Unpacker receives VP9. Refer to RFC 9628.
type vp9Unpacker struct {
	*Receiver
	assembly
}

// newVP9Unpacker makes a [vp9Unpacker].
//
// Parameters:
//   - r: the receiver.
func newVP9Unpacker(r *Receiver) (unpacker, error) { return &vp9Unpacker{Receiver: r}, nil }

// vp9Fields reads the header of a payload.
type vp9Fields struct {
	data  []byte
	short bool // The payload ended too early.
}

// next returns the next bytes. If the payload is too short, they are zero.
//
// Parameters:
//   - n: the number of bytes. It is not larger than 4.
func (f *vp9Fields) next(n int) []byte {
	if n > len(f.data) {
		f.short, f.data = true, nil
		return make([]byte, n)
	}
	field := f.data[:n]
	f.data = f.data[n:]
	return field
}

// unpack implements [unpacker].
func (v *vp9Unpacker) unpack(a *arrival) error {
	const (
		hasPicture, hasLayers, isFlexible = 0x80, 0x20, 0x10
		isFirst, isLast, hasStructure     = 0x08, 0x04, 0x02
		isLong                            = 0x80
		isPredicted                       = 0x40
	)
	f := &vp9Fields{data: a.data}
	flags := f.next(1)[0]
	if v.dropOld(a.time); flags&isLast != 0 != a.marker {
		return errors.New("VP9: the flag for the last packet of a frame is not correct")
	}
	if flags&hasPicture != 0 && f.next(1)[0]&isLong != 0 {
		f.next(1)
	}
	// FFmpeg uses an old draft for the layers and for the references. Thus it cannot receive VP9 from Chrome.
	if flags&hasLayers != 0 {
		if f.next(1); flags&isFlexible == 0 {
			f.next(1)
		}
	}
	const mostReferences, hasMore = 3, 1
	for range mostReferences {
		if flags&isFlexible == 0 || flags&isPredicted == 0 || f.next(1)[0]&hasMore == 0 {
			break
		}
	}
	if flags&hasStructure != 0 {
		if err := f.skipStructure(); err != nil {
			return err
		}
	}
	if f.short || len(f.data) == 0 {
		return errShort
	}
	if !v.open {
		if flags&isFirst == 0 {
			return nil
		}
		v.start(a.time)
	}
	if err := v.add(a.time, f.data); err != nil || !a.marker {
		return err
	}
	v.emit(v.close()).Key = flags&isPredicted == 0
	return nil
}

// skipStructure reads the description of the layers. It is not necessary for one layer.
func (f *vp9Fields) skipStructure() error {
	const hasSize, hasGroup = 0x10, 0x08
	flags := f.next(1)[0]
	if flags>>5 > 0 {
		return fmt.Errorf("VP9 with several layers: %w", avutil.ErrUnsupported)
	}
	if flags&hasSize != 0 {
		f.next(4)
	}
	if flags&hasGroup != 0 {
		for range f.next(1)[0] {
			for range f.next(1)[0] >> 2 & 3 {
				f.next(1)
			}
		}
	}
	return nil
}
