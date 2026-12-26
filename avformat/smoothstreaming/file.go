// The files of a Smooth Streaming stream
// Copyright (c) 2012 Martin Storsjo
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

// Ported to Go from libavformat/smoothstreamingenc.c in FFmpeg 9.1.

package smoothstreaming

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

// fragmentFile is the output of the MP4 muxer. The muxer writes one long file, but each fragment goes into its own files. The muxer
// also goes back and writes the times of new fragments into old fragments. Such data goes into the correct files.
type fragmentFile struct {
	directory string

	position, end int64  // The position in the long file, and its size.
	start         int64  // The position of the present fragment.
	present       []byte // The contents of the present fragment.
	isOpen        bool   // The muxer writes a fragment at this time. The data between fragments, for example the header, has no use.

	fragments []publish.Fragment
	places    []place // The places of the fragments in the long file. The last ones are for the fragments.
	complete  int     // The number of complete fragments, with the deleted ones.
}

// place is the location of a fragment in the long file.
type place struct{ start, size int64 }

// begin gets the present fragment from the muxer.
//
// Parameters:
//   - inner: the output with the muxer.
func (f *fragmentFile) begin(inner *avformat.Output) error {
	f.start, f.present, f.isOpen = f.end, f.present[:0], true
	err := inner.FlushPackets()
	f.isOpen = false
	return err
}

// finish adds the present fragment to the list.
//
// Parameters:
//   - fragment: the fragment. The function sets its number.
func (f *fragmentFile) finish(fragment publish.Fragment) {
	fragment.Number = f.complete
	f.complete++
	f.fragments = append(f.fragments, fragment)
	f.places = append(f.places, place{f.start, int64(len(f.present))})
}

// Write implements [avformat.Resource].
func (f *fragmentFile) Write(p []byte) (int, error) {
	position := f.position
	f.position += int64(len(p))
	f.end = max(f.end, f.position)
	if position < f.start {
		return len(p), f.patch(position, p)
	}
	if f.isOpen {
		// The data can replace a part of the fragment.
		f.present = append(f.present, make([]byte, f.end-f.start-int64(len(f.present)))...)
		copy(f.present[position-f.start:], p)
	}
	return len(p), nil
}

// patch changes the files of an old fragment.
//
// Parameters:
//   - position: the position in the long file.
//   - p: the data.
func (f *fragmentFile) patch(position int64, p []byte) error {
	places := f.places[len(f.places)-len(f.fragments):]
	for i, at := range places {
		if position < at.start || position >= at.start+at.size {
			continue
		}
		for _, file := range f.fragments[i].Files {
			if err := publish.Patch(file, position-at.start, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// Seek implements [avformat.Resource]. The muxer uses only absolute positions.
func (f *fragmentFile) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.ErrUnsupported
	}
	f.position = offset
	return offset, nil
}

// Read implements [avformat.Resource]. The operation is not possible.
func (f *fragmentFile) Read([]byte) (int, error) { return 0, errors.ErrUnsupported }

// Close implements [avformat.Resource].
func (f *fragmentFile) Close() error { return nil }

// Seekable implements [avformat.Resource].
func (f *fragmentFile) Seekable() bool { return true }

// Size implements [avformat.Resource].
func (f *fragmentFile) Size() int64 { return f.end }

// timeBox identifies the box with the time of a fragment.
var timeBox = []byte{0x6D, 0x1D, 0x9B, 0x05, 0x42, 0xD5, 0x44, 0xE6, 0x80, 0xE2, 0x14, 0x1D, 0xAF, 0xF7, 0x57, 0xB2}

// fragmentTimes reads the time and the duration of a fragment, and the size of its header.
//
// Parameters:
//   - data: the fragment.
func fragmentTimes(data []byte) (start, duration int64, headerSize int, err error) {
	const boxHeader, versionSize = 8, 4
	incorrect := fmt.Errorf("the fragment is not correct: %w", avutil.ErrInvalidData)
	kind, header, _ := nextBox(data)
	_, _, rest := nextBox(header) // This box has only the number of the fragment.
	track, boxes, _ := nextBox(rest)
	if kind != "moof" || track != "traf" {
		return 0, 0, 0, incorrect
	}
	for len(boxes) > 0 {
		var contents []byte
		kind, contents, boxes = nextBox(boxes)
		if kind == "" {
			break
		}
		times, found := bytes.CutPrefix(contents, timeBox)
		if kind == "uuid" && found && len(times) >= versionSize+16 {
			order := binary.BigEndian
			start, duration = int64(order.Uint64(times[versionSize:])), int64(order.Uint64(times[versionSize+8:]))
			return start, duration, len(header) + boxHeader, nil
		}
	}
	return 0, 0, 0, incorrect
}

// nextBox reads a box.
//
// Parameters:
//   - data: starts with the box.
//
// The kind is empty if the box is not correct. The rest is the data after the box.
func nextBox(data []byte) (kind string, contents, rest []byte) {
	const header = 8
	if len(data) < header {
		return "", nil, nil
	}
	size := int64(binary.BigEndian.Uint32(data))
	if size < header || size > int64(len(data)) {
		return "", nil, nil
	}
	return string(data[4:header]), data[header:size], data[size:]
}
