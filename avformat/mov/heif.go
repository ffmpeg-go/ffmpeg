// Atoms that describe still pictures
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

package mov

import (
	"bytes"
	"io"
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// item is one object in a HEIF or AVIF file: a coded picture, a picture that is made from other pictures, or metadata.
type item struct {
	id     uint32
	kind   string // The type, such as "hvc1" for a coded picture or "grid" for a picture in tiles.
	name   string
	hidden bool // Programs must not show the object alone.

	position, size int64 // The position of the data in the file.
	inside         bool  // The position is relative to the atom with the data of the items.

	width, height  int
	rotation       int // In degrees, counterclockwise.
	flipHorizontal bool
	flipVertical   bool
	gainMap        bool // The picture changes the brightness of a different picture.
	alpha          bool // The picture is the alpha channel of a different picture.
	profile        []byte
	metadata       *exif.Directory

	describedBy []*item    // The metadata for this picture.
	links       []itemLink // The pictures to which this picture belongs.

	// A coded picture becomes a stream. The other pictures become a group of streams.
	track *track
	group *avformat.StreamGroup
}

// itemLink is a reference to an item.
type itemLink struct {
	kind string
	item *item
}

// derivation describes a picture that is made from other pictures.
type derivation struct {
	item   *item
	inputs []uint32 // The numbers of the other pictures.
}

// pictures contains the description of the still pictures in a file.
type pictures struct {
	items          []*item
	limit          int // The largest number of items that the tables of the file permit.
	derivations    []derivation
	primary        int64 // The number of the picture that programs show, or none.
	foundLocations bool  // The program knows the positions of the items.
	foundTypes     bool  // The program knows the types of the items.
	data           int64 // The position of the atom that contains the data of small items, or zero.
	profiles       int   // The number of the color profiles that belong to items without a stream.

	// The program reads the properties of an item, and not a track. The item is nil if the file did not declare it.
	editing bool
	edited  *item
}

// find returns the item with a number, or nil if there is none.
//
// Parameters:
//   - id: the number.
func (p *pictures) find(id uint32) *item {
	if i := slices.IndexFunc(p.items, func(i *item) bool { return i.id == id }); i >= 0 {
		return p.items[i]
	}
	return nil
}

// declare returns the item with a number, and adds it if it does not exist. The result is nil if there are too many items.
//
// Parameters:
//   - id: the number.
func (p *pictures) declare(id uint32) *item {
	found := p.find(id)
	if found == nil && len(p.items) < p.limit {
		found = &item{id: id}
		p.items = append(p.items, found)
	}
	return found
}

// readSized reads a number with a size that the file gives.
//
// Parameters:
//   - size: the number of bytes.
//
// The second result is false if the size or the number is not correct.
func (d *demuxer) readSized(size byte) (value int64, correct bool) {
	switch size {
	case 0:
	case 1:
		value = int64(d.r.Byte())
	case 2:
		value = int64(d.r.Big16())
	case 4:
		value = int64(d.r.Big32())
	case 8:
		value = int64(d.r.Big64())
	default:
		return 0, false
	}
	return value, value >= 0
}

// readItemID reads the number of an item.
//
// Parameters:
//   - long: the number has 4 bytes, and not 2.
func (d *demuxer) readItemID(long bool) uint32 {
	if long {
		return d.r.Big32()
	}
	return uint32(d.r.Big16())
}

// readPrimaryItem reads the number of the picture that programs show.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readPrimaryItem(atom) error {
	d.r.Skip(4)
	d.pictures.primary = int64(d.r.Big16())
	return nil
}

// readItemData finds the data of small items.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readItemData(atom) error {
	d.pictures.data = d.r.Tell()
	return nil
}

// readItemLocations reads the positions of the items.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readItemLocations(a atom) error {
	p, r := &d.pictures, d.r
	if p.foundLocations {
		return nil
	}
	version, _ := d.readVersion()
	sizes := r.Big16() // Four numbers with 4 bits.
	if version > 0 && sizes&15 != 0 {
		return damaged("items with an index are not supported")
	}
	count := int64(0)
	if version < 2 {
		count = int64(r.Big16())
	} else {
		count = int64(r.Big32())
	}
	if count > a.size {
		return damaged("the number of items is not correct")
	}
	p.limit = max(p.limit, int(count))
	for range count {
		id := d.readItemID(version >= 2)
		method := uint16(0)
		if version > 0 {
			method = r.Big16() & 15
		}
		if r.EOF() {
			return io.ErrUnexpectedEOF
		}
		if method > 1 {
			return damaged("the type %d of a position is not supported", method)
		}
		r.Skip(2) // The number of an external file.
		base, correctBase := d.readSized(byte(sizes >> 4 & 15))
		if !correctBase {
			return damaged("the position of an item is not correct")
		}
		if extents := r.Big16(); extents > 1 {
			return damaged("items in several parts are not supported")
		}
		offset, correctOffset := d.readSized(byte(sizes >> 12))
		length, correctLength := d.readSized(byte(sizes >> 8 & 15))
		if !correctOffset || !correctLength || base > math.MaxInt64-offset {
			return damaged("the position of an item is not correct")
		}
		i := p.declare(id)
		if i == nil {
			return damaged("there are too many items")
		}
		i.inside = i.inside || method == 1
		i.position, i.size = base+offset, length
	}
	p.foundLocations = true
	return nil
}

// readItemInfos reads the types of the items.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readItemInfos(a atom) error {
	p, r := &d.pictures, d.r
	if p.foundTypes {
		d.warn("Duplicate iinf box found")
		return nil
	}
	version, _ := d.readVersion()
	count, size := int64(0), a.size
	if version != 0 {
		count = int64(r.Big32())
		size -= 8
	} else {
		count = int64(r.Big16())
		size -= 6
	}
	if count > a.size || size < 0 {
		return damaged("the number of items is not correct")
	}
	p.limit = max(p.limit, int(count))
	found := false
	for range count {
		info := atom{size: int64(r.Big32()), kind: r.Tag()}
		if r.EOF() || info.size < 8 || info.size > size || info.kind != "infe" {
			return damaged("the description of an item is not correct")
		}
		size -= info.size
		end := r.Tell() + info.size - 8
		known, err := d.readItemInfo(info.size - 8)
		if err != nil {
			return err
		}
		found = found || known
		r.Skip(end - r.Tell())
	}
	p.foundTypes = found
	return nil
}

// readItemInfo reads the type and the name of an item. The first result is false if the format of the data is too old.
//
// Parameters:
//   - size: the number of bytes.
func (d *demuxer) readItemInfo(size int64) (known bool, err error) {
	r := d.r
	version, flags := d.readVersion()
	if version < 2 {
		d.warn("infe version < 2 is not supported")
		return false, nil
	}
	id := d.readItemID(version > 2)
	r.Skip(2) // The number of the protection.
	kind := r.Tag()
	if size -= 12; size < 1 {
		return false, damaged("the description of an item is too short")
	}
	name, err := d.bytes(size)
	if err != nil {
		return false, err
	}
	i := d.pictures.declare(id)
	if i == nil {
		return false, damaged("there are too many items")
	}
	i.name, i.kind, i.hidden = cString(name), kind, flags&1 != 0
	switch kind {
	case "av01", "jpeg", "hvc1":
		d.addItemTrack(i)
	}
	return true, nil
}

// addItemTrack adds a stream for a coded picture. The stream has one packet.
//
// Parameters:
//   - i: the item.
func (d *demuxer) addItemTrack(i *item) {
	one := avutil.Rational{Num: 1, Den: 1}
	s := d.in.AddStream(avcodec.Parameters{Type: avcodec.Video}, one)
	s.Code = int(int32(i.id))
	s.ID = setFormat(s, i.kind)
	s.AverageRate, s.Frames = one, 1
	i.track = d.newTrack(s)
	i.track.timeScale = 1
	i.track.reader = d.in.Reader
	i.track.runs = []chunkRun{{first: 1, samples: 1, description: 1}}
	i.track.durations = []durationRun{{count: 1}}
}

// readItemReferences reads the relations between the items.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readItemReferences(a atom) error {
	r := d.r
	version, _ := d.readVersion()
	if version > 1 {
		d.warn("Unknown iref box version %d", version)
		return nil
	}
	long := version == 1
	for size := a.size - 4; size != 0; {
		start := r.Tell()
		own, kind := int64(r.Big32()), r.Tag()
		if own < 14 || own > size {
			return damaged("the reference between two items is not correct")
		}
		switch kind {
		case "dimg", "cdsc", "auxl", "thmb":
			if err := d.readItemReference(kind, own, long); err != nil {
				return err
			}
		}
		size -= own
		r.Skip(start + own - r.Tell())
	}
	return nil
}

// readItemReference reads the reference from one item to other items.
//
// Parameters:
//   - kind: the type of the reference.
//   - size: the number of bytes, with the start of the atom.
//   - long: the numbers of the items have 4 bytes, and not 2.
func (d *demuxer) readItemReference(kind string, size int64, long bool) error {
	from := d.readItemID(long)
	targets := make([]uint32, d.r.Big16())
	width := int64(2)
	if long {
		width = 4
	}
	if size < 10+width+int64(len(targets))*width {
		return damaged("the reference between two items is too short")
	}
	for i := range targets {
		targets[i] = d.readItemID(long)
	}
	if d.r.EOF() {
		return io.ErrUnexpectedEOF
	}
	return d.pictures.link(kind, from, targets, d.warn)
}

// link adds a reference between items.
//
// Parameters:
//   - kind: the type of the reference.
//   - from: the number of the item with the reference.
//   - targets: the numbers of the other items.
//   - warn: the receiver of messages.
func (p *pictures) link(kind string, from uint32, targets []uint32, warn func(format string, values ...any)) error {
	source := p.find(from)
	if source == nil {
		return damaged("the item %d with a reference does not exist", from)
	}
	switch {
	case kind == "dimg":
		if slices.ContainsFunc(p.derivations, func(d derivation) bool { return d.item == source }) {
			return damaged("two references tell how to make the picture %d", from)
		}
		if source.kind != "grid" && source.kind != "iovl" && source.kind != "tmap" {
			warn("Derived Image item of type %s is not supported", kindName(source.kind))
			return nil
		}
		if len(targets) == 0 {
			return damaged("the picture %d is made from nothing", from)
		}
		if source.kind == "tmap" && len(targets) != 2 {
			warn("Derived image item of type tmap with an item reference count other than 2 is not supported")
			return nil
		}
		p.derivations = append(p.derivations, derivation{source, targets})
	case kind != "cdsc" && len(targets) != 1:
		warn("%s iref with an item reference count other than 1 is not supported", kind)
	default:
		for _, id := range targets {
			switch target := p.find(id); {
			case target == nil:
				warn("Missing item referenced by %s iref", kind)
			case kind == "cdsc":
				target.describedBy = append(target.describedBy, source)
			default:
				source.links = append(source.links, itemLink{kind, target})
			}
		}
	}
	return nil
}

// readItemProperties reads the properties of all items. The file has a list of properties. Then a table gives the positions in
// this list for each item.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readItemProperties(a atom) error {
	r := d.r
	size := a.size
	// start reads the start of an atom, which must have a known type.
	start := func(kind string) (int64, error) {
		own, name := int64(r.Big32()), r.Tag()
		if own <= 8 || own > size || name != kind {
			return 0, damaged("the %s atom is not correct", kind)
		}
		size -= own
		return own - 8, nil
	}
	left, err := start("ipco")
	if err != nil {
		return err
	}
	var properties [][]byte
	for left >= 8 {
		own := int64(bigEndian32(r.Peek(4)))
		if own > left || own < 8 {
			break
		}
		property, err := d.bytes(own)
		if err != nil {
			return err
		}
		properties = append(properties, property)
		left -= own
	}
	if left != 0 {
		return damaged("the list of properties is not correct")
	}
	if left, err = start("ipma"); err != nil {
		return err
	}
	defer func() { d.pictures.editing, d.pictures.edited = false, nil }()
	return d.assignProperties(left, properties)
}

// bigEndian32 returns a number with 4 bytes, or zero if there are not enough bytes.
//
// Parameters:
//   - data: the bytes.
func bigEndian32(data []byte) (v uint32) {
	if len(data) >= 4 {
		v = uint32(data[0])<<24 | uint32(data[1])<<16 | uint32(data[2])<<8 | uint32(data[3])
	}
	return v
}

// assignProperties reads the table with the properties of each item.
//
// Parameters:
//   - left: the number of bytes in the table.
//   - properties: the atoms of all properties.
func (d *demuxer) assignProperties(left int64, properties [][]byte) error {
	r := d.r
	version, flags := d.readVersion()
	count := r.Big32()
	idSize, indexSize := int64(2), int64(1)
	if version != 0 {
		idSize = 4
	}
	if flags&1 != 0 {
		indexSize = 2
	}
	left -= 8
	for range count {
		id := d.readItemID(version != 0)
		number := int64(r.Byte())
		left -= idSize + 1 + number*indexSize
		if r.EOF() || left < 0 {
			return damaged("the table with the properties is too short")
		}
		d.pictures.editing, d.pictures.edited = true, d.pictures.find(id)
		for range number {
			index := int(r.Byte() & 0x7F)
			if indexSize == 2 {
				index = index<<8 | int(r.Byte())
			}
			if index == 0 {
				continue
			}
			if index > len(properties) {
				return damaged("the property %d does not exist", index)
			}
			property := properties[index-1]
			d.r = avformat.NewMemoryReader(property)
			err := d.readAtoms(atom{kind: "ipco", size: int64(len(property))})
			d.r = r
			if err != nil {
				return err
			}
		}
	}
	if left != 0 {
		return damaged("the table with the properties is too long")
	}
	return nil
}

// editItem returns a handler that reads a property of an item. The handler does nothing if there is no such item.
//
// Parameters:
//   - read: the function that reads the property.
func editItem(read func(d *demuxer, i *item, a atom) error) handler {
	return func(d *demuxer, a atom) error {
		if d.pictures.edited == nil {
			return nil
		}
		return read(d, d.pictures.edited, a)
	}
}

// readAuxiliaryType reads the purpose of a picture that belongs to a different picture.
//
// Parameters:
//   - i: the picture.
//   - a: the atom.
func (d *demuxer) readAuxiliaryType(i *item, a atom) error {
	d.r.Skip(4)
	text, err := d.bytes(a.size - 4)
	if err != nil {
		return err
	}
	name := cString(text)
	switch {
	case strings.Contains(strings.ToLower(name), "hdrgainmap"):
		i.gainMap = true
	case strings.Contains(name, "urn:mpeg:hevc:2015:auxid:1"),
		strings.Contains(name, "urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"):
		i.alpha = true
	}
	return nil
}

// readItemSize reads the size of a picture.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readItemSize(atom) error {
	d.r.Skip(4)
	width, height := d.r.Big32(), d.r.Big32()
	if width == 0 || height == 0 || width > math.MaxInt32 || height > math.MaxInt32 {
		return damaged("Invalid ispe dimensions %dx%d", width, height)
	}
	if i := d.pictures.edited; i != nil {
		i.width, i.height = int(width), int(height)
	}
	return nil
}

// readRotation reads the rotation of a picture.
//
// Parameters:
//   - i: the picture.
//   - a: the atom.
func (d *demuxer) readRotation(i *item, _ atom) error {
	i.rotation = int(d.r.Byte()&3) * 90
	return nil
}

// readMirror reads the direction in which programs invert a picture.
//
// Parameters:
//   - i: the picture.
//   - a: the atom.
func (d *demuxer) readMirror(i *item, _ atom) error {
	i.flipHorizontal = d.r.Byte()&1 != 0
	i.flipVertical = !i.flipHorizontal
	return nil
}

// readItemProfile reads the color profile of a picture that is not a stream.
//
// Parameters:
//   - i: the picture.
//   - a: the atom with the color properties.
func (d *demuxer) readItemProfile(i *item, a atom) error {
	kind, err := d.bytes(4)
	if err != nil || string(kind) != "prof" {
		return err
	}
	if d.pictures.profiles >= d.in.StreamLimit() {
		d.warn("HEIF ICC profile copies exceed cap %d; ignoring further items", d.in.StreamLimit())
		return nil
	}
	d.pictures.profiles++
	profile, err := d.bytes(a.size - 4)
	i.profile = bytes.Clone(profile)
	return err
}
