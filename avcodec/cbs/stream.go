// Streams that the program divides into syntax elements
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

// Ported to Go from libavcodec/cbs.c in FFmpeg 9.1.

// Package cbs reads the headers of encoded video, and writes them again after a change. CBS is the abbreviation in FFmpeg
// for "coded bitstream".
//
// A packet contains units, such as the NAL units of H.264. A [Codec] knows how to find the units, and knows the syntax of
// their contents. A [Stream] uses it to read and write packets.
package cbs

import (
	"errors"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Unit is a part of a packet.
type Unit struct {
	Type    int
	Data    []byte // The unit in the form that the stream has. It is empty for a new unit.
	Padding int    // The number of bits at the end of Data that are not part of the unit.

	// Content is a pointer to the elements of the unit. It is nil if the program did not read them. Then the unit does not
	// change.
	Content any
}

// Codec knows the syntax of a codec. It also keeps the headers that are necessary to read the next headers.
type Codec interface {
	// Split finds the units of a packet or of a global header.
	//
	// Parameters:
	//   - data: the packet.
	//   - header: true for a global header. It can have a different form.
	Split(data []byte, header bool) ([]Unit, error)

	// Read reads the elements of a unit.
	//
	// Parameters:
	//   - c: a coder that reads the data of the unit.
	//   - u: the unit. The function sets Content.
	Read(c *Coder, u *Unit)

	// Write writes the elements of a unit.
	//
	// Parameters:
	//   - c: a coder that writes.
	//   - u: the unit. The function uses Content, and sets Data and Padding.
	Write(c *Coder, u *Unit)

	// Join makes a packet from units.
	//
	// Parameters:
	//   - units: the units.
	Join(units []Unit) ([]byte, error)

	// Reset forgets the headers. The program calls it when it goes to a different time.
	Reset()
}

// Discarder is a [Codec] that can tell how important a unit is.
type Discarder interface {
	// Discards tells if a decoder does not need a unit.
	//
	// Parameters:
	//   - u: the unit.
	//   - level: the pictures that the decoder does not need.
	Discards(u *Unit, level avcodec.Discard) bool
}

// ErrSkip tells [Stream] to continue without the elements of a unit. A function gives it to [Coder.Stop].
var ErrSkip = errors.New("the program does not read the elements of the unit")

var codecs = map[avcodec.ID]func() Codec{}

// Register adds a codec. Call it only from an init function.
//
// Parameters:
//   - id: the codec.
//   - create: makes a [Codec] for one stream.
func Register(id avcodec.ID, create func() Codec) { codecs[id] = create }

// Indexed is a [Codec] with packets that can have an index of their units. The index is not in a unit. A [Stream] reads it only
// to show its elements, because the method Split also uses it.
type Indexed interface {
	// Index returns the index of a packet. The result is nil if the packet has no index.
	//
	// Parameters:
	//   - data: the packet. The method Split could read it.
	Index(data []byte) []byte
	// ReadIndex reads the elements of an index.
	//
	// Parameters:
	//   - c: a coder that reads the index.
	ReadIndex(c *Coder)
}

// Stream reads or writes the packets of one stream.
type Stream struct {
	Codec Codec

	// Types contains the types of the units for which the program needs the elements. It is nil for all types.
	Types []int

	// Log gets one line for each element that the stream reads. It can be nil.
	Log func(line string)
}

// NewStream makes a stream for a codec.
//
// Parameters:
//   - id: the codec.
func NewStream(id avcodec.ID) (*Stream, error) {
	create := codecs[id]
	if create == nil {
		return nil, fmt.Errorf("the program cannot read the headers of the codec %s: %w", id, avutil.ErrUnsupported)
	}
	return &Stream{Codec: create()}, nil
}

// Read reads the units of a packet. The units use the memory of the packet.
//
// Parameters:
//   - data: the packet.
//   - header: true for a global header.
func (s *Stream) Read(data []byte, header bool) ([]Unit, error) {
	units, err := s.Codec.Split(data, header)
	if err != nil {
		return nil, err
	}
	if codec, ok := s.Codec.(Indexed); ok && s.Log != nil {
		if index := codec.Index(data); index != nil {
			c := NewReader(index)
			c.log = s.Log
			if err := Try(func() { codec.ReadIndex(c) }); err != nil {
				return nil, fmt.Errorf("cannot read the index of a packet: %w", err)
			}
		}
	}
	for i := range units {
		u := &units[i]
		if s.Types != nil && !slices.Contains(s.Types, u.Type) {
			continue
		}
		c := NewReader(u.Data)
		c.log = s.Log
		if err := Try(func() { s.Codec.Read(c, u) }); err == ErrSkip {
			u.Content = nil
		} else if err != nil {
			return nil, fmt.Errorf("cannot read unit %d of type %d: %w", i, u.Type, err)
		}
	}
	return units, nil
}

// Write makes a packet from units.
//
// Parameters:
//   - units: the units. The function sets the data of the units that have elements.
func (s *Stream) Write(units []Unit) ([]byte, error) {
	for i := range units {
		if u := &units[i]; u.Content != nil {
			if err := Try(func() { s.Codec.Write(NewWriter(), u) }); err != nil {
				return nil, fmt.Errorf("cannot write unit %d of type %d: %w", i, u.Type, err)
			}
		}
	}
	return s.Codec.Join(units)
}

// Concatenate returns the data of all units. It is the method Join of a codec that has nothing between its units.
//
// Parameters:
//   - units: the units.
func Concatenate(units []Unit) []byte {
	size := 0
	for _, u := range units {
		size += len(u.Data)
	}
	data := make([]byte, 0, size)
	for _, u := range units {
		data = append(data, u.Data...)
	}
	return data
}
