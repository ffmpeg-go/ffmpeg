// Messages of H.264, HEVC and VVC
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

// Ported to Go from libavcodec/cbs_sei.c and libavcodec/cbs_sei_syntax_template.c in FFmpeg 9.1.

package h2645

import (
	"iter"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// These are the types of messages.
const (
	MessageBufferingPeriod           = 0
	MessagePictureTiming             = 1
	MessagePanScan                   = 2
	MessageFiller                    = 3
	MessageUserDataRegistered        = 4
	MessageUserDataUnregistered      = 5
	MessageRecoveryPoint             = 6
	MessageFilmGrain                 = 19
	MessageFramePacking              = 45
	MessageDisplayOrientation        = 47
	MessageActiveParameterSets       = 129
	MessagePictureHash               = 132
	MessageTimeCode                  = 136
	MessageMasteringDisplay          = 137
	MessageLightLevel                = 144
	MessageAlternativeTransfer       = 147
	MessageAmbientViewing            = 148
	MessageAlphaChannel              = 165
	MessageFrameField                = 168
	MessageThreeDimensionalReference = 176
)

// Message is supplemental enhancement information (SEI). It has data that a decoder does not need, or that can improve the
// picture.
type Message struct {
	Type, Size int

	// Payload is a pointer to the elements of the message. It is a [*RawUnknown] if the program does not know the type.
	Payload any

	Extension
}

// Extension contains the bits after the elements that the program knows.
type Extension struct {
	Data []byte // The last byte has its bits at the right.
	Bits int
}

// Code codes the bits and the end marker after them.
//
// Parameters:
//   - c: the coder. If it reads, it has only the bytes up to the end marker.
//   - one, zero: the names of the elements in the end marker.
func (e *Extension) Code(c *cbs.Coder, one, zero string) {
	if c.Reading() {
		if e.Bits = beforeMarker(c); e.Bits < 0 {
			c.Fail("the message has no end marker")
		}
		e.Data = make([]byte, (e.Bits+7)/8)
	}
	left := e.Bits
	for i := range e.Data {
		value := int(e.Data[i])
		c.U(min(left, 8), "reserved_payload_extension_data", &value)
		e.Data[i] = byte(value)
		left -= 8
	}
	EndMarker(c, one, zero)
}

// RawUnknown contains the bytes of a message with an unknown type.
type RawUnknown struct{ Data []byte }

// MessageList contains the messages of a unit. The unit has it as a part.
type MessageList struct{ Messages []Message }

// List returns the list. It lets the program find the messages in a unit of each codec.
func (l *MessageList) List() *MessageList { return l }

// Payloads knows the syntax of the messages. The key is the type of the message.
type Payloads map[int]Payload

// Payload knows the syntax of one type of message.
type Payload struct {
	// create makes a pointer to empty elements.
	create func() any

	// code codes the elements. The result tells if the message must have an end marker, also if its last element is at the end
	// of a byte. The parameter marked tells the same about the present message, if the coder writes.
	code func(c *cbs.Coder, payload any, marked bool) bool
}

// PayloadOf makes a [Payload] from the function for its elements.
//
// Parameters:
//   - f: codes the elements.
func PayloadOf[T any](f func(c *cbs.Coder, h *T)) Payload {
	return MarkedPayloadOf(func(c *cbs.Coder, h *T, marked bool) bool {
		f(c, h)
		return marked
	})
}

// MarkedPayloadOf makes a [Payload] for a message that can have a different number of elements before its end marker.
//
// Parameters:
//   - f: codes the elements. Refer to the field code of [Payload].
func MarkedPayloadOf[T any](f func(c *cbs.Coder, h *T, marked bool) bool) Payload {
	return Payload{
		create: func() any { return new(T) },
		code:   func(c *cbs.Coder, payload any, marked bool) bool { return f(c, payload.(*T), marked) },
	}
}

// find returns the syntax of a message. If the codec does not define it, the function uses the messages that all codecs have.
//
// Parameters:
//   - kind: the type of the message.
func (p Payloads) find(kind int) Payload {
	if payload, ok := p[kind]; ok {
		return payload
	}
	if payload, ok := commonPayloads[kind]; ok {
		return payload
	}
	return PayloadOf(codeUnknown)
}

// codeUnknown codes a message with an unknown type.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func codeUnknown(c *cbs.Coder, h *RawUnknown) {
	if c.Reading() {
		h.Data = make([]byte, c.Left()/8)
	}
	c.Bytes("payload_byte", h.Data, 0)
}

// Code codes all messages of a unit.
//
// Parameters:
//   - c: the coder.
//   - payloads: the messages that the codec defines.
func (l *MessageList) Code(c *cbs.Coder, payloads Payloads) {
	if c.Writing() {
		for i := range l.Messages {
			l.Messages[i].write(c, payloads)
		}
		return
	}
	for more := true; more; more = hasMore(c) {
		var m Message
		codeNumber(c, "last_payload_type_byte", &m.Type)
		codeNumber(c, "last_payload_size_byte", &m.Size)
		// There must also be a byte for the trailing bits of the unit.
		if m.Size+1 > c.Left()/8 {
			c.Fail("the message has %d bytes, but the unit is shorter", m.Size)
		}
		c.Within(m.Size, func() { m.code(c, payloads.find(m.Type)) })
		l.Messages = append(l.Messages, m)
	}
}

// codeNumber codes a number that is the sum of bytes. All bytes before the last one are 255.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the last byte.
//   - v: the number.
func codeNumber(c *cbs.Coder, name string, v *int) {
	const full = 255
	last := *v % full
	count := *v / full
	if c.Reading() {
		for r := c.Peek(); r.Peek(8) == full; r.Skip(8) {
			count++
		}
	}
	for range count {
		c.Fixed(8, "ff_byte", full)
	}
	c.Range(8, name, &last, 0, full-1)
	*v = count*full + last
}

// write writes a message.
//
// Parameters:
//   - c: the coder.
//   - payloads: refer to [MessageList.Code].
func (m *Message) write(c *cbs.Coder, payloads Payloads) {
	payload := cbs.NewWriter()
	m.code(payload, payloads.find(m.Type))
	data := payload.Take()
	m.Size = len(data)
	codeNumber(c, "last_payload_type_byte", &m.Type)
	codeNumber(c, "last_payload_size_byte", &m.Size)
	c.WriteBytes(data)
}

// CodeContents codes a message without its type and its size. A codec uses it if it has these numbers in a different form.
//
// Parameters:
//   - c: the coder. If it reads, it has only the bytes of the message. The position must be at the start of a byte.
//   - payloads: refer to [MessageList.Code].
func (m *Message) CodeContents(c *cbs.Coder, payloads Payloads) {
	if c.Reading() {
		m.Size = c.Left() / 8
	}
	m.code(c, payloads.find(m.Type))
}

// code codes the contents of a message. The position must be at the start of a byte.
//
// Parameters:
//   - c: the coder. If it reads, it has only the bytes of the message.
//   - payload: the syntax.
func (m *Message) code(c *cbs.Coder, payload Payload) {
	if c.Reading() {
		m.Payload = payload.create()
	}
	start := c.Position()
	marked := payload.code(c, m.Payload, m.Extension.Bits > 0)
	if c.Aligned() && !marked && c.Position()-start >= 8*m.Size {
		return
	}
	m.Extension.Code(c, "bit_equal_to_one", "bit_equal_to_zero")
}

// lister is the contents of a unit with messages.
type lister interface{ List() *MessageList }

// lists returns the lists of messages of a packet.
//
// Parameters:
//   - units: the units of the packet.
func lists(units []cbs.Unit) iter.Seq[*MessageList] {
	return func(yield func(*MessageList) bool) {
		for _, u := range units {
			if l, ok := u.Content.(lister); ok && !yield(l.List()) {
				return
			}
		}
	}
}

// Messages returns the elements of all messages of one type in a packet.
//
// Parameters:
//   - T: the type of the elements.
//   - units: the units of the packet.
func Messages[T any](units []cbs.Unit) iter.Seq[*T] {
	return func(yield func(*T) bool) {
		for l := range lists(units) {
			for _, m := range l.Messages {
				if payload, ok := m.Payload.(*T); ok && !yield(payload) {
					return
				}
			}
		}
	}
}

// DeleteMessages removes all messages of one type from a packet. It does not remove a unit that then has no messages.
//
// Parameters:
//   - units: the units of the packet.
//   - kind: the type of the messages.
func DeleteMessages(units []cbs.Unit, kind int) {
	for l := range lists(units) {
		l.Messages = slices.DeleteFunc(l.Messages, func(m Message) bool { return m.Type == kind })
	}
}

// AddMessage adds a message to the first unit with messages in a packet. If there is no such unit, the function makes one.
//
// Parameters:
//   - units: the units of the packet.
//   - m: the message.
//   - empty: a unit without messages.
//   - lastPicture: the largest type of a unit with a part of a picture. The new unit is before the first unit with a smaller
//     type. If there is no such unit, it is the last one.
func AddMessage(units []cbs.Unit, m Message, empty cbs.Unit, lastPicture int) []cbs.Unit {
	i := slices.IndexFunc(units, func(u cbs.Unit) bool { return u.Type == empty.Type })
	if i < 0 {
		if i = slices.IndexFunc(units, func(u cbs.Unit) bool { return u.Type < lastPicture }); i < 0 {
			i = len(units)
		}
		units = slices.Insert(units, i, empty)
	}
	l := units[i].Content.(lister).List()
	l.Messages = append(l.Messages, m)
	return units
}
