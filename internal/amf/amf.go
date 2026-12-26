// Action Message Format
// Copyright (c) 2008 Konstantin Shishkov
// Copyright (c) 2003 The FFmpeg Project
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

// Ported to Go from libavformat/flvenc.c, flv.h and rtmppkt.c in FFmpeg 9.1.

// Package amf reads and writes values in version 0 of the Action Message Format (AMF). FLV files and RTMP use it.
package amf

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of the values.
const (
	Number      = 0
	Bool        = 1
	String      = 2
	Object      = 3
	Null        = 5
	Undefined   = 6
	Reference   = 7
	MixedArray  = 8 // An object that has the number of its members before it.
	ObjectEnd   = 9
	Array       = 10
	Date        = 11
	LongString  = 12
	Unsupported = 13
)

// Buffer makes a list of values.
type Buffer []byte

// Key writes the name of the next value in an object. It is also the contents of a text.
//
// Parameters:
//   - name: the name. Only its first 65535 bytes are written.
func (b *Buffer) Key(name string) {
	name = name[:min(len(name), math.MaxUint16)]
	*b = append(binary.BigEndian.AppendUint16(*b, uint16(len(name))), name...)
}

// Number writes a number.
//
// Parameters:
//   - v: the number.
func (b *Buffer) Number(v float64) {
	*b = binary.BigEndian.AppendUint64(append(*b, Number), math.Float64bits(v))
}

// Bool writes a Boolean value.
//
// Parameters:
//   - v: the value.
func (b *Buffer) Bool(v bool) {
	number := byte(0)
	if v {
		number = 1
	}
	*b = append(*b, Bool, number)
}

// String writes a text.
//
// Parameters:
//   - v: the text.
func (b *Buffer) String(v string) {
	*b = append(*b, String)
	b.Key(v)
}

// Null writes a value that shows that there is no value.
func (b *Buffer) Null() { *b = append(*b, Null) }

// Values writes several values.
//
// Parameters:
//   - values: the values. Their types are string, float64, bool and nil. The function ignores other types.
func (b *Buffer) Values(values ...any) {
	for _, value := range values {
		switch v := value.(type) {
		case string:
			b.String(v)
		case float64:
			b.Number(v)
		case bool:
			b.Bool(v)
		case nil:
			b.Null()
		}
	}
}

// Object starts an object. For each member, call Key and then a function for its value. Then call End.
func (b *Buffer) Object() { *b = append(*b, Object) }

// MixedArray starts an object with the number of its members. Refer to [Buffer.Object].
//
// Parameters:
//   - count: the number of members. Programs that read the object ignore it.
func (b *Buffer) MixedArray(count int) { b.list(MixedArray, count) }

// Array starts a list. The values follow it, and it has no end.
//
// Parameters:
//   - count: the number of values.
func (b *Buffer) Array(count int) { b.list(Array, count) }

// list writes a type and a number of values.
//
// Parameters:
//   - kind: the type.
//   - count: the number of values.
func (b *Buffer) list(kind byte, count int) {
	*b = binary.BigEndian.AppendUint32(append(*b, kind), uint32(count))
}

// End writes the end of an object.
func (b *Buffer) End() { *b = append(*b, 0, 0, ObjectEnd) }

// Member is a value in an object.
type Member struct {
	Name  string
	Value any
}

// Members is the contents of an object. The order is the same as in the data.
type Members []Member

// Get returns the value with a name, or nil.
//
// Parameters:
//   - name: the name.
func (m Members) Get(name string) any {
	for _, member := range m {
		if member.Name == name {
			return member.Value
		}
	}
	return nil
}

// Text returns the text with a name, or an empty text.
//
// Parameters:
//   - name: the name.
func (m Members) Text(name string) string {
	text, _ := m.Get(name).(string)
	return text
}

// errData is the error for incorrect data.
var errData = fmt.Errorf("the AMF data is not correct: %w", avutil.ErrInvalidData)

// maxDepth is the largest number of objects in objects.
const maxDepth = 16

// Parse reads all values in a message. The Go types of the values are float64, bool, string, [Members] and []any. The value is
// nil for the other types. If the data has an error, the result also has the values before it.
//
// Parameters:
//   - data: the message.
func Parse(data []byte) (values []any, err error) {
	r := reader{data}
	for len(r.data) > 0 {
		v, err := r.value(0)
		if err != nil {
			return values, err
		}
		values = append(values, v)
	}
	return values, nil
}

// reader reads values from the start of its data.
type reader struct{ data []byte }

// next returns the next bytes, or an error if there is not sufficient data.
//
// Parameters:
//   - n: the number of bytes.
func (r *reader) next(n int) ([]byte, error) {
	if n > len(r.data) {
		return nil, errData
	}
	part := r.data[:n]
	r.data = r.data[n:]
	return part, nil
}

// number reads an integer.
//
// Parameters:
//   - size: the number of bytes.
func (r *reader) number(size int) (v uint64, err error) {
	data, err := r.next(size)
	for _, b := range data {
		v = v<<8 | uint64(b)
	}
	return v, err
}

// text reads a text that has its size before it.
//
// Parameters:
//   - sizeBytes: the number of bytes of the size.
func (r *reader) text(sizeBytes int) (string, error) {
	size, err := r.number(sizeBytes)
	if err != nil {
		return "", err
	}
	data, err := r.next(int(size))
	return string(data), err
}

// value reads one value. Refer to [Parse].
//
// Parameters:
//   - depth: the number of objects that contain the value.
func (r *reader) value(depth int) (any, error) {
	kind, err := r.number(1)
	if err != nil || depth > maxDepth {
		return nil, errData
	}
	switch kind {
	case Number:
		bits, err := r.number(8)
		return math.Float64frombits(bits), err
	case Bool:
		v, err := r.number(1)
		return v != 0, err
	case String:
		return r.text(2)
	case LongString:
		return r.text(4)
	case Null, Undefined, Unsupported:
		return nil, nil
	case Reference:
		_, err := r.next(2)
		return nil, err
	case Date:
		_, err := r.next(10)
		return nil, err
	case MixedArray:
		if _, err := r.next(4); err != nil {
			return nil, err
		}
		return r.members(depth + 1)
	case Object:
		return r.members(depth + 1)
	case Array:
		count, err := r.number(4)
		if err != nil || count > uint64(len(r.data)) { // Each value has one byte or more.
			return nil, errData
		}
		list := []any{}
		for range count {
			v, err := r.value(depth + 1)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		return list, nil
	}
	return nil, errData
}

// members reads the contents of an object.
//
// Parameters:
//   - depth: refer to [reader.value].
func (r *reader) members(depth int) (any, error) {
	list := Members{}
	for {
		name, err := r.text(2)
		if err != nil {
			return nil, err
		}
		if name == "" {
			if end, err := r.number(1); end != ObjectEnd || err != nil {
				return nil, errData
			}
			return list, nil
		}
		v, err := r.value(depth)
		if err != nil {
			return nil, err
		}
		list = append(list, Member{name, v})
	}
}
