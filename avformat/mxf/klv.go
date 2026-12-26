// The parts of an MXF file and its partitions
// Copyright (c) 2006 SmartJog S.A., Baptiste Coudurier <baptiste dot coudurier at smartjog dot com>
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

// Ported to Go from libavformat/mxfdec.c in FFmpeg 9.1.

package mxf

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	longestRunIn     = 65536 // The largest number of bytes before the first partition. FFmpeg accepts one byte more than the standard.
	partitionKeySize = 14    // The number of bytes that are the same in the keys of all header partitions.
	essenceKeySize   = 12    // The number of bytes that are the same in the keys of all essence parts.
	mostLocalTags    = 65536
	localTagSize     = 18
)

// klv is a part of the file: a key, a length and a value.
type klv struct {
	key    ul
	offset int64 // The position of the key.
	length int64 // The number of bytes of the value.
	next   int64 // The position after the value.
}

// start returns the position of the value.
func (k *klv) start() int64 { return k.next - k.length }

// readLength reads the length of a value.
//
// Parameters:
//   - r: the file.
func readLength(r *avformat.Reader) (int64, error) {
	size := uint64(r.Byte())
	if size&0x80 != 0 {
		count := size & 0x7F
		if count > 8 {
			return 0, fmt.Errorf("a length has %d bytes: %w", count, avutil.ErrInvalidData)
		}
		size = 0
		for range count {
			size = size<<8 | uint64(r.Byte())
		}
	}
	if size > math.MaxInt64 {
		return 0, fmt.Errorf("a length is too large: %w", avutil.ErrInvalidData)
	}
	return int64(size), nil
}

// readLabel reads a universal label. The missing bytes at the end of the file are zero.
//
// Parameters:
//   - r: the file.
func readLabel(r *avformat.Reader) (u ul) {
	r.Read(u[:])
	return u
}

// errNoKey is the error if there is no key before the end of the file.
var errNoKey = fmt.Errorf("the next key is missing: %w", avutil.ErrInvalidData)

// readKLV reads the key and the length of the next part. It ignores the bytes before the key.
func (d *demuxer) readKLV() (k klv, err error) {
	r := d.in.Reader
	const start = 0x060E2B34 // All keys start with this number.
	for key := r.Big32(); key != start; key = key<<8 | uint32(r.Byte()) {
		if r.EOF() {
			return k, errNoKey
		}
	}
	k.offset = r.Tell() - 4
	if k.offset < d.runIn {
		return k, errNoKey
	}
	copy(k.key[:], keyPrimer[:4])
	if r.Read(k.key[4:]) < 12 {
		return k, io.ErrUnexpectedEOF
	}
	if k.length, err = readLength(r); err != nil {
		return k, err
	}
	if k.next = r.Tell() + k.length; k.next < 0 {
		return k, fmt.Errorf("a length is too large: %w", avutil.ErrInvalidData)
	}
	return k, nil
}

// partitionType is the type of a partition.
type partitionType byte

// These are the values of [partitionType], which are in the key of the partition.
const (
	partitionHeader partitionType = 2
	partitionBody   partitionType = 3
	partitionFooter partitionType = 4
)

// partition is a section of the file.
type partition struct {
	kind             partitionType
	closed, complete bool
	previous         int64 // The position of the partition before this one, after the run-in.
	bodySID          int32 // The number of the essence container that has data in this partition, or zero.
	position         int64 // The position in the file.
	bodyOffset       int64 // The position of the first essence byte in the essence container.
	firstEssence     klv
	essenceStart     int64 // The position of the essence in the file.
	essenceLength    int64 // The number of bytes, or zero if it is not known.
}

// isPartition tells if a key is for a partition.
//
// Parameters:
//   - key: the key.
func isPartition(key *ul) bool {
	return key.hasPrefix(&keyHeaderPartition, partitionKeySize-1) &&
		partitionType(key[13]) >= partitionHeader && partitionType(key[13]) <= partitionFooter
}

// isReadablePartition tells if a key is for a partition with a status that the standard permits.
//
// Parameters:
//   - key: the key.
func isReadablePartition(key *ul) bool {
	if !isPartition(key) || key[15] != 0 {
		return false
	}
	if partitionType(key[13]) == partitionFooter {
		return key[14] == 2 || key[14] == 4
	}
	return key[14] >= 1 && key[14] <= 4
}

// score returns the priority of the metadata in the partition. If the file has the same metadata two times, the demuxer uses
// the one with the higher score.
func (p *partition) score() uint64 {
	if p == nil {
		return 0
	}
	score := uint64(1)
	switch {
	case p.kind == partitionFooter:
		score = 5
	case p.complete:
		score = 4
	case p.closed:
		score = 3
	}
	return score<<60 | uint64(p.position)>>4
}

// readPartition reads the header of a partition and adds it to the list. The list is in the order of the file.
//
// Parameters:
//   - k: the part of the file.
func (d *demuxer) readPartition(k klv) error {
	r, p := d.in.Reader, &partition{kind: partitionType(k.key[13]), position: k.offset}
	d.partition = p
	if d.backward {
		d.partitions = slices.Insert(d.partitions, d.forwardCount, p)
	} else {
		d.partitions = append(d.partitions, p)
		d.forwardCount++
	}
	p.closed = p.kind == partitionFooter || k.key[14]&1 == 0
	p.complete = k.key[14] > 2

	r.Skip(8) // The version and the size of the alignment grid.
	this := int64(r.Big64())
	if this != k.offset-d.runIn {
		return fmt.Errorf("the partition at %d gives the position %d: %w", k.offset, this, avutil.ErrInvalidData)
	}
	p.previous = int64(r.Big64())
	footer := int64(r.Big64())
	r.Skip(20) // The sizes of the metadata and of the index, and the number of the index.
	p.bodyOffset = int64(r.Big64())
	p.bodySID = int32(r.Big32())
	if p.bodyOffset < 0 {
		return fmt.Errorf("a partition has an incorrect position: %w", avutil.ErrInvalidData)
	}
	var pattern ul
	if r.Read(pattern[:]) < len(pattern) {
		return io.ErrUnexpectedEOF
	}
	containers := r.Big32()
	if p.kind == partitionHeader {
		d.in.Metadata.Set("operational_pattern_ul", fmt.Sprintf("%08x.%08x.%08x.%08x", pattern[:4], pattern[4:8], pattern[8:12], pattern[12:]))
	}

	if this != 0 && p.previous == this {
		// The position is not correct. Use the position of the partition that the demuxer read before this one.
		if !d.backward && d.forwardCount > 1 {
			p.previous = d.partitions[d.forwardCount-2].position - d.runIn
		}
		if p.previous == this {
			p.previous = 0
		}
	}
	// Some files do not give the position of the footer in each partition.
	if footer != 0 && (d.footer == 0 || d.footer == footer) {
		d.footer = footer
	}
	if p.previous != 0 && uint64(d.runIn+p.previous) >= uint64(k.offset) {
		return fmt.Errorf("the partition at %d does not give the position of an earlier partition: %w", k.offset, avutil.ErrInvalidData)
	}
	// The pattern OPAtom has one essence container. There are files with two containers that are not OPAtom, and files from Avid
	// without a container that are.
	d.atom = pattern[12] == 0x10 && containers <= 1
	return nil
}

// goToPrevious goes to the partition before the present one and reads its header.
//
// The result is false if there is no such partition or if it is damaged. Then the demuxer has all metadata that it can get.
func (d *demuxer) goToPrevious() bool {
	if d.partition == nil || uint64(d.runIn+d.partition.previous) <= uint64(d.forwardEnd) {
		return false
	}
	present := d.partition.position
	d.in.Reader.SeekTo(d.runIn + d.partition.previous)
	d.partition = nil
	k, err := d.readKLV()
	// A damaged position can be a short distance before the present partition. Then the next key is the present partition.
	if err != nil || !isPartition(&k.key) || k.offset >= present {
		return false
	}
	return d.readValue(k, func() error { return d.readPartition(k) }) == nil
}

// leaveEssence goes to the metadata after the essence.
//
// The result is false if the demuxer has all metadata that it can get.
func (d *demuxer) leaveEssence() bool {
	if d.backward {
		return d.goToPrevious()
	}
	if d.footer == 0 {
		return false
	}
	d.forwardEnd = d.in.Reader.Tell() // Do not read the data before this position again.
	if !d.in.Reader.Seekable() || d.in.Reader.SeekTo(d.runIn+d.footer) != nil {
		return false
	}
	d.partition, d.backward = nil, true
	return true
}

// readValue reads the value of a part with a function and goes to the end of the value.
//
// Parameters:
//   - k: the part of the file.
//   - read: the function.
func (d *demuxer) readValue(k klv, read func() error) error {
	next := d.in.Reader.Tell() + k.length
	err := read()
	if d.in.Reader.Tell() > next {
		return fmt.Errorf("the part of the file at %d is too short: %w", k.offset, avutil.ErrInvalidData)
	}
	d.in.Reader.SeekTo(next)
	return err
}

// findFooter reads the position of the footer from the list of partitions at the end of the file. Then it goes to the start of
// the first partition.
func (d *demuxer) findFooter() {
	r := d.in.Reader
	if !r.Seekable() {
		return
	}
	defer func() { r.SeekTo(d.runIn) }()
	const smallest = 16 + 1 + 2*12 + 4 // A list with two entries.
	size := r.Size()
	// The smallest partition has 105 bytes, and each entry has 12 bytes.
	largest := min((size-d.runIn)/105*12+28, math.MaxInt32)
	r.SeekTo(size - 4)
	length := int64(r.Big32())
	if length < smallest || length > largest {
		return
	}
	r.SeekTo(size - length)
	k, err := d.readKLV()
	if err != nil || k.key != keyRandomIndex || k.next != size || k.length <= 4 || (k.length-4)%12 != 0 {
		return
	}
	r.Skip(k.length - 12) // Go to the position in the last entry.
	d.footer = int64(r.Big64())
	if uint64(d.runIn+d.footer) >= uint64(size) {
		d.footer = 0
	}
}

// readPrimer reads the table that gives a universal label to each local tag.
func (d *demuxer) readPrimer() error {
	r := d.in.Reader
	count, size := r.Big32(), r.Big32()
	if size != localTagSize || count > mostLocalTags {
		return fmt.Errorf("a table of tags has %d entries with %d bytes: %w", count, size, avutil.ErrInvalidData)
	}
	d.localTags = make(map[int]ul)
	for range count {
		entry := r.Next(localTagSize)
		if len(entry) < localTagSize {
			break
		}
		d.localTags[int(entry[0])<<8|int(entry[1])] = ul(entry[2:])
	}
	return nil
}

// errLocalSet is the error if a property is longer than the set that contains it.
var errLocalSet = fmt.Errorf("a set of properties is too short: %w", avutil.ErrInvalidData)

// readProperties reads a set of properties.
//
// Parameters:
//   - k: the part of the file with the set.
//   - read: reads the value of a property. It gets the tag, the size of the value and the label of the property. The label is
//     zero if the tag is constant.
func (d *demuxer) readProperties(k klv, read propertyReader) error {
	r := d.in.Reader
	end := r.Tell() + k.length
	for r.Tell()+4 < end && !r.EOF() {
		tag, size := int(r.Big16()), int64(r.Big16())
		next := r.Tell() + size
		if size == 0 {
			continue // Some files have an empty identifier.
		}
		var label ul
		if tag > 0x7FFF {
			label = d.localTags[tag]
		}
		if err := read(r, tag, size, &label); err != nil {
			return errors.Join(fmt.Errorf("the property %#04x", tag), err)
		}
		// Avid writes sets that are longer than 64 KiB. A property can also be longer than its size.
		if r.Tell() > end {
			return errLocalSet
		}
		if r.Tell() <= next {
			r.SeekTo(next)
		}
	}
	return nil
}
