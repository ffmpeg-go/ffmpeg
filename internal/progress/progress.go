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

// Package progress lets goroutines wait for the rows of a picture that a different goroutine makes.
package progress

import (
	"sync"
	"sync/atomic"
)

// All is the number of rows of a complete picture.
const All = 1 << 30

// Rows counts the complete rows of a picture. The zero value has no complete rows.
type Rows struct {
	count   atomic.Int32
	mutex   sync.Mutex
	changed sync.Cond
}

// Reset removes all rows. No goroutine can wait at this time.
func (r *Rows) Reset() { r.count.Store(0) }

// Report tells the other goroutines that rows are complete.
//
// Parameters:
//   - count: the number of complete rows, from the top.
func (r *Rows) Report(count int) {
	r.mutex.Lock()
	r.count.Store(int32(count))
	if r.changed.L != nil {
		r.changed.Broadcast()
	}
	r.mutex.Unlock()
}

// Has tells if some rows are complete.
//
// Parameters:
//   - count: the number of rows, from the top.
func (r *Rows) Has(count int) bool { return r.count.Load() >= int32(count) }

// Wait waits until some rows are complete.
//
// Parameters:
//   - count: the number of rows, from the top.
func (r *Rows) Wait(count int) {
	if r.Has(count) {
		return
	}
	r.mutex.Lock()
	defer r.mutex.Unlock()
	if r.changed.L == nil {
		r.changed.L = &r.mutex
	}
	for !r.Has(count) {
		r.changed.Wait()
	}
}
