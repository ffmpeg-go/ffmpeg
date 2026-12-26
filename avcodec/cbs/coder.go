// Reader and writer of syntax elements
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

// Ported to Go from libavcodec/cbs.c and libavcodec/cbs_h2645.c in FFmpeg 9.1.

package cbs

import (
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// Coder reads or writes the syntax elements of a header. One function describes the syntax of a header for the two
// directions: each method gets a pointer to a value. It reads the value from the data, or writes it to the data.
//
// The names of the values are the names in the specification of the codec. The coder uses them in the messages and in the
// list of elements that the filter trace_headers shows. A value of an array also has its indexes.
//
// A method that finds an error does not return. [Stream] catches the error. Thus a function that describes a syntax does
// not examine errors.
type Coder struct {
	reader  bitio.Reader
	writer  bitio.Writer
	writing bool
	log     func(line string) // It gets each element that the coder reads. It is nil if this is not necessary.
}

// failure is the value of a panic that a method of [Coder] starts.
type failure struct{ err error }

// NewReader returns a coder that reads.
//
// Parameters:
//   - data: the data.
func NewReader(data []byte) *Coder { return &Coder{reader: bitio.NewReader(data)} }

// NewWriter returns a coder that writes.
func NewWriter() *Coder { return &Coder{writing: true} }

// Try calls a function that uses a coder, and returns the error of the coder.
//
// Parameters:
//   - f: the function.
func Try(f func()) (err error) {
	defer func() {
		switch v := recover().(type) {
		case nil:
		case failure:
			err = v.err
		default:
			panic(v)
		}
	}()
	f()
	return nil
}

// Stop stops the function that uses the coder.
//
// Parameters:
//   - err: the cause.
func (c *Coder) Stop(err error) { panic(failure{err}) }

// Fail stops the function that uses the coder because the data are not correct.
//
// Parameters:
//   - format, values: the message.
func (c *Coder) Fail(format string, values ...any) {
	c.Stop(fmt.Errorf(format+": %w", append(values, avutil.ErrInvalidData)...))
}

// Writing tells if the coder writes.
func (c *Coder) Writing() bool { return c.writing }

// Reading tells if the coder reads.
func (c *Coder) Reading() bool { return !c.writing }

// Position returns the number of bits from the start of the data.
func (c *Coder) Position() int {
	if c.writing {
		return c.writer.Len()
	}
	return c.reader.Position()
}

// Left returns the number of bits that the coder did not read yet.
func (c *Coder) Left() int { return c.reader.Left() }

// Aligned tells if the position is at the start of a byte.
func (c *Coder) Aligned() bool { return c.Position()&7 == 0 }

// Peek returns a copy of the reader. The caller can use it to examine the next bits.
func (c *Coder) Peek() bitio.Reader { return c.reader }

// Rest returns the bytes that the coder did not read yet. The position must be at the start of a byte.
func (c *Coder) Rest() []byte { return c.reader.Rest() }

// Take aligns the writer and returns the bytes that it wrote. Then the coder writes the start of new data.
func (c *Coder) Take() []byte {
	data := c.writer.Bytes()
	c.writer = bitio.Writer{}
	return data
}

// Written returns a copy of the last bits that the coder read or wrote. The copy starts at the start of a byte.
//
// Parameters:
//   - start: the position of the first bit, which must be at the start of a byte.
//   - data: the data that the coder reads. The function does not use it if the coder writes.
func (c *Coder) Written(start int, data []byte) []byte {
	if c.writing {
		copied := c.writer // The copy does not align the original.
		data = copied.Bytes()
	}
	return append([]byte(nil), data[start/8:(c.Position()+7)/8]...)
}

// ReadBits reads bits that are a part of an element.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
//   - name: the name of the element.
func (c *Coder) ReadBits(n int, name string) uint32 {
	if c.reader.Left() < n {
		c.Fail("%s: the data end too early", name)
	}
	return c.reader.Bits(n)
}

// WriteBits writes bits that are a part of an element.
//
// Parameters:
//   - n: the number of bits, from 0 to 32.
//   - v: the bits.
func (c *Coder) WriteBits(n int, v uint32) { c.writer.Bits(n, v) }

// WriteBytes writes complete bytes.
//
// Parameters:
//   - data: the bytes.
func (c *Coder) WriteBytes(data []byte) { c.writer.Append(data) }

// Check stops if a value is not in a range.
//
// Parameters:
//   - name: the name of the element.
//   - v, low, high: the value and the limits.
func (c *Coder) Check(name string, v, low, high int) {
	if v < low || v > high {
		c.Fail("%s is %d, but it must be from %d to %d", name, v, low, high)
	}
}

// Range codes an unsigned number that has limits.
//
// Parameters:
//   - n: the number of bits, from 1 to 32.
//   - name: the name of the element.
//   - v: the number.
//   - low, high: the limits.
//   - index: the indexes, if the number is a part of an array.
func (c *Coder) Range(n int, name string, v *int, low, high int, index ...int) {
	if c.writing {
		c.Check(name, *v, low, high)
		c.writer.Bits(n, uint32(*v))
		return
	}
	start := c.reader
	value := int(c.ReadBits(n, name))
	c.Trace(start, name, value, index...)
	c.Check(name, value, low, high)
	*v = value
}

// U codes an unsigned number.
//
// Parameters:
//   - n, name, v, index: refer to [Coder.Range].
func (c *Coder) U(n int, name string, v *int, index ...int) {
	c.Range(n, name, v, 0, 1<<uint(n)-1, index...)
}

// S codes a signed number.
//
// Parameters:
//   - n, name, v, index: refer to [Coder.Range].
func (c *Coder) S(n int, name string, v *int, index ...int) {
	limit := 1 << uint(n-1)
	c.SignedRange(n, name, v, -limit, limit-1, index...)
}

// SignedRange codes a signed number that has limits.
//
// Parameters:
//   - n, name, v, low, high, index: refer to [Coder.Range].
func (c *Coder) SignedRange(n int, name string, v *int, low, high int, index ...int) {
	if c.writing {
		c.Range(n, name, v, low, high)
		return
	}
	start := c.reader
	value := int(int32(c.ReadBits(n, name)<<uint(32-n)) >> uint(32-n))
	c.Trace(start, name, value, index...)
	c.Check(name, value, low, high)
	*v = value
}

// Flag codes one bit.
//
// Parameters:
//   - name, v, index: refer to [Coder.Range].
func (c *Coder) Flag(name string, v *bool, index ...int) {
	number := 0
	if *v {
		number = 1
	}
	c.Range(1, name, &number, 0, 1, index...)
	*v = number != 0
}

// FlagIf codes one bit if the data have it. If not, it is the same as [Coder.Infer].
//
// Parameters:
//   - present: true if the data have the bit.
//   - name, v, index: refer to [Coder.Range].
//   - usual: the value of a bit that is not in the data.
func (c *Coder) FlagIf(present bool, name string, v *bool, usual bool, index ...int) {
	if present {
		c.Flag(name, v, index...)
	} else {
		c.Infer(name, v, usual)
	}
}

// Fixed codes an element that always has the same value.
//
// Parameters:
//   - n, name, index: refer to [Coder.Range].
//   - value: the value.
func (c *Coder) Fixed(n int, name string, value int, index ...int) {
	c.Range(n, name, &value, value, value, index...)
}

// Infer gives an element the value that it has when it is not in the data. If the coder writes, the element must already have
// this value.
//
// Parameters:
//   - name: the name of the element.
//   - v: the element.
//   - value: the value.
func (c *Coder) Infer[T comparable](name string, v *T, value T) {
	if c.writing && *v != value {
		c.Fail("%s is %v, but it must be %v", name, *v, value)
	}
	*v = value
}

// Assume is the same as [Coder.Infer], but if the coder writes, the element can have any value.
//
// Parameters:
//   - v, value: refer to [Coder.Infer].
func (c *Coder) Assume[T comparable](v *T, value T) {
	if c.Reading() {
		*v = value
	}
}

// UE codes an unsigned Exp-Golomb code.
//
// Parameters:
//   - name, v, low, high, index: refer to [Coder.Range].
func (c *Coder) UE(name string, v *int, low, high int, index ...int) {
	if c.writing {
		c.Check(name, *v, low, high)
		c.writeGolomb(uint32(*v))
		return
	}
	start := c.reader
	value := int(c.readGolomb(name))
	c.Trace(start, name, value, index...)
	c.Check(name, value, low, high)
	*v = value
}

// SE codes a signed Exp-Golomb code.
//
// Parameters:
//   - name, v, low, high, index: refer to [Coder.Range].
func (c *Coder) SE(name string, v *int, low, high int, index ...int) {
	if c.writing {
		c.Check(name, *v, low, high)
		if *v > 0 {
			c.writeGolomb(uint32(2**v - 1))
		} else {
			c.writeGolomb(uint32(-2 * *v))
		}
		return
	}
	start := c.reader
	value := int(c.readGolomb(name))
	if value&1 != 0 {
		value = value>>1 + 1
	} else {
		value = -(value >> 1)
	}
	c.Trace(start, name, value, index...)
	c.Check(name, value, low, high)
	*v = value
}

// readGolomb reads an unsigned Exp-Golomb code.
//
// Parameters:
//   - name: the name of the element.
func (c *Coder) readGolomb(name string) uint32 {
	zeros := c.reader.Zeros(32)
	if zeros > 31 || c.reader.Left() < zeros {
		c.Fail("%s: the Exp-Golomb code is not correct", name)
	}
	return uint32(1<<uint(zeros)-1) + c.reader.Bits(zeros)
}

// writeGolomb writes an unsigned Exp-Golomb code.
//
// Parameters:
//   - v: the number. It is not the largest number of 32 bits.
func (c *Coder) writeGolomb(v uint32) {
	size := bits.Len32(v + 1)
	c.writer.Bits(size-1, 0)
	c.writer.Bits(size, v+1)
}

// Bytes codes an array of bytes. Each byte is one element.
//
// Parameters:
//   - name: the name of the elements.
//   - data: the bytes.
//   - first: the index of the first byte in the list of elements.
func (c *Coder) Bytes(name string, data []byte, first int) {
	switch {
	case c.writing:
		for _, b := range data {
			c.writer.Bits(8, uint32(b))
		}
	case c.log == nil && c.Aligned() && len(data)*8 <= c.Left():
		copy(data, c.reader.Rest())
		c.reader.Skip(len(data) * 8)
	default:
		for i := range data {
			value := 0
			c.U(8, name, &value, first+i)
			data[i] = byte(value)
		}
	}
}

// Raw codes bytes that the filter trace_headers does not show, for example a compressed picture. The position must be at the
// start of a byte. If the coder reads, the result uses the memory of the unit.
//
// Parameters:
//   - name: the name of the bytes, for an error.
//   - data: the bytes.
//   - size: the number of bytes, if the coder reads.
func (c *Coder) Raw(name string, data *[]byte, size int) {
	if c.writing {
		c.writer.Append(*data)
		return
	}
	rest := c.reader.Rest()
	if size > len(rest) {
		c.Fail("%s: the data end too early", name)
	}
	*data = rest[:size:size]
	c.reader.Skip(size * 8)
}

// Within calls a function that can read only the next bytes. Then the position is after these bytes.
//
// Parameters:
//   - size: the number of bytes. If the position is not at the start of a byte, this byte is the first one.
//   - f: the function.
func (c *Coder) Within(size int, f func()) {
	outer := c.reader
	c.reader = outer.Limit(size)
	f()
	outer.SetPosition((outer.Position()/8 + size) * 8)
	c.reader = outer
}

// MaxUE is the largest number for [Coder.UE].
const MaxUE = math.MaxUint32 - 1

// Heading writes a heading to the list of elements.
//
// Parameters:
//   - text: the heading.
func (c *Coder) Heading(text string) {
	if c.log != nil {
		c.log(text)
	}
}

// Trace adds an element to the list of elements.
//
// Parameters:
//   - start: a copy of the reader before the element.
//   - name: the name of the element. It can have constant indexes.
//   - value: the value.
//   - index: the indexes.
func (c *Coder) Trace(start bitio.Reader, name string, value int, index ...int) {
	if c.log != nil {
		c.trace(start, c.reader.Position(), name, value, index)
	}
}

// TraceValue adds an element that contains other elements to the list of elements. The function does not show the bits,
// because they are in the other elements.
//
// Parameters:
//   - start, name, value, index: refer to [Coder.Trace].
func (c *Coder) TraceValue(start bitio.Reader, name string, value int, index ...int) {
	if c.log != nil {
		c.trace(start, start.Position(), name, value, index)
	}
}

// trace writes a line with the position, the name, the bits and the value of an element.
//
// Parameters:
//   - start: a copy of the reader before the element.
//   - end: the position after the element.
//   - name, value, index: refer to [Coder.Trace].
func (c *Coder) trace(start bitio.Reader, end int, name string, value int, index []int) {
	const width = 61 // The width of the columns with the name and the bits.
	for _, i := range index {
		name += "[" + strconv.Itoa(i) + "]"
	}
	position := start.Position()
	var digits strings.Builder
	for range end - position {
		digits.WriteByte('0' + byte(start.Bit()))
	}
	pad := width - len(name)
	if len(name)+digits.Len() >= width {
		pad = digits.Len() + 2
	}
	c.log(fmt.Sprintf("%-10d  %s%*s = %d", position, name, pad, digits.String(), value))
}

// Sized makes a list with a given number of items, if the coder reads. If it writes, the list must have this number of items.
//
// Parameters:
//   - c: the coder.
//   - list: the list.
//   - count: the number of items.
func Sized[T any](c *Coder, list *[]T, count int) []T {
	if c.Reading() {
		*list = make([]T, count)
	}
	if len(*list) != count {
		c.Fail("a list has %d items, but the unit needs %d", len(*list), count)
	}
	return *list
}
