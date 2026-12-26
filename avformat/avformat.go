// Format registration
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/format.c and libavformat/avformat.h in FFmpeg 9.1.

// Package avformat reads and writes media files. It finds the file formats and the protocols by name.
package avformat

import (
	"encoding/binary"
	"fmt"
	"iter"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/registry"
)

// Demuxer reads one file format.
type Demuxer interface {
	// ReadPacket reads the next packet. The fields that the demuxer does not know keep their values: the times are
	// avutil.NoTimestamp, the position is -1, and the other fields are zero. The error is io.EOF at the end of the file, and
	// [ErrAgain] if there is no packet yet.
	ReadPacket(p *avcodec.Packet) error
}

// Muxer writes one file format.
type Muxer interface {
	// WriteHeader writes the start of the file. It can change the time bases of the streams, but only if New did not do this.
	WriteHeader() error

	// WritePacket writes one packet.
	WritePacket(p *avcodec.Packet) error

	// WriteTrailer completes the file.
	WriteTrailer() error
}

// Descriptor contains the information that demuxers and muxers have in common.
type Descriptor struct {
	Name       string // The name that a user gives, such as "wav".
	LongName   string
	Extensions []string // The extensions of the file names, without the period.
	Options    []string // The names of the private options.
}

// hasExtension tells if the format uses the extension of a file name.
//
// Parameters:
//   - name: the name of the file.
func (d *Descriptor) hasExtension(name string) bool { return HasExtension(name, d.Extensions...) }

// HasExtension tells if the name of a file ends with one of several extensions.
//
// Parameters:
//   - name: the name of the file.
//   - extensions: the extensions, without the period.
func HasExtension(name string, extensions ...string) bool {
	extension := strings.TrimPrefix(filepath.Ext(name), ".")
	return slices.ContainsFunc(extensions, func(e string) bool { return strings.EqualFold(e, extension) })
}

// HasOption tells if the format has a private option.
//
// Parameters:
//   - name: the name of the option.
func (d *Descriptor) HasOption(name string) bool { return slices.Contains(d.Options, name) }

// CodecTag connects a codec with its code in a file.
type CodecTag struct {
	ID  avcodec.ID
	Tag uint32
}

// MakeTag returns a code from its four letters.
//
// Parameters:
//   - letters: the letters. A shorter text has zeros at the end.
func MakeTag(letters string) uint32 {
	var bytes [4]byte
	copy(bytes[:], letters)
	return binary.LittleEndian.Uint32(bytes[:])
}

// upperTag changes the small letters in a code to capital letters.
//
// Parameters:
//   - tag: the code.
func upperTag(tag uint32) uint32 {
	bytes := binary.LittleEndian.AppendUint32(nil, tag)
	for i, b := range bytes {
		if b >= 'a' && b <= 'z' {
			bytes[i] = b - 'a' + 'A'
		}
	}
	return binary.LittleEndian.Uint32(bytes)
}

// ParseTags reads a table of codes. Each line has a codec, a colon and its codes. A code is 4 letters, or a hexadecimal
// number with the prefix 0x.
//
// Parameters:
//   - table: the text. The function panics if the text is not correct, because only the port contains such tables.
func ParseTags(table string) (tags []CodecTag) {
	for line := range strings.Lines(table) {
		codec, codes, _ := strings.Cut(line, ":")
		for code := range strings.FieldsSeq(codes) {
			tag := MakeTag(code)
			if digits, isNumber := strings.CutPrefix(code, "0x"); isNumber {
				number, err := strconv.ParseUint(digits, 16, 32)
				if err != nil {
					panic(err)
				}
				tag = uint32(number)
			} else if len(code) != 4 {
				panic("the code " + code + " does not have 4 letters")
			}
			tags = append(tags, CodecTag{avcodec.ID(codec), tag})
		}
	}
	return tags
}

// TagTables is a list of tables with codes. The tables that are first have priority.
type TagTables [][]CodecTag

// Tag returns the first code of a codec. The second result is false if there is no code.
//
// Parameters:
//   - id: the codec.
func (t TagTables) Tag(id avcodec.ID) (uint32, bool) {
	for _, table := range t {
		for _, entry := range table {
			if entry.ID == id {
				return entry.Tag, true
			}
		}
	}
	return 0, false
}

// Codec returns the codec for a code, or avcodec.None. A code with the same letters but a different case is sufficient if
// there is no equal code.
//
// Parameters:
//   - tag: the code.
func (t TagTables) Codec(tag uint32) avcodec.ID {
	for _, table := range t {
		if id := CodecFor(table, tag); id != avcodec.None {
			return id
		}
	}
	return avcodec.None
}

// CodecFor returns the codec for a code in one table, or avcodec.None. Refer to [TagTables.Codec].
//
// Parameters:
//   - table: the table.
//   - tag: the code.
func CodecFor(table []CodecTag, tag uint32) avcodec.ID {
	for _, change := range []func(uint32) uint32{func(tag uint32) uint32 { return tag }, upperTag} {
		for _, entry := range table {
			if change(entry.Tag) == change(tag) {
				return entry.ID
			}
		}
	}
	return avcodec.None
}

// accepts tells if a stream can have its code.
//
// Parameters:
//   - p: the format of the stream.
//   - strict: how strictly to follow the standards.
func (t TagTables) accepts(p *avcodec.Parameters, strict avutil.Compliance) bool {
	other, hasTag := false, false
	for _, table := range t {
		for _, entry := range table {
			if upperTag(entry.Tag) == upperTag(p.Tag) {
				if other = true; entry.ID == p.ID {
					return true
				}
			}
			hasTag = hasTag || entry.ID == p.ID
		}
	}
	return !other && (!hasTag || strict < avutil.ComplianceNormal)
}

// The probe scores show how sure a demuxer is that it can read a file.
const (
	ProbeScoreMax       = 100
	ProbeScoreExtension = 50 // Only the file name agrees.
	ProbeScoreRetry     = 25 // Try again with more data if the score is not larger. Also the score without a file.

	contentTypeBonus = 30 // The server of the file also gives the content type of the format.

	ProbeScoreStreamRetry = ProbeScoreRetry - 1 // The same for the data of one stream.

	ProbeUndecided = -1 // The demuxer needs more data. The program does not select a format before that, if there is more data.
)

// DemuxerDescriptor describes a demuxer.
type DemuxerDescriptor struct {
	Descriptor

	// ContentTypes lists the content types of the format on web servers.
	ContentTypes []string

	// Probe examines the start of a file and returns a score. It is nil if the format has no header.
	Probe func(start []byte) int

	// Accepts tells if a file can have the format, from its name and its content type. It is nil if all files can have it.
	Accepts func(name, contentType string) bool

	// ProbeFile is similar to Probe, but it also gets the name of the file. A format has only one of the two functions.
	ProbeFile func(name string, start []byte) int

	NoFile bool // The demuxer does not read a file. The address has a different meaning.

	// ProbeName examines an address before the program opens a file and returns a score. It is nil if the format always needs
	// the start of a file, or if only the user can select it.
	ProbeName func(address string) int

	// Schemes lists the starts of the addresses that select the demuxer, such as "rtsp". Only demuxers without a file use it.
	Schemes []string

	// These fields tell how the format stores times.
	NoTimestamps    bool  // The format has no times.
	TrustTimes      bool  // The difference between the two times of a packet is always correct.
	TimesAtEnd      bool  // The program must read the end of the file to find its duration.
	PreferCodecRate bool  // The frame rate of the codec is frequently better than the mean rate of the packets.
	AnalyzeLonger   int64 // The duration to read for the stream information, in microseconds, or zero for the usual duration.
	Discontinuous   bool  // The times can suddenly change.
	SeekToPTS       bool  // The times for a seek are presentation times.
	ShowCodes       bool  // The numbers of the streams in the file are useful for the user.

	// These fields tell how to find a time in the file.
	GenericIndex   bool // Add each key frame to the index while the program reads the file.
	NoByteSeek     bool
	NoBinarySearch bool
	NoGenericSeek  bool

	// Open reads the header and adds the streams to the input.
	Open func(in *Input, options *avutil.Options) (Demuxer, error)
}

// MuxerDescriptor describes a muxer.
type MuxerDescriptor struct {
	Descriptor

	// Variant is different for each muxer with the same name. It is empty for the muxer that [MuxerByName] returns.
	Variant string

	// These are the usual codecs of the format, or empty if the format cannot have such a stream.
	AudioCodec, VideoCodec, SubtitleCodec avcodec.ID

	// NameCodec returns the usual codec for the video in a file with this address. If the function is nil or its result is
	// empty, the usual codec is VideoCodec.
	NameCodec func(address string) avcodec.ID

	// CodecsFromName tells that the usual codecs are those of the format for the address. Muxers that contain a different
	// muxer use it.
	CodecsFromName bool

	// PreferredVideoCodec replaces VideoCodec if the program has an encoder for it. It can be empty.
	PreferredVideoCodec avcodec.ID

	// Tags lists the codes of the codecs in the file. It is empty if the format does not use codes.
	Tags TagTables

	OnlyUsualCodecs  bool // The usual codecs are the only permitted codecs.
	OneStreamPerType bool // The file can have only one stream of each type.
	NoFile           bool // The muxer does not write a file.
	Sequence         bool // The muxer writes each packet to its own file. Refer to [NumberedAddress].
	NoStreams        bool // The file can have no streams.
	NoDimensions     bool // The size of the video is not necessary.
	FixedFrameSize   bool // The last frame of an audio stream must have the same size as the other frames.
	OnlyPictures     bool // Each video stream must have [DispositionAttachedPicture].
	GlobalHeader     bool // The extradata must be in the header of the file, not in the packets.

	// These fields tell how the format stores times.
	NoTimestamps  bool // The format has no times.
	VariableRate  bool // The time between two video frames can change.
	EqualTimes    bool // Two packets of a stream can have the same time.
	NegativeTimes bool // The times can be negative.

	// New makes a muxer for an output that has all its streams. It can change the time bases of the streams.
	New func(out *Output, options *avutil.Options) (Muxer, error)
}

// UsualCodec returns the usual codec for a type of stream, or an empty identifier.
//
// Parameters:
//   - t: the type of the stream.
func (d *MuxerDescriptor) UsualCodec(t avcodec.MediaType) avcodec.ID {
	switch t {
	case avcodec.Audio:
		return d.AudioCodec
	case avcodec.Video:
		if d.PreferredVideoCodec != "" {
			if _, err := avcodec.FindEncoder(d.PreferredVideoCodec); err == nil {
				return d.PreferredVideoCodec
			}
		}
		return d.VideoCodec
	case avcodec.Subtitle:
		return d.SubtitleCodec
	}
	return ""
}

// UsualCodecFor does the same as [MuxerDescriptor.UsualCodec], but the address can select a different codec.
//
// Parameters:
//   - t: the type of the stream.
//   - address: the address of the file.
func (d *MuxerDescriptor) UsualCodecFor(t avcodec.MediaType, address string) avcodec.ID {
	if d.CodecsFromName {
		if m, err := GuessMuxer(address); err == nil {
			return m.UsualCodecFor(t, address)
		}
	}
	if t == avcodec.Video && d.NameCodec != nil {
		if id := d.NameCodec(address); id != "" {
			return id
		}
	}
	return d.UsualCodec(t)
}

var (
	demuxers registry.Registry[DemuxerDescriptor]
	muxers   registry.Registry[MuxerDescriptor]
)

// RegisterDemuxer adds a demuxer. Call it only from an init function.
func RegisterDemuxer(d *DemuxerDescriptor) { demuxers.Add(d.Name, d) }

// RegisterMuxer adds a muxer. Call it only from an init function.
func RegisterMuxer(m *MuxerDescriptor) {
	name := m.Name
	if m.Variant != "" {
		name += " " + m.Variant // The name of a format never has a space.
	}
	muxers.Add(name, m)
}

// Demuxers returns all demuxers in the order of their names.
func Demuxers() iter.Seq[*DemuxerDescriptor] { return demuxers.All() }

// Muxers returns all muxers in the order of their names.
func Muxers() iter.Seq[*MuxerDescriptor] { return muxers.All() }

// demuxerForScheme returns the demuxer that opens an address without a file, or nil if a protocol must open the address.
//
// Parameters:
//   - address: the address.
func demuxerForScheme(address string) *DemuxerDescriptor {
	scheme, _, _ := strings.Cut(address, ":")
	for d := range demuxers.All() {
		if slices.Contains(d.Schemes, scheme) {
			return d
		}
	}
	return nil
}

// DemuxerByName returns the demuxer with a name.
func DemuxerByName(name string) (*DemuxerDescriptor, error) {
	if d := demuxers.Get(name); d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("unknown input format: %q", name)
}

// MuxerByName returns the muxer with a name.
func MuxerByName(name string) (*MuxerDescriptor, error) {
	if m := muxers.Get(name); m != nil {
		return m, nil
	}
	return nil, fmt.Errorf("unknown output format: %q", name)
}

// GuessMuxer returns the muxer for the extension of a file name.
//
// Parameters:
//   - name: the name of the file.
func GuessMuxer(name string) (*MuxerDescriptor, error) {
	if _, err := NumberedAddress(name, 0); err == nil {
		for m := range muxers.All() {
			if m.Sequence && m.NameCodec(name) != "" {
				return m, nil
			}
		}
	}
	for m := range muxers.All() {
		if m.hasExtension(name) {
			return m, nil
		}
	}
	return nil, fmt.Errorf("unable to choose an output format for %q; use a standard extension for the filename or specify the format manually", name)
}

// id3Size returns the number of bytes of an ID3v2 tag at the start of a file, or zero if there is no tag.
//
// Parameters:
//   - start: the first bytes of the file.
func id3Size(start []byte) int {
	if len(start) < 10 || string(start[:3]) != "ID3" || start[3] == 0xFF || start[4] == 0xFF ||
		(start[6]|start[7]|start[8]|start[9])&0x80 != 0 {
		return 0
	}
	size := int(start[6])<<21 | int(start[7])<<14 | int(start[8])<<7 | int(start[9])
	if start[5]&0x10 != 0 {
		size += 10 // The tag has a footer.
	}
	return size + 10
}

// probeName returns the demuxer that selects an address without a file, or nil.
//
// Parameters:
//   - address: the address.
func probeName(address string) *DemuxerDescriptor {
	for d := range demuxers.All() {
		if d.ProbeName != nil && d.ProbeName(address) > ProbeScoreRetry {
			return d
		}
	}
	return nil
}

// probe returns the demuxer with the best score. The result is nil if no demuxer or several demuxers have it. The result undecided
// tells that a demuxer needs more data.
//
// Parameters:
//   - name: the name of the file.
//   - contentType: the content type from the server, or empty.
//   - start: the first bytes of the file.
func probe(name, contentType string, start []byte) (best *DemuxerDescriptor, bestScore int, undecided bool) {
	// The score for an extension that agrees is larger if a tag hides the start of the format.
	extensionScore, most := 1, ProbeScoreMax
	for {
		size := id3Size(start)
		if size == 0 {
			break
		}
		if len(start) <= size+16 {
			if extensionScore = ProbeScoreExtension; size < 1<<20 {
				extensionScore = ProbeScoreExtension/2 - 1
				most = extensionScore
			}
			break
		}
		if len(start) < 2*size+16 {
			extensionScore = ProbeScoreExtension/2 - 1
		}
		start = start[size:]
	}
	for d := range demuxers.All() {
		score := 0
		if d.Accepts != nil && !d.Accepts(name, contentType) {
			continue
		}
		if d.Probe != nil || d.ProbeFile != nil {
			if d.Probe != nil {
				score = d.Probe(start)
			} else {
				score = d.ProbeFile(name, start)
			}
			undecided = undecided || score == ProbeUndecided
			score = max(score, 0)
			if d.hasExtension(name) {
				score = max(score, extensionScore)
			}
		} else if d.hasExtension(name) {
			score = ProbeScoreExtension
		}
		if slices.ContainsFunc(d.ContentTypes, func(t string) bool { return strings.EqualFold(t, contentType) }) {
			score = min(score+contentTypeBonus, ProbeScoreMax)
		}
		if score > bestScore {
			best, bestScore = d, score
		} else if score == bestScore {
			best = nil
		}
	}
	return best, min(bestScore, most), undecided
}
