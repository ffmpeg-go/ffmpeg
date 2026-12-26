// Demuxer for Ogg files
// Copyright (C) 2005  Michael Ahlberg, Måns Rullgård
//
// Permission is hereby granted, free of charge, to any person
// obtaining a copy of this software and associated documentation
// files (the "Software"), to deal in the Software without
// restriction, including without limitation the rights to use, copy,
// modify, merge, publish, distribute, sublicense, and/or sell copies
// of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be
// included in all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND,
// EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
// MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND
// NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT
// HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY,
// WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER
// DEALINGS IN THE SOFTWARE.

// Ported to Go from libavformat/oggdec.c in FFmpeg 9.1.

// Package ogg contains the demuxer and the muxers for Ogg files.
//
// An Ogg file is a sequence of pages. Each page has data of one stream, and a packet can continue in the next page of
// its stream. The format of the first packets and the meaning of the times depend on the codec. Refer to codec.
package ogg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "ogg", LongName: "Ogg", Extensions: []string{"ogg"}},
		GenericIndex: true, Discontinuous: true, NoBinarySearch: true, Probe: probe, Open: open,
	})
}

const (
	magic      = "OggS"
	headerSize = 27 // The size of a page header without the sizes of the segments.

	// maxPage is the largest size of a page.
	maxPage = headerSize + 255 + 255*255

	// noGranule marks a page on which no packet ends.
	noGranule = math.MaxUint64
)

// These are the flags of a page.
const (
	flagContinued = 1 << iota // The page starts with the next part of a packet.
	flagFirst                 // This is the first page of the stream.
	flagLast                  // This is the last page of the stream.
)

// noStream is the number of the stream if the demuxer did not find one.
const noStream = -1

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) int {
	if len(start) > 5 && string(start[:4]) == magic && start[4] == 0 && start[5] <= 7 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// logical is one stream of the file.
type logical struct {
	*avformat.Stream
	d    *demuxer
	slot int // The position in the list of the demuxer. Pictures are streams of the input, but not of the demuxer.
	state
}

// headerState tells which packets of a stream are headers.
type headerState int8

const (
	headersUnknown headerState = iota // The demuxer did not get the first packet.
	headersPresent                    // The next packet can be a header.
	headersDone                       // The other packets are data.
)

// startState tells if the time of the first packet is known.
type startState int8

const (
	startUnknown startState = iota
	startMissing            // The time is necessary to calculate the duration.
	startKnown
)

// state is the part of a stream that depends on the position in the file.
type state struct {
	serial  uint32
	codec   *codec
	mapping mapping // The object that knows the codec. It is nil if the codec is unknown.

	data        []byte // The packets of the page, and the start of the packet that continues.
	start, size int    // The position of the packet in data.
	segments    [255]byte
	count, next int // The number of segments in the page, and the next segment.
	flags       byte
	incomplete  bool // The packet continues in the next page.
	startsPage  bool // The packet is the first one that starts in the page.
	endsPage    bool // The packet is the last one that ends in the page.

	key                bool
	corrupt            bool
	duration           int64
	trimStart, trimEnd int

	granule      uint64 // The time of the page, in the unit of the codec.
	startGranule uint64 // The time of the first packet, from a skeleton stream.
	pts, dts     int64  // The times of the next packet, or avutil.NoTimestamp.
	syncPosition int64  // The position of the page with the start of the packet.
	pagePosition int64

	header       headerState
	headers      int  // The number of headers.
	onlyKeys     bool // Discard the packets before the next key frame.
	first        startState
	hasData      bool // The demuxer found a page after the first one.
	replaced     bool // A new stream replaced this one.
	newMetadata  []byte
	newExtradata []byte
}

// packet returns the data of the present packet.
func (o *logical) packet() []byte { return o.data[o.start:][:o.size] }

// demuxer reads an Ogg file.
type demuxer struct {
	in           *avformat.Input
	streams      []*logical
	current      int   // The stream with a page that has more packets, or noStream.
	pagePosition int64 // The position of the last page, or -1.
	dataStart    int64 // The position of the first packet that is not a header, or zero.
	hasHeaders   bool
	saved        int // The number of calls of save without a call of restore.
}

// open reads the headers of all streams and finds the duration.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in, current: noStream}
	for !d.hasHeaders {
		if _, err := d.nextPacket(); err != nil {
			return nil, err
		}
	}
	for _, o := range d.streams {
		if o.header == headersUnknown {
			in.Warn("the header of a stream is not correct")
			o.codec, o.mapping = nil, nil
		} else if o.codec != nil && o.headers < o.codec.headers {
			in.Warn("a stream does not have all its headers")
			if in.Detection&avformat.DetectExplode != 0 {
				return nil, avutil.ErrInvalidData
			}
		}
		if o.startGranule != noGranule {
			o.pts, _ = o.times(o.startGranule)
			o.Start = o.pts
		}
	}
	if in.Reader.Seekable() && in.Size() > 0 {
		if err := d.findDurations(); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// find returns the number of the stream with a serial number, or noStream.
//
// Parameters:
//   - serial: the serial number.
func (d *demuxer) find(serial uint32) int {
	for i, o := range d.streams {
		if o.serial == serial {
			return i
		}
	}
	return noStream
}

// snapshot contains all data that depends on the position in the file.
type snapshot struct {
	position int64
	current  int
	states   []state
}

// save returns the state of the demuxer. The demuxer can then read a different part of the file.
func (d *demuxer) save() snapshot {
	s := snapshot{d.in.Reader.Tell(), d.current, make([]state, len(d.streams))}
	for i, o := range d.streams {
		s.states[i] = o.state
		o.data = bytes.Clone(o.data)
		o.newMetadata, o.newExtradata = nil, nil
	}
	d.saved++
	return s
}

// restore goes back to a saved state.
//
// Parameters:
//   - s: the state.
func (d *demuxer) restore(s snapshot) error {
	d.saved--
	d.pagePosition, d.current = -1, s.current
	for i, o := range d.streams {
		o.state = s.states[i]
	}
	return d.in.Reader.SeekTo(s.position)
}

// Repositioned implements [avformat.Repositioner]. It discards all data from the old position.
func (d *demuxer) Repositioned() {
	atStart := d.in.Reader.Tell() <= d.dataStart
	for _, o := range d.streams {
		o.data, o.start, o.size = o.data[:0], 0, 0
		o.count, o.next, o.incomplete = 0, 0, false
		o.granule, o.syncPosition, o.pagePosition = noGranule, -1, 0
		o.pts, o.dts = avutil.NoTimestamp, avutil.NoTimestamp
		if atStart {
			o.pts = 0
		}
		o.hasData = false
		o.trimStart, o.trimEnd = 0, 0
		o.newMetadata, o.newExtradata = nil, nil
	}
	d.pagePosition, d.current = -1, noStream
}

// addStream adds a stream to the input.
//
// Parameters:
//   - serial: the serial number of the stream.
func (d *demuxer) addStream(serial uint32) (int, error) {
	if d.saved > 0 {
		return noStream, errors.New("a new stream starts after the headers")
	}
	o := &logical{Stream: d.in.AddStream(avcodec.Parameters{}, avutil.Microseconds), d: d}
	o.Code, o.slot = o.Index, len(d.streams)
	o.serial, o.startGranule = serial, noGranule
	d.streams = append(d.streams, o)
	return o.slot, nil
}

// replaceStream starts a new stream at the end of the only stream. Radio stations frequently do this for each new
// program.
//
// Parameters:
//   - serial: the serial number of the new stream.
//   - page: the data of its first page.
//   - scanning: true while the demuxer searches for the duration.
func (d *demuxer) replaceStream(serial uint32, page []byte, scanning bool) (int, error) {
	if len(d.streams) != 1 {
		return noStream, fmt.Errorf("a change of the streams in a file with several streams: %w", avutil.ErrUnsupported)
	}
	c := findCodec(page)
	if c == nil && !scanning {
		return noStream, fmt.Errorf("the codec of the new stream is not known: %w", avutil.ErrInvalidData)
	}
	o := d.streams[0]
	if o.codec != c {
		return noStream, errors.New("the new stream has a different codec")
	}
	o.serial, o.pts, o.dts, o.flags = serial, 0, 0, 0
	o.trimStart, o.trimEnd, o.replaced = 0, 0, true
	return 0, nil
}

// eof returns the error at the end of the input.
func (d *demuxer) eof() error {
	if err := d.in.Reader.Err(); err != nil {
		return err
	}
	return io.EOF
}

// findPage goes to the end of the next page marker.
func (d *demuxer) findPage() error {
	r := d.in.Reader
	var last [4]byte
	if r.Read(last[:]) < len(last) {
		return d.eof()
	}
	marker := binary.BigEndian.Uint32([]byte(magic))
	window := binary.BigEndian.Uint32(last[:])
	for i := range maxPage {
		if window == marker {
			return nil
		}
		if i == 0 && r.Seekable() && d.pagePosition > 0 {
			// The page before this one probably had an incorrect size. Thus examine its contents.
			window = 0
			if err := r.SeekTo(d.pagePosition + 4); err != nil {
				return err
			}
			d.pagePosition = -1
		}
		b := r.Byte()
		if r.EOF() {
			return d.eof()
		}
		window = window<<8 | uint32(b)
	}
	return fmt.Errorf("cannot find the start of a page: %w", avutil.ErrInvalidData)
}

// readPage reads the next page. The result is the number of its stream, or noStream if the page is not correct.
//
// Parameters:
//   - scanning: true while the demuxer searches for the duration.
func (d *demuxer) readPage(scanning bool) (int, error) {
	if err := d.findPage(); err != nil {
		return noStream, err
	}
	r := d.in.Reader
	const known = len(magic) // The bytes of the page that the reader is already past.
	header := r.Peek(headerSize - known)
	if len(header) < headerSize-known {
		return noStream, d.eof()
	}
	count, size := int(header[headerSize-known-1]), headerSize-known
	size += count
	table := r.Peek(size)
	if len(table) < size {
		return noStream, d.eof()
	}
	for _, segment := range table[size-count:] {
		size += int(segment)
	}
	page := r.Peek(size)
	if len(page) < size {
		return noStream, d.eof()
	}
	if sum := binary.LittleEndian.Uint32(page[18:]); sum != checksum(page, nil) {
		d.in.Warn("CRC mismatch!")
		return noStream, nil
	}
	if page[0] != 0 {
		d.in.Warn("the version of an Ogg page is not correct")
		return noStream, nil
	}
	position := r.Tell() - int64(known)
	flags, serial := page[1], binary.LittleEndian.Uint32(page[10:])
	segments, data := page[23:][:count], page[23+count:]

	i := d.find(serial)
	if i < 0 {
		var err error
		if d.hasData() {
			i, err = d.replaceStream(serial, data, scanning)
		} else {
			i, err = d.addStream(serial)
		}
		if err != nil {
			return noStream, err
		}
	}
	o := d.streams[i]
	o.addPage(data)
	d.pagePosition, o.pagePosition = position, position
	o.count, o.next = copy(o.segments[:], segments), 0
	o.hasData = flags&flagFirst == 0
	o.granule, o.flags = binary.LittleEndian.Uint64(page[2:]), flags
	o.startPacket()
	return i, r.Skip(int64(size))
}

// checksum returns the check of a page.
//
// Parameters:
//   - header: the header of the page without its marker.
//   - data: the other bytes of the page. They can also be a part of header.
func checksum(header, data []byte) uint32 {
	const (
		markerSum = 0x5FB0A94F // The check of the marker.
		position  = 18         // The position of the check in the header. The calculation uses zeros there.
	)
	sum := crc.IEEE32.Update(markerSum, header[:position])
	sum = crc.IEEE32.Update(sum, []byte{0, 0, 0, 0})
	return crc.IEEE32.Update(crc.IEEE32.Update(sum, header[position+4:]), data)
}

// hasData tells if a stream already has data after its first page.
func (d *demuxer) hasData() bool {
	for _, o := range d.streams {
		if o.hasData {
			return true
		}
	}
	return false
}

// addPage adds the data of a page to the buffer of a stream.
//
// Parameters:
//   - data: the data.
func (o *logical) addPage(data []byte) {
	if o.codec != nil && o.start > 0 {
		o.data = o.data[:copy(o.data, o.data[o.start:])]
		o.start = 0
	}
	o.data = append(o.data, data...)
}

// startPacket prepares the first packet of a page.
func (o *logical) startPacket() {
	continues := o.flags&flagContinued != 0 || o.incomplete
	switch {
	case !continues:
		o.size = 0
	case o.size != 0:
		return
	default:
		// The start of the packet is missing. Thus discard the other part.
		for o.next < o.count {
			segment := o.segments[o.next]
			o.next++
			if o.start += int(segment); endsPacket(segment) {
				break
			}
		}
	}
	o.syncPosition = o.pagePosition
}

// packet is a packet of the file.
type packet struct {
	stream   *logical // It is nil if the packet is a header, or if the program does not know the codec.
	data     []byte   // It is valid until the demuxer reads the next page.
	position int64    // The position of the page with the start of the packet.
}

// nextPacket reads the next packet.
func (d *demuxer) nextPacket() (p packet, err error) {
	o, first, size, err := d.collectPacket()
	if err != nil || o == nil {
		return p, err
	}
	if o.granule == noGranule {
		d.in.Warn("a page does not have a time")
	}
	d.current = o.slot
	o.incomplete = false
	o.startsPage = first == 0
	if o.header == headersDone {
		p, err = o.readData()
	} else {
		err = o.readHeader(first, size)
	}
	if err != nil {
		return packet{}, err
	}
	o.endsPage = !slices.ContainsFunc(o.segments[o.next:o.count], endsPacket)
	if o.next == o.count {
		d.current = noStream
	}
	return p, nil
}

// endsPacket tells if a packet ends at a segment. A packet continues only after a segment that is full.
//
// Parameters:
//   - segment: the size of the segment.
func endsPacket(segment byte) bool { return segment < 255 }

// collectPacket reads pages until one of them has the end of a packet. The stream in the result is nil if the program
// does not know its codec. The results first and size are the values of next and size in the stream before the call.
func (d *demuxer) collectPacket() (o *logical, first, size int, err error) {
	for {
		i := d.current
		for i < 0 {
			if i, err = d.readPage(false); err != nil {
				return nil, 0, 0, err
			}
		}
		o = d.streams[i]
		if o.codec == nil {
			if o.header != headersUnknown {
				return nil, 0, 0, nil
			}
			if o.codec = findCodec(o.data); o.codec == nil {
				d.in.Warn("Codec not found")
				o.header = headersDone
				return nil, 0, 0, nil
			}
			o.mapping = o.codec.new(o)
		}
		first, size = o.next, o.size
		for o.next < o.count {
			segment := o.segments[o.next]
			o.next++
			if o.size += int(segment); endsPacket(segment) {
				return o, first, size, nil
			}
		}
		d.current = noStream
		// An empty packet cannot continue, because then the demuxer would discard all pages after it.
		o.incomplete = o.size != 0
	}
}

// readHeader examines a packet that can be a header.
//
// Parameters:
//   - first, size: refer to collectPacket.
func (o *logical) readHeader(first, size int) error {
	isHeader, err := o.mapping.header(o.packet())
	if err != nil {
		return fmt.Errorf("a header of the Ogg stream is not correct: %w", err)
	}
	if isHeader {
		o.header = headersPresent
		o.headers++
		o.start, o.size = o.start+o.size, 0
		return nil
	}
	// The demuxer must read this packet again as data. Other streams can have more headers, but to read them now could
	// lose data.
	o.header, o.next, o.size = headersDone, first, size
	d := o.d
	d.hasHeaders = true
	if d.dataStart == 0 {
		d.dataStart = o.syncPosition
	}
	for _, other := range d.streams {
		if other.incomplete {
			d.dataStart = min(d.dataStart, other.syncPosition)
		}
	}
	d.in.SetDataStart(d.dataStart)
	return nil
}

// readData examines a packet with data.
func (o *logical) readData() (p packet, err error) {
	o.key, o.corrupt, o.duration = false, false, 0
	skip, err := o.mapping.data(o.packet())
	if err != nil {
		return p, fmt.Errorf("a packet of the Ogg stream is not correct: %w", err)
	}
	if !skip {
		p = packet{o, o.packet(), o.syncPosition}
	}
	o.start, o.size = o.start+o.size, 0
	if o.start == len(o.data) {
		o.data, o.start = o.data[:0], 0
	}
	o.syncPosition = o.pagePosition
	return p, nil
}

// times changes the time of a page to the times of a packet.
//
// Parameters:
//   - granule: the time of the page.
func (o *logical) times(granule uint64) (pts, dts int64) {
	unsigned, dts := granule, int64(granule)
	if o.mapping != nil {
		unsigned, dts = o.mapping.times(granule)
	}
	if pts = int64(unsigned); pts < 0 && pts != avutil.NoTimestamp {
		o.d.in.Warn("the time of a page is not correct")
		pts = avutil.NoTimestamp
	}
	return pts, dts
}

// takeTimes returns the times of the present packet. If the packet is the last one in its page, the function also
// examines the time of the page.
func (o *logical) takeTimes() (pts, dts int64) {
	pts, dts = o.pts, o.dts
	o.pts, o.dts = avutil.NoTimestamp, avutil.NoTimestamp
	if o.endsPage && o.granule != noGranule {
		if o.codec.timeAtStart {
			pts, dts = o.times(o.granule)
		} else {
			o.pts, o.dts = o.times(o.granule)
		}
		o.granule = noGranule
	}
	return pts, dts
}

// checkKey corrects the type of a video frame. Some files do not give the correct type.
//
// Parameters:
//   - data: the frame.
func (o *logical) checkKey(data []byte) {
	if len(data) == 0 {
		return
	}
	key := o.key
	switch o.ID {
	case avcodec.Theora:
		key = data[0]&0x40 == 0
	case avcodec.VP8:
		key = data[0]&1 == 0
	}
	if key != o.key {
		o.d.in.Warn("Broken file, a key frame is not correctly marked.")
		o.key = key
	}
}

// findDurations calculates the durations of the streams from the times of the last pages.
func (d *demuxer) findDurations() error {
	r := d.in.Reader
	saved := d.save()
	if err := r.SeekTo(max(d.in.Size()-maxPage, 0)); err != nil {
		return err
	}
	d.pagePosition = -1
	missing := 0 // The number of streams with an unknown start.
	for {
		i, err := d.readPage(true)
		if err != nil {
			break
		}
		if i < 0 {
			continue
		}
		o := d.streams[i]
		if o.granule == noGranule || o.granule == 0 || o.codec == nil {
			continue
		}
		o.Duration, _ = o.times(o.granule)
		if o.Start != avutil.NoTimestamp {
			o.Duration -= o.Start
			if o.first == startMissing {
				missing--
			}
			o.first = startKnown
		} else if o.first == startUnknown {
			o.first = startMissing
			missing++
		}
	}
	if err := d.restore(saved); err != nil {
		return err
	}

	// The first packets give the start.
	saved = d.save()
	if err := r.SeekTo(d.dataStart); err != nil {
		return err
	}
	d.Repositioned()
	for missing > 0 {
		p, err := d.nextPacket()
		if err != nil {
			break
		}
		o := p.stream
		if o == nil {
			continue
		}
		pts, _ := o.takeTimes()
		if o.Duration == avutil.NoTimestamp || o.first != startUnknown {
			continue
		}
		if o.Start != avutil.NoTimestamp || pts != avutil.NoTimestamp {
			if o.Start == avutil.NoTimestamp {
				o.Duration -= pts
			}
			o.first = startKnown
			missing--
		}
	}
	return d.restore(saved)
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	for {
		found, err := d.nextPacket()
		if err != nil {
			return err
		}
		o := found.stream
		if o == nil {
			continue
		}
		pts, dts := o.takeTimes()
		o.checkKey(found.data)
		if o.onlyKeys && !o.key {
			continue
		}
		o.onlyKeys = false

		p.Allocate(len(found.data))
		copy(p.Data, found.data)
		p.Stream, p.Position = o.Index, found.position
		p.PTS, p.DTS, p.Duration = pts, dts, o.duration
		p.Key, p.Corrupt = o.key, o.corrupt
		p.SkipStart, p.SkipEnd = o.trimStart, o.trimEnd
		o.trimStart, o.trimEnd = 0, 0
		if o.replaced {
			o.replaced = false
			p.PTS, p.DTS = avutil.NoTimestamp, avutil.NoTimestamp
		}
		if o.newMetadata != nil {
			p.SideData.Set(avcodec.SideStrings, o.newMetadata)
			o.newMetadata = nil
		}
		if o.newExtradata != nil {
			p.SideData.Set(avcodec.SideNewExtradata, o.newExtradata)
			o.newExtradata = nil
		}
		return nil
	}
}

// ReadTime implements [avformat.TimeReader].
func (d *demuxer) ReadTime(s *avformat.Stream, position, limit int64) (at, time int64) {
	r := d.in.Reader
	at, time = position, avutil.NoTimestamp
	if r.SeekTo(position) != nil {
		return at, time
	}
	d.Repositioned()
	defer d.Repositioned()
	key := int64(-1) // The position of the last key frame.
	for r.Tell() <= limit {
		p, err := d.nextPacket()
		if err != nil {
			break
		}
		o := p.stream
		if o != nil {
			at = p.position
		}
		if o == nil || o.Stream != s || o.codec.endUnreliable && o.flags&flagLast != 0 && o.flags&flagFirst == 0 {
			continue
		}
		time, _ = o.takeTimes()
		o.checkKey(p.data)
		if o.key {
			key = at
		} else if o.onlyKeys {
			// The time belongs to the last key frame, if there is one.
			if key >= 0 {
				at = key
			} else {
				time = avutil.NoTimestamp
			}
		}
		if time != avutil.NoTimestamp {
			break
		}
	}
	return at, time
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	at := slices.IndexFunc(d.streams, func(o *logical) bool { return o.Stream == s })
	if at < 0 {
		return avutil.ErrUnsupported // The stream is a picture.
	}
	o := d.streams[at]
	d.Repositioned()
	// First try to find a key frame. If this is not possible, the program permits all frames.
	if s.Type == avcodec.Video && flags&avformat.SeekAny == 0 {
		o.onlyKeys = true
	}
	err := d.in.SeekBinary(d, s, time, flags)
	d.Repositioned()
	if err != nil {
		o.onlyKeys = false
	}
	return err
}
