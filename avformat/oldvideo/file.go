// The common parts of the demuxers for old video formats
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

// Package oldvideo reads and writes old and rare video formats: the files of computer games, game consoles, cameras, television
// receivers, and old programs.
//
// Each format has a function that examines the start of a file and a function that reads the header. The second function fills
// a [file] with the functions that read the packets and find a time.
package oldvideo

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

var (
	little = binary.LittleEndian
	big    = binary.BigEndian
)

const (
	pcm8  avcodec.ID = "pcm_u8"
	pcm16 avcodec.ID = "pcm_s16le"
)

// file is an input with the functions of its format.
type file struct {
	*avformat.Reader
	in      *avformat.Input
	options *avutil.Options

	read  func(p *avcodec.Packet) error
	seek  func(s *avformat.Stream, time int64, flags avformat.SeekFlags) error // It is nil if the format has no method of its own.
	time  func(s *avformat.Stream, position, limit int64) (at, time int64)     // It is nil if the format cannot find the time at a position.
	close func() error                                                         // It is nil if the format uses only one file.
	moved func()                                                               // Receives a note that the program changed the position. It can be nil.
}

// demuxer implements [avformat.Demuxer] for all formats.
type demuxer struct{ *file }

// ReadPacket implements [avformat.Demuxer].
func (d demuxer) ReadPacket(p *avcodec.Packet) error { return d.read(p) }

// Close releases the resources of the format.
func (d demuxer) Close() error {
	if d.close == nil {
		return nil
	}
	return d.close()
}

// Repositioned implements [avformat.Repositioner].
func (d demuxer) Repositioned() {
	if d.moved != nil {
		d.moved()
	}
}

// seekableDemuxer is a demuxer for a format with its own method to find a time.
type seekableDemuxer struct{ demuxer }

// Seek implements [avformat.Seeker].
func (d seekableDemuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	return d.seek(s, time, flags)
}

// timedDemuxer is a demuxer for a format that can find the time at a position.
type timedDemuxer struct{ demuxer }

// ReadTime implements [avformat.TimeReader].
func (d timedDemuxer) ReadTime(s *avformat.Stream, position, limit int64) (at, time int64) {
	return d.time(s, position, limit)
}

// register adds a format to the list of demuxers.
//
// Parameters:
//   - d: the description of the format, without its functions.
//   - probe: examines the start of a file. It is nil if the format has no mark.
//   - open: reads the header and sets the functions of the file.
func register(d avformat.DemuxerDescriptor, probe func(start audiofile.Head) int, open func(f *file) error) {
	if probe != nil {
		d.Probe = func(start []byte) int { return probe(start) }
	}
	d.Open = func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
		f := &file{Reader: in.Reader, in: in, options: options}
		if err := open(f); err != nil {
			return nil, err
		}
		switch {
		case f.seek != nil:
			return seekableDemuxer{demuxer{f}}, nil
		case f.time != nil:
			return timedDemuxer{demuxer{f}}, nil
		}
		return demuxer{f}, nil
	}
	avformat.RegisterDemuxer(&d)
}

// isMark returns a probe function for formats that start with one of several marks.
//
// Parameters:
//   - marks: the marks.
func isMark(marks ...string) func(audiofile.Head) int {
	return func(start audiofile.Head) int {
		for _, mark := range marks {
			if start.Has(0, mark) {
				return avformat.ProbeScoreMax
			}
		}
		return 0
	}
}

// hasForm returns a probe function for formats with a mark, a size, and a type.
//
// Parameters:
//   - mark: the mark.
//   - types: the types.
func hasForm(mark string, types ...string) func(audiofile.Head) int {
	return func(start audiofile.Head) int {
		for _, form := range types {
			if start.Has(0, mark) && start.Has(8, form) {
				return avformat.ProbeScoreMax
			}
		}
		return 0
	}
}

// int32 reads a number with a sign.
func (f *file) int32() int { return int(int32(f.Uint32(little))) }

// half reads a number with 16 bits.
func (f *file) half() int { return int(f.Uint16(little)) }

// exact reads bytes. It is an error if the file ends before the last byte.
//
// Parameters:
//   - size: the number of bytes. It can come from a damaged file.
func (f *file) exact(size int64) ([]byte, error) {
	data, err := f.Bytes(size)
	if err != nil || size == 0 && f.EOF() {
		return nil, fmt.Errorf("the file ends before %d bytes: %w", size, avutil.ErrInvalidData)
	}
	return data, nil
}

// limit returns the size of a chunk. If the chunk is longer than the file, the result is the remaining size, but not zero.
//
// Parameters:
//   - size: the size that the file gives.
func (f *file) limit(size int64) int64 {
	if total := f.Size(); total > 0 && f.Tell() <= total && size > 1 {
		return min(size, max(total-f.Tell(), 1))
	}
	return size
}

// prefixed reads a packet that starts with bytes from a different place.
//
// Parameters:
//   - p: receives the packet. It has no position.
//   - prefix: the bytes at the start.
//   - size: the number of bytes to read. It is an error if the file ends before the last byte.
func (f *file) prefixed(p *avcodec.Packet, prefix []byte, size int64) error {
	data, err := f.exact(size)
	if err != nil {
		return err
	}
	p.Position = -1
	p.Allocate(len(prefix) + len(data))
	copy(p.Data[copy(p.Data, prefix):], data)
	return nil
}

// appended reads a packet that starts with bytes from a different place. The packet can be shorter if the file ends.
//
// Parameters:
//   - p: receives the packet. It has no position.
//   - prefix: the bytes at the start.
//   - size: the number of bytes to read. The error is [io.EOF] if the file ends before the first byte.
func (f *file) appended(p *avcodec.Packet, prefix []byte, size int) error {
	p.SetBuffer(nil, prefix)
	err := f.AppendPacket(p, size)
	p.Position, p.Corrupt = -1, false
	return err
}

// addVideo adds a video stream.
//
// Parameters:
//   - id: the codec.
//   - width, height: the dimensions.
//   - num, den: the duration of a frame in seconds.
func (f *file) addVideo(id avcodec.ID, width, height int, num, den int64) *avformat.Stream {
	s := f.in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: id, Width: width, Height: height}, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, num, den)
	return s
}

// addAudio adds an audio stream. The unit of its times is one sample.
//
// Parameters:
//   - id: the codec.
//   - rate: the sample rate.
//   - channels: the number of channels.
//   - bits: the number of bits of a sample.
func (f *file) addAudio(id avcodec.ID, rate, channels, bits int) *avformat.Stream {
	s := f.in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: id, SampleRate: rate, Layout: avutil.DefaultLayout(channels), BitsPerCodedSample: bits,
	}, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, 1, int64(rate))
	return s
}

// indexed reads the packets of a format with an index for each stream. The next packet is the one with the smallest position.
type indexed struct {
	*file
	next []int // The number of the next entry of each stream.
}

// readIndexed sets the functions of a file that read the packets from the indexes of the streams.
func (f *file) readIndexed() {
	x := &indexed{file: f, next: make([]int, len(f.in.Streams))}
	f.read, f.seek = x.readPacket, x.seekEntry
}

func (x *indexed) readPacket(p *avcodec.Packet) error {
	var entry *avformat.IndexEntry
	stream := 0
	for i, s := range x.in.Streams {
		if next := x.next[i]; next < len(s.Entries) && (entry == nil || s.Entries[next].Position < entry.Position) {
			entry, stream = &s.Entries[next], i
		}
	}
	if entry == nil {
		return io.EOF
	}
	x.next[stream]++
	x.SeekTo(entry.Position)
	if x.ReadPacket(p, entry.Size); len(p.Data) != entry.Size {
		return fmt.Errorf("a packet is not complete: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.PTS = stream, entry.Time
	return nil
}

// seekEntry finds the entries of all streams for a time.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
//   - flags: the options.
func (x *indexed) seekEntry(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	found := s.Entries.Search(time, flags)
	if found < 0 {
		return fmt.Errorf("the index does not contain the time %d: %w", time, avutil.ErrInvalidData)
	}
	time = s.Entries[found].Time
	for i, other := range x.in.Streams {
		x.next[i] = max(other.Entries.Search(avutil.RescaleTime(time, s.TimeBase, other.TimeBase), flags|avformat.SeekBackward), 0)
	}
	return nil
}

// numbers reads a table of numbers. It is an error if the file ends before the last number.
//
// Parameters:
//   - count: the number of values. It can come from a damaged file.
func (f *file) numbers(count uint32) (table []uint32, err error) {
	for range count {
		if f.EOF() {
			return nil, fmt.Errorf("the file ends before a table with %d numbers: %w", count, avutil.ErrInvalidData)
		}
		table = append(table, f.Uint32(little))
	}
	return table, nil
}

// setBitRate sets the bit rate and the size of a block of uncompressed audio.
//
// Parameters:
//   - s: the stream.
func setBitRate(s *avformat.Stream) {
	s.BlockAlign = s.Layout.Channels * s.BitsPerCodedSample / 8
	s.BitRate = int64(s.SampleRate * s.Layout.Channels * s.BitsPerCodedSample)
}

// setPalette adds a palette to a packet. The decoder uses it from this frame.
//
// Parameters:
//   - p: the packet.
//   - palette: the 256 colors.
func setPalette(p *avcodec.Packet, palette *[256]uint32) {
	data := make([]byte, 0, 4*len(palette))
	for _, color := range palette {
		data = little.AppendUint32(data, color)
	}
	p.SideData.Set(avcodec.SidePalette, data)
}
