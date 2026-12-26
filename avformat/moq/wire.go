// Numbers and structures of Media over QUIC
// Copyright (c) 2026 The ffmpeg-go authors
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

package moq

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/bits"
	"slices"
	"strings"
)

// largestNumber is the number of bytes of the longest number. Refer to section 8.1 of the transport specification.
const largestNumber = 9

// appendNumber writes a number of variable length at the end of a buffer. The number of ones at the start of the first byte tells how many bytes
// follow it.
//
// Parameters:
//   - dst: the buffer.
//   - v: the number.
func appendNumber(dst []byte, v uint64) []byte {
	const bitsPerByte = 7
	size := max(bits.Len64(v)+bitsPerByte-1, bitsPerByte) / bitsPerByte
	if size >= largestNumber {
		return binary.BigEndian.AppendUint64(append(dst, 0xFF), v)
	}
	v |= uint64(0xFF00>>(size-1)&0xFF) << (8 * (size - 1))
	for i := size - 1; i >= 0; i-- {
		dst = append(dst, byte(v>>(8*i)))
	}
	return dst
}

// appendBytes writes the length of some data and the data at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - data: the data.
func appendBytes[T string | []byte](dst []byte, data T) []byte {
	return append(appendNumber(dst, uint64(len(data))), data...)
}

// byteReader reads from a stream.
type byteReader interface {
	io.Reader
	io.ByteReader
}

// readNumber reads a number from a stream. The error is [io.EOF] only if the stream ends before the number.
//
// Parameters:
//   - r: the stream.
func readNumber(r io.ByteReader) (uint64, error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	more := bits.LeadingZeros8(^first)
	v := uint64(first) & (0x7F >> more)
	for range more {
		b, err := r.ReadByte()
		if err != nil {
			return 0, incomplete(err)
		}
		v = v<<8 | uint64(b)
	}
	return v, nil
}

// incomplete changes the error for the end of a stream, because the stream ended too early.
//
// Parameters:
//   - err: the error.
func incomplete(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// fields reads the fields of a message. After an error, all functions return zero values.
type fields struct {
	data []byte
	err  error
}

// fail stores the first error.
//
// Parameters:
//   - code: the reason for the end of the session.
//   - text: the description.
func (f *fields) fail(code closeCode, text string) {
	if f.err == nil {
		f.err = &sessionError{code: code, text: text}
	}
	f.data = nil
}

// number reads a number.
func (f *fields) number() uint64 {
	if len(f.data) == 0 {
		f.fail(malformedMessage, "a message is too short")
		return 0
	}
	size := bits.LeadingZeros8(^f.data[0]) + 1
	b := f.take(uint64(size))
	if b == nil {
		return 0
	}
	v := uint64(b[0]) & (0x7F >> (size - 1))
	for _, next := range b[1:] {
		v = v<<8 | uint64(next)
	}
	return v
}

// take reads some bytes.
//
// Parameters:
//   - size: the number of bytes.
func (f *fields) take(size uint64) []byte {
	if uint64(len(f.data)) < size {
		f.fail(malformedMessage, "a message is too short")
		return nil
	}
	b := f.data[:size:size]
	f.data = f.data[size:]
	return b
}

// bytes reads a length and that number of bytes.
//
// Parameters:
//   - most: the largest permitted length.
func (f *fields) bytes(most uint64) []byte {
	size := f.number()
	if size > most {
		f.fail(fieldTooLong, "a field is too long")
		return nil
	}
	return f.take(size)
}

// trackName is the full name of a track. The fields of the namespace and the name can contain all bytes.
type trackName struct {
	namespace []string
	name      string
}

// These are the limits of a name. Refer to section 8.7 of the transport specification.
const (
	mostNamespaceFields = 32
	longestName         = 4096
)

// appendNamespace writes a namespace at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - namespace: the fields.
func appendNamespace(dst []byte, namespace []string) []byte {
	dst = appendNumber(dst, uint64(len(namespace)))
	for _, field := range namespace {
		dst = appendBytes(dst, field)
	}
	return dst
}

// namespace reads a namespace.
func (f *fields) namespace() (list []string) {
	count := f.number()
	if count > mostNamespaceFields {
		f.fail(badNamespace, "a namespace has too many fields")
	}
	total := 0
	for i := uint64(0); i < count && f.err == nil; i++ {
		field := f.bytes(longestName)
		if total += len(field); total > longestName {
			f.fail(fieldTooLong, "a namespace is too long")
		} else if len(field) == 0 {
			f.fail(badNamespace, "a namespace has an empty field")
		}
		list = append(list, string(field))
	}
	return list
}

// equal compares two names.
//
// Parameters:
//   - other: the other name.
func (t *trackName) equal(other *trackName) bool {
	return t.name == other.name && slices.Equal(t.namespace, other.namespace)
}

// String returns the name in the form for an address, such as "customer-live--catalog".
func (t *trackName) String() string {
	parts := make([]string, len(t.namespace))
	for i, field := range t.namespace {
		parts[i] = escapeName(field)
	}
	return strings.Join(parts, "-") + "--" + escapeName(t.name)
}

// escapeName replaces the bytes that have a special function in an address with a period and two digits.
//
// Parameters:
//   - text: the name.
func escapeName(text string) string {
	var b strings.Builder
	for _, c := range []byte(text) {
		if c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, ".%02x", c)
		}
	}
	return b.String()
}

// parseTrackName reads a name from an address. Refer to [trackName.String].
//
// Parameters:
//   - text: the text.
func parseTrackName(text string) (t trackName, err error) {
	incorrect := fmt.Errorf("the name %q of a track is not correct", text)
	namespace, name, found := strings.Cut(text, "--")
	if !found {
		return t, incorrect
	}
	if t.name, err = unescapeName(name); err != nil || name == "" || len(t.name) > longestName {
		return t, incorrect
	}
	if namespace == "" {
		return t, nil
	}
	size := len(t.name)
	for part := range strings.SplitSeq(namespace, "-") {
		field, err := unescapeName(part)
		if size += len(field); err != nil || field == "" || size > longestName || len(t.namespace) == mostNamespaceFields {
			return t, incorrect
		}
		t.namespace = append(t.namespace, field)
	}
	return t, nil
}

// unescapeName is the opposite of [escapeName].
//
// Parameters:
//   - text: the text.
func unescapeName(text string) (string, error) {
	var b []byte
	for i := 0; i < len(text); i++ {
		if text[i] != '.' {
			b = append(b, text[i])
			continue
		}
		var c byte
		if len(text)-i < 3 {
			return "", io.ErrUnexpectedEOF
		}
		if _, err := fmt.Sscanf(text[i+1:i+3], "%02x", &c); err != nil {
			return "", err
		}
		b = append(b, c)
		i += 2
	}
	return string(b), nil
}

// property is information about a track or an object. A property with an even number has a value, and a property with an odd number has data.
type property struct {
	kind  uint64
	value uint64
	data  []byte
}

// These are the numbers of the properties. The first group is from the transport specification, and the second group is from the specification of
// the media format (LOC).
const (
	immutableProperty = 0x0B // It contains other properties that a relay must not change.

	timescaleProperty   = 0x08 // The number of units in one second.
	audioConfigProperty = 0x0F // The extradata of an audio stream.
	timestampProperty   = 0x10
	videoConfigProperty = 0x0D // The extradata of a video stream.
)

// properties is a list of properties. The options of the first message and the details of an error have the same form.
type properties []property

// appendTo writes the list at the end of a buffer. The numbers must be in ascending order.
//
// Parameters:
//   - dst: the buffer.
func (p properties) appendTo(dst []byte) []byte {
	last := uint64(0)
	for _, one := range p {
		dst = appendNumber(dst, one.kind-last)
		last = one.kind
		if one.kind%2 == 0 {
			dst = appendNumber(dst, one.value)
		} else {
			dst = appendBytes(dst, one.data)
		}
	}
	return dst
}

// properties reads properties until the end of the data.
func (f *fields) properties() (list properties) {
	kind := uint64(0)
	for len(f.data) > 0 {
		delta := f.number()
		if delta > math.MaxUint64-kind {
			f.fail(deltaOverflow, "the number of a property is too large")
			break
		}
		kind += delta
		one := property{kind: kind}
		if kind%2 == 0 {
			one.value = f.number()
		} else {
			one.data = f.bytes(math.MaxUint16)
		}
		if f.err != nil {
			break
		}
		list = append(list, one)
	}
	return list
}

// find returns a property, or nil. It also examines the properties that a relay must not change.
//
// Parameters:
//   - kind: the number of the property.
func (p properties) find(kind uint64) *property {
	for i := range p {
		if p[i].kind == kind {
			return &p[i]
		}
		if p[i].kind == immutableProperty {
			inner := fields{data: p[i].data}
			if found := inner.properties().find(kind); found != nil {
				return found
			}
		}
	}
	return nil
}
