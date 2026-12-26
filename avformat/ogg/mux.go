// Muxers for Ogg files
// Copyright (c) 2007 Baptiste Coudurier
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

// Ported to Go from libavformat/oggenc.c in FFmpeg 9.1.

package ogg

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"math/rand/v2"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/vorbiscomment"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
)

func init() {
	// register adds a muxer. All muxers write the same format, but their usual codecs are different.
	register := func(m avformat.MuxerDescriptor, name, longName string) {
		m.Name, m.LongName, m.Extensions = name, longName, []string{name}
		m.Options = []string{"serial_offset", "page_duration"}
		m.NegativeTimes, m.New = true, newMuxer
		avformat.RegisterMuxer(&m)
	}
	flac := avcodec.FLAC // FFmpeg uses Vorbis only if it has an external library.
	register(avformat.MuxerDescriptor{AudioCodec: flac, VideoCodec: avcodec.Theora, EqualTimes: true}, "ogg", "Ogg")
	register(avformat.MuxerDescriptor{AudioCodec: flac}, "oga", "Ogg Audio")
	register(avformat.MuxerDescriptor{AudioCodec: flac, VideoCodec: avcodec.VP8, EqualTimes: true}, "ogv", "Ogg Video")
	register(avformat.MuxerDescriptor{AudioCodec: avcodec.Speex}, "spx", "Ogg Speex")
	register(avformat.MuxerDescriptor{AudioCodec: avcodec.Opus}, "opus", "Ogg Opus")
}

// maxPageData is the largest number of bytes in a page.
const maxPageData = 255 * 255

// outputPage is a page that the muxer fills or that waits for the pages of other streams.
type outputPage struct {
	stream   *outputStream
	granule  int64 // The time, or -1 if no packet ends in the page.
	flags    byte
	segments []byte
	data     []byte
}

// outputStream is a stream of the output.
type outputStream struct {
	*avformat.Stream
	granules granules
	headers  [3][]byte
	serial   uint32
	number   uint32 // The number of the next page.
	page     *outputPage
	start    int64 // The time at which the page starts, in the time base.
	waiting  int   // The number of pages in the queue.
	last     int64 // The granule of the last packet.
	started  bool  // The muxer got a packet.
}

// muxer writes an Ogg file.
type muxer struct {
	out          *avformat.Output
	streams      []*outputStream
	queue        []*outputPage // The full pages in the order of time.
	spare        []*outputPage // Pages that the muxer can use again.
	header       []byte        // The memory for the header of a page.
	serialOffset int           // The first serial number, or -1.
	pageDuration int64         // The preferred duration of a page in microseconds. Zero fills each page.
	failed       bool          // The muxer could not start a new part of the stream.
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out}
	m.serialOffset = options.Int("serial_offset", -1, -1, math.MaxInt32)
	m.pageDuration = int64(options.Int("page_duration", 1000000, 0, math.MaxInt))
	return m, m.prepare()
}

// prepare makes the headers of all streams. The muxer can call it again to start a new part of the file.
func (m *muxer) prepare() error {
	m.streams = nil
	for _, s := range m.out.Streams {
		o := &outputStream{Stream: s}
		o.page = &outputPage{stream: o}
		if s.Type == avcodec.Audio {
			rate := int64(s.SampleRate)
			if s.ID == avcodec.Opus {
				rate = opusRate
			}
			s.SetTimeBase(64, 1, rate)
		}
		build, supported := headerBuilders[s.ID]
		if !supported {
			return fmt.Errorf("stream %d: an Ogg file cannot have the codec %s", s.Index, s.ID)
		}
		if len(s.Extradata) == 0 && s.ID != avcodec.VP8 {
			return fmt.Errorf("stream %d: No extradata present: %w", s.Index, avutil.ErrInvalidData)
		}
		for key, value := range m.out.Metadata.All() {
			if _, exists := s.Metadata.Get(key); !exists {
				s.Metadata.Set(key, value)
			}
		}
		if err := build(m, o); err != nil {
			return fmt.Errorf("stream %d: the headers of the codec %s are not possible: %w", s.Index, s.ID, err)
		}
		o.serial = m.newSerial(o)
		m.streams = append(m.streams, o)
	}
	return nil
}

// newSerial returns a serial number that no other stream has.
//
// Parameters:
//   - o: the stream.
func (m *muxer) newSerial(o *outputStream) uint32 {
	serial, next := rand.Uint32(), func(uint32) uint32 { return rand.Uint32() }
	if m.out.BitExact {
		next = func(serial uint32) uint32 { return serial + 1 }
		if serial = uint32(o.Index); m.serialOffset >= 0 {
			serial += uint32(m.serialOffset)
		} else {
			// The headers give a number that is usually different in a different file. FFmpeg keeps the bytes of the
			// checksum in the opposite order.
			sum := bits.ReverseBytes32(serial)
			for _, header := range o.headers {
				sum = crc.IEEE32.Update(sum, header)
			}
			serial = bits.ReverseBytes32(sum)
		}
	}
	for slices.ContainsFunc(m.streams, func(other *outputStream) bool { return other.serial == serial }) {
		serial = next(serial)
	}
	return serial
}

// comments makes the header with the metadata.
//
// Parameters:
//   - o: the stream.
//   - start: the bytes before the metadata.
//   - chapters: the chapters.
func (m *muxer) comments(o *outputStream, start string, chapters ...*avformat.Chapter) []byte {
	return vorbiscomment.Append([]byte(start), &o.Metadata, m.out.Vendor(), chapters...)
}

// WriteHeader implements [avformat.Muxer]. The first pages of all streams come before all other pages.
func (m *muxer) WriteHeader() error {
	for _, o := range m.streams {
		m.addData(o, o.headers[0], 0, true)
		o.page.flags |= flagFirst
		m.endPage(o)
	}
	for i, o := range m.streams {
		for _, header := range o.headers[1:] {
			if len(header) > 0 {
				m.addData(o, header, 0, true)
			}
		}
		m.endPage(o)
		if i == len(m.streams)-1 {
			o.start = avutil.NoTimestamp // The first packet gives the start. FFmpeg does this only for the last stream.
		}
	}
	m.writePages(flushPages)
	return nil
}

// endPage moves the page of a stream to the queue, and starts a new page.
//
// Parameters:
//   - o: the stream.
func (m *muxer) endPage(o *outputStream) {
	page := o.page
	o.start = o.granules.time(page.granule)
	o.waiting++
	i := len(m.queue)
	if at := slices.IndexFunc(m.queue, func(other *outputPage) bool { return other.isAfter(page) }); at >= 0 {
		i = at
	}
	m.queue = slices.Insert(m.queue, i, page)

	next := &outputPage{}
	if n := len(m.spare); n > 0 {
		next, m.spare = m.spare[n-1], m.spare[:n-1]
	}
	*next = outputPage{stream: o, granule: -1, segments: next.segments[:0], data: next.data[:0]}
	o.page = next
}

// isAfter tells if the time of a page is after the time of a different page.
//
// Parameters:
//   - other: the different page.
func (p *outputPage) isAfter(other *outputPage) bool {
	return p.granule != -1 && other.granule != -1 && p.microseconds() > other.microseconds()
}

// microseconds returns the time of a page.
func (p *outputPage) microseconds() int64 {
	return p.stream.microseconds(p.stream.granules.time(p.granule))
}

// microseconds changes the unit of a time.
//
// Parameters:
//   - time: the time in the time base of the stream.
func (o *outputStream) microseconds(time int64) int64 {
	return avutil.RescaleTime(time, o.TimeBase, avutil.Microseconds)
}

// addData adds a packet to the pages of a stream.
//
// Parameters:
//   - o: the stream.
//   - data: the packet.
//   - granule: the time of the packet.
//   - header: true for a header.
func (m *muxer) addData(o *outputStream, data []byte, granule int64, header bool) {
	// A page has only one time. Thus a video frame starts a new page if its time does not follow the time before it. A
	// key frame also needs its own time, because this time marks it.
	own := o.Type == avcodec.Video && !header &&
		(o.granules.time(granule) > o.granules.time(o.last)+1 || o.granules.isKey(granule))
	if own && o.page.granule != -1 {
		m.endPage(o)
	}
	// If possible, do not continue a packet in the next page.
	if !header && len(o.page.data) > 0 && maxPageData-len(o.page.data) < len(data) {
		m.endPage(o)
	}
	for left, first := len(data)/255+1, true; left > 0; first = false {
		page := o.page
		if !first && len(page.segments) == 0 {
			page.flags |= flagContinued
		}
		count := min(left, 255-len(page.segments))
		left -= count
		size := min(len(data), count*255)
		for range count - 1 {
			page.segments = append(page.segments, 255)
		}
		page.segments = append(page.segments, byte(size-(count-1)*255))
		page.data = append(page.data, data[:size]...)
		data = data[size:]
		if left == 0 {
			page.granule = granule
		}
		if len(page.segments) == 255 {
			m.endPage(o)
		} else if !header && m.pageDuration > 0 && page.microseconds()-o.microseconds(o.start) >= m.pageDuration {
			m.endPage(o)
		}
	}
	if own && o.page.granule != -1 {
		m.endPage(o)
	}
}

// flushMode tells which pages the muxer writes.
type flushMode int

const (
	keepLastPages flushMode = iota // Keep the last page of each stream, because it can need the mark for the end.
	flushPages                     // Write all pages.
	endStreams                     // Write all pages and mark the end of each stream.
)

// writePages writes pages from the queue.
//
// Parameters:
//   - mode: it selects the pages.
func (m *muxer) writePages(mode flushMode) {
	written := 0
	for _, page := range m.queue {
		if page.stream.waiting < 2 && mode == keepLastPages {
			break
		}
		if page.stream.waiting == 1 && mode == endStreams {
			page.flags |= flagLast
		}
		m.writePage(page)
		written++
	}
	m.spare = append(m.spare, m.queue[:written]...)
	m.queue = slices.Delete(m.queue, 0, written)
}

// writePage writes one page.
//
// Parameters:
//   - page: the page.
func (m *muxer) writePage(page *outputPage) {
	o := page.stream
	le := binary.LittleEndian
	h := append(m.header[:0], magic...)
	h = append(h, 0, page.flags)
	h = le.AppendUint64(h, uint64(page.granule))
	h = le.AppendUint32(h, o.serial)
	h = le.AppendUint32(h, o.number)
	h = append(h, 0, 0, 0, 0, byte(len(page.segments)))
	h = append(h, page.segments...)
	binary.LittleEndian.PutUint32(h[22:], checksum(h[len(magic):], page.data))
	m.header = h
	m.out.Writer.Write(h)
	m.out.Writer.Write(page.data)
	o.number++
	o.waiting--
}

// restart ends the stream and starts a new one if a packet has new metadata.
//
// Parameters:
//   - o: the stream.
//   - p: the packet.
//
// The result is the new stream, or the present one if a new stream is not necessary.
func (m *muxer) restart(o *outputStream, p *avcodec.Packet) (*outputStream, error) {
	if !p.SideData.Has(avcodec.SideStrings) || !o.started {
		return o, nil
	}
	if len(m.streams) > 1 {
		m.out.Warn("Multiple streams present: cannot insert new metadata!")
		return o, nil
	}
	if o.ID != avcodec.Vorbis && o.ID != avcodec.FLAC && o.ID != avcodec.Opus {
		m.out.Warn("Inserting metadata is only supported for vorbis, flac and opus streams!")
		return o, nil
	}
	m.failed = true
	m.WriteTrailer()
	tags, err := avcodec.UnpackStrings(p.SideData.Get(avcodec.SideStrings))
	if err != nil {
		return o, err
	}
	o.Metadata = tags
	if err := m.prepare(); err != nil {
		return o, err
	}
	m.failed = false
	return m.streams[0], m.WriteHeader()
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if len(p.Data) == 0 && len(p.SideData) > 0 {
		return nil
	}
	if m.failed {
		return fmt.Errorf("the start of the new stream failed: %w", avutil.ErrInvalidData)
	}
	o, err := m.restart(m.streams[p.Stream], p)
	if err != nil {
		return err
	}
	granule := o.granules.packet(p)
	if o.start == avutil.NoTimestamp {
		o.start = p.PTS
	}
	m.addData(o, p.Data, granule, false)
	m.writePages(keepLastPages)
	o.last, o.started = granule, true
	return nil
}

// endPages moves the pages that have data to the queue.
func (m *muxer) endPages() {
	for _, o := range m.streams {
		if len(o.page.segments) > 0 {
			m.endPage(o)
		}
	}
}

// FlushPackets implements [avformat.PacketFlusher].
func (m *muxer) FlushPackets() error {
	m.endPages()
	m.writePages(flushPages)
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	m.endPages()
	m.writePages(endStreams)
	return nil
}
