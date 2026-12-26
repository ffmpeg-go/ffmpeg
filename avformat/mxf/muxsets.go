// Metadata and index of the MXF muxers
// Copyright (c) 2008 GUCAS, Zhentan Feng <spyfeng at gmail dot com>
// Copyright (c) 2008 Baptiste Coudurier <baptiste dot coudurier at gmail dot com>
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

// Ported to Go from libavformat/mxfenc.c in FFmpeg 9.1.

package mxf

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"runtime"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// appendLength adds the length of a value with the smallest number of bytes.
//
// Parameters:
//   - dst: the buffer.
//   - length: the length.
func appendLength(dst []byte, length int) []byte {
	if length < 128 {
		return append(dst, byte(length))
	}
	size := (bits.Len(uint(length)) + 7) / 8
	dst = append(dst, 0x80+byte(size))
	for size--; size >= 0; size-- {
		dst = append(dst, byte(length>>(8*size)))
	}
	return dst
}

// appendLongLength adds the length of a value with 4 bytes.
//
// Parameters:
//   - dst: the buffer.
//   - length: the length.
func appendLongLength(dst []byte, length int) []byte {
	return binary.BigEndian.AppendUint32(dst, 0x83<<24|uint32(length)&0xFFFFFF)
}

// fillSize returns the size of the part that fills the space until the next multiple of the grid size. A part has a minimum of 20
// bytes.
//
// Parameters:
//   - size: the position in the file.
func fillSize(size int64) int {
	space := gridSize - int(size&(gridSize-1))
	if space < keyAndLength {
		return space + gridSize
	}
	return space & (gridSize - 1)
}

// appendFill adds a part that fills the space until the next multiple of the grid size.
//
// Parameters:
//   - dst: the buffer.
//   - position: the position in the file of the end of the buffer.
func appendFill(dst []byte, position int64) []byte {
	size := fillSize(position)
	if size == 0 {
		return dst
	}
	size -= keyAndLength
	return append(appendLongLength(append(dst, keyFill[:]...), size), make([]byte, size)...)
}

// align fills the space until the next multiple of the grid size.
func (m *muxer) align() { m.Write(appendFill(nil, m.Tell())) }

// subset is the type of a metadata set in the identifiers of this muxer.
type subset uint16

// These are the values of [subset]. The numbers are the same as in FFmpeg.
const (
	noSubset         subset = 0
	materialSet      subset = 1
	sourceSet        subset = 2
	clipSet          subset = 3
	timecodeSet      subset = 4
	sequenceSet      subset = 6
	groupSet         subset = 7
	trackSet         subset = 9
	prefaceSet       subset = 11
	programSet       subset = 12
	storageSet       subset = 13
	descriptorSet    subset = 14
	indexSet         subset = 15
	containerDataSet subset = 16
	taggedValueSet   subset = 18
	tapeSet          subset = 19
	h264Set          subset = 20
	ffv1Set          subset = 24
	jpeg2000Set      subset = 25
)

// identifier returns the identifier of a metadata set.
//
// Parameters:
//   - kind: the type of the set.
//   - instance: the number of the set.
func identifier(kind subset, instance int) (u ul) {
	b := binary.BigEndian.AppendUint16(append(u[:0], identifierPrefix...), uint16(kind))
	binary.BigEndian.AppendUint32(b, uint32(instance))
	return u
}

// properties is the value of a metadata set: a list of properties. Each one has a tag and a size with 16 bits.
type properties []byte

// newProperties returns a list that has the identifier of the set.
//
// Parameters:
//   - kind: the type of the set.
//   - instance: the number of the set.
func newProperties(kind subset, instance int) properties {
	p := make(properties, 0, 256)
	p.label(tagInstance, identifier(kind, instance))
	return p
}

// start adds the tag and the size of a property.
//
// Parameters:
//   - tag: the tag.
//   - size: the number of bytes of the value.
func (p *properties) start(tag, size int) {
	*p = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(*p, uint16(tag)), uint16(size))
}

// bytes adds a property.
//
// Parameters:
//   - tag: the tag.
//   - value: the bytes of the value.
func (p *properties) bytes(tag int, value ...byte) {
	p.start(tag, len(value))
	*p = append(*p, value...)
}

// label adds a property with a universal label.
//
// Parameters:
//   - tag: the tag.
//   - value: the label.
func (p *properties) label(tag int, value ul) { p.bytes(tag, value[:]...) }

// halves adds a property with numbers of 16 bits.
//
// Parameters:
//   - tag: the tag.
//   - values: the numbers.
func (p *properties) halves(tag int, values ...uint16) {
	p.start(tag, 2*len(values))
	for _, value := range values {
		*p = binary.BigEndian.AppendUint16(*p, value)
	}
}

// numbers adds a property with numbers of 32 bits.
//
// Parameters:
//   - tag: the tag.
//   - values: the numbers.
func (p *properties) numbers(tag int, values ...int) {
	p.start(tag, 4*len(values))
	for _, value := range values {
		*p = binary.BigEndian.AppendUint32(*p, uint32(value))
	}
}

// long adds a property with a number of 64 bits.
//
// Parameters:
//   - tag: the tag.
//   - value: the number.
func (p *properties) long(tag int, value int64) {
	p.start(tag, 8)
	*p = binary.BigEndian.AppendUint64(*p, uint64(value))
}

// rational adds a property with a fraction.
//
// Parameters:
//   - tag: the tag.
//   - value: the fraction.
func (p *properties) rational(tag int, value avutil.Rational) { p.numbers(tag, value.Num, value.Den) }

// labels adds a property with a list of universal labels.
//
// Parameters:
//   - tag: the tag.
//   - list: the labels.
func (p *properties) labels(tag int, list ...ul) {
	size := len(ul{})
	p.start(tag, 8+size*len(list))
	*p = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(*p, uint32(len(list))), uint32(size))
	for _, u := range list {
		*p = append(*p, u[:]...)
	}
}

// encodeText returns a text with 16 bits for each unit and a zero at the end. The result is nil if the text is too long.
//
// Parameters:
//   - order: the order of the bytes.
//   - text: the text.
func encodeText(order binary.AppendByteOrder, text string) (b []byte) {
	const most = 65535 / 2
	units := append(utf16.Encode([]rune(strings.ToValidUTF8(text, ""))), 0)
	if len(units) >= most {
		return nil
	}
	for _, unit := range units {
		b = order.AppendUint16(b, unit)
	}
	return b
}

// text adds a property with a text. It ignores a text that is too long.
//
// Parameters:
//   - tag: the tag.
//   - text: the text.
func (p *properties) text(tag int, text string) {
	if b := encodeText(binary.BigEndian, text); b != nil {
		p.bytes(tag, b...)
	}
}

// appendSet adds a metadata set to the header.
//
// Parameters:
//   - dst: the buffer.
//   - key: the key.
//   - p: the properties.
func appendSet(dst []byte, key ul, p properties) []byte {
	return append(appendLength(append(dst, key[:]...), len(p)), p...)
}

// longSet returns a metadata set in which the length has 4 bytes.
//
// Parameters:
//   - key: the key.
//   - p: the properties.
func longSet(key ul, p properties) []byte {
	return append(appendLongLength(append(make([]byte, 0, keyAndLength+len(p)), key[:]...), len(p)), p...)
}

// These are the numbers of the packages.
const (
	materialNumber = iota // The package that describes the result for a viewer.
	filePackage           // The package that describes the essence in the file.
	tapePackage           // The package that describes the origin.
)

// outputPackage is a package that the muxer writes.
type outputPackage struct {
	key    ul
	kind   subset
	number int // It is also the number of the package from which the next package comes, minus 1.
	name   string
}

// packages returns the packages of the file.
func (m *muxer) packages() []outputPackage {
	metadata := &m.out.Metadata
	material, _ := metadata.Get("material_package_name")
	const fileKey = "file_package_name"
	file, found := metadata.Get(fileKey)
	for _, t := range m.tracks {
		if !found {
			file, found = t.Metadata.Get(fileKey)
		}
	}
	list := []outputPackage{{keyMaterialPackage, materialSet, materialNumber, material}, {keySourcePackage, sourceSet, filePackage, file}}
	if reel, found := metadata.Get("reel_name"); found {
		list = append(list, outputPackage{keySourcePackage, sourceSet, tapePackage, reel})
	}
	return list
}

// packageID returns the identifier of a package.
//
// Parameters:
//   - number: the number of the package.
func (m *muxer) packageID(number int) []byte {
	b := append(append([]byte(packageIDStart), m.fileNumber[:]...), m.fileID[:]...)
	return append(b, byte(number))
}

// containers returns the labels of the essence containers.
func (m *muxer) containers() (list []ul) {
	for _, t := range m.tracks {
		if t.element[15] != 0 {
			continue // It is not the first track of its type.
		}
		if list = append(list, t.container); m.essenceCount == 1 {
			return list
		}
	}
	return append(list, severalEssences)
}

// writePartition writes the header of a partition.
//
// Parameters:
//   - key: the key.
//   - bodySID: the number of the essence container, or zero if the partition does not have essence.
//   - indexSID: the number of the index, or zero if the partition does not have an index.
//   - hasMetadata: true to write the metadata after the header.
func (m *muxer) writePartition(key *ul, bodySID, indexSID uint32, hasMetadata bool) {
	const version1, version3, constantIndexSize = 1, 3, 80
	indexSize := 0
	if m.unitSize == 0 && m.unitCount > 0 {
		indexSize = 85 + 12 + (len(m.tracks)+1)*6 + 12 + m.unitCount*15
	} else if m.unitSize != 0 && indexSID != 0 {
		indexSize = constantIndexSize
	}
	if indexSize == 0 {
		indexSID = 0
	} else {
		indexSize += keyAndLength
		indexSize += fillSize(int64(indexSize))
	}

	position, previous := m.Tell(), int64(0)
	if *key == keyBody && !slices.Contains(m.bodies, position) {
		m.bodies = append(m.bodies, position)
	}
	switch count := len(m.bodies); {
	case *key == keyBody && count > 1:
		previous = m.bodies[count-2]
	case *key == keyFooter && count > 0:
		previous = m.bodies[count-1]
	}
	bodyOffset := int64(0)
	if bodySID != 0 && m.unitCount > 0 && len(m.bodies) > 0 && !m.atom {
		bodyOffset = m.bodySize
	}

	containers := m.containers()
	b := appendLongLength(append(make([]byte, 0, gridSize), key[:]...), 88+16*len(containers))
	b = binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(b, version1), version3)
	b = binary.BigEndian.AppendUint32(b, gridSize)
	for _, value := range []int64{position, previous, m.footer} {
		b = binary.BigEndian.AppendUint64(b, uint64(value))
	}
	var metadata []byte
	if hasMetadata {
		const restOfHeader = 64 // The fields of the partition after this position.
		start := position + int64(len(b)+restOfHeader+16*len(containers))
		start += int64(fillSize(start))
		metadata = m.appendMetadata(nil, start)
	}
	b = binary.BigEndian.AppendUint64(b, uint64(len(metadata)))
	b = binary.BigEndian.AppendUint64(b, uint64(indexSize))
	b = binary.BigEndian.AppendUint32(b, indexSID)
	b = binary.BigEndian.AppendUint64(b, uint64(bodyOffset))
	b = binary.BigEndian.AppendUint32(b, bodySID)
	pattern := m.pattern()
	b = append(b, pattern[:]...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(containers)))
	b = binary.BigEndian.AppendUint32(b, uint32(len(ul{})))
	for _, u := range containers {
		b = append(b, u[:]...)
	}
	if m.Write(b); hasMetadata {
		m.align()
		m.Write(metadata)
	}
}

// pattern returns the label for the structure of the file.
func (m *muxer) pattern() ul {
	if m.atom {
		return patternAtom
	}
	return patternOP1a
}

// appendMetadata adds the metadata of the file, with space until the next multiple of the grid size.
//
// Parameters:
//   - dst: the buffer.
//   - start: the position of the metadata in the file.
func (m *muxer) appendMetadata(dst []byte, start int64) []byte {
	base := len(dst)
	dst = m.appendTags(dst)
	dst = appendFill(dst, start+int64(len(dst)-base))
	packages := m.packages()
	dst = m.appendPreface(dst)
	dst = m.appendProgram(dst)
	dst = m.appendStorage(dst, packages)
	m.trackCount = 0
	for _, p := range packages {
		dst = m.appendPackage(dst, p)
	}
	p := newProperties(containerDataSet, 0)
	p.bytes(0x2701, m.packageID(filePackage)...)
	p.numbers(0x3F07, bodyID)
	p.numbers(0x3F06, indexID)
	dst = appendSet(dst, keyContainerData, p)
	m.shownWarnings = true
	return appendFill(dst, start+int64(len(dst)-base))
}

// appendTags adds the list with the names of the properties that the file has.
//
// Parameters:
//   - dst: the buffer.
func (m *muxer) appendTags(dst []byte) []byte {
	used := [tagUses]bool{always: true, onlyComments: m.comments}
	set := func(use tagUse, condition bool) { used[use] = used[use] || condition }
	for _, t := range m.tracks {
		set(onlySubsets, t.details != noSubset)
		set(onlyRGB, t.picture == keyRGBDescriptor)
		set(onlyH264, t.details == h264Set)
		set(onlyDisplay, t.SideData.Get(avcodec.SideMasteringDisplay) != nil)
		set(onlyFFV1, t.ID == "ffv1")
		set(onlyJPEG2000, t.ID == avcodec.JPEG2000)
	}
	var list []byte
	for i := range localTags {
		if tag := &localTags[i]; used[tag.use] {
			list = append(binary.BigEndian.AppendUint16(list, tag.tag), tag.name[:]...)
		}
	}
	dst = appendLength(append(dst, keyPrimer[:]...), 8+len(list))
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(list)/localTagSize))
	dst = binary.BigEndian.AppendUint32(dst, localTagSize)
	return append(dst, list...)
}

// appendPreface adds the first metadata set. It refers to the other sets.
//
// Parameters:
//   - dst: the buffer.
func (m *muxer) appendPreface(dst []byte) []byte {
	p := newProperties(prefaceSet, 0)
	p.long(0x3B02, int64(m.date))
	p.halves(0x3B05, 0x103) // The version 1.3 of the standard.
	p.numbers(0x3B07, 1)
	p.labels(0x3B06, identifier(programSet, 0))
	p.label(0x3B03, identifier(storageSet, 0))
	p.label(0x3B09, m.pattern())
	p.labels(0x3B0A, m.containers()...)
	p.long(0x3B0B, 0) // The types of descriptive metadata.
	return appendSet(dst, keyPreface, p)
}

// appendProgram adds the information about the program that made the file.
//
// Parameters:
//   - dst: the buffer.
func (m *muxer) appendProgram(dst []byte) []byte {
	// These are the values that do not depend on the version of the program.
	version, platform, product := "0.0.0", "Lavf", "OP1a Muxer"
	if m.atom {
		product = "OPAtom Muxer"
	}
	var numbers [5]uint16
	if !m.out.BitExact {
		version, platform = strings.TrimPrefix(m.out.Vendor(), "Lavf"), "Lavf ("+runtime.GOOS+")"
		fmt.Sscanf(version, "%d.%d.%d", &numbers[0], &numbers[1], &numbers[2])
	}
	// text returns a value from the metadata of the file, if there is one.
	text := func(key, other string) string {
		if value, found := m.out.Metadata.Get(key); found {
			return value
		}
		return other
	}

	p := newProperties(programSet, 0)
	p.label(0x3C09, identifier(programSet, 1))
	p.text(0x3C01, text("company_name", "FFmpeg"))
	p.text(0x3C02, text("product_name", product))
	p.halves(0x3C03, numbers[:]...)
	p.text(0x3C04, text("product_version", version))
	p.text(0x3C08, platform)
	p.label(0x3C05, programID)
	p.long(0x3C06, int64(m.date))
	p.halves(0x3C07, numbers[:]...)
	return appendSet(dst, keyIdentification, p)
}

// appendStorage adds the list of the packages.
//
// Parameters:
//   - dst: the buffer.
//   - packages: the packages.
func (m *muxer) appendStorage(dst []byte, packages []outputPackage) []byte {
	var list []ul
	for _, p := range packages {
		list = append(list, identifier(p.kind, p.number))
	}
	p := newProperties(storageSet, 0)
	p.labels(0x1901, list...)
	p.labels(0x1902, identifier(containerDataSet, 0))
	return appendSet(dst, keyStorage, p)
}

// userComments returns the texts of the user from the metadata: the names and the values.
func (m *muxer) userComments() (list [][2]string) {
	const prefix = "comment_"
	for key, value := range m.out.Metadata.All() {
		if len(key) >= len(prefix) && strings.EqualFold(key[:len(prefix)], prefix) {
			list = append(list, [2]string{key[len(prefix):], value})
		}
	}
	return list
}

// appendComments adds the texts of the user. The second result contains the identifiers of their sets.
//
// Parameters:
//   - dst: the buffer.
func (m *muxer) appendComments(dst []byte) ([]byte, []ul) {
	const most = 65535
	var list []ul
	for _, comment := range m.userComments() {
		name, value := encodeText(binary.BigEndian, comment[0]), encodeText(binary.LittleEndian, comment[1])
		if m.taggedCount >= most {
			m.out.Warn("The file has too many comments. The program ignores the rest.")
			break
		}
		if name == nil || value == nil {
			continue
		}
		p := newProperties(taggedValueSet, m.taggedCount)
		p.bytes(0x5001, name...)
		p.bytes(0x5003, append([]byte(indirectLittleEndian), value...)...)
		dst = appendSet(dst, keyTaggedValue, p)
		list = append(list, identifier(taggedValueSet, m.taggedCount))
		m.taggedCount++
	}
	return dst, list
}

// appendPackage adds a package, its tracks and its descriptors.
//
// Parameters:
//   - dst: the buffer.
//   - pack: the package.
func (m *muxer) appendPackage(dst []byte, pack outputPackage) []byte {
	var comments, tracks []ul
	if pack.number == materialNumber && m.comments {
		dst, comments = m.appendComments(dst)
	}
	for i := range len(m.tracks) + 1 {
		tracks = append(tracks, identifier(trackSet, m.trackCount+i))
	}
	p := newProperties(pack.kind, pack.number)
	p.bytes(0x4401, m.packageID(pack.number)...)
	if pack.name != "" {
		p.text(0x4402, pack.name)
	}
	p.long(0x4405, int64(m.date))
	p.long(0x4404, int64(m.date))
	p.labels(0x4403, tracks...)
	if m.comments {
		p.labels(0x4406, comments...)
	}
	switch {
	case pack.number == filePackage && len(m.tracks) > 1:
		p.label(0x4701, identifier(groupSet, 0))
		dst = m.appendDescriptorGroup(appendSet(dst, pack.key, p))
	case pack.number == filePackage:
		p.label(0x4701, identifier(descriptorSet, 0))
		dst = appendSet(dst, pack.key, p)
	case pack.number == tapePackage:
		p.label(0x4701, identifier(tapeSet, 0))
		dst = appendSet(appendSet(dst, pack.key, p), keyTape, newProperties(tapeSet, 0))
	default:
		dst = appendSet(dst, pack.key, p)
	}

	dst = m.appendTrack(dst, nil, pack)
	for _, t := range m.tracks {
		if dst = m.appendTrack(dst, t, pack); pack.number == filePackage {
			dst = append(dst, t.essence.describe(m, t)...)
		}
	}
	return dst
}

// appendDescriptorGroup adds the descriptor of a file with several tracks.
//
// Parameters:
//   - dst: the buffer.
func (m *muxer) appendDescriptorGroup(dst []byte) []byte {
	var list []ul
	for i := range m.tracks {
		list = append(list, identifier(descriptorSet, i))
	}
	p := newProperties(groupSet, 0)
	p.rational(0x3001, m.base.Inverse())
	containers := m.containers()
	p.label(0x3004, containers[len(containers)-1])
	p.labels(0x3F01, list...)
	return appendSet(dst, keyDescriptorGroup, p)
}

// appendTrack adds a track and its contents: a sequence with one component.
//
// Parameters:
//   - dst: the buffer.
//   - t: the track, or nil for the track with the timecode.
//   - pack: the package of the track.
func (m *muxer) appendTrack(dst []byte, t *outputTrack, pack outputPackage) []byte {
	number, id, rate, duration := uint32(0), 1, m.base.Inverse(), m.duration
	data, component := timecodeData, timecodeSet
	if t != nil {
		id, component, data = t.Index+2, clipSet, ul{}
		kind := t.Type
		if t.isData() {
			kind = avcodec.Data
		} else if m.atom && t.Type == avcodec.Audio {
			duration = m.bodySize / int64(m.unitSize)
		}
		if data, _ = findLabel(trackTypes, kind); pack.number != materialNumber {
			number = binary.BigEndian.Uint32(t.element[12:])
		}
	} else if m.atom {
		rate = m.time.Rate
	}
	instance := m.trackCount
	m.trackCount++

	p := newProperties(trackSet, instance)
	p.numbers(0x4801, id)
	p.numbers(0x4804, int(number))
	p.rational(0x4B01, rate)
	p.long(0x4B02, 0) // The start.
	p.label(0x4803, identifier(sequenceSet, instance))
	dst = appendSet(dst, keyTrack, p)

	p = newProperties(sequenceSet, instance)
	p.label(0x0201, data)
	p.long(tagDuration, duration)
	p.labels(0x1001, identifier(component, instance))
	dst = appendSet(dst, keySequence, p)

	p = newProperties(component, instance)
	p.label(0x0201, data)
	p.long(tagDuration, duration)
	if t == nil {
		drops := byte(0)
		if m.time.Drop {
			drops = 1
		}
		p.long(0x1501, int64(m.time.Start))
		p.halves(0x1502, uint16(m.time.FramesPerSecond()))
		p.bytes(0x1503, drops)
		return appendSet(dst, keyTimecode, p)
	}
	source := make([]byte, 32) // The package from which the data comes.
	if hasTape := len(m.packages()) > tapePackage; pack.number == materialNumber || pack.number == filePackage && hasTape {
		source = m.packageID(pack.number + 1)
	} else {
		id = 0
	}
	p.long(0x1201, 0) // The start.
	p.bytes(0x1101, source...)
	p.numbers(0x1102, id)
	return appendSet(dst, keySourceClip, p)
}

// writeIndex writes a part of the index. For edit units with the same size, it contains only the size of the units. In all other
// cases, it contains the edit units since the last part.
func (m *muxer) writeIndex() error {
	if m.unitCount == 0 && m.unitSize == 0 {
		return nil
	}
	slices, count := byte(0), 0
	if m.unitSize == 0 {
		slices, count = 1, m.unitCount
	}
	p := newProperties(indexSet, m.indexed)
	p.rational(0x3F0B, m.base.Inverse())
	p.long(0x3F0C, int64(m.indexed))
	p.long(0x3F0D, int64(count))
	p.numbers(0x3F05, m.unitSize)
	p.numbers(0x3F06, indexID)
	p.numbers(0x3F07, bodyID)
	p.bytes(0x3F08, slices)
	reorders := m.appendDeltas(&p)
	if m.unitSize == 0 {
		if err := m.appendUnits(&p, reorders); err != nil {
			return err
		}
	}
	m.Write(longSet(keyIndexSegment, p))
	return nil
}

// appendDeltas adds the positions of the tracks in an edit unit. The result is true if a track has pictures that are not in the
// order of the display.
//
// Parameters:
//   - p: the properties of the index.
func (m *muxer) appendDeltas(p *properties) (reorders bool) {
	const entrySize = 6
	count := len(m.tracks) + 1
	p.start(0x3F09, 8+count*entrySize)
	*p = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(*p, uint32(count)), entrySize)
	add := func(reorders, slice byte, offset int) {
		*p = binary.BigEndian.AppendUint32(append(*p, reorders, slice), uint32(offset))
	}
	add(0, 0, 0) // The system item.
	soundSize := 0
	for i, t := range m.tracks {
		order := byte(0)
		if t.mpeg.reorders {
			order, reorders = 0xFF, true
		}
		switch {
		case m.unitSize != 0:
			add(order, 0, t.offset)
		case i == 0:
			add(order, 0, gridSize) // The video is after the system item.
		default:
			if soundSize == 0 {
				soundSize = t.size + fillSize(int64(t.size))
			}
			add(order, 1, (i-1)*soundSize)
		}
	}
	return reorders
}

// appendUnits adds the entries of the edit units and removes them from the muxer.
//
// Parameters:
//   - p: the properties of the index.
//   - reorders: the pictures are not in the order of the display.
func (m *muxer) appendUnits(p *properties, reorders bool) error {
	const entrySize = 15
	mpeg := &m.tracks[0].mpeg
	p.start(0x3F0A, 8+len(m.units)*entrySize)
	*p = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(*p, uint32(len(m.units))), entrySize)
	key, lastReference := m.lastKey, 0
	for i := range m.units {
		unit := &m.units[i]
		if unit.flags&unitPredicted == 0 {
			mpeg.mostGOP = max(mpeg.mostGOP, i-m.lastKey)
			m.lastKey, key = key, i
		}
		display := 0 // The distance to the picture that the display shows at this position.
		if reorders {
			display = m.displayDistance(i, key)
		}
		distance := key - i // The distance to the picture where a decoder must start.
		if unit.flags&unitBoth == unitBoth {
			distance = m.lastKey - i
			mpeg.mostB = max(mpeg.mostB, i-lastReference)
		} else {
			if unit.flags&unitForward != 0 {
				m.lastKey = key
			}
			lastReference = i
		}
		if min(display, distance) < -128 || max(display, distance) > 127 {
			return fmt.Errorf("a group of pictures is too long for the index of an MXF file: the distance is %d or %d", display, distance)
		}
		if unit.flags&unitPredicted == 0 && unit.flags&unitHasHeader != 0 && display == 0 {
			unit.flags |= unitRandomAccess
		}
		*p = append(*p, byte(display), byte(distance), unit.flags)
		*p = binary.BigEndian.AppendUint64(*p, uint64(unit.offset))
		*p = binary.BigEndian.AppendUint32(*p, uint32(unit.sound))
	}
	m.lastKey = key - len(m.units)
	m.indexed += len(m.units)
	m.units, m.unitCount = m.units[:0], 0
	return nil
}

// displayDistance returns the distance from an edit unit to the unit with the picture that the display shows at its position.
//
// Parameters:
//   - i: the position of the edit unit.
//   - key: the position of the first picture of the group.
func (m *muxer) displayDistance(i, key int) int {
	if int(m.units[i].order) == i-key {
		return 0
	}
	for j := max(key, 0); j < len(m.units); j++ {
		if int(m.units[j].order) == i-key {
			return j - i
		}
	}
	m.out.Warn("missing frames")
	return len(m.units) - i
}
