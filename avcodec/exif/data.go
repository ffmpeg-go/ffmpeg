// Reader and writer of EXIF metadata
// Copyright (c) 2013 Thilo Borgmann <thilo.borgmann _at_ mail.de>
// Copyright (c) 2024-2025 Leo Izen <leo.izen@gmail.com>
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

// Ported to Go from libavcodec/exif.c and libavcodec/tiff_common.c in FFmpeg 9.1.

package exif

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
)

const (
	entrySize     = 12 // The number of bytes of an entry in a directory.
	directorySize = 6  // The number of bytes of a directory without entries.
	maxDepth      = 3  // The largest number of directories that can contain a directory.
	maxEntries    = 4096
)

// jpegStart is the start of the data in a JPEG file.
const jpegStart = "Exif\x00\x00"

// budget limits the quantity of data. Damaged directories can refer to the same data many times.
type budget struct{ entries, bytes int }

// parser reads EXIF metadata.
type parser struct {
	data  []byte // All data. The positions in the file are relative to its start.
	order binary.ByteOrder

	// The parser tries to read private data of a camera as a directory. This guess can be wrong. Thus it has its own limits.
	sure, guess budget
}

// Parse reads EXIF metadata.
//
// Parameters:
//   - data: the data.
//   - format: the start of the data.
func Parse(data []byte, format Format) (*Directory, error) {
	size := len(data)
	switch format {
	case JPEG:
		if size < len(jpegStart) {
			return nil, errDamaged
		}
		data = data[len(jpegStart):]
	case Offset:
		if size < 4 {
			return nil, errDamaged
		}
		start := int64(binary.BigEndian.Uint32(data)) + 4
		if start >= int64(size) {
			return nil, errDamaged
		}
		data = data[start:]
	}
	limit := budget{size / entrySize, size}
	p := &parser{data: data, order: binary.LittleEndian, sure: limit, guess: limit}
	position := 0
	if format == BigEndian {
		p.order = binary.BigEndian
	}
	if format != LittleEndian && format != BigEndian {
		var err error
		if position, err = p.readHeader(); err != nil {
			return nil, err
		}
	}
	d, next, err := p.readDirectory(position, 0, false)
	if err != nil {
		return nil, err
	}
	// The other directories describe smaller copies of the picture.
	visited := []int{position}
	for tag := uint16(firstExtra); tag > firstExtra-maxExtras && next != 0 && next < len(data); tag-- {
		if slices.Contains(visited, next) {
			break
		}
		visited = append(visited, next)
		extra, following, err := p.readDirectory(next, 0, true)
		if err != nil {
			break
		}
		d.Set(Entry{Tag: tag, Type: Subdirectory, Directory: extra})
		next = following
	}
	return d, nil
}

// readHeader reads the header of a TIFF file. It returns the position of the first directory.
func (p *parser) readHeader() (int, error) {
	if len(p.data) < 8 {
		return 0, errDamaged
	}
	switch string(p.data[:2]) {
	case "II":
	case "MM":
		p.order = binary.BigEndian
	default:
		return 0, errDamaged
	}
	if p.order.Uint16(p.data[2:]) != 42 {
		return 0, errDamaged
	}
	return int(p.order.Uint32(p.data[4:])), nil
}

// after returns the data after a position. It is empty if the position is not in the data.
//
// Parameters:
//   - position: the position.
func (p *parser) after(position int) []byte { return p.data[min(max(position, 0), len(p.data)):] }

// readDirectory reads a directory. It also returns the position of the next directory, or zero if there is none.
//
// Parameters:
//   - position: the position of the directory.
//   - depth: the number of directories that contain this directory.
//   - guess: the program does not know if there is a directory at the position.
func (p *parser) readDirectory(position, depth int, guess bool) (d *Directory, next int, err error) {
	data := p.after(position)
	if len(data) < 2 {
		return nil, 0, errDamaged
	}
	count := int(p.order.Uint16(data))
	data = data[2:]
	limit := p.limit(guess)
	if len(data) < count*entrySize || count > maxEntries || count > limit.entries {
		return nil, 0, errDamaged
	}
	limit.entries -= count
	d = &Directory{Entries: make([]Entry, count)}
	for i := range d.Entries {
		if err := p.readEntry(&d.Entries[i], position+2+i*entrySize, depth, guess); err != nil {
			return nil, 0, err
		}
	}
	if end := data[count*entrySize:]; len(end) >= 4 {
		link := p.order.Uint32(end)
		if link > math.MaxInt32 {
			return nil, 0, errDamaged
		}
		next = int(link)
	}
	return d, next, nil
}

// limit returns the quantity of data that the parser can still read.
//
// Parameters:
//   - guess: as in [parser.readDirectory].
func (p *parser) limit(guess bool) *budget {
	if guess {
		return &p.guess
	}
	return &p.sure
}

// readEntry reads an entry.
//
// Parameters:
//   - e: the destination.
//   - position: the position of the entry.
//   - depth: the number of directories that contain the directory of the entry.
//   - guess: as in [parser.readDirectory].
func (p *parser) readEntry(e *Entry, position, depth int, guess bool) error {
	if depth > maxDepth {
		return errDamaged
	}
	data := p.after(position)
	kind, count, target := Type(p.order.Uint16(data[2:])), int64(p.order.Uint32(data[4:])), int(p.order.Uint32(data[8:]))
	e.Tag = p.order.Uint16(data)
	if kind == 0 {
		return nil
	}
	if kind > Subdirectory || count >= math.MaxInt32/8 {
		return errDamaged
	}
	directory := kind == Subdirectory || e.Tag == Camera || e.Tag == gpsDirectory || e.Tag == interoperation
	if (directory || e.Tag == MakerNote) && target == 0 {
		return nil
	}
	if e.Tag == MakerNote {
		lead := makerNoteStart(p.after(target))
		if directory = lead >= 0; directory {
			e.Lead = bytes.Clone(p.after(target)[:lead])
			target += lead
		}
	}
	if directory {
		var err error
		e.Type = Subdirectory
		e.Directory, _, err = p.readDirectory(target, depth+1, guess || e.Tag == MakerNote)
		if err == nil || e.Tag != MakerNote {
			return err
		}
		target -= len(e.Lead) // The private data is not a directory. The parser keeps the bytes.
		e.Lead = nil
	}

	values := data[8:]
	if int(count)*typeSizes[kind].value > 4 {
		values = p.after(target)
	}
	if kind == Subdirectory {
		kind = Undefined
	}
	size := int(count) * typeSizes[kind].value
	limit := p.limit(guess)
	if size > len(values) || size > limit.bytes {
		return errDamaged
	}
	limit.bytes -= size
	e.Type = kind
	e.Data = bytes.Clone(values[:size])
	reorder(e.Data, e.Type, p.order)
	return nil
}

// reorder changes the sequence of the bytes in each number from a sequence to the little-endian sequence, or back.
//
// Parameters:
//   - data: the numbers.
//   - kind: the type of the numbers.
//   - order: the other sequence.
func reorder(data []byte, kind Type, order binary.ByteOrder) {
	if size := typeSizes[kind].number; size > 1 && order != binary.LittleEndian {
		for number := range slices.Chunk(data, size) {
			slices.Reverse(number)
		}
	}
}

// makerNotes gives the known starts of the private data, and the position of the directory. The position is negative if there is
// no directory that the parser can read.
var makerNotes = []struct {
	start    string
	position int
}{
	{"AOC\x00", 6}, {"Apple iOS\x00\x00\x01MM", 14}, {"QVC\x00\x00\x00", -1}, {"FOVEON\x00\x00", 10}, {"FUJI", -1},
	{"OLYMP\x00", 8}, {"OLYMPUS\x00II", -1}, {"Panasonic\x00\x00\x00", 12}, {"SIGMA\x00\x00\x00", 10},
	{"SONY DSC \x00\x00\x00", 12},
}

// makerNoteStart returns the position of the directory in the private data of a camera. It is negative if there is none.
//
// Parameters:
//   - data: the private data and all data after it.
func makerNoteStart(data []byte) int {
	if len(data) < entrySize {
		return -1
	}
	for _, m := range makerNotes {
		if bytes.HasPrefix(data, []byte(m.start)) {
			if len(data) < m.position {
				return -1
			}
			return m.position
		}
	}
	if bytes.HasPrefix(data, []byte("Nikon\x00")) {
		// The new cameras of Nikon put a complete TIFF file here.
		if len(data) < 14 || string(data[10:14]) == "MM\x00*" || string(data[10:14]) == "II*\x00" {
			return -1
		}
		return 8
	}
	return 0
}

// writer writes EXIF metadata.
type writer struct {
	data  []byte
	start int // The position in the data to which all other positions are relative.
	order binary.ByteOrder
}

// Append adds EXIF metadata to a buffer.
//
// Parameters:
//   - data: the buffer.
//   - format: the start of the metadata.
func (d *Directory) Append(data []byte, format Format) []byte {
	switch format {
	case JPEG:
		data = append(data, jpegStart...)
	case Offset:
		data = append(data, 0, 0, 0, 0)
	}
	w := &writer{data: data, start: len(data), order: binary.LittleEndian}
	switch format {
	case BigEndian:
		w.order = binary.BigEndian
	case LittleEndian:
	default:
		w.data = append(w.data, "II*\x00\x08\x00\x00\x00"...)
	}

	// The other directories of the file follow the first one.
	first := Directory{Entries: slices.Clone(d.Entries)}
	var extras []*Directory
	for i := range uint16(maxExtras) {
		if e := first.Get(firstExtra - i); e != nil && e.Directory != nil {
			extras = append(extras, e.Directory)
			first.Remove(firstExtra - i)
		}
	}
	link := w.addDirectory(&first, true)
	for _, extra := range extras {
		w.order.PutUint32(w.data[link:], uint32(len(w.data)-w.start))
		link = w.addDirectory(extra, true)
	}
	return w.data
}

// addDirectory writes a directory and the data of its entries. It returns the position for the link to the next directory.
//
// Parameters:
//   - d: the directory.
//   - top: no other directory contains this directory.
func (w *writer) addDirectory(d *Directory, top bool) (link int) {
	position := len(w.data)
	link = position + 2 + len(d.Entries)*entrySize
	w.data = append(w.data, make([]byte, directorySize+len(d.Entries)*entrySize)...)
	w.order.PutUint16(w.data[position:], uint16(len(d.Entries)))
	position += 2
	for i := range d.Entries {
		e := &d.Entries[i]
		kind, count, target := e.Type, 1, len(w.data)-w.start
		value := make([]byte, 4)
		w.order.PutUint32(value, uint32(target))
		switch {
		case e.Directory != nil:
			w.data = append(w.data, e.Lead...)
			begin := len(w.data)
			w.addDirectory(e.Directory, false)
			if e.Tag == MakerNote {
				kind, count = Undefined, len(w.data)-begin
			}
		case kind == 0:
			count, value = 0, make([]byte, 4)
		default:
			count = len(e.Data) / typeSizes[kind].value
			contents := bytes.Clone(e.Data)
			reorder(contents, kind, w.order)
			if len(contents) > 4 {
				w.data = append(w.data, contents...)
			} else {
				value = append(contents, make([]byte, 4-len(contents))...)
			}
		}
		entry := w.data[position+i*entrySize:]
		w.order.PutUint16(entry, e.Tag)
		w.order.PutUint16(entry[2:], uint16(kind))
		w.order.PutUint32(entry[4:], uint32(count))
		copy(entry[8:], value)
	}
	if !top {
		w.order.PutUint32(w.data[link:], uint32(len(w.data)-w.start))
	}
	return link
}
