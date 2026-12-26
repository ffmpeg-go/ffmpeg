// Tables in transport streams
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
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/charset"
)

// fields reads numbers from a part of a table. After the end of the data, the functions return -1.
type fields []byte

// byte reads a number of 1 byte.
func (f *fields) byte() int {
	if len(*f) < 1 {
		return -1
	}
	v := int((*f)[0])
	*f = (*f)[1:]
	return v
}

// big16 reads a number of 2 bytes. It reads nothing if there is only 1 byte.
func (f *fields) big16() int {
	if len(*f) < 2 {
		return -1
	}
	v := int(binary.BigEndian.Uint16(*f))
	*f = (*f)[2:]
	return v
}

// next returns the next bytes. The result is shorter at the end of the data.
//
// Parameters:
//   - n: the number of bytes.
func (f *fields) next(n int) fields {
	n = min(n, len(*f))
	v := (*f)[:n:n]
	*f = (*f)[n:]
	return v
}

// list reads a list of descriptors that starts with its size. The result is false if it is not complete.
func (f *fields) list() (list fields, complete bool) {
	size := f.big16()
	if size < 0 || size&0xFFF > len(*f) {
		return nil, false
	}
	return f.next(size & 0xFFF), true
}

// descriptor reads the type and the contents of a descriptor. The result is false at the end of the list.
func (f *fields) descriptor() (kind int, contents fields, found bool) {
	kind = f.byte()
	size := f.byte()
	if size < 0 || size > len(*f) {
		return 0, nil, false
	}
	return kind, f.next(size), true
}

// handler reads the contents of a section.
//
// Parameters:
//   - f: the filter that found the section.
//   - h: the header.
//   - body: the data after the header, without the checksum.
//   - section: the full section.
type handler func(f *filter, h header, body fields, section []byte)

// header is the start of a section.
type header struct {
	table   int
	id      int // The number of the program or of the stream.
	version int
	current bool // The table is valid now.
}

// sections collects the parts of the tables in the packets with one number.
type sections struct {
	handle handler
	isPMT  bool

	buffer   [sectionLimit]byte
	used     int
	complete bool // The program does not need more data before the next start.

	version        int    // The version of the last table, or -1.
	checksum       uint32 // The checksum of the present section.
	latestChecksum uint32 // The checksum of the last table.
}

// addSections adds a filter for tables. The function does nothing if the number already has a filter.
//
// Parameters:
//   - pid: the number.
//   - handle: the function that reads a section.
func (d *demuxer) addSections(pid int, handle handler) *filter {
	f := d.addFilter(pid)
	if f != nil {
		f.sections = &sections{handle: handle, version: -1}
	}
	return f
}

// unchanged tells if a section is equal to the last one.
//
// Parameters:
//   - h: the header of the section.
func (s *sections) unchanged(h header) bool {
	if h.version == s.version && s.latestChecksum == s.checksum {
		return true
	}
	s.version, s.latestChecksum = h.version, s.checksum
	return false
}

// write adds the contents of a packet and reads the sections that are complete.
//
// Parameters:
//   - d: the demuxer.
//   - f: the filter.
//   - data: the contents.
//   - start: true if a section starts in the data.
func (s *sections) write(d *demuxer, f *filter, data []byte, start bool) {
	if start {
		s.used, s.complete = 0, false
	} else if s.complete {
		return
	}
	s.used += copy(s.buffer[s.used:], data)

	for offset := 0; offset < sectionLimit && s.buffer[offset] != stuffing; {
		left := s.used - offset
		size := 0
		if left >= 3 {
			if size = int(binary.BigEndian.Uint16(s.buffer[offset+1:])&0xFFF) + 3; size > sectionLimit {
				return
			}
		}
		if size == 0 || left < size {
			s.complete = false
			return
		}
		s.complete = true
		section := s.buffer[offset:][:size]
		valid, accepted := s.check(&d.validity[f.pid], section)
		if accepted {
			s.read(f, section)
		}
		if accepted && !valid {
			s.version = -1 // Read the next section also if it has the same version.
		}
		offset += size
	}
}

// check examines the checksum of a section. If all checksums are incorrect, the function accepts the sections.
//
// Parameters:
//   - validity: the counter for the results.
//   - section: the section.
//
// The first result tells if the checksum is correct. The second result tells if the program can use the section.
func (s *sections) check(validity *int8, section []byte) (valid, accepted bool) {
	if len(section) >= 4 {
		s.checksum = binary.BigEndian.Uint32(section[len(section)-4:])
	}
	if crc.IEEE32.Update(0xFFFFFFFF, section) == 0 {
		*validity = 100
		return true, true
	}
	if *validity > -10 {
		*validity--
		return false, false
	}
	return false, true
}

// read reads the header of a section and calls the handler.
//
// Parameters:
//   - f: the filter.
//   - section: the section.
func (s *sections) read(f *filter, section []byte) {
	if len(section) < 12 {
		s.handle(f, header{table: -1}, nil, section)
		return
	}
	body := fields(section[:len(section)-4])
	h := header{
		table: int(section[0]), id: int(binary.BigEndian.Uint16(section[3:])),
		version: int(section[5] >> 1 & 31), current: section[5]&1 != 0,
	}
	s.handle(f, h, body[8:], section)
}

// program is the state of one program.
type program struct {
	code     int
	pids     []int // The numbers of the packets. The first number is for the table of the program.
	streams  []component
	groups   []*layerGroup
	hasTable bool
}

// component is a stream in a program.
type component struct {
	stream     *avformat.Stream
	identifier int // The component tag, which starts at 1, or zero.
}

// has tells if a program contains a number.
//
// Parameters:
//   - pid: the number.
func (p *program) has(pid int) bool { return slices.Contains(p.pids, pid) }

// add adds a number. The function does nothing if p is nil.
//
// Parameters:
//   - pid: the number.
func (p *program) add(pid int) {
	if p != nil && !p.has(pid) && len(p.pids) < mostStreams+2 {
		p.pids = append(p.pids, pid)
	}
}

// clear removes the contents of a program. The function does nothing if p is nil.
func (p *program) clear() {
	if p != nil {
		*p = program{code: p.code}
	}
}

// program returns the program with a number, or nil.
//
// Parameters:
//   - code: the number.
func (d *demuxer) program(code int) *program {
	for _, p := range d.programs {
		if p.code == code {
			return p
		}
	}
	return nil
}

// clearPublic removes the streams from a program that the user can see.
//
// Parameters:
//   - code: the number of the program.
func (d *demuxer) clearPublic(code int) {
	for _, p := range d.in.Programs {
		if p.Code == code {
			p.Streams = nil
			return
		}
	}
}

// readPrograms reads the list of programs. Refer to [handler].
func (d *demuxer) readPrograms(f *filter, h header, body fields, _ []byte) {
	if h.table != tablePAT || !h.current || d.skipChanges || f.sections.unchanged(h) {
		return
	}
	d.code = h.id
	count := 0 // The programs of this list are before the others.
	for {
		code := body.big16()
		pid := body.big16()
		if pid < 0 {
			break
		}
		if pid &= 0x1FFF; pid <= 0x0F || pid == pidNull || code == 0 {
			continue // The number zero is for the table with the names of the networks.
		}
		public := d.in.AddProgram(code)
		public.Number, public.PMTPID = code, pid
		if old := d.filters[pid]; old != nil && (old.sections == nil || !old.sections.isPMT) {
			d.filters[pid] = nil
		}
		if table := d.addSections(pid, d.readProgram); table != nil {
			table.sections.isPMT = true
		}
		p := d.program(code)
		if p == nil {
			p = &program{code: code}
			d.programs = append(d.programs, p)
		}
		if len(p.pids) > 0 && p.pids[0] != pid {
			p.clear()
		}
		p.add(pid)
		if i := slices.Index(d.programs, p); i >= count {
			d.programs[count], d.programs[i] = d.programs[i], d.programs[count]
			count++
		}
	}
	d.programs = slices.Clip(d.programs[:count])
	if d.skipClear {
		return
	}
	for _, public := range d.in.Programs {
		if d.program(public.Code) == nil {
			d.clearPublic(public.Code)
		}
	}
}

// mostStreams is the largest number of streams in a program.
const mostStreams = 128

// readProgram reads the table of a program. Refer to [handler].
func (d *demuxer) readProgram(f *filter, h header, body fields, _ []byte) {
	if h.table != tablePMT || !h.current || f.sections.unchanged(h) || d.scanAll == 0 && d.skipChanges {
		return
	}
	p := d.program(h.id)
	if p == nil && d.skipUnknown || p != nil && len(p.pids) > 0 && p.pids[0] != d.now {
		return
	}
	t := programTable{d: d, code: h.id, program: p}
	if p != nil {
		t.old = p.streams
	}
	if !d.skipClear {
		d.clearPublic(h.id)
	}
	p.clear()
	p.add(d.now)
	defer t.addGroups()

	clock := body.big16()
	if clock < 0 {
		return
	}
	clock &= 0x1FFF
	p.add(clock)
	for _, public := range d.in.Programs {
		if public.Code == h.id {
			public.PCRPID, public.PMTVersion = clock, h.version
			break
		}
	}
	information, complete := body.list()
	if !complete {
		return
	}
	t.readInformation(information)
	if len(body) == 0 {
		return
	}
	if d.out == nil {
		d.stop = 2 // The search in the header is complete.
	}
	if p != nil {
		p.hasTable = true
	}
	for range mostStreams {
		more, complete := t.readStream(&body)
		if !complete {
			return
		}
		if !more {
			break
		}
	}
	d.addFilter(clock)
}

// programTable is the state while the demuxer reads the table of a program.
type programTable struct {
	d            *demuxer
	code         int
	program      *program // It is nil if the list of programs does not contain it.
	old          []component
	registration uint32         // The organization that defined the types of the streams, or zero.
	systems      []systemStream // The streams of MPEG-4 systems.
}

// readInformation reads the descriptors for the full program.
//
// Parameters:
//   - list: the descriptors.
func (t *programTable) readInformation(list fields) {
	for {
		kind, contents, found := list.descriptor()
		if !found {
			return
		}
		switch {
		case kind == descriptorIOD && len(contents) >= 2:
			t.systems = append(t.systems, readSystems(contents[2:], isom.InitialObjectDescriptor, mostSystems-len(t.systems))...)
		case kind == descriptorRegistration && len(contents) >= 4:
			t.registration = binary.LittleEndian.Uint32(contents)
		}
	}
}

// readStream reads the entry of one stream.
//
// Parameters:
//   - body: the table. The function goes past the entry.
//
// The first result is false at the end of the table. The second result is false if the table is not correct.
func (t *programTable) readStream(body *fields) (more, complete bool) {
	d := t.d
	kind := body.byte()
	if kind < 0 {
		return false, true
	}
	pid := body.big16()
	if pid < 0 || pid&0x1FFF == d.now {
		return false, false
	}
	pid &= 0x1FFF
	rest := *body
	list, hasList := rest.list()
	identifier := findIdentifier(list)

	e, s := t.stream(kind, pid, identifier)
	if s == nil {
		return false, false
	}
	if e != nil && e.kind != kind {
		d.setKind(s, e, kind, t.registration)
	}
	t.program.add(pid)
	if t.program != nil {
		t.program.streams = append(t.program.streams, component{s, identifier})
	}
	d.in.AddToProgram(t.code, s.Index)
	if !hasList {
		return false, false
	}
	*body = rest
	for {
		descriptor, contents, found := list.descriptor()
		if !found || !t.readDescriptor(s, kind, pid, descriptor, contents, list) {
			return true, true
		}
		if t.registration == registrationDisc && kind == typeDiscTrueHD && e != nil && e.core != nil {
			d.in.AddToProgram(t.code, e.core.Index)
			e.core.Tag = s.Tag
		}
	}
}

// findIdentifier returns the component tag in a list of descriptors plus 1, or zero.
//
// Parameters:
//   - list: the descriptors.
func findIdentifier(list fields) int {
	for {
		kind, contents, found := list.descriptor()
		if !found {
			return 0
		}
		if kind == descriptorIdentifier {
			return contents.byte() + 1
		}
	}
}

// isPES tells if a stream uses PES packets. The other streams use sections.
//
// Parameters:
//   - kind: the type of the stream.
func (t *programTable) isPES(kind int) bool {
	switch kind {
	case typeSection, typeSystemsTable:
		return false
	case typeSCTE35: // Other organizations use this number for PES packets.
		return t.registration != registrationSCTE
	}
	return !t.isCableSubtitle(kind)
}

// stream finds or makes the stream for an entry of the table.
//
// Parameters:
//   - kind: the type of the stream.
//   - pid: the number.
//   - identifier: the component tag plus 1, or zero.
//
// The first result is nil if the stream does not use PES packets.
func (t *programTable) stream(kind, pid, identifier int) (*elementary, *avformat.Stream) {
	d := t.d
	f := d.filters[pid]
	if f == nil || f.stream == nil {
		if !t.isPES(kind) {
			return nil, t.sectionStream(kind, pid, identifier)
		}
		d.filters[pid] = nil // The guess that these packets contain sections was not correct.
		f = d.addStream(pid)
	}
	e := f.stream
	if e.stream == nil && d.mergeVersions {
		if s := t.matching(identifier); s != nil {
			e.stream, e.kind = s, kind
		}
	}
	s := e.stream
	if s == nil {
		s = d.newStream(pid)
		e.stream = s
	}
	return e, s
}

// sectionStream finds or makes the stream for an entry that uses sections.
//
// Parameters: refer to stream.
func (t *programTable) sectionStream(kind, pid, identifier int) *avformat.Stream {
	d := t.d
	if s := d.streamWithCode(pid); s != nil {
		return s
	}
	if d.mergeVersions {
		if s := t.matching(identifier); s != nil {
			return s
		}
	}
	s := d.newStream(pid)
	s.Type = avcodec.Data
	if kind == typeSCTE35 && t.registration == registrationSCTE {
		s.ID = "scte_35"
		s.Changed()
		d.addSections(pid, d.readSplice)
	} else if t.isCableSubtitle(kind) {
		s.Type, s.ID = avcodec.Subtitle, "scte_27"
		s.Changed()
		d.addSections(pid, d.readCableSubtitle)
	}
	return s
}

// matching finds the stream of the last version of the table that has the same purpose.
//
// Parameters:
//   - identifier: the component tag plus 1. If it is zero, the function uses the position in the table.
func (t *programTable) matching(identifier int) *avformat.Stream {
	position := 0
	if t.program != nil {
		position = len(t.program.streams)
	}
	if identifier == 0 {
		if position < len(t.old) {
			return t.old[position].stream
		}
		return nil
	}
	var found *avformat.Stream
	for i, c := range t.old {
		if c.identifier == identifier && (found == nil || i == position) {
			found = c.stream
		}
	}
	return found
}

// newStream adds a stream to the input.
//
// Parameters:
//   - pid: the number of its packets.
func (d *demuxer) newStream(pid int) *avformat.Stream {
	s := d.in.AddStream(avcodec.Parameters{ID: avcodec.None}, timeBase)
	s.WrapBits, s.Code = 33, pid
	return s
}

// streamWithCode returns the stream for a number, or nil.
//
// Parameters:
//   - pid: the number.
func (d *demuxer) streamWithCode(pid int) *avformat.Stream {
	for _, s := range d.in.Streams {
		if s.Code == pid {
			return s
		}
	}
	return nil
}

// sendSection makes a packet from a full section.
//
// Parameters:
//   - s: the stream of the packet.
//   - section: the section.
func (d *demuxer) sendSection(s *avformat.Stream, section []byte) {
	d.out.Allocate(len(section))
	copy(d.out.Data, section)
	d.out.Stream = s.Index
	d.stop = 1
}

// readSplice makes a packet from a section with the start or the end of advertisements. Refer to [handler].
func (d *demuxer) readSplice(f *filter, _ header, _ fields, section []byte) {
	if s := d.streamWithCode(f.pid); s != nil && d.out != nil {
		d.sendTimedSection(s, section)
	}
}

// sendTimedSection is [demuxer.sendSection] for a table without a time. The packet gets the present time of the program.
//
// Parameters:
//   - s: the stream of the packet.
//   - section: the section.
func (d *demuxer) sendTimedSection(s *avformat.Stream, section []byte) {
	d.sendSection(s, section)
	programs := d.in.ProgramsWith(s.Index)
	if len(programs) == 0 {
		return
	}
	if f := d.clockOf(programs[0]); f != nil && f.clock != -1 {
		d.out.PTS = f.clock / clockDivider
		d.out.DTS = d.out.PTS
	}
}

// clockOf returns the filter that has the clock of a program, or nil.
//
// Parameters:
//   - p: the program.
func (d *demuxer) clockOf(p *avformat.Program) *filter {
	if p.PMTVersion == -1 || p.Discard == avcodec.DiscardAll {
		return nil
	}
	return d.filters[p.PCRPID]
}

// readGuide makes a packet from a section of the program guide. Refer to [handler].
func (d *demuxer) readGuide(_ *filter, h header, _ fields, section []byte) {
	if d.guide == nil {
		d.guide = d.newStream(pidEIT)
		d.guide.Type, d.guide.ID = avcodec.Data, "epg"
	}
	const scrambled = 0xFFFF
	if d.guide.Discard == avcodec.DiscardAll || h.table < tableEITFirst || h.table > tableEITLast || h.id == scrambled || d.out == nil {
		return
	}
	d.sendSection(d.guide, section)
}

// readServices reads the names of the programs. Refer to [handler].
func (d *demuxer) readServices(f *filter, h header, body fields, _ []byte) {
	if h.table != tableSDT || !h.current || d.skipChanges || f.sections.unchanged(h) {
		return
	}
	body.next(3) // The number of the network.
	for {
		code := body.big16()
		body.next(1)
		list, complete := body.list()
		if !complete {
			return
		}
		for {
			kind, contents, found := list.descriptor()
			if !found {
				break
			}
			if kind != descriptorService || contents.byte() < 0 {
				continue
			}
			provider, hasProvider := readText(&contents)
			name, hasName := readText(&contents)
			if hasProvider && hasName {
				p := d.in.AddProgram(code)
				p.Metadata.Set("service_name", name)
				p.Metadata.Set("service_provider", provider)
			}
		}
	}
}

// characterSets lists the character sets for the first byte of a text.
var characterSets = [32]string{
	"ISO6937", "ISO-8859-5", "ISO-8859-6", "ISO-8859-7", "ISO-8859-8", "ISO-8859-9", "ISO-8859-10", "ISO-8859-11", "",
	"ISO-8859-13", "ISO-8859-14", "ISO-8859-15", 17: "UCS-2BE", 18: "KSC_5601", 19: "GB2312", 20: "UCS-2BE", 21: "UTF-8",
}

// readText reads a text that starts with its size, and converts it to UTF-8. The result is false if it is not complete.
//
// Parameters:
//   - f: the data.
func readText(f *fields) (text string, complete bool) {
	size := f.byte()
	if size < 0 || size > len(*f) {
		return "", false
	}
	data := f.next(size)
	if size == 0 {
		return "", true
	}
	set, contents := characterSets[0], data
	switch {
	case size >= 3 && data[0] == 0x10 && data[1] == 0 && data[2] > 0 && data[2] < 16 && data[2] != 12:
		set, contents = fmt.Sprintf("ISO-8859-%d", data[2]), data[3:]
	case data[0] < 0x20:
		if set, contents = characterSets[data[0]], data[1:]; set == "" {
			set = "ASCII"
		}
	}
	text, err := charset.Decode(set, contents)
	if err != nil {
		text = string(data)
	}
	return untilZero(text), true
}
