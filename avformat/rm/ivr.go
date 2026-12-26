// The header of IVR files
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/rmdec.c in FFmpeg 9.1.

package rm

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of the properties in the header.
const (
	propertyNumber = 3
	propertyData   = 4
	propertyText   = 5
)

// probeIVR implements the function Probe of the descriptor of IVR files.
//
// Parameters:
//   - start: the start of the file.
func probeIVR(start []byte) int {
	if s := string(start[:min(len(start), 7)]); s == ".R1M\x00\x01\x01" || strings.HasPrefix(s, ".REC") {
		return avformat.ProbeScoreMax
	}
	return 0
}

// openIVR implements the function Open of the descriptor of IVR files.
//
// Parameters:
//   - in: the input.
func openIVR(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d, r := &ivrDemuxer{packets: packets{in: in}}, in.Reader
	start, tag := r.Tell(), r.Tag()
	if tag == ".R1M" {
		if err := d.findRecording(); err != nil {
			return nil, err
		}
		start, tag = r.Tell(), r.Tag()
	}
	if tag != ".REC" || r.Byte() != 0 {
		return nil, avutil.ErrInvalidData
	}
	streams := 0
	err := d.readProperties(func(name property, size uint32) (known bool, err error) {
		if name.kind == propertyNumber && size == 4 && name.is("StreamCount") {
			streams = int(int32(r.Big32()))
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	for range streams {
		if err := d.readStream(); err != nil {
			return nil, err
		}
	}
	if r.Byte() != 6 {
		return nil, avutil.ErrInvalidData
	}
	r.Skip(12)
	r.SeekTo(int64(r.Big64()) + start)
	if r.Byte() != 8 {
		return nil, avutil.ErrInvalidData
	}
	r.Skip(8)
	return d, nil
}

// findRecording goes to the last recording in a file with several recordings.
func (d *ivrDemuxer) findRecording() error {
	r := d.in.Reader
	if r.Big16() != 1 || r.Byte() != 1 {
		return avutil.ErrInvalidData
	}
	r.Skip(int64(r.Big32()))
	r.Skip(5)
	var position int64
	for next := int64(r.Big64()); !r.EOF() && next != 0; next = int64(r.Big64()) {
		position = next
	}
	if position <= 0 {
		return avutil.ErrInvalidData
	}
	r.Skip(position - r.Tell())
	if r.Byte() != 1 {
		return avutil.ErrInvalidData
	}
	r.Skip(int64(r.Big32()))
	if r.Byte() != 2 {
		return avutil.ErrInvalidData
	}
	r.Skip(16)
	return nil
}

// property is the type and the name of a value in the header.
type property struct {
	kind byte
	name string
	size uint32 // The size of the name in the file.
}

// is compares the names. As in FFmpeg, the name in the file can be the start of the correct name.
//
// Parameters:
//   - name: the correct name.
func (p property) is(name string) bool {
	return p.name == name || int64(p.size) <= int64(len(p.name)) && strings.HasPrefix(name, p.name[:p.size])
}

// readProperties reads a list of properties.
//
// Parameters:
//   - use: a function that gets the property and the size of its value. If it knows the property, it reads the value and returns
//     true.
func (d *ivrDemuxer) readProperties(use func(p property, size uint32) (known bool, err error)) error {
	r := d.in.Reader
	for range int32(r.Big32()) {
		if r.EOF() {
			return avutil.ErrInvalidData
		}
		p := property{kind: r.Byte(), size: r.Big32()}
		p.name, _ = r.Text(int64(int32(p.size)), 255)
		size := r.Big32()
		if known, err := use(p, size); known || err != nil {
			if err != nil {
				return err
			}
			continue
		}
		switch p.kind {
		case propertyText:
			r.Text(int64(int32(size)), 0)
		case propertyData:
			if n := int64(size); n > 0 {
				if r.Skip(n - 1); r.EOF() {
					return avutil.ErrInvalidData
				}
				r.Byte()
			}
		default:
			r.Skip(int64(size))
		}
	}
	return nil
}

// readStream reads the description of a stream.
func (d *ivrDemuxer) readStream() error {
	r, s := d.in.Reader, d.addStream(avcodec.Unknown)
	if r.Byte() != 1 {
		return avutil.ErrInvalidData
	}
	return d.readProperties(func(p property, size uint32) (known bool, err error) {
		switch {
		case p.kind == propertyData && p.is("OpaqueData"):
			if string(r.Peek(4)) == tagVariants {
				r.Next(4)
				return true, d.readVariants(s)
			}
			if len(r.Peek(4)) < 4 {
				return true, avutil.ErrInvalidData
			}
			return true, d.readCodecHeader(s, size)
		case p.kind == propertyNumber && size == 4 && p.is("Duration"):
			s.Duration = int64(r.Big32())
			return true, nil
		}
		return false, nil
	})
}
