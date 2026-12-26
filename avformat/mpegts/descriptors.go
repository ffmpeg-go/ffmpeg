// Descriptors in transport streams
// Copyright (c) 2002-2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegts.c in FFmpeg 9.1.

package mpegts

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// ReadDescriptor reads one descriptor of a stream in a file of a different format. It ignores descriptors that are not correct.
//
// Parameters:
//   - in: the input.
//   - s: the stream.
//   - data: the descriptor. There can be other data after it.
func ReadDescriptor(in *avformat.Input, s *avformat.Stream, data []byte) {
	const unknownType, noPID = 0, 0
	after := fields(data)
	if descriptor, contents, found := after.descriptor(); found {
		t := programTable{d: &demuxer{in: in, identifiers: map[*avformat.Stream]int{}}}
		t.readDescriptor(s, unknownType, noPID, descriptor, contents, after)
	}
}

// readDescriptor reads one descriptor of a stream.
//
// Parameters:
//   - s: the stream.
//   - kind: the type of the stream.
//   - pid: the number of its packets.
//   - descriptor: the type of the descriptor.
//   - f: the contents.
//   - after: the descriptors after this one.
//
// The result is false if the demuxer must ignore the other descriptors.
func (t *programTable) readDescriptor(s *avformat.Stream, kind, pid, descriptor int, f, after fields) bool {
	if kind == typePrivate && (s.ID == avcodec.None || s.Probing()) {
		descriptorCodecs.find(s, uint32(descriptor))
	}
	switch descriptor {
	case descriptorVideo:
		if f.byte()&1 != 0 {
			s.Disposition |= avformat.DispositionStillImage
		}
	case descriptorSyncLayer:
		t.connectSystem(s, pid, f.big16())
	case descriptorFlexMux:
		t.readFlexMux(s, pid, f)
	case descriptorTeletext:
		return readTeletext(s, f)
	case descriptorSubtitles:
		return readSubtitles(s, f)
	case descriptorLanguage:
		readLanguages(s, f)
	case descriptorRegistration:
		s.Tag = registration(f, after)
		if s.ID == avcodec.None || s.Probing() {
			registeredCodecs.find(s, s.Tag)
			if s.Tag == avformat.MakeTag("BSSD") { // Different codecs use this number.
				s.ProbeCodec(50)
			}
		}
	case descriptorIdentifier:
		t.d.identifiers[s] = f.byte() + 1
	case descriptorMetadata:
		if f.big16() == 0xFFFF {
			f.next(4)
		}
		if f.byte() == 0xFF {
			s.Tag = registration(f, after)
			if s.ID == avcodec.None {
				metadataCodecs.find(s, s.Tag)
			}
		}
	case descriptorDVBExtension:
		return readDVBExtension(s, f)
	case descriptorAC3, descriptorEAC3:
		const descriptions = 2
		if hasType := f.byte()&0x80 != 0; hasType && f.byte()>>3&7 == descriptions {
			s.Disposition |= avformat.DispositionDescriptions
		}
	case descriptorDataComponent:
		return kind != typePrivate || t.readCaptions(s, f)
	case descriptorDolbyVision:
		return t.readDolbyVision(s, f)
	case descriptorExtension:
		switch f.byte() {
		case extensionJPEGXS:
			return t.d.readJPEGXS(s, f)
		case extensionLCEVC:
			return t.readEnhancement(s, f)
		case extensionLCEVCLinkage:
			return t.readLinkage(s, f)
		}
	}
	return true
}

// registration reads the 4 letters of an organization or a format.
//
// Parameters:
//   - f: the contents of the descriptor.
//   - after: the bytes that are necessary if the descriptor is too short.
func registration(f, after fields) uint32 {
	var letters [4]byte
	n := copy(letters[:], f)
	copy(letters[n:], after)
	return binary.LittleEndian.Uint32(letters[:])
}

// setLanguage sets the language of a stream.
//
// Parameters:
//   - s: the stream.
//   - codes: the languages.
func setLanguage(s *avformat.Stream, codes []string) {
	s.Metadata.Set("language", untilZero(strings.Join(codes, ",")))
}

// readTeletext reads the languages and the pages of teletext. The result is false if the data is not correct.
//
// Parameters:
//   - s: the stream.
//   - f: the contents.
func readTeletext(s *avformat.Stream, f fields) bool {
	const size = 5
	if len(f)%size != 0 {
		return false
	}
	count := len(f) / size
	if count == 0 {
		return true
	}
	if s.Extradata == nil {
		s.Extradata = make([]byte, 2*count)
	}
	if len(s.Extradata) < 2*count {
		return false
	}
	var languages []string
	for i := range count {
		languages = append(languages, string(f.next(3)))
		copy(s.Extradata[2*i:], f.next(2))
	}
	setLanguage(s, languages)
	s.Changed()
	return true
}

// readSubtitles reads the languages and the pages of DVB subtitles. The result is false if the data is not correct.
//
// Parameters:
//   - s: the stream.
//   - f: the contents.
func readSubtitles(s *avformat.Stream, f fields) bool {
	const size, stored = 8, 5
	if len(f)%size != 0 {
		return false
	}
	count := len(f) / size
	if count == 0 {
		return true
	}
	if s.Extradata == nil {
		s.Extradata = make([]byte, stored*count)
	}
	if len(s.Extradata) < stored*count {
		return false
	}
	var languages []string
	for i := range count {
		languages = append(languages, string(f.next(3)))
		kind := f.byte()
		if kind >= 0x20 && kind <= 0x25 { // Subtitles for persons who cannot hear, for different screens.
			s.Disposition |= avformat.DispositionHearingImpaired
		}
		copy(s.Extradata[stored*i:], f.next(4)) // The numbers of the pages.
		s.Extradata[stored*i+4] = byte(kind)
	}
	setLanguage(s, languages)
	s.Changed()
	return true
}

// readLanguages reads the languages and the purpose of an audio stream.
//
// Parameters:
//   - s: the stream.
//   - f: the contents.
func readLanguages(s *avformat.Stream, f fields) {
	var languages []string
	for len(f) >= 4 {
		languages = append(languages, string(f.next(3)))
		switch f.byte() {
		case 1:
			s.Disposition |= avformat.DispositionCleanEffects
		case 2:
			s.Disposition |= avformat.DispositionHearingImpaired
		case 3:
			s.Disposition |= avformat.DispositionVisualImpaired | avformat.DispositionDescriptions
		}
	}
	if len(languages) == 0 || languages[0][0] == 0 {
		return
	}
	if _, found := s.Metadata.Get("language"); !found { // The language of a different descriptor is more accurate.
		setLanguage(s, languages)
	}
}

// readDVBExtension reads the descriptors for Opus, AC-4 and additional audio. The result is false if the data is not correct.
//
// Parameters:
//   - s: the stream.
//   - f: the contents.
func readDVBExtension(s *avformat.Stream, f fields) bool {
	size := len(f)
	switch kind := f.byte(); {
	case kind < 0:
		return false
	case kind == extensionDVBOpus && s.ID == avcodec.Opus:
		if s.Extradata != nil {
			return true
		}
		configuration := f.byte()
		if configuration < 0 {
			return false
		}
		s.Extradata = opusHeader(configuration)
		s.Parsing = avformat.ParseFull
		s.Changed()
	case kind == extensionDVBSupplementAudio:
		return readSupplementAudio(s, f, size)
	case kind == extensionDVBAC4:
		s.ID, s.Type = "ac4", avcodec.Audio
	}
	return true
}

// These lists give the mapping of the channels in Opus for the number of channels.
var (
	opusCoupled = [9]byte{1, 0, 1, 1, 2, 2, 2, 3, 3}
	opusStreams = [9]byte{1, 1, 1, 2, 2, 3, 4, 4, 5}
	opusMaps    = [8]string{
		"\x00", "\x00\x01", "\x00\x02\x01", "\x00\x01\x02\x03", "\x00\x04\x01\x02\x03", "\x00\x04\x01\x02\x03\x05",
		"\x00\x04\x01\x02\x03\x05\x06", "\x00\x06\x01\x02\x03\x04\x05\x07",
	}
)

// opusHeader makes the global header of an Opus stream.
//
// Parameters:
//   - configuration: the number of channels, or zero for two independent channels.
func opusHeader(configuration int) []byte {
	const (
		size       = 19 // Without the mapping of the channels.
		twoSingles = 255
	)
	if configuration > 8 {
		return append([]byte("OpusHead\x01"), make([]byte, 21)...)
	}
	h := append(make([]byte, 0, size+10), "OpusHead\x01"...)
	channels, family := configuration, 0
	switch {
	case configuration == 0:
		channels, family = 2, twoSingles
	case configuration > 2:
		family = 1
	}
	h = append(h, byte(channels), 0, 0)
	h = binary.LittleEndian.AppendUint32(h, 48000)
	h = append(h, 0, 0, byte(family))
	if family == 0 {
		return h
	}
	h = append(h, opusStreams[configuration], opusCoupled[configuration])
	return append(h, opusMaps[channels-1]...)
}

// readSupplementAudio reads the purpose and the language of additional audio. The result is false if the data is not correct.
//
// Parameters:
//   - s: the stream.
//   - f: the contents after the type.
//   - size: the size of the full descriptor.
func readSupplementAudio(s *avformat.Stream, f fields, size int) bool {
	flags := f.byte()
	if flags < 0 {
		return true
	}
	if flags&0x80 == 0 {
		s.Disposition |= avformat.DispositionDependent
	}
	switch flags >> 2 & 31 {
	case 1:
		s.Disposition |= avformat.DispositionVisualImpaired | avformat.DispositionDescriptions
	case 2:
		s.Disposition |= avformat.DispositionHearingImpaired
	case 3:
		s.Disposition |= avformat.DispositionVisualImpaired
	}
	if flags&1 == 0 {
		return true
	}
	if size < 4 {
		return false
	}
	if language := f.next(3); len(language) == 3 && language[0] != 0 {
		setLanguage(s, []string{string(language)})
	}
	return true
}

// readCaptions finds the captions of Japanese television. The result is false if the data is not correct.
//
// Parameters:
//   - s: the stream.
//   - f: the contents.
func (t *programTable) readCaptions(s *avformat.Stream, f fields) bool {
	const (
		profileA = 0
		profileC = 1 // For mobile receivers.
	)
	tag := t.d.identifiers[s] - 1
	profile := 0
	switch id := f.big16(); {
	case id < 0:
		return false
	case id == 0x08 && tag >= 0x30 && tag <= 0x37:
		profile = profileA
	case id == 0x12 && tag == 0x87:
		profile = profileC
	default:
		return true
	}
	s.Type, s.ID, s.Parsing = avcodec.Subtitle, "arib_caption", avformat.ParseNone
	s.ProbeCodec(0)
	if s.Profile != avcodec.KnownGrade(profile) {
		s.Profile = avcodec.KnownGrade(profile)
		s.Changed()
	}
	return true
}

// readDolbyVision reads the configuration of Dolby Vision. The result is false if the data is not correct.
//
// Parameters:
//   - s: the stream.
//   - f: the contents.
func (t *programTable) readDolbyVision(s *avformat.Stream, f fields) bool {
	if len(f) < 4 {
		return false
	}
	record := append([]byte(nil), f.next(4)...)
	base := -1
	if hasBase := record[3]&1 != 0; !hasBase && len(f) >= 2 {
		base = f.big16() >> 3 // The number of the packets of the stream with the base layer.
	}
	v, err := isom.ParseDolbyVision(append(record, f.next(1)...))
	if err != nil {
		return false
	}
	s.SideData.Set(avcodec.SideDolbyVision, avcodec.PackSideData(v))
	if t.program == nil || v.Profile != 7 || v.HasEnhancement == 0 || base < 0 {
		return true
	}
	g := t.program.layers(avformat.LayerDolbyVision, s.Code)
	if g == nil {
		return false
	}
	g.streams, g.base = []*avformat.Stream{s}, base
	return true
}

// readJPEGXS reads the properties of a JPEG XS stream. The result is false if the data is not correct.
//
// Parameters:
//   - s: the stream.
//   - f: the contents after the type.
func (d *demuxer) readJPEGXS(s *avformat.Stream, f fields) bool {
	const size = 29
	if len(f) < size {
		return false
	}
	if version := f.byte(); version != 0 {
		d.in.Warn(fmt.Sprintf("Unsupported JPEG-XS descriptor version (%d != 0)", version))
		return false
	}
	width, height := f.big16(), f.big16()
	f.next(4) // The bit rate.
	rate := binary.BigEndian.Uint32(f.next(4))
	sampling := f.big16()
	f.next(9) // The profile, the level and the model of the buffer.
	primaries, transfer, matrix, fullRange := f.byte(), f.byte(), f.byte(), f.byte()&0x80 != 0

	switch rate >> 30 {
	case 0:
		s.FieldOrder = avcodec.FieldProgressive
	case 1:
		s.FieldOrder = avcodec.FieldTopTop
	case 2:
		s.FieldOrder = avcodec.FieldBottomBottom
	default:
		d.in.Warn("Unknown JPEG XS interlace mode 3")
		return false
	}
	s.Width, s.Height = width, height
	if s.FieldOrder != avcodec.FieldProgressive {
		s.Height *= 2
	}
	if rate != 0 {
		switch code := rate >> 24 & 0x3F; code {
		case 1:
			s.FrameRate = avutil.Rational{Num: int(rate & 0xFFFF), Den: 1}
		case 2:
			s.FrameRate = avutil.Rational{Num: int(rate&0xFFFF) * 1000, Den: 1001}
		default:
			d.in.Warn(fmt.Sprintf("Unknown JPEG XS framerate denominator code %d", code))
			return false
		}
	}
	switch sampling & 15 {
	case 0:
		s.PixelFormat = avutil.PixelFormatYUV422P10LE
	case 1:
		s.PixelFormat = avutil.PixelFormatYUV444P10LE
	default:
		d.in.Warn("Unknown JPEG XS sampling format")
	}
	s.Color = avutil.Color{
		Primaries: avutil.FromColorCode[avutil.ColorPrimaries](primaries),
		Transfer:  avutil.FromColorCode[avutil.ColorTransfer](transfer),
		Space:     avutil.FromColorCode[avutil.ColorSpace](matrix),
		Range:     avutil.RangeLimited,
	}
	if fullRange {
		s.Color.Range = avutil.RangeFull
	}
	return true
}

// mostSystems is the largest number of streams of MPEG-4 systems that the demuxer accepts.
const mostSystems = 16

// systemStream is the description of a stream in MPEG-4 systems.
type systemStream struct {
	code   int
	config []byte // The decoder configuration.
	layer  syncLayer
}

// systemsReader reads the descriptors of MPEG-4 systems.
type systemsReader struct {
	r       *avformat.Reader
	streams []systemStream
	active  *systemStream // The stream that the reader examines, or nil.
	most    int
	level   int
}

// readSystems reads the descriptors of streams.
//
// Parameters:
//   - data: the descriptors.
//   - expected: the type of the first descriptor, or zero to read all descriptors.
//   - most: the largest number of streams.
func readSystems(data []byte, expected byte, most int) []systemStream {
	s := systemsReader{r: avformat.NewMemoryReader(data), most: most}
	if expected != 0 {
		s.read(int64(len(data)), expected)
	} else {
		s.readAll(int64(len(data)))
	}
	return s.streams
}

// readAll reads all descriptors before a position. The result is false if one is not correct.
//
// Parameters:
//   - end: the position.
func (s *systemsReader) readAll(end int64) bool {
	for s.r.Tell() < end {
		if !s.read(end, 0) {
			return false
		}
	}
	return true
}

// read reads one descriptor. The result is false if it is not correct.
//
// Parameters:
//   - end: the end of the data.
//   - expected: the type, or zero to accept all types.
func (s *systemsReader) read(end int64, expected byte) (correct bool) {
	const deepest = 4
	kind, size := isom.ReadDescriptor(s.r)
	start := s.r.Tell()
	next := start + int64(size)
	if size <= 0 || next > end {
		return false
	}
	defer func() { _ = s.r.SeekTo(next) }()
	if s.level == deepest || expected != 0 && kind != expected {
		return false
	}
	s.level++
	defer func() { s.level-- }()

	switch kind {
	case isom.InitialObjectDescriptor:
		s.r.Skip(7)
		return s.readAll(next)
	case isom.ObjectDescriptor:
		const hasAddress = 0x20
		if size < 2 || s.r.Big16()&hasAddress != 0 {
			return true
		}
		return s.readAll(next)
	case isom.StreamDescriptor:
		return s.readStream(next)
	case isom.DecoderConfig:
		if s.active == nil {
			return false
		}
		s.active.config = append([]byte(nil), s.r.Peek(size)...)
	case isom.SyncLayerConfig:
		return s.active != nil && s.active.layer.configure(s.r)
	}
	return true
}

// readStream reads the description of one stream. The result is false if it is not correct.
//
// Parameters:
//   - end: the end of the description.
func (s *systemsReader) readStream(end int64) bool {
	if len(s.streams) >= s.most {
		return false
	}
	s.streams = append(s.streams, systemStream{code: isom.ReadStreamHeader(s.r)})
	s.active = &s.streams[len(s.streams)-1]
	if !s.read(end, isom.DecoderConfig) {
		return false
	}
	if s.r.Tell() < end && !s.read(end, isom.SyncLayerConfig) {
		s.active = nil
		return false
	}
	s.active = nil
	return true
}

// configure reads the description of the additional headers. The result is false if it is not correct.
//
// Parameters:
//   - r: the reader.
func (l *syncLayer) configure(r *avformat.Reader) bool {
	if r.Byte() != 0 { // The standard defines the values.
		return true
	}
	flags := r.Byte()
	l.hasStart, l.hasEnd, l.hasRandomAccess = flags&0x80 != 0, flags&0x40 != 0, flags&0x20 != 0
	l.hasPadding, l.hasTimes, l.hasIdle = flags&0x08 != 0, flags&0x04 != 0, flags&0x02 != 0
	l.resolution = int(r.Big32())
	r.Big32()
	for _, field := range []struct {
		value *int
		most  int
	}{{&l.timeBits, 63}, {&l.clockBits, 63}, {&l.lengthBits, 31}} {
		value := int(r.Byte())
		if *field.value = min(value, field.most); value > field.most {
			return false
		}
	}
	l.rateBits = int(r.Byte())
	sizes := int(r.Big16())
	l.priorityBits, l.unitCounterBits, l.counterDigits = sizes>>12, sizes>>7&31, sizes>>2&31
	return true
}

// configure sets the codec of a stream from the description in MPEG-4 systems.
//
// Parameters:
//   - s: the stream.
func (y *systemStream) configure(s *avformat.Stream) {
	_ = isom.ReadDecoderConfig(avformat.NewMemoryReader(y.config), &s.Parameters)
}

// connectSystem connects a stream with a number in MPEG-4 systems.
//
// Parameters:
//   - s: the stream.
//   - pid: the number of its packets.
//   - code: the number in MPEG-4 systems, or -1.
func (t *programTable) connectSystem(s *avformat.Stream, pid, code int) {
	if code < 0 {
		return
	}
	if f := t.d.filters[pid]; f != nil {
		f.object = code
	}
	for i := range t.systems {
		y := &t.systems[i]
		if len(y.config) == 0 || y.code != code {
			continue
		}
		y.configure(s)
		if s.ID == avcodec.AAC && len(s.Extradata) > 0 {
			s.Parsing = avformat.ParseNone
			s.Changed()
		}
		if s.ID == "mpeg4systems" {
			t.d.addSections(pid, t.d.readObjects)
		}
	}
}

// readFlexMux sets the codec of a stream of MPEG-4 systems that uses the usual headers of AAC.
//
// Parameters:
//   - s: the stream.
//   - pid: the number of its packets.
//   - f: the contents.
func (t *programTable) readFlexMux(s *avformat.Stream, pid int, f fields) {
	if f.big16() < 0 || len(t.systems) == 0 {
		return
	}
	y := &t.systems[0]
	wanted := s.ID == avcodec.AACLATM || s.ProbeScore() == 0 && s.ID == avcodec.None || s.Probing()
	if !wanted || len(y.config) == 0 || y.code != pid {
		return
	}
	y.configure(s)
	if s.ID == avcodec.AAC && len(s.Extradata) > 0 {
		s.ProbeCodec(0)
		s.Parsing, s.Type = avformat.ParseNone, avcodec.Audio
		s.Changed()
	}
}

// readObjects reads the descriptions of the streams of MPEG-4 systems. Refer to [handler].
func (d *demuxer) readObjects(f *filter, h header, body fields, _ []byte) {
	if h.table != tableOD || f.sections.unchanged(h) {
		return
	}
	streams := readSystems(body, 0, mostSystems)
	for _, other := range d.filters {
		if other == nil || other.stream == nil || other.stream.stream == nil {
			continue
		}
		s := other.stream.stream
		for i := range streams {
			if streams[i].code != other.object {
				continue
			}
			other.stream.layer = streams[i].layer
			streams[i].configure(s)
			if (s.ID == avcodec.AAC || s.ID == avcodec.H264) && len(s.Extradata) > 0 {
				s.Parsing = avformat.ParseNone
			}
			s.Type = s.ID.Info().Type
			s.Changed()
		}
	}
}
