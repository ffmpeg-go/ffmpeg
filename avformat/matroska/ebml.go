// EBML, the binary format of Matroska files
// Copyright (c) 2003-2008 The FFmpeg project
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

// Ported to Go from libavformat/matroskadec.c in FFmpeg 9.1.

// Package matroska contains the demuxers and the muxers for Matroska and WebM files.
//
// These files use the format EBML: a tree of elements, each with a number, a length and contents. Refer to syntax for the
// parts of the tree that the program knows, and to schema.go for the elements of Matroska.
package matroska

import (
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"reflect"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	unknownLength = math.MaxUint64 // The length of an element that ends when an element of a higher level starts.

	maxDepth = 16 // The largest number of levels in the tree.

	// These constants control the search for damaged data in a file that is not seekable. An unknown element counts as
	// unknownCost bytes.
	skipThreshold = 1 << 20
	unknownCost   = 50 << 10

	idVoid  = 0xEC
	idCRC   = 0xBF
	idTrack = 0xAE
)

// kind is the type of the contents of an element.
type kind uint8

const (
	kindIgnored kind = iota
	kindUint
	kindInt
	kindFloat
	kindString
	kindBinary
	kindMaster // The element contains other elements.
	kindStop   // The parser stops before the element.
)

// maxLengths contains the largest length for each type. Zero permits all lengths.
var maxLengths = [...]uint64{
	kindIgnored: unknownLength - 1, kindUint: 8, kindInt: 8, kindFloat: 8, kindString: 1 << 24, kindBinary: 1 << 28, kindStop: 0,
}

// These types are for blank fields in the description of an element. The program ignores the elements of the first type. It
// stops before the elements of the second type.
type (
	ignored struct{}
	stop    struct{}
)

// blob is an element that contains bytes. Its memory can come from a pool.
type blob struct {
	Data     []byte
	Position int64 // The position of the data in the file.
	buffer   *avutil.Buffer
}

// release returns the memory to the pool.
func (b *blob) release() {
	if b.buffer != nil {
		b.buffer.Release()
	}
	*b = blob{}
}

// counted is a value with the number of times that the element occurred.
type counted[T any] struct {
	Value T
	Count int
}

// add counts the element.
func (c *counted[T]) add() { c.Count++ }

// counter is the interface of all types of counted.
type counter interface{ add() }

// element describes an element that can occur at one place in the tree.
type element struct {
	id       uint32
	kind     kind
	top      bool // The element is directly in the segment.
	list     bool // The element can occur several times. The field is a slice.
	counted  bool // The field has the type counted.
	field    int  // The position of the field in the structure.
	fallback reflect.Value
	child    *syntax
}

// syntax lists the elements that can occur in a master element.
type syntax struct {
	elements []element
	parent   *syntax // It is nil if the parser must not go to a higher level.
}

// find returns the description of an element, or nil.
//
// Parameters:
//   - id: the number of the element.
func (s *syntax) find(id uint32) *element {
	for i := range s.elements {
		if s.elements[i].id == id {
			return &s.elements[i]
		}
	}
	return nil
}

// newSyntax makes the syntax from the fields of a structure.
//
// The tag "ebml" of a field contains the hexadecimal numbers of the elements. The word "top" marks the elements that are
// directly in the segment. The tag "default" contains the value of an element that is empty or absent. The type of the
// field selects the type of the element. A structure is a master element, and a slice is for an element that can occur
// several times.
//
// Parameters:
//   - t: the type of the structure.
//   - parent: the syntax of the element that contains this one, or nil.
//   - known: the results for other types. A type can contain itself.
func newSyntax(t reflect.Type, parent *syntax, known map[reflect.Type]*syntax) *syntax {
	if s := known[t]; s != nil {
		return s
	}
	s := &syntax{parent: parent}
	known[t] = s
	for i := range t.NumField() {
		field := t.Field(i)
		e := element{field: i}
		var ids []uint32
		for _, word := range strings.Fields(field.Tag.Get("ebml")) {
			if word == "top" {
				e.top = true
				continue
			}
			id, err := strconv.ParseUint(word, 16, 32)
			if err != nil {
				panic(err)
			}
			ids = append(ids, uint32(id))
		}
		if len(ids) == 0 {
			continue // The field is for the demuxer.
		}
		contents := field.Type
		if e.list = contents.Kind() == reflect.Slice; e.list {
			contents = contents.Elem()
		} else if e.counted = reflect.PointerTo(contents).Implements(reflect.TypeFor[counter]()); e.counted {
			contents = contents.Field(0).Type
		}
		e.kind = kindOf(contents)
		if e.kind == kindMaster {
			e.child = newSyntax(contents, s, known)
		}
		e.fallback = parseDefault(contents, field.Tag.Get("default"))
		for _, e.id = range ids {
			s.elements = append(s.elements, e)
		}
	}
	return s
}

// kindOf returns the type of an element.
//
// Parameters:
//   - t: the type of the field.
func kindOf(t reflect.Type) kind {
	switch t {
	case reflect.TypeFor[ignored]():
		return kindIgnored
	case reflect.TypeFor[stop]():
		return kindStop
	case reflect.TypeFor[blob]():
		return kindBinary
	}
	switch t.Kind() {
	case reflect.Uint64:
		return kindUint
	case reflect.Int64:
		return kindInt
	case reflect.Float64:
		return kindFloat
	case reflect.Pointer:
		return kindString
	}
	return kindMaster
}

// parseDefault converts the default value of an element to the type of its field.
//
// Parameters:
//   - t: the type.
//   - text: the value, or an empty text for zero.
func parseDefault(t reflect.Type, text string) reflect.Value {
	value := reflect.New(t).Elem()
	if text == "" {
		return value
	}
	var err error
	switch t.Kind() {
	case reflect.Uint64, reflect.Int64:
		var number int64
		if number, err = strconv.ParseInt(text, 10, 64); err == nil {
			value.Set(reflect.ValueOf(number).Convert(t))
		}
	case reflect.Float64:
		var number float64
		number, err = strconv.ParseFloat(text, 64)
		value.SetFloat(number)
	case reflect.Pointer:
		value.Set(reflect.ValueOf(&text))
	default:
		err = errors.New("the element cannot have a default value")
	}
	if err != nil {
		panic(err)
	}
	return value
}

// level is a master element that the parser examines.
type level struct {
	start  uint64
	length uint64 // The number of bytes, or unknownLength.
}

// outcome is the result of the parser for one element.
type outcome int

const (
	outcomeMore    outcome = iota // The level can contain more elements.
	outcomeStopped                // The parser is before an element of the type stop.
	outcomeEnded                  // This was the last element of the level.
)

// parser reads the tree of elements.
type parser struct {
	r      *avformat.Reader
	warn   func(message string)
	levels []level
	id     uint32 // The number of the next element if the parser already read it, or zero.

	// lastGood is the position of the last element that was correct. After an error, the search for the next correct
	// element starts there. It is -1 if it is not known.
	lastGood int64
	unknown  int  // The number of unknown elements after the last correct one.
	live     bool // The file can end at any position.

	maxTracks int // The largest number of tracks.

	// entered is a function that gets each master element before its contents.
	entered func(e *element, position, start int64)
}

// idSize returns the number of bytes of the number of an element.
//
// Parameters:
//   - id: the number.
func idSize(id uint32) int64 { return int64(bits.Len32(id)+6) / 8 }

// problem reports an error in the file.
//
// Parameters:
//   - format, args: the message, as for fmt.Sprintf.
func (p *parser) problem(format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	p.warn(message)
	return fmt.Errorf("%s: %w", message, avutil.ErrInvalidData)
}

// ended returns the error for the end of the file.
//
// Parameters:
//   - permitted: the file can end at this position.
func (p *parser) ended(permitted bool) error {
	if err := p.r.Err(); err != nil {
		return err
	}
	if permitted {
		return io.EOF
	}
	return io.ErrUnexpectedEOF
}

// readNumber reads a number with a variable size. The number of zero bits at its start gives the size.
//
// Parameters:
//   - r: the reader.
//   - most: the largest size.
//
// The result contains the value and the size. The size is zero if the file ends before the number. It is negative if the
// file ends in the number or if the number is not correct.
func readNumber(r *avformat.Reader, most int) (value uint64, size int) {
	first := r.Byte()
	if r.EOF() {
		return 0, 0
	}
	if size = bits.LeadingZeros8(first) + 1; size > most {
		return 0, -1
	}
	value = uint64(first) &^ (0x80 >> (size - 1))
	for range size - 1 {
		value = value<<8 | uint64(r.Byte())
	}
	if r.EOF() {
		return 0, -1
	}
	return value, size
}

// number reads a number with a variable size from the file.
//
// Parameters:
//   - most: the largest size.
//   - last: the file can end before the number.
func (p *parser) number(most int, last bool) (uint64, int, error) {
	value, size := readNumber(p.r, most)
	switch {
	case size > 0:
		return value, size, nil
	case p.r.EOF():
		return 0, 0, p.ended(last && size == 0)
	}
	return 0, 0, p.problem("incorrect EBML number before position %d", p.r.Tell())
}

// length reads the length of an element.
func (p *parser) length() (uint64, int, error) {
	length, size, err := p.number(8, false)
	if err == nil && length+1 == 1<<(7*size) {
		length = unknownLength // All bits are 1.
	}
	return length, size, err
}

// pop goes back to the higher level.
func (p *parser) pop() { p.levels = p.levels[:len(p.levels)-1] }

// reset prepares the parser for elements that are directly in the segment.
//
// Parameters:
//   - id: the number of the next element if the parser already read it, or zero.
//   - position: the new position in the file, or -1 to keep it.
func (p *parser) reset(id uint32, position int64) error {
	var err error
	if position >= 0 {
		err = p.r.SeekTo(position)
	} else {
		position = p.r.Tell()
	}
	if cap(p.levels) == 0 {
		p.levels = make([]level, 1, maxDepth) // After the end of the segment, the memory still has its limits.
	}
	p.id, p.levels, p.unknown = id, p.levels[:1], 0
	if p.lastGood = position; id != 0 {
		p.lastGood -= idSize(id)
	}
	return err
}

// parse reads one element and all elements in it.
//
// Parameters:
//   - s: the elements that are possible at this place.
//   - data: the structure that gets the contents, or the zero value to ignore them.
func (p *parser) parse(s *syntax, data reflect.Value) (outcome, error) {
	position := p.r.Tell()
	start := position
	if p.id == 0 {
		number, size, err := p.number(4, true)
		if err != nil {
			return p.endOfFile(position, err)
		}
		p.id = uint32(number) | 1<<(7*size)
		start += int64(size)
	} else {
		position -= idSize(p.id)
	}
	id := p.id
	e := s.find(id)
	known := e != nil || id == idVoid || id == idCRC
	if !known && p.belongsHigher(s, id) {
		p.pop()
		return outcomeEnded, nil
	}
	if e == nil {
		e = &element{id: id}
	}

	var field reflect.Value
	if data.IsValid() && e.kind != kindIgnored && e.kind != kindStop {
		if field = data.Field(e.field); e.list {
			if id == idTrack && field.Len() >= p.maxTracks {
				return 0, fmt.Errorf("the file has more than %d tracks; refer to the option max_streams", p.maxTracks)
			}
			// The list gets the element also if the element is damaged.
			field.Set(reflect.Append(field, reflect.Zero(field.Type().Elem())))
			field = field.Index(field.Len() - 1)
		}
	}
	if e.kind == kindStop {
		return outcomeStopped, nil
	}
	p.id = 0
	length, size, err := p.length()
	if err != nil {
		return 0, err
	}
	start += int64(size)
	result, err := p.check(e, known, position, start, length)
	if err != nil {
		return 0, err
	}
	switch {
	case e.kind == kindIgnored || !field.IsValid() && length != unknownLength:
		err = p.skip(length)
	case e.kind == kindMaster:
		var inner outcome
		if inner, err = p.enter(e, field, position, start, length); err == nil && inner == outcomeStopped {
			return inner, nil
		}
	default:
		err = p.value(e, field, start, int(length))
	}
	if err != nil {
		return 0, err
	}
	if result == outcomeEnded {
		at := uint64(p.r.Tell())
		for n := len(p.levels); n > 0 && at == p.levels[n-1].start+p.levels[n-1].length; n-- {
			p.pop()
		}
	}
	return result, nil
}

// endOfFile finds the result if there is no element at the present position.
//
// Parameters:
//   - position: the position before the program read the number of the element.
//   - err: the error.
func (p *parser) endOfFile(position int64, err error) (outcome, error) {
	if err != io.EOF {
		return 0, err
	}
	if p.live {
		return outcomeStopped, nil
	}
	if n := len(p.levels); n > 0 && position == p.r.Tell() {
		if p.levels[n-1].length == unknownLength {
			p.pop() // A level without a length ends at the end of the file.
			return outcomeEnded, nil
		}
		p.warn(fmt.Sprintf("File ended prematurely at pos. %d", position))
	}
	return 0, err
}

// belongsHigher tells if an element ends the present level, because the element belongs to a higher level. This is only
// possible if the length of the level is not known.
//
// Parameters:
//   - s: the elements that are possible at this place.
//   - id: the number of the element.
func (p *parser) belongsHigher(s *syntax, id uint32) bool {
	n := len(p.levels)
	if n == 0 || p.levels[n-1].length != unknownLength {
		return false
	}
	for s = s.parent; s != nil; s = s.parent {
		if s.find(id) != nil {
			return true
		}
	}
	return false
}

// check examines the length of an element.
//
// Parameters:
//   - e: the element.
//   - known: the element is possible at this place.
//   - position: the position of the element.
//   - start: the position of its contents.
//   - length: the length of its contents.
//
// The result tells if the element ends its level.
func (p *parser) check(e *element, known bool, position, start int64, length uint64) (outcome, error) {
	result, good := outcomeMore, known
	if n := len(p.levels); n > 0 {
		outer := p.levels[n-1]
		switch {
		case length != unknownLength && outer.length != unknownLength:
			end, last := uint64(start)+length, outer.start+outer.length
			if end > last {
				return 0, p.problem("Element at %d ending at %d exceeds containing master element ending at %d", position, end, last)
			}
			if end == last {
				result = outcomeEnded
			}
		case length != unknownLength:
		case outer.length != unknownLength:
			return 0, p.problem("Unknown-sized element at %d inside parent with finite size", position)
		case e.id != idCluster && e.kind == kindMaster:
			p.warn(fmt.Sprintf("Found unknown-length element 0x%X other than a cluster at %d. Spec-incompliant, but parsing will nevertheless be attempted.", e.id, position))
			good = false
		}
	}
	if most := maxLengths[e.kind]; most != 0 && length > most {
		return 0, p.problem("Invalid length %d of the element 0x%X at %d", length, e.id, position)
	}
	if !p.r.Seekable() {
		// Damaged data looks like unknown elements. The program cannot go back in this file. Thus it must not skip too many
		// bytes because of unknown elements. After several unknown elements, the distance to the last correct element is
		// also important.
		if known {
			p.unknown = 0
		} else {
			distance := int64(length) + unknownCost*int64(p.unknown)
			if p.unknown++; p.unknown > 3 {
				distance += start - p.lastGood
			}
			if distance > skipThreshold {
				return 0, p.problem("Unknown element 0x%X at pos. %d with length %d considered as invalid data", e.id, position, length)
			}
		}
	}
	if good {
		p.lastGood = position
	}
	return result, nil
}

// skip ignores the contents of an element.
//
// Parameters:
//   - length: the length of the contents.
func (p *parser) skip(length uint64) error {
	if length == 0 {
		return nil
	}
	if length > math.MaxInt32 || p.missing(int64(length)) {
		return p.ended(false)
	}
	// It is possible to go to a position after the end of the file. Thus read the last byte.
	if err := p.r.Skip(int64(length) - 1); err != nil && err != io.EOF {
		return err
	}
	return p.confirm()
}

// missing tells if the file is too short for the next bytes.
//
// Parameters:
//   - length: the number of bytes.
func (p *parser) missing(length int64) bool {
	size := p.r.Size()
	return size > 0 && length > 1 && size-p.r.Tell() < length
}

// confirm reads one byte and tells if the file has it.
func (p *parser) confirm() error {
	p.r.Byte()
	return p.complete()
}

// complete returns an error if the program tried to read after the end of the file.
func (p *parser) complete() error {
	if p.r.EOF() {
		return p.ended(false)
	}
	return nil
}

// enter reads the contents of a master element.
//
// Parameters:
//   - e: the element.
//   - data: the structure that gets the contents, or the zero value.
//   - position: the position of the element.
//   - start: the position of its contents.
//   - length: the length of its contents.
func (p *parser) enter(e *element, data reflect.Value, position, start int64, length uint64) (outcome, error) {
	if len(p.levels) >= maxDepth {
		return 0, fmt.Errorf("the file has more than %d levels: %w", maxDepth, avutil.ErrUnsupported)
	}
	p.levels = append(p.levels, level{uint64(start), length})
	p.entered(e, position, start)
	if data.IsValid() {
		e.child.setDefaults(data)
		if length == 0 {
			p.pop()
			return outcomeMore, nil
		}
	}
	for {
		result, err := p.parse(e.child, data)
		if err != nil || result == outcomeStopped {
			return result, err
		}
		if result == outcomeEnded {
			return outcomeMore, nil
		}
	}
}

// setDefaults gives the fields for numbers and texts their default values.
//
// Parameters:
//   - data: the structure.
func (s *syntax) setDefaults(data reflect.Value) {
	for i := range s.elements {
		e := &s.elements[i]
		if e.list || e.kind < kindUint || e.kind > kindString || e.kind == kindString && e.fallback.IsNil() {
			continue
		}
		e.scalar(data.Field(e.field)).Set(e.fallback)
	}
}

// scalar returns the part of a field that contains the value.
//
// Parameters:
//   - field: the field.
func (e *element) scalar(field reflect.Value) reflect.Value {
	if e.counted {
		return field.Field(0)
	}
	return field
}

// value reads the contents of an element that is not a master element.
//
// Parameters:
//   - e: the element.
//   - field: the field that gets the value.
//   - start: the position of the contents.
//   - length: the length of the contents.
func (p *parser) value(e *element, field reflect.Value, start int64, length int) error {
	to := e.scalar(field)
	switch e.kind {
	case kindBinary:
		return p.blob(to.Addr().Interface().(*blob), start, length)
	case kindString:
		if length == 0 && !e.fallback.IsNil() {
			to.Set(e.fallback)
			break
		}
		data, buffer, err := p.bytes(length)
		if err != nil {
			return err
		}
		text, _, _ := strings.Cut(string(data), "\x00")
		if buffer != nil {
			buffer.Release()
		}
		to.Set(reflect.ValueOf(&text))
	default:
		if length == 0 {
			to.Set(e.fallback)
			break
		}
		var number uint64
		for range length {
			number = number<<8 | uint64(p.r.Byte())
		}
		if err := p.complete(); err != nil {
			return err
		}
		switch unused := 64 - 8*length; {
		case e.kind == kindUint:
			to.SetUint(number)
		case e.kind == kindInt:
			to.SetInt(int64(number<<unused) >> unused)
		case length == 4:
			to.SetFloat(float64(math.Float32frombits(uint32(number))))
		case length == 8:
			to.SetFloat(math.Float64frombits(number))
		default:
			return p.problem("Invalid element at %d", start)
		}
	}
	if e.counted {
		field.Addr().Interface().(counter).add()
	}
	return nil
}

// largeBlock is the size from which the program does not trust the length of an element if it does not know the size of
// the file.
const largeBlock = 1 << 20

// bytes reads a block of data.
//
// Parameters:
//   - length: the number of bytes.
//
// The result contains the data and the buffer that contains it. The buffer is nil if the data does not come from a pool.
func (p *parser) bytes(length int) ([]byte, *avutil.Buffer, error) {
	if p.missing(int64(length)) {
		return nil, nil, p.ended(false)
	}
	if length <= largeBlock || p.r.Size() > 0 {
		b := avutil.NewBuffer(length)
		if p.r.Read(b.Data[:length]) != length {
			b.Release()
			return nil, nil, p.ended(false)
		}
		return b.Data[:length], b, nil
	}
	var data []byte
	for len(data) < length {
		n := min(length-len(data), max(largeBlock, len(data)))
		data = append(data, make([]byte, n)...)
		if p.r.Read(data[len(data)-n:]) != n {
			return nil, nil, p.ended(false)
		}
	}
	return data, nil, nil
}

// blob reads the contents of an element that contains bytes.
//
// Parameters:
//   - b: the field that gets the data.
//   - start: the position of the contents.
//   - length: the length of the contents.
func (p *parser) blob(b *blob, start int64, length int) error {
	b.release()
	data, buffer, err := p.bytes(length)
	if err != nil {
		return err
	}
	*b = blob{Data: data, Position: start, buffer: buffer}
	return nil
}
