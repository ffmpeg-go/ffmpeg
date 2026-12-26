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

// Package spool keeps the samples of a sound that an effect needs again later.
package spool

import (
	"errors"
	"io"
	"os"
	"slices"
	"unsafe"
)

// memoryLimit is the maximum number of samples in the memory of the program. A longer sound goes to a temporary file.
const memoryLimit = 1 << 24

// sampleSize is the number of bytes in a sample.
const sampleSize = 4

// Spool is a list of samples. The zero value is an empty list.
type Spool struct {
	// Limit is the maximum number of samples in the memory. Zero selects the usual limit.
	Limit int

	memory []int32 // The samples that are not in the file.
	file   *os.File
	inFile int64 // The number of samples in the file.
}

// Len returns the number of samples.
func (s *Spool) Len() int64 { return s.inFile + int64(len(s.memory)) }

// Append adds samples at the end.
//
// Parameters:
//   - samples: the samples.
func (s *Spool) Append(samples []int32) error {
	limit := s.Limit
	if limit == 0 {
		limit = memoryLimit
	}
	if len(s.memory) > 0 && len(s.memory)+len(samples) > limit {
		if s.file == nil {
			file, err := os.CreateTemp("", "sox")
			if err != nil {
				return err
			}
			s.file = file
		}
		if _, err := s.file.WriteAt(bytes(s.memory), s.inFile*sampleSize); err != nil {
			return err
		}
		s.inFile += int64(len(s.memory))
		s.memory = s.memory[:0]
	}
	if len(s.memory)+len(samples) > cap(s.memory) {
		// Go increases a large slice by only a quarter, thus it copies the samples too many times.
		s.memory = slices.Grow(s.memory, max(len(s.memory), len(samples)))
	}
	s.memory = append(s.memory, samples...)
	return nil
}

// Read copies samples to a buffer and returns their number. The number is smaller than the buffer only at the end.
//
// Parameters:
//   - buffer: the destination.
//   - position: the number of the first sample.
func (s *Spool) Read(buffer []int32, position int64) (int, error) {
	n := 0
	if position < s.inFile {
		part := buffer[:min(int64(len(buffer)), s.inFile-position)]
		if _, err := s.file.ReadAt(bytes(part), position*sampleSize); err != nil && err != io.EOF {
			return 0, err
		}
		n, position = len(part), s.inFile
	}
	if position < s.Len() {
		n += copy(buffer[n:], s.memory[position-s.inFile:])
	}
	return n, nil
}

// Close removes the samples.
func (s *Spool) Close() error {
	s.memory, s.inFile = nil, 0
	if s.file == nil {
		return nil
	}
	name := s.file.Name()
	err := errors.Join(s.file.Close(), os.Remove(name))
	s.file = nil
	return err
}

// bytes returns the memory of samples. The file is only for this program, thus the order of the bytes is not important.
//
// Parameters:
//   - samples: the samples.
func bytes(samples []int32) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(samples))), len(samples)*sampleSize)
}
