// The metadata sets of an MXF file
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
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// propertyReader reads the value of a property of a metadata set. It ignores the properties that it does not know.
//
// Parameters:
//   - r: the file.
//   - tag: the local tag of the property.
//   - size: the number of bytes of the value.
//   - label: the name of the property if the tag is not constant, or zero.
type propertyReader func(r *avformat.Reader, tag int, size int64, label *ul) error

// setKind is the type of a metadata set.
type setKind int

// These are the values of [setKind].
const (
	materialPackage setKind = iota
	sourcePackage
	setSourceClip
	setTimecode
	setPulldown
	setSequence
	setDescriptorGroup
	setDescriptor
	setTrack
	setEncryption
	setIndexSegment
	setContainerData
	setEssenceGroup
	setTaggedValue
	setChannelLabel
	setGroupLabel
	setGroupsLabel
	setFFV1
	setKinds // The number of types.
)

// metadataSet is a set of properties. Other sets refer to it with its identifier.
type metadataSet interface {
	base() *setBase
	// read is a [propertyReader].
	read(r *avformat.Reader, tag int, size int64, label *ul) error
}

// setBase has the properties that all sets have.
type setBase struct {
	id    ul
	score uint64 // The priority if there are two sets with the same identifier.
}

func (b *setBase) base() *setBase { return b }

// setGroup contains the sets of one type.
type setGroup struct {
	list []metadataSet
	byID map[ul]metadataSet // The last set for each identifier.
}

// structural returns the key of a set of structural metadata.
//
// Parameters:
//   - code: the byte that is different for each type of set.
func structural(code byte) ul {
	key := name("060e2b34 02530101 0d010101 01010000")
	key[14] = code
	return key
}

// setType makes the sets for a key.
type setType struct {
	kind setKind
	make func() metadataSet
}

// newSet makes a set. T is the type of the set.
func newSet[T any, P interface {
	*T
	metadataSet
}]() metadataSet {
	return P(new(T))
}

// setTypes gives the type of set for each key.
var setTypes = func() map[ul]setType {
	types := map[ul]setType{
		structural(0x37):  {sourcePackage, newSet[pack]},
		structural(0x36):  {materialPackage, newSet[pack]},
		structural(0x0F):  {setSequence, newSet[sequence]},
		structural(0x05):  {setEssenceGroup, newSet[essenceGroup]},
		structural(0x11):  {setSourceClip, newSet[sourceClip]},
		structural(0x3F):  {setTaggedValue, newSet[taggedValue]},
		structural(0x44):  {setDescriptorGroup, newDescriptor},
		structural(0x6B):  {setChannelLabel, newSet[audioLabel]},
		structural(0x6C):  {setGroupLabel, newSet[audioLabel]},
		structural(0x6D):  {setGroupsLabel, newSet[audioLabel]},
		structural(0x3A):  {setTrack, newSet[track]}, // A track without times.
		structural(0x3B):  {setTrack, newSet[track]},
		structural(0x14):  {setTimecode, newSet[timecode]},
		structural(0x0C):  {setPulldown, newSet[pulldown]},
		structural(0x23):  {setContainerData, newSet[containerData]},
		keyFFV1Descriptor: {setFFV1, newSet[ffv1Descriptor]},
		keyCryptographic:  {setEncryption, newSet[encryption]},
		keyIndexSegment:   {setIndexSegment, newSet[indexSegment]},
	}
	// The descriptors for sound, video with luma and chroma, RGB video, wave audio, AES3 audio, MPEG-2 video, lines without a
	// picture (two types), MPEG-2 audio, and texts.
	for _, code := range []byte{0x42, 0x28, 0x29, 0x48, 0x47, 0x51, 0x5B, 0x5C, 0x5E, 0x64} {
		types[structural(code)] = setType{setDescriptor, newDescriptor}
	}
	return types
}()

// readSet reads a metadata set and keeps it.
//
// Parameters:
//   - k: the part of the file.
//   - t: the type of the set.
func (d *demuxer) readSet(k klv, t setType) error {
	set := t.make()
	base := set.base()
	base.score = d.partition.score()
	err := d.readProperties(k, func(r *avformat.Reader, tag int, size int64, label *ul) error {
		if tag == tagInstance {
			base.id = readLabel(r)
			return nil
		}
		return set.read(r, tag, size, label)
	})
	if err != nil {
		return err
	}
	d.addSet(t.kind, set)
	return nil
}

// addSet keeps a metadata set, if there is no set with the same identifier and a higher score.
//
// Parameters:
//   - kind: the type of the set.
//   - set: the set.
func (d *demuxer) addSet(kind setKind, set metadataSet) {
	group, id := &d.sets[kind], set.base().id
	// The index is different, because some files have the same identifier for different segments.
	if old, exists := group.byID[id]; exists && kind != setIndexSegment && old.base().score > set.base().score {
		return
	}
	if group.byID == nil {
		group.byID = make(map[ul]metadataSet)
	}
	group.byID[id] = set
	group.list = append(group.list, set)
}

// resolve finds the metadata set to which a reference points. The result is nil if it does not exist.
//
// Parameters:
//   - d: the demuxer.
//   - kind: the type of the set.
//   - id: the reference.
func resolve[T any](d *demuxer, kind setKind, id ul) *T {
	set, _ := any(d.sets[kind].byID[id]).(*T)
	return set
}

// readReferences reads a list of references to other sets.
//
// Parameters:
//   - r: the file.
func readReferences(r *avformat.Reader) ([]ul, error) {
	count := int64(r.Big32())
	r.Skip(4) // The size of a reference, which is always 16.
	data, err := r.Bytes(count * int64(len(ul{})))
	if err != nil {
		return nil, err
	}
	list := make([]ul, count)
	for i := range list {
		list[i] = ul(data[i*len(ul{}):])
	}
	return list, nil
}

// readRational reads a rational number.
//
// Parameters:
//   - r: the file.
func readRational(r *avformat.Reader) avutil.Rational {
	num := int(int32(r.Big32()))
	return avutil.Rational{Num: num, Den: int(int32(r.Big32()))}
}

// readText reads a text with 16 bits for each unit.
//
// Parameters:
//   - r: the file.
//   - size: the number of bytes.
func readText(r *avformat.Reader, size int64) string {
	text, _ := r.UTF16(size, binary.BigEndian)
	return text
}

// packageID is the unique identifier of a package. The second part is different for each package.
type packageID [2]ul

// readPackageID reads the identifier of a package.
//
// Parameters:
//   - r: the file.
func readPackageID(r *avformat.Reader) packageID { return packageID{readLabel(r), readLabel(r)} }

// String returns the identifier as in the metadata of the file.
func (p packageID) String() string { return fmt.Sprintf("0x%X%X", p[0][:], p[1][:]) }

// These are the tags of properties that occur in several sets.
const (
	tagInstance = 0x3C0A // The identifier of the set.
	tagDuration = 0x0202
)

// pack is a package: a list of tracks. A material package describes the result for a viewer. A source package describes the
// essence in the file, or the tape or the file from which the essence came.
type pack struct {
	setBase
	id         packageID
	tracks     []ul
	descriptor ul
	name       string
	comments   []ul
}

func (p *pack) read(r *avformat.Reader, tag int, size int64, _ *ul) (err error) {
	switch tag {
	case 0x4403:
		p.tracks, err = readReferences(r)
	case 0x4401:
		p.id = readPackageID(r)
	case 0x4701:
		p.descriptor = readLabel(r)
	case 0x4402:
		p.name = readText(r, size)
	case 0x4406:
		p.comments, err = readReferences(r)
	}
	return err
}

// track is a track of a package. The demuxer keeps the state of a stream in the track of the source package.
type track struct {
	setBase
	number   uint32 // The identifier of the track in its package.
	key      [4]byte
	name     string
	editRate avutil.Rational // The number of edit units in one second. An edit unit is usually one frame.
	origin   int64
	sequence ul

	// These fields are the state of the stream.
	intraOnly      bool
	count          int64 // The time of the next packet in the time base of the stream.
	duration       int64 // The number of edit units.
	indexSID       int32
	bodySID        int32
	wrapping       wrapping
	unitsPerPacket int64
}

func (t *track) read(r *avformat.Reader, tag int, size int64, _ *ul) error {
	switch tag {
	case 0x4801:
		t.number = r.Big32()
	case 0x4804:
		r.Read(t.key[:])
	case 0x4802:
		t.name = readText(r, size)
	case 0x4B01:
		t.editRate = readRational(r)
	case 0x4B02:
		t.origin = int64(r.Big64())
	case 0x4803:
		t.sequence = readLabel(r)
	}
	return nil
}

// sequence is the list of the parts of a track.
type sequence struct {
	setBase
	dataType   ul
	components []ul
}

func (s *sequence) read(r *avformat.Reader, tag int, _ int64, _ *ul) (err error) {
	switch tag {
	case 0x0201:
		s.dataType = readLabel(r)
	case 0x1001:
		s.components, err = readReferences(r)
	}
	return err
}

// sourceClip is a part of a track that comes from a different package.
type sourceClip struct {
	setBase
	source   packageID
	track    uint32
	duration int64
	start    int64
}

func (c *sourceClip) read(r *avformat.Reader, tag int, _ int64, _ *ul) error {
	switch tag {
	case tagDuration:
		c.duration = int64(r.Big64())
	case 0x1201:
		c.start = int64(r.Big64())
	case 0x1101:
		c.source = readPackageID(r)
	case 0x1102:
		c.track = r.Big32()
	}
	return nil
}

// timecode is a part of a track that gives the time of each frame.
type timecode struct {
	setBase
	drop  bool
	start int32
	rate  avutil.Rational
}

func (t *timecode) read(r *avformat.Reader, tag int, _ int64, _ *ul) error {
	switch tag {
	case 0x1501:
		t.start = int32(r.Big64())
	case 0x1502:
		t.rate = avutil.Rational{Num: int(r.Big16()), Den: 1}
	case 0x1503:
		t.drop = r.Byte() == 1
	}
	return nil
}

// text returns the timecode of a frame, or false if the rate is not correct.
//
// Parameters:
//   - frame: the number of the frame after the start.
func (t *timecode) text(frame int64) (string, bool) {
	c, err := avutil.NewTimecode(t.rate, t.drop)
	if err != nil {
		return "", false
	}
	return c.Text(int(int32(frame + int64(t.start)))), true
}

// pulldown changes the frame rate of a different part of a track.
type pulldown struct {
	setBase
	input ul
}

func (p *pulldown) read(r *avformat.Reader, tag int, _ int64, _ *ul) error {
	if tag == 0x0D01 {
		p.input = readLabel(r)
	}
	return nil
}

// essenceGroup is a list of parts with the same contents in different formats.
type essenceGroup struct {
	setBase
	components []ul
}

func (g *essenceGroup) read(r *avformat.Reader, tag int, _ int64, _ *ul) (err error) {
	if tag == 0x0501 {
		g.components, err = readReferences(r)
	}
	return err
}

// containerData connects a source package to the essence container in the file.
type containerData struct {
	setBase
	source            packageID
	indexSID, bodySID int32
}

func (c *containerData) read(r *avformat.Reader, tag int, _ int64, _ *ul) error {
	switch tag {
	case 0x2701:
		c.source = readPackageID(r)
	case 0x3F06:
		c.indexSID = int32(r.Big32())
	case 0x3F07:
		c.bodySID = int32(r.Big32())
	}
	return nil
}

// encryption gives the original type of encrypted essence.
type encryption struct {
	setBase
	container ul
}

func (e *encryption) read(r *avformat.Reader, _ int, size int64, label *ul) error {
	if size != int64(len(e.container)) {
		return fmt.Errorf("a property for the encryption has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if *label == propertySourceContainer {
		e.container = readLabel(r)
	}
	return nil
}

// taggedValue is a comment.
type taggedValue struct {
	setBase
	name, value string
}

func (v *taggedValue) read(r *avformat.Reader, tag int, size int64, _ *ul) error {
	switch tag {
	case 0x5001:
		v.name = readText(r, size)
	case 0x5003:
		const typeSize = len(indirectBigEndian)
		if size <= int64(typeSize) {
			break
		}
		kind := r.Next(typeSize)
		if len(kind) < typeSize {
			return io.ErrUnexpectedEOF
		}
		switch string(kind) {
		case indirectLittleEndian:
			v.value, _ = r.UTF16(size-int64(typeSize), binary.LittleEndian)
		case indirectBigEndian:
			v.value = readText(r, size-int64(typeSize))
		}
	}
	return nil
}

// audioLabel gives the meaning of an audio channel or of a group of channels.
type audioLabel struct {
	setBase
	link     ul // The identifier for the links to the label.
	group    ul // The link to the group of a channel.
	groups   []ul
	meaning  ul
	channel  int32
	language string
}

func (l *audioLabel) read(r *avformat.Reader, _ int, size int64, label *ul) (err error) {
	switch *label {
	case propertyLabelDictionary:
		l.meaning = readLabel(r)
	case propertyLabelLink:
		l.link = readLabel(r)
	case propertyGroupLink:
		l.group = readLabel(r)
	case propertyGroupsLinks:
		l.groups, err = readReferences(r)
	case propertyChannelNumber:
		l.channel = int32(r.Big32())
	case propertySpokenLanguage:
		l.language, _ = r.Text(size, math.MaxInt32)
	}
	return err
}

// ffv1Descriptor contains the extradata of FFV1.
type ffv1Descriptor struct {
	setBase
	extradata []byte
}

func (f *ffv1Descriptor) read(r *avformat.Reader, _ int, size int64, label *ul) error {
	if *label == propertyFFV1Extradata {
		f.extradata = make([]byte, size)
		r.Read(f.extradata)
	}
	return nil
}

// frameLayout tells how the fields of a picture are in the essence.
type frameLayout byte

// These are the values of [frameLayout].
const (
	layoutFull frameLayout = iota
	layoutSeparateFields
	layoutOneField
	layoutMixedFields
	layoutSegmentedFrame
)

// descriptor gives the format of the essence of a track, or a list of descriptors for several tracks.
type descriptor struct {
	setBase
	container ul // The method to put the essence into the file.
	coding    ul // The codec of the picture or of the sound.
	codec     ul // An alternative for coding.
	track     uint32
	duration  int64 // The number of edit units, or avutil.NoTimestamp.
	extradata []byte
	children  []ul // The descriptors in the list.
	labels    []ul // The sets with more information.

	// These fields are for video.
	width, height int32 // The height of a field, if the picture has two fields.
	aspect        avutil.Rational
	layout        frameLayout
	lines         [2]int32 // The number of the first line of each field.
	dominance     byte     // 0 or 1 if the first field in the file is the first one on the display, or 2.
	pixelFormat   avutil.PixelFormat
	depth         uint32
	black, white  uint32
	chromaRange   uint32
	chromaX       uint32 // The subsampling of the chroma.
	chromaY       uint32
	primaries     ul
	transfer      ul
	space         ul
	display       *avcodec.MasteringDisplay
	light         *avcodec.ContentLight

	// These fields are for audio.
	sampleRate avutil.Rational
	channels   int32
	sampleBits int32
}

// newDescriptor makes a descriptor.
func newDescriptor() metadataSet { return &descriptor{duration: avutil.NoTimestamp} }

func (d *descriptor) read(r *avformat.Reader, tag int, size int64, label *ul) (err error) {
	switch tag {
	case 0x3F01:
		d.children, err = readReferences(r)
	case 0x3002:
		d.duration = int64(r.Big64())
	case 0x3004:
		d.container = readLabel(r)
	case 0x3005:
		d.codec = readLabel(r)
	case 0x3006:
		d.track = r.Big32()
	case 0x3201, 0x3D06:
		d.coding = readLabel(r)
	case 0x3D03:
		d.sampleRate = readRational(r)
	case 0x3D07:
		d.channels = int32(r.Big32())
	case 0x3D01:
		d.sampleBits = int32(r.Big32())
	default:
		if tag <= 0x7FFF {
			d.readPicture(r, tag)
			return nil
		}
		return d.readPrivate(r, size, label)
	}
	return err
}

// readPicture reads a property of video.
//
// Parameters:
//   - r: the file.
//   - tag: the tag of the property.
func (d *descriptor) readPicture(r *avformat.Reader, tag int) {
	switch tag {
	case 0x3203:
		d.width = int32(r.Big32())
	case 0x3202:
		d.height = int32(r.Big32())
	case 0x320C:
		d.layout = frameLayout(r.Byte())
	case 0x320D:
		if count, size := int32(r.Big32()), r.Big32(); size == 4 {
			d.lines = [2]int32{}
			for i := range min(max(count, 0), 2) {
				d.lines[i] = int32(r.Big32())
			}
		}
	case 0x320E:
		d.aspect = readRational(r)
	case 0x3210:
		d.transfer = readLabel(r)
	case 0x3212:
		d.dominance = r.Byte()
	case 0x3219:
		d.primaries = readLabel(r)
	case 0x321A:
		d.space = readLabel(r)
	case 0x3301:
		d.depth = r.Big32()
	case 0x3302:
		d.chromaX = r.Big32()
	case 0x3304:
		d.black = r.Big32()
	case 0x3305:
		d.white = r.Big32()
	case 0x3306:
		d.chromaRange = r.Big32()
	case 0x3308:
		d.chromaY = r.Big32()
	case 0x3401:
		d.readPixelLayout(r)
	}
}

// readPixelLayout reads the list of the components of a pixel. A zero ends the list.
//
// Parameters:
//   - r: the file.
func (d *descriptor) readPixelLayout(r *avformat.Reader) {
	const most = 8 // The largest number of components, with the end of the list.
	var layout []byte
	for {
		code, bits := r.Byte(), r.Byte()
		if len(layout) == 2*most {
			break
		}
		if layout = append(layout, code, bits); code == 0 {
			break
		}
	}
	if format, known := pixelLayouts[string(bytes.TrimRight(layout, "\x00"))]; known {
		d.pixelFormat = format
	}
}

// readPrivate reads a property that does not have a constant tag.
//
// Parameters: refer to [propertyReader].
func (d *descriptor) readPrivate(r *avformat.Reader, size int64, label *ul) (err error) {
	switch *label {
	case propertySonyExtradata:
		d.extradata = make([]byte, size)
		r.Read(d.extradata)
	case propertyJPEG2000Size:
		if profile := r.Big16(); profile == 3 || profile == 4 {
			d.pixelFormat = avutil.PixelFormatXYZ12LE // Digital cinema.
		}
	case propertyPrimaries, propertyWhitePoint, propertyMostLuminance, propertyLeastLuminance:
		d.readDisplay(r, label)
	case propertyMostLight, propertyMostMeanLight:
		if d.light == nil {
			d.light = &avcodec.ContentLight{}
		}
		if *label == propertyMostLight {
			d.light.Max = uint32(r.Big16())
		} else {
			d.light.MaxAverage = uint32(r.Big16())
		}
	case propertySubDescriptors:
		d.labels, err = readReferences(r)
	}
	return err
}

// readDisplay reads a property of the display on which the maker of the video examined it.
//
// Parameters:
//   - r: the file.
//   - label: the property.
func (d *descriptor) readDisplay(r *avformat.Reader, label *ul) {
	if d.display == nil {
		display := avcodec.NewMasteringDisplay()
		d.display = &display
	}
	point := func() (p [2]avcodec.SideRational) {
		for i := range p {
			p[i] = avcodec.SideRational{Num: int32(r.Big16()), Den: 50000}
		}
		return p
	}
	switch *label {
	case propertyPrimaries:
		for i := range d.display.Primaries {
			d.display.Primaries[i] = point()
		}
		d.display.HasPrimaries = 1
	case propertyWhitePoint:
		d.display.WhitePoint = point()
		d.display.HasPrimaries = 1
	case propertyMostLuminance:
		d.display.MaxLuminance = avcodec.SideRational{Num: int32(r.Big32()), Den: 10000}
		d.display.HasLuminance = 1
	case propertyLeastLuminance:
		d.display.MinLuminance = avcodec.SideRational{Num: int32(r.Big32()), Den: 10000}
		d.display.HasLuminance = 1
	}
}

// readStorage reads the lists with the packages and with the essence containers. It is a [propertyReader].
func (d *demuxer) readStorage(r *avformat.Reader, tag int, _ int64, _ *ul) (err error) {
	switch tag {
	case 0x1901:
		d.packages, err = readReferences(r)
	case 0x1902:
		d.containers, err = readReferences(r)
	}
	return err
}

// readPreface reads the name of the project from the first set of the header. It is a [propertyReader].
func (d *demuxer) readPreface(r *avformat.Reader, _ int, size int64, label *ul) error {
	if *label == propertyAvidProject {
		d.in.Metadata.Set("project_name", readText(r, size))
	}
	return nil
}

// These are the names of the information about the program that made the file.
var (
	programTexts = map[int]string{
		0x3C01: "company_name", 0x3C02: "product_name", 0x3C04: "product_version", 0x3C08: "application_platform",
	}
	programIdentifiers = map[int]string{0x3C05: "product_uid", 0x3C09: "generation_uid", tagInstance: "uid"}
	programVersions    = map[int]string{0x3C03: "product_version_num", 0x3C07: "toolkit_version_num"}
)

// readIdentification reads the information about the program that made the file. It is a [propertyReader].
func (d *demuxer) readIdentification(r *avformat.Reader, tag int, size int64, _ *ul) error {
	if key, found := programTexts[tag]; found {
		d.in.Metadata.Set(key, readText(r, size))
	} else if key, found := programIdentifiers[tag]; found {
		id := readLabel(r)
		d.in.Metadata.Set(key, fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]))
	} else if key, found := programVersions[tag]; found {
		var numbers [5]any
		for i := range numbers {
			numbers[i] = r.Big16()
		}
		d.in.Metadata.Set(key, fmt.Sprintf("%d.%d.%d.%d.%d", numbers[:]...))
	} else if tag == 0x3C06 {
		if date := r.Big64(); date != 0 {
			d.in.Metadata.Set("modification_date", avutil.FormatDate(unpackDate(date)))
		}
	}
	return nil
}

// unpackDate converts a date of the file. As in FFmpeg, it corrects values that are out of range.
//
// Parameters:
//   - date: the year with 16 bits, and the month, the day, the hour, the minute, the second and the units of 4 milliseconds with
//     8 bits.
func unpackDate(date uint64) time.Time {
	field := func(shift, low, high int) int { return min(max(int(date>>shift&0xFF), low), high) }
	return time.Date(int(date>>48), time.Month(field(40, 1, 12)), field(32, 1, 31), field(24, 0, 23), field(16, 0, 59), field(8, 0, 59),
		min(int(date&0xFF)*4, 999)*int(time.Millisecond), time.UTC)
}
