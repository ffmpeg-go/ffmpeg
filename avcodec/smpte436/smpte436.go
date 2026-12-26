// Ancillary data packets in the format SMPTE 436M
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

// Ported to Go from libavcodec/smpte_436m.c and libavcodec/smpte_436m.h in FFmpeg 9.1.

// Package smpte436 reads and writes ancillary data (SMPTE 291M), such as closed captions, in the form that MXF and MCC files
// use (SMPTE 436M). It also has the bitstream filters that change closed captions from and to this form.
package smpte436

import (
	"encoding/binary"
	"fmt"
	"iter"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// SampleCoding tells how the samples of an ancillary packet are stored.
type SampleCoding uint8

// These are the sample codings. The names with VBI are not for ancillary packets.
const (
	VBILuma SampleCoding = iota + 1
	VBIColor
	VBILumaAndColor
	Luma8
	Color8
	LumaAndColor8
	Luma10
	Color10
	LumaAndColor10
	Luma8ParityError
	Color8ParityError
	LumaAndColor8ParityError
)

// is8Bit tells if each sample has 8 bits.
func (c SampleCoding) is8Bit() bool {
	return c >= Luma8 && c <= LumaAndColor8 || c >= Luma8ParityError && c <= LumaAndColor8ParityError
}

// is10Bit tells if each sample has 10 bits.
func (c SampleCoding) is10Bit() bool { return c >= Luma10 && c <= LumaAndColor10 }

// Wrapping tells in which part of the picture an ancillary packet was.
type Wrapping uint8

// These are the wrapping types for the vertical (VANC) and the horizontal (HANC) ancillary space.
const (
	VANCFrame Wrapping = iota + 1
	VANCField1
	VANCField2
	VANCProgressiveFrame
	HANCFrame Wrapping = iota + 0x11 - 4
	HANCField1
	HANCField2
	HANCProgressiveFrame
)

// isValid tells if the value is one of the wrapping types.
func (w Wrapping) isValid() bool {
	return w >= VANCFrame && w <= VANCProgressiveFrame || w >= HANCFrame && w <= HANCProgressiveFrame
}

const (
	maxData     = 255                      // The largest number of data words in an ancillary packet.
	maxSamples  = maxData + 4              // The data, the two words of the type, the number of words, and the checksum.
	MaxPayload  = (maxSamples + 2) / 3 * 4 // The largest size of the samples.
	entryHeader = 2 + 1 + 1 + 2 + 4 + 4    // The size of the fields before the samples.
	countSize   = 2                        // The size of the number of entries.
)

// invalid makes an error for data that is not correct.
//
// Parameters:
//   - format, args: the description, as for [fmt.Errorf].
func invalid(format string, args ...any) error {
	return fmt.Errorf("smpte 436m: "+format+": %w", append(args, avutil.ErrInvalidData)...)
}

// Packet is an ancillary packet with 8 bits in each word (SMPTE 291M). It has no checksum, because the 8-bit form does not
// store it.
type Packet struct {
	Type, Subtype uint8  // The data identifier (DID), and the secondary data identifier (SDID) or the block number.
	Data          []byte // At most 255 bytes.
}

// Checksum returns the checksum of the packet.
func (p Packet) Checksum() uint8 {
	sum := p.Type + p.Subtype + uint8(len(p.Data))
	for _, b := range p.Data {
		sum += b
	}
	return sum
}

// Entry is an ancillary packet with its position in the picture.
type Entry struct {
	Line        uint16
	Wrapping    Wrapping
	Coding      SampleCoding
	SampleCount uint16
	Payload     []byte // The samples and the padding.
}

// NewEntry makes an entry from an ancillary packet. FFmpeg does not support sample codings with 10 bits.
//
// Parameters:
//   - line: the number of the line in the picture.
//   - wrapping: the part of the picture.
//   - coding: the sample coding.
//   - p: the packet.
func NewEntry(line uint16, wrapping Wrapping, coding SampleCoding, p Packet) (Entry, error) {
	if err := coding.check(); err != nil {
		return Entry{}, err
	}
	if len(p.Data) > maxData {
		return Entry{}, invalid("a packet with %d bytes", len(p.Data))
	}
	payload := make([]byte, 0, MaxPayload)
	payload = append(append(payload, p.Type, p.Subtype, byte(len(p.Data))), p.Data...)
	count := len(payload)
	return Entry{line, wrapping, coding, uint16(count), payload[:paddedSize(count)]}, nil
}

// paddedSize returns the size of 8-bit samples with the padding to a multiple of 4 bytes.
//
// Parameters:
//   - count: the number of samples.
func paddedSize(count int) int { return (count + 3) &^ 3 }

// check makes sure that the port can read and write the samples.
func (c SampleCoding) check() error {
	if c.is10Bit() {
		return fmt.Errorf("smpte 436m: ancillary packets with 10-bit samples: %w", avutil.ErrUnsupported)
	}
	if !c.is8Bit() {
		return invalid("sample coding %d", c)
	}
	return nil
}

// Packet reads the ancillary packet in an entry. The data of the packet is a part of the payload.
func (e *Entry) Packet() (Packet, error) {
	if err := e.Coding.check(); err != nil {
		return Packet{}, err
	}
	const header = 3
	samples := e.Payload[:min(int(e.SampleCount), len(e.Payload))]
	if len(samples) < header || len(samples) < header+int(samples[2]) {
		return Packet{}, invalid("an ancillary packet with %d samples", len(samples))
	}
	return Packet{samples[0], samples[1], samples[header:][:samples[2]]}, nil
}

// Append adds an entry to a packet of SMPTE 436M.
//
// Parameters:
//   - data: the packet, or nil to start a packet.
//   - e: the entry.
func Append(data []byte, e Entry) ([]byte, error) {
	if len(data) == 0 {
		data = make([]byte, countSize, countSize+entryHeader+len(e.Payload))
	}
	if len(data) < countSize || len(e.Payload) > MaxPayload {
		return nil, invalid("size of a packet or of an entry")
	}
	count := binary.BigEndian.Uint16(data) + 1
	if count == 0 {
		return nil, invalid("too many entries")
	}
	binary.BigEndian.PutUint16(data, count)
	data = binary.BigEndian.AppendUint16(data, e.Line)
	data = append(data, byte(e.Wrapping), byte(e.Coding))
	data = binary.BigEndian.AppendUint16(data, e.SampleCount)
	data = binary.BigEndian.AppendUint32(data, uint32(len(e.Payload)))
	data = binary.BigEndian.AppendUint32(data, 1) // The size of each element of the payload.
	return append(data, e.Payload...), nil
}

// Entries returns the entries of a packet of SMPTE 436M. It stops at the first error.
//
// Parameters:
//   - data: the packet.
func Entries(data []byte) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		if len(data) < countSize {
			yield(Entry{}, invalid("a packet with %d bytes", len(data)))
			return
		}
		count := int(binary.BigEndian.Uint16(data))
		rest := data[countSize:]
		if count > len(rest) {
			yield(Entry{}, invalid("%d entries in %d bytes", count, len(rest)))
			return
		}
		for range count {
			e, size, err := readEntry(rest)
			if !yield(e, err) || err != nil {
				return
			}
			rest = rest[size:]
		}
	}
}

// readEntry reads the first entry, and returns its size.
//
// Parameters:
//   - data: the entries.
func readEntry(data []byte) (e Entry, size int, err error) {
	if len(data) < entryHeader {
		return e, 0, invalid("an entry with %d bytes", len(data))
	}
	e = Entry{
		Line: binary.BigEndian.Uint16(data), Wrapping: Wrapping(data[2]), Coding: SampleCoding(data[3]),
		SampleCount: binary.BigEndian.Uint16(data[4:]),
	}
	length, element := binary.BigEndian.Uint32(data[6:]), binary.BigEndian.Uint32(data[10:])
	data = data[entryHeader:]
	if element != 1 || length > MaxPayload || int(length) > len(data) {
		return e, 0, invalid("an entry with %d elements of %d bytes", length, element)
	}
	e.Payload = data[:length]
	if !e.Wrapping.isValid() || e.SampleCount > maxSamples {
		return e, 0, invalid("wrapping type %d or %d samples", e.Wrapping, e.SampleCount)
	}
	needed := paddedSize(int(e.SampleCount))
	switch {
	case e.Coding.is10Bit():
		needed = (int(e.SampleCount) + 2) / 3 * 4 // Three samples use 4 bytes.
	case !e.Coding.is8Bit():
		return e, 0, invalid("sample coding %d", e.Coding)
	}
	if len(e.Payload) < needed {
		return e, 0, invalid("%d bytes for %d samples", len(e.Payload), e.SampleCount)
	}
	return e, entryHeader + int(length), nil
}
