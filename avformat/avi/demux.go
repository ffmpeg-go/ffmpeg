// The demuxer for AVI files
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

// Ported to Go from libavformat/avidec.c in FFmpeg 9.1.

// Package avi contains the demuxer for AVI files, OpenDML files and AMV files.
package avi

import (
	"encoding/binary"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/dv"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "avi", LongName: "AVI (Audio Video Interleaved)", Extensions: []string{"avi"}, Options: []string{"use_odml"},
		},
		Probe: probe, Open: open,
	})
}

// headers lists the correct values of the first and the third word of a file.
var headers = []string{"RIFFAVI ", "RIFFAVIX", "RIFFAVI\x19", "ON2 ON2f", "RIFFAMV "}

// probe examines the start of a file. Refer to [avformat.DemuxerDescriptor].
func probe(start []byte) int {
	if len(start) >= 12 && slices.Contains(headers, string(start[:4])+string(start[8:12])) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// noStream is the number of a stream that does not exist.
const noStream = 100

// stream is the state of a stream.
type stream struct {
	*avformat.Stream

	offset     int64 // The time of the next packet, multiplied by sampleSize if this is not zero.
	remaining  int   // The number of bytes of the present chunk that the demuxer did not read.
	chunkSize  int   // The size of the present chunk and its header.
	handler    uint32
	scale      uint32 // The duration of a sample is scale/rate.
	rate       uint32
	sampleSize int   // The number of bytes of a sample, or zero if each chunk is one sample.
	length     int64 // The sum of the durations while the demuxer reads an index.
	blockSize  int   // The program for which most files were made calculates the time of audio chunks from this size.

	prefix      int // The last two letters of the chunks of this stream.
	prefixCount int // The number of chunks with these letters.

	palette    isom.Palette
	newPalette bool // The next packet must have the palette.

	subtitles    *subtitles // Nil if the stream does not contain a file with subtitles.
	seekPosition int64      // Discard the packets before this position.
}

// duration returns the duration of a chunk.
//
// Parameters:
//   - size: the number of bytes.
func (s *stream) duration(size int) int64 {
	switch {
	case s.sampleSize != 0:
		return int64(size)
	case s.blockSize != 0:
		return (int64(size) + int64(s.blockSize) - 1) / int64(s.blockSize)
	}
	return 1
}

// divisor returns the factor between the times in the index and the times of the packets.
func (s *stream) divisor() int64 { return int64(max(s.sampleSize, 1)) }

// demuxer reads AVI files.
type demuxer struct {
	in *avformat.Input

	// The streams of the header. If the file has DV frames, the input has more streams.
	streams []*stream
	current int // The stream of the present chunk, or -1.

	riffEnd    int64
	listStart  int64 // The position of the name of the list with the packets.
	listEnd    int64
	size       int64 // The size of the file as the header gives it, or the real size.
	realSize   int64 // Not positive if it is not known.
	lastPacket int64 // The position of the last packet.

	splitter *dv.Splitter // It is not nil if each chunk is a DV frame with its audio.

	index       indexReader
	indexLoaded int  // 0: not read, 1: the file has no index, 2: the index is available.
	separated   bool // The packets of the streams are not near to each other. Then the demuxer uses the index to read them.
	latest      int64
}

// tagText returns the letters of a code.
//
// Parameters:
//   - tag: the code.
func tagText(tag uint32) string { return string(binary.LittleEndian.AppendUint32(nil, tag)) }

// little32 reads a number.
func (d *demuxer) little32() uint32 { return d.in.Reader.Uint32(binary.LittleEndian) }

// little16 reads a number.
func (d *demuxer) little16() uint16 { return d.in.Reader.Uint16(binary.LittleEndian) }

// streamNumber returns the number of the stream from the first two letters of a chunk, or noStream.
//
// Parameters:
//   - a, b: the letters.
func streamNumber(a, b byte) int {
	if a < '0' || a > '9' || b < '0' || b > '9' {
		return noStream
	}
	return int(a-'0')*10 + int(b-'0')
}

// findChunk goes to the data of the next chunk with a packet, and selects its stream.
//
// Parameters:
//   - only: only go to the data of the chunk. Do not change the state of the stream.
//
// The error is [io.EOF] if there are no more chunks.
func (d *demuxer) findChunk(only bool) error {
	r := d.in.Reader
	for {
		skip, err := d.findHeader(only)
		if err != nil {
			return err
		}
		if skip < 0 {
			return nil
		}
		r.Skip(skip)
	}
}

// findHeader finds the header of the next chunk. Refer to [demuxer.findChunk].
//
// The result is the number of bytes to skip before the next search. It is negative if the chunk has a packet.
func (d *demuxer) findHeader(only bool) (skip int64, err error) {
	r := d.in.Reader
	first := r.Tell()
	var h [8]byte
	if r.Read(h[:7]) < 7 {
		return 0, d.end()
	}
	for at := first + 7; !r.EOF(); at++ {
		h[7] = r.Byte()
		if skip, found := d.useHeader(h, at, first, only); found {
			return skip, nil
		}
		copy(h[:], h[1:])
	}
	return 0, d.end()
}

// end returns the error at the end of the file.
func (d *demuxer) end() error {
	if err := d.in.Reader.Err(); err != nil {
		return err
	}
	return io.EOF
}

// useHeader examines 8 bytes that can be the header of a chunk.
//
// Parameters:
//   - h: the bytes.
//   - at: the position of the last of them.
//   - first: the position at which the search started.
//   - only: refer to [demuxer.findChunk].
//
// The result found is false if the bytes are not a header. Refer to [demuxer.findHeader] for the result skip.
func (d *demuxer) useHeader(h [8]byte, at, first int64, only bool) (skip int64, found bool) {
	size, count := binary.LittleEndian.Uint32(h[4:]), len(d.in.Streams)
	end := uint64(size)
	if d.realSize > 0 {
		end += uint64(at)
	}
	if end > uint64(d.size) || h[0] > 127 {
		return 0, false
	}
	name := string(h[:4])
	switch {
	case h[0] == 'i' && h[1] == 'x' && streamNumber(h[2], h[3]) < count, name == "JUNK", name == "idx1", name == "indx":
		return int64(size), true
	case name == "LIST":
		return 4, true
	}
	n := streamNumber(h[0], h[1])
	if (at-d.lastPacket)&1 == 0 && streamNumber(h[1], h[2]) < count || n >= count {
		return 0, false
	}
	switch name[2:] {
	case "ix":
		return int64(size), true
	case "wc":
		return 16*3 + 8, true
	}
	if n >= len(d.streams) {
		return 0, false // The splitter for DV made this stream.
	}
	s := d.streams[n]
	prefix := int(h[2])<<8 | int(h[3])
	if n == 0 && count >= 2 && len(d.streams) > 1 && name[2:] == "wb" && s.prefix == 'd'<<8|'c' {
		// Some files give the number of the video to the audio.
		if other := d.streams[1]; s.Type == avcodec.Video && other.Type == avcodec.Audio && (prefix == other.prefix || other.prefixCount == 0) {
			d.in.Warn("Invalid stream + prefix combination, assuming audio.")
			n, s = 1, other
		}
	}
	if name[2:] == "pc" && size <= 4*256+4 {
		d.readPalette(s)
		return 0, true
	}
	if !((s.prefixCount < 5 || first+9 > at) && h[2] < 128 && h[3] < 128 || prefix == s.prefix) {
		return 0, false
	}
	if !only {
		return d.startChunk(n, prefix, size)
	}
	return -1, true
}

// readPalette reads a chunk with new colors.
//
// Parameters:
//   - s: the stream.
func (d *demuxer) readPalette(s *stream) {
	r := d.in.Reader
	color := int(r.Byte())
	last := (color + int(r.Byte()) - 1) & 0xFF
	d.little16() // The flags.
	for ; color <= last; color++ {
		s.palette[color] = 0xFF<<24 | r.Big32()>>8
	}
	s.newPalette = true
}

// startChunk prepares a stream for the data of a chunk. Refer to [demuxer.useHeader] for the results.
//
// Parameters:
//   - n: the number of the stream.
//   - prefix: the last two letters of the chunk.
//   - size: the number of bytes.
func (d *demuxer) startChunk(n, prefix int, size uint32) (skip int64, found bool) {
	s := d.streams[n]
	if prefix == s.prefix {
		s.prefixCount++
	} else {
		s.prefix, s.prefixCount = prefix, 0
	}
	if d.splitter == nil && (s.Discard >= avcodec.DiscardDefault && size == 0 || s.Discard >= avcodec.DiscardAll) {
		s.offset += s.duration(int(size))
		return int64(size), true
	}
	d.current, s.chunkSize, s.remaining = n, int(size)+8, int(size)
	if size != 0 {
		position := d.in.Reader.Tell() - 8
		if count := len(s.Entries); count == 0 || s.Entries[count-1].Position < position {
			s.AddEntry(avformat.IndexEntry{Position: position, Time: s.offset, Size: int(size), Key: true})
		}
	}
	return -1, true
}

// findSeparated selects the stream with the earliest packet, and goes to this packet.
func (d *demuxer) findSeparated() error {
	best, bestTime := -1, int64(math.MaxInt64)
	for i, s := range d.streams {
		if len(s.Entries) == 0 || s.remaining == 0 && s.offset > s.Entries[len(s.Entries)-1].Time {
			continue
		}
		unit := avutil.Rational{Num: int(s.divisor()), Den: 1_000_000}
		if time := avutil.RescaleTime(s.offset, s.TimeBase, unit); time < bestTime {
			best, bestTime = i, time
		}
	}
	if best < 0 {
		return io.EOF
	}
	s, flags := d.streams[best], avformat.SeekAny
	if s.remaining != 0 {
		flags |= avformat.SeekBackward
	}
	i := s.Entries.Search(s.offset, flags)
	if i < 0 {
		return io.EOF
	}
	e := &s.Entries[i]
	if s.remaining == 0 {
		s.offset = e.Time
	}
	if d.in.Reader.SeekTo(e.Position+int64(s.chunkSize-s.remaining)+8) != nil {
		return io.EOF
	}
	d.current = best
	if s.remaining == 0 {
		s.chunkSize, s.remaining = e.Size, e.Size
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.splitter != nil && d.splitter.NextAudio(p) {
		return nil
	}
	if d.separated {
		if err := d.findSeparated(); err != nil {
			return err
		}
	}
	for {
		for d.current < 0 {
			if err := d.findChunk(false); err != nil {
				return err
			}
		}
		if d.nextSubtitle(p) {
			return nil
		}
		if used, err := d.readChunk(p); used || err != nil {
			return err
		}
	}
}

// packetSize returns the number of bytes of the next packet from the present chunk.
func (s *stream) packetSize() int {
	size := s.sampleSize
	switch {
	case size <= 1:
		return s.remaining
	case size < 32:
		size *= 1024 // Do not make very small packets for PCM audio.
	}
	return min(size, s.remaining)
}

// readChunk reads a packet from the present chunk.
//
// Parameters:
//   - p: the packet.
//
// The result is false if the packet is not for the user.
func (d *demuxer) readChunk(p *avcodec.Packet) (used bool, err error) {
	r, s := d.in.Reader, d.streams[d.current]
	d.lastPacket = r.Tell()
	if err := r.ReadPacket(p, s.packetSize()); err != nil {
		return false, err
	}
	size := len(p.Data)
	switch {
	case d.splitter != nil:
		if d.splitter.Split(p) != nil {
			p.Release() // As in FFmpeg, a damaged frame is an empty packet.
			p.Stream, p.Position, p.PTS, p.DTS = 0, -1, avutil.NoTimestamp, avutil.NoTimestamp
		}
	case s.Type == avcodec.Subtitle && s.Tag == 0 && d.openSubtitles(s, p):
		p.Release()
		s.offset++
		s.remaining, d.current = 0, -1
		return false, nil
	default:
		if s.newPalette {
			p.SideData.Set(avcodec.SidePalette, s.palette.Bytes())
			s.newPalette = false
		}
		p.DTS, p.PTS, p.Stream = s.offset/s.divisor(), avutil.NoTimestamp, s.Index
		p.Key = s.isKey(p.Data)
		s.offset += s.duration(size)
	}
	if s.remaining -= size; s.remaining == 0 {
		d.current, s.chunkSize = -1, 0
	}
	if !d.separated && p.Position >= 0 && s.seekPosition > p.Position {
		p.Release()
		return false, nil
	}
	s.seekPosition = 0
	d.checkOrder(s, p.DTS)
	return true, nil
}

// checkOrder examines the time of a packet. If the packets of the streams are not near to each other, the demuxer uses the
// index from now on.
//
// Parameters:
//   - s: the stream.
//   - dts: the time of the packet.
func (d *demuxer) checkOrder(s *stream, dts int64) {
	if d.separated || d.splitter != nil || len(s.Entries) <= 1 || d.indexLoaded <= 1 {
		return
	}
	time := avutil.RescaleTime(dts, s.TimeBase, avutil.Microseconds)
	if d.latest < time {
		d.latest = time
	} else if uint64(d.latest)-uint64(time) > 2_000_000 {
		d.separated = true
		d.in.Warn("Switching to NI mode, due to poor interleaving")
	}
}

// isKey tells if a decoder can start with a packet.
//
// Parameters:
//   - data: the packet.
func (s *stream) isKey(data []byte) bool {
	if s.Type != avcodec.Video || len(s.Entries) == 0 {
		return true
	}
	i := s.Entries.Search(s.offset, avformat.SeekAny)
	if i < 0 || s.Entries[i].Time != s.offset {
		return false
	}
	e := &s.Entries[i]
	if i == len(s.Entries)-1 && s.ID == avcodec.MPEG4 && !isIntraMPEG4(data) {
		e.Key = false // The demuxer made this entry, and it did not know the type of the picture.
	}
	return e.Key
}

// isIntraMPEG4 tells if an MPEG-4 packet does not contain a picture that needs other pictures.
//
// Parameters:
//   - data: the packet.
func isIntraMPEG4(data []byte) bool {
	const pictureStart = 0xB6
	data = data[:min(len(data), 256)]
	for at, code := range nal.StartCodes(data) {
		if code == pictureStart && at+4 < len(data) {
			return data[at+4]&0xC0 == 0
		}
	}
	return true
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(target *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if d.indexLoaded == 0 {
		d.loadIndex()
		d.indexLoaded |= 1
	}
	if d.splitter != nil {
		return d.seekDV(time, flags)
	}
	r, s := d.in.Reader, d.streams[target.Index]
	i := s.Entries.Search(time*s.divisor(), flags)
	if i < 0 {
		return avutil.ErrInvalidData
	}
	start := s.Entries[i].Position
	time = s.Entries[i].Time / s.divisor()

	// Find the entry of each stream for this time.
	entries := make([]int, len(d.streams))
	for i, other := range d.streams {
		other.chunkSize, other.remaining = 0, 0
		if other.subtitles != nil {
			other.subtitles.seek(avutil.RescaleTime(time, s.TimeBase, other.TimeBase))
			continue
		}
		if len(other.Entries) == 0 {
			continue
		}
		mode := flags | avformat.SeekBackward
		if other.Type != avcodec.Video {
			mode |= avformat.SeekAny
		}
		entries[i] = max(other.Entries.Search(avutil.RescaleTime(time, s.TimeBase, other.TimeBase)*other.divisor(), mode), 0)
		other.seekPosition = other.Entries[entries[i]].Position
		start = min(start, other.seekPosition)
	}
	// The demuxer reads all chunks after the start. Thus the times of the other streams must be correct for that position.
	for i, other := range d.streams {
		if other.subtitles != nil || len(other.Entries) == 0 {
			continue
		}
		at := entries[i]
		for !d.separated && at > 0 && other.Entries[at-1].Position >= start {
			at--
		}
		other.offset = other.Entries[at].Time
	}
	if err := r.SeekTo(start); err != nil {
		return err
	}
	d.current, d.latest = -1, math.MinInt32
	return nil
}

// seekDV goes to a time in a file with DV frames. Refer to [demuxer.Seek].
func (d *demuxer) seekDV(time int64, flags avformat.SeekFlags) error {
	s := d.streams[0]
	clock := avutil.Rational{Num: int(s.scale), Den: int(s.rate)} // The entries of the index use this time base.
	i := s.Entries.Search(avutil.RescaleTime(time, d.splitter.Video.TimeBase, clock), flags)
	if i < 0 {
		return avutil.ErrInvalidData
	}
	if err := d.in.Reader.SeekTo(s.Entries[i].Position); err != nil {
		return err
	}
	d.splitter.Reset(avutil.RescaleTime(s.Entries[i].Time, clock, d.splitter.Video.TimeBase))
	d.current = -1
	return nil
}

// Close implements [io.Closer].
func (d *demuxer) Close() error {
	for _, s := range d.streams {
		if s.subtitles != nil {
			s.subtitles.close()
		}
	}
	return nil
}
