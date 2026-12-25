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

package testmedia

import (
	"errors"
	"io"
)

// Memory is a file in memory for tests. It has the methods of a resource of the avformat package.
type Memory struct {
	Data []byte
	Pipe bool // If true, the file cannot go to a different position.

	position int
}

// Read copies bytes from the current position.
func (m *Memory) Read(p []byte) (int, error) {
	if m.position >= len(m.Data) {
		return 0, io.EOF
	}
	n := copy(p, m.Data[m.position:])
	m.position += n
	return n, nil
}

// Write puts bytes at the current position. The file becomes larger if necessary.
func (m *Memory) Write(p []byte) (int, error) {
	if end := m.position + len(p); end > len(m.Data) {
		m.Data = append(m.Data, make([]byte, end-len(m.Data))...)
	}
	m.position += copy(m.Data[m.position:], p)
	return len(p), nil
}

// Seek changes the current position.
func (m *Memory) Seek(offset int64, whence int) (int64, error) {
	base := map[int]int{io.SeekStart: 0, io.SeekCurrent: m.position, io.SeekEnd: len(m.Data)}[whence]
	if m.Pipe || int64(base)+offset < 0 {
		return 0, errors.New("the position is not possible")
	}
	m.position = base + int(offset)
	return int64(m.position), nil
}

// Close does nothing.
func (m *Memory) Close() error { return nil }

// Seekable tells if Seek operates.
func (m *Memory) Seekable() bool { return !m.Pipe }

// Size returns the number of bytes, or -1 for a pipe.
func (m *Memory) Size() int64 {
	if m.Pipe {
		return -1
	}
	return int64(len(m.Data))
}
