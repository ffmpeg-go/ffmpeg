// The tables of an MPEG transport stream that the muxer writes
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegtsenc.c in FFmpeg 9.1.

package mpegts

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
)

// largestTable is the number of bytes in a table without its header.
const largestTable = 1020

// usualProvider is the name of the provider if the metadata does not have one.
const usualProvider = "FFmpeg"

// service is one program in the output.
type service struct {
	line           // The packets with the table of the program.
	code           int
	name, provider []byte
	clockPID       int
	program        *avformat.Program // It is nil if the file has one program with all streams.
}

// contains tells if a program has a stream.
//
// Parameters:
//   - stream: the position of the stream.
func (s *service) contains(stream int) bool {
	return s.program == nil || slices.Contains(s.program.Streams, stream)
}

// addServices prepares the programs.
func (m *muxer) addServices() error {
	var err error
	if m.provider, err = packText(cmp.Or(find(&m.out.Metadata, "service_provider"), usualProvider)); err != nil {
		return err
	}
	if len(m.out.Programs) == 0 {
		return m.addService(m.serviceCode, &m.out.Metadata, nil)
	}
	for _, p := range m.out.Programs {
		if err := m.addService(p.Code, &p.Metadata, p); err != nil {
			return err
		}
	}
	return nil
}

// find returns a value from the metadata, or an empty text.
//
// Parameters:
//   - metadata: the metadata.
//   - key: the name of the value.
func find(metadata *avutil.Dict, key string) string {
	value, _ := metadata.Get(key)
	return value
}

// addService prepares one program.
//
// Parameters:
//   - code: the number of the program.
//   - metadata: the metadata with the names.
//   - program: refer to [service].
func (m *muxer) addService(code int, metadata *avutil.Dict, program *avformat.Program) error {
	number := len(m.services)
	name := cmp.Or(find(metadata, "service_name"), find(metadata, "title"), fmt.Sprintf("Service%02d", number+1))
	s := &service{line: m.newLine(m.firstPMT + number), code: code, clockPID: pidNull, program: program}
	var nameErr, providerErr error
	s.name, nameErr = packText(name)
	s.provider, providerErr = packText(cmp.Or(find(metadata, "service_provider"), usualProvider))
	if err := errors.Join(nameErr, providerErr); err != nil {
		return err
	}
	m.services = append(m.services, s)
	if len(m.names()) > largestTable {
		return errors.New("the names of the programs are too long")
	}
	return nil
}

// packText returns a text in the format of the tables. The first byte is the length.
//
// Parameters:
//   - text: the text in UTF-8, or in a different character set with the code for that set at its start.
func packText(text string) ([]byte, error) {
	const inUTF8 = "\x15"
	isPlain := strings.IndexFunc(text, func(r rune) bool { return r >= utf8.RuneSelf }) < 0
	if !isPlain && text[0] >= ' ' && utf8.ValidString(text) {
		text = inUTF8 + text
	}
	if len(text) > 255 {
		return nil, errors.New("the name of a program or of its provider is too long")
	}
	return append([]byte{byte(len(text))}, text...), nil
}

// writeTables writes the tables if it is time to do this. Receivers need the tables at regular intervals.
//
// Parameters:
//   - programs: true to write the tables of the programs at any time.
//   - all: true to write all tables at any time.
//   - now: the present time in units of 27 MHz, or avutil.NoTimestamp.
func (m *muxer) writeTables(programs, all bool, now int64) {
	// due tells if a table is necessary.
	due := func(last *int64, period int64, force bool) bool {
		if now != avutil.NoTimestamp && (*last == avutil.NoTimestamp || now-*last >= period) {
			force = true
		}
		if force && now != avutil.NoTimestamp {
			*last = max(now, *last)
		}
		return force
	}
	if due(&m.lastSDT, m.periodSDT, all) {
		m.writeTable(&m.sdt, tableSDT, m.transportCode, m.names())
	}
	if due(&m.lastPAT, m.periodPAT, all || programs) {
		m.writeTable(&m.pat, tablePAT, m.transportCode, m.programList())
		for _, s := range m.services {
			m.writeTable(&s.line, tablePMT, s.code, m.programStreams(s))
		}
	}
	if due(&m.lastNIT, m.periodNIT, all) && m.flags&flagNIT != 0 {
		m.writeTable(&m.nit, tableNIT, m.networkCode, m.network())
	}
}

// writeTable writes the packets with a table.
//
// Parameters:
//   - l: the counter for the packets.
//   - kind: the type of the table.
//   - code: the number of the network, the stream or the program.
//   - contents: the table without its header.
func (m *muxer) writeTable(l *line, kind byte, code int, contents []byte) {
	const (
		header      = 8
		checksum    = 4
		most        = 1024
		flagsPublic = 0xF000 // The tables of DVB have a different reserved bit.
		flags       = 0xB000
	)
	size := header + len(contents) + checksum
	if size > most {
		return
	}
	start := flags
	if kind == tableSDT || kind == tableNIT {
		start = flagsPublic
	}
	section := make([]byte, 0, size+1)
	section = append(section, 0, kind) // The first byte of the packet is the distance to the start of the table.
	section = binary.BigEndian.AppendUint16(section, uint16(start|size-3))
	section = binary.BigEndian.AppendUint16(section, uint16(code))
	section = append(section, 0xC1|byte(m.version)<<1, 0, 0)
	section = append(section, contents...)
	section = binary.BigEndian.AppendUint32(section, crc.IEEE32.Update(0xFFFFFFFF, section[1:]))

	for isFirst := true; len(section) > 0; isFirst = false {
		p := &m.packet
		l.counter = (l.counter + 1) & 15
		rest := append(p[:0], syncByte, byte(l.pid>>8), byte(l.pid), 0x10|l.counter)
		if isFirst {
			p[1] |= 0x40
		}
		if l.discontinuity {
			p[3] |= 0x20
			rest = append(rest, 1, 0x80)
			l.discontinuity = false
		}
		used := copy(p[len(rest):], section)
		fill(p[len(rest)+used:])
		section = section[used:]
		m.send(p)
	}
}

// programList returns the table with the list of programs.
func (m *muxer) programList() (table []byte) {
	if m.flags&flagNIT != 0 {
		table = append(table, 0, 0, 0, pidNIT)
	}
	for _, s := range m.services {
		table = binary.BigEndian.AppendUint16(table, uint16(s.code))
		table = binary.BigEndian.AppendUint16(table, uint16(0xE000|s.pid))
	}
	return table
}

// names returns the table with the names of the programs.
func (m *muxer) names() []byte {
	table := binary.BigEndian.AppendUint16(nil, uint16(m.networkCode))
	table = append(table, 0xFF)
	for _, s := range m.services {
		const noGuide, running = 0xFC, 4 << 13
		table = binary.BigEndian.AppendUint16(table, uint16(s.code))
		table = append(table, noGuide)
		contents := slices.Concat([]byte{byte(m.serviceType)}, s.provider, s.name)
		table = binary.BigEndian.AppendUint16(table, uint16(running|len(contents)+2))
		table = appendDescriptor(table, descriptorService, contents)
	}
	return table
}

// network returns the table with the information about the network.
func (m *muxer) network() []byte {
	list := []byte{descriptorServiceList, byte(3 * len(m.services))}
	for _, s := range m.services {
		list = append(list, byte(s.code>>8), byte(s.code), byte(m.serviceType))
	}
	stream := binary.BigEndian.AppendUint16(nil, uint16(m.transportCode))
	stream = binary.BigEndian.AppendUint16(stream, uint16(m.networkCode))
	stream = appendSized(stream, list)
	name := append([]byte{descriptorNetworkName}, m.provider...)
	return appendSized(appendSized(nil, name), stream)
}

// appendSized adds a list and its size.
//
// Parameters:
//   - dst: the table.
//   - list: the list.
func appendSized(dst, list []byte) []byte {
	return append(binary.BigEndian.AppendUint16(dst, uint16(0xF000|len(list))), list...)
}

// appendDescriptor adds a descriptor.
//
// Parameters:
//   - dst: the table.
//   - kind: the type of the descriptor.
//   - contents: the contents.
func appendDescriptor(dst []byte, kind byte, contents []byte) []byte {
	return append(append(dst, kind, byte(len(contents))), contents...)
}

// appendRegistration adds a descriptor that tells who defined the data in a stream.
//
// Parameters:
//   - dst: the table.
//   - name: the name with 4 characters.
func appendRegistration(dst []byte, name string) []byte {
	return appendDescriptor(dst, descriptorRegistration, []byte(name))
}

// programStreams returns the table with the streams of a program.
//
// Parameters:
//   - program: the program.
func (m *muxer) programStreams(program *service) []byte {
	table := binary.BigEndian.AppendUint16(nil, uint16(0xE000|program.clockPID))
	var descriptors []byte
	if m.disc {
		descriptors = appendRegistration(nil, "HDMV")
		const copyControl = 0x88
		descriptors = appendDescriptor(descriptors, copyControl, []byte{0x0F, 0xFF, 0xFC, 0xFC})
	}
	table = appendSized(table, descriptors)
	for _, s := range m.streams {
		if !program.contains(s.Index) {
			continue
		}
		kind := m.kindOf(s)
		start := len(table) + 5
		if len(table) <= largestTable-32 {
			var complete bool
			if descriptors, complete = m.describe(s, kind, largestTable-start); complete {
				table = append(table, kind)
				table = binary.BigEndian.AppendUint16(table, uint16(0xE000|s.pid))
				table = appendSized(table, descriptors)
				continue
			}
		}
		m.out.Warn(fmt.Sprintf("The PMT section cannot fit stream %d and all following streams.\nTry reducing the number of "+
			"languages in the audio streams or the total number of streams.", s.Index))
		break
	}
	return table
}

// kindOf returns the type of a stream.
//
// Parameters:
//   - s: the stream.
func (m *muxer) kindOf(s *muxStream) byte {
	types := broadcastTypes
	if m.disc {
		types = discTypes
	}
	kind, known := types[s.ID]
	if !known {
		if !s.warned {
			m.out.Warn(fmt.Sprintf("Stream %d, codec %s, is muxed as a private data stream and may not be recognized upon reading.",
				s.Index, s.ID))
			s.warned = true
		}
		return typePrivate
	}
	switch {
	case m.disc && s.ID == avcodec.DTS && s.Layout.Channels > 6:
		return typeDiscDTSHD
	case m.disc:
		return kind
	case kind == typeMPEG1Audio && s.SampleRate > 0 && s.SampleRate < 32000:
		return typeMPEG2Audio
	case s.ID == avcodec.AAC && m.flags&flagLATM != 0:
		return typeLATM
	case (s.ID == avcodec.AC3 || s.ID == avcodec.EAC3) && m.flags&flagSystemB != 0:
		return typePrivate
	case s.ID == "klv" && s.Profile.Or(-1) == 0: // The data has times.
		return typeMetadata
	}
	return kind
}

// describe returns the descriptors of a stream. The result complete is false if they need too much space.
//
// Parameters:
//   - s: the stream.
//   - kind: the type of the stream.
//   - space: the number of free bytes in the table.
func (m *muxer) describe(s *muxStream, kind byte, space int) (list []byte, complete bool) {
	switch s.Type {
	case avcodec.Audio:
		list = m.describeAudio(s)
	case avcodec.Subtitle:
		list = describeSubtitles(s)
	case avcodec.Video:
		switch kind {
		case typeDirac:
			list = appendRegistration(nil, "drac")
		case typeVC1:
			list = appendRegistration(nil, "VC-1")
		case typeHEVC:
			if m.out.Strict <= avutil.ComplianceNormal {
				list = appendRegistration(nil, "HEVC")
			}
		case typeCAVS, typeAVS2, typeAVS3:
			list = appendRegistration(nil, "AVSV")
		}
		list = append(list, describeLayers(s)...)
	case avcodec.Data:
		switch s.ID {
		case "klv":
			list = appendRegistration(nil, "KLVA")
		case "smpte_2038":
			list = appendRegistration(nil, "VANC")
		case "timed_id3":
			list = appendDescriptor(nil, descriptorMetadata, []byte("\xFF\xFFID3 \xFFID3 \x00\x0F"))
		}
	}
	return list, len(list) <= space
}

// describeAudio returns the descriptors of an audio stream.
//
// Parameters:
//   - s: the stream.
func (m *muxer) describeAudio(s *muxStream) (list []byte) {
	isSystemB := m.flags&flagSystemB != 0
	switch s.ID {
	case avcodec.AC3:
		list = appendRegistration(list, "AC-3")
		if isSystemB {
			contents := s.ac3Descriptor
			if contents == nil {
				contents = []byte{0}
			}
			list = appendDescriptor(list, descriptorAC3, contents)
		}
	case avcodec.EAC3:
		list = appendRegistration(list, "EAC3")
		if isSystemB {
			list = appendDescriptor(list, descriptorEAC3, []byte{0})
		}
	case "s302m":
		list = appendRegistration(list, "BSSD")
	case avcodec.Opus:
		list = appendRegistration(list, "Opus")
		configuration, known := opusConfiguration(s.Extradata, s.Layout.Channels)
		if !known {
			m.out.Warn("Unsupported Opus channel mapping")
		}
		list = appendDescriptor(list, descriptorDVBExtension, []byte{extensionDVBOpus, configuration})
	}

	purpose := byte(0)
	switch {
	case s.Disposition&avformat.DispositionCleanEffects != 0:
		purpose = 1
	case s.Disposition&avformat.DispositionHearingImpaired != 0:
		purpose = 2
	case s.Disposition&avformat.DispositionVisualImpaired != 0:
		purpose = 3
	}
	const mostContents = 252 // The size of a descriptor has one byte.
	var contents []byte
	if text, given := language(s.Stream); given || purpose != 0 {
		for code := range strings.SplitSeq(text, ",") {
			if len(code) == 3 && len(contents) < mostContents {
				contents = append(append(contents, code...), purpose)
			}
		}
	}
	if len(contents) > 0 {
		list = appendDescriptor(list, descriptorLanguage, contents)
	}
	return list
}

// language returns the languages of a stream. The metadata has them with a comma between them. The result given is false if
// the metadata does not have a correct language.
//
// Parameters:
//   - s: the stream.
func language(s *avformat.Stream) (text string, given bool) {
	if text, _ := s.Metadata.GetExact("language"); len(text) >= 3 {
		return text, true
	}
	return "und", false
}

// opusConfiguration returns the number for the channels of an Opus stream. The result known is false if the format does not
// have a number for them.
//
// Parameters:
//   - extradata: the header of Opus. It can be empty.
//   - channels: the number of channels.
func opusConfiguration(extradata []byte, channels int) (configuration byte, known bool) {
	const family, mapping = 18, 19 // The positions of the fields in the header.
	const allSeparate = 0x80       // The stream has no pairs of channels.
	if len(extradata) <= family {
		if channels <= 2 {
			return byte(channels), true
		}
		return 0xFF, false
	}
	if extradata[family] == 0 && channels <= 2 {
		return byte(channels), true
	}
	if extradata[family] != 1 || channels < 1 || channels > 8 || len(extradata) < mapping+2+channels {
		return 0xFF, false
	}
	usual := string([]byte{opusStreams[channels], opusCoupled[channels]}) + opusMaps[channels-1]
	if string(extradata[mapping:][:len(usual)]) == usual {
		return byte(channels), true
	}
	if channels >= 2 && int(extradata[mapping]) == channels && extradata[mapping+1] == 0 {
		for i, c := range extradata[mapping+2:][:channels] {
			if int(c) != i {
				return 0xFF, false
			}
		}
		return allSeparate | byte(channels), true
	}
	return 0xFF, false
}

// describeSubtitles returns the descriptors of a subtitle stream.
//
// Parameters:
//   - s: the stream.
func describeSubtitles(s *muxStream) (list []byte) {
	// The extradata has the same number of bytes for each language.
	extra := s.Extradata
	var contents []byte
	text, _ := language(s.Stream)
	const mostLanguages = 31 // The size of a descriptor has one byte.
	var codes []string
	for len(text) >= 3 && len(codes) < mostLanguages {
		codes = append(codes, text[:3])
		text = text[min(4, len(text)):]
	}
	switch s.ID {
	case avcodec.DVBSubtitle:
		const normal, hearingImpaired = 0x10, 0x20
		for i, code := range codes {
			kind, pages := byte(normal), []byte{0, 1, 0, 1}
			if s.Disposition&avformat.DispositionHearingImpaired != 0 {
				kind = hearingImpaired
			}
			if len(extra) >= 5 {
				kind, pages, extra = extra[4], extra[:4], extra[5:]
			} else if i == 0 && len(extra) == 4 { // Old programs did not give the type.
				pages = extra
			}
			contents = append(append(append(contents, code...), kind), pages...)
		}
		return appendDescriptor(nil, descriptorSubtitles, contents)
	case avcodec.DVBTeletext:
		for _, code := range codes {
			page := []byte{0x08, 0x00} // The first page of a magazine.
			if len(extra) >= 2 {
				page, extra = extra[:2], extra[2:]
			}
			contents = append(append(contents, code...), page...)
		}
		return appendDescriptor(nil, descriptorTeletext, contents)
	case "arib_caption":
		const information = 0x3D // Japanese television signals always use this value.
		var component, code byte
		switch s.Profile.Or(-1) {
		case 0:
			component, code = 0x30, 0x08
		case 1:
			component, code = 0x87, 0x12
		default:
			return nil
		}
		list = appendDescriptor(nil, descriptorIdentifier, []byte{component})
		return appendDescriptor(list, descriptorDataComponent, []byte{0, code, information})
	}
	return nil
}
