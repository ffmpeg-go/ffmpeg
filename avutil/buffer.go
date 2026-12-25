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

package avutil

import (
	"math/bits"
	"sync"
	"sync/atomic"
)

// Buffer is a block of memory with a reference count. It comes from a pool and goes back to the pool when
// the last owner releases it. Thus the steady state of a conversion does not allocate memory.
type Buffer struct {
	// Data has the size that the caller asked for. Its address is a multiple of 8.
	Data []byte

	references atomic.Int32
	class      int
	mapping    *mapping // The origin of the memory if it is from a device. Then Data is empty.
	readOnly   bool     // Nothing may change the contents.
}

// bufferPools holds free buffers. The buffers in pool n have 1<<n bytes.
var bufferPools [bits.UintSize]sync.Pool

// NewBuffer returns a buffer with one reference. Its contents are not defined.
//
// Parameters:
//   - size: the number of bytes.
func NewBuffer(size int) *Buffer {
	class := bits.Len(uint(max(size, 64) - 1))
	b, _ := bufferPools[class].Get().(*Buffer)
	if b == nil {
		b = &Buffer{Data: make([]byte, 1<<class), class: class}
	}
	b.Data = b.Data[:size]
	b.references.Store(1)
	return b
}

// Retain adds a reference and returns the same buffer. A nil buffer stays nil.
func (b *Buffer) Retain() *Buffer {
	if b != nil {
		b.references.Add(1)
	}
	return b
}

// Release removes a reference. The caller must not use the buffer after this. A nil buffer is permitted.
func (b *Buffer) Release() {
	if b == nil {
		return
	}
	switch n := b.references.Add(-1); {
	case n == 0 && b.mapping != nil:
		b.mapping.end()
	case n == 0:
		bufferPools[b.class].Put(b)
	case n < 0:
		panic("avutil: buffer released too many times")
	}
}
