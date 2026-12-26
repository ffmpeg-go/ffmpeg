// Files with subtitles in the packets of AVI files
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

package avi

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// subtitles reads an SRT file or an ASS file that is in one packet.
type subtitles struct {
	in     *avformat.Input
	packet *avcodec.Packet // The next packet, or nil if there are no more packets.
	start  int64           // The number of bytes before the file. The positions of the packets include them.
}

// openSubtitles examines the first packet of a subtitle stream.
//
// Parameters:
//   - s: the stream. The function sets its format and its metadata.
//   - p: the packet.
//
// The result is false if the packet does not contain a file that the port can read.
func (d *demuxer) openSubtitles(s *stream, p *avcodec.Packet) bool {
	const signature = "GAB2\x00"
	if len(p.Data) < 7 || string(p.Data[:5]) != signature || binary.LittleEndian.Uint16(p.Data[5:]) != 2 || s.subtitles != nil {
		return false
	}
	r := avformat.NewMemoryReader(append([]byte(nil), p.Data[7:]...))
	size := int64(r.Uint32(binary.LittleEndian))
	if size > r.Size()-r.Tell() {
		return false
	}
	title, used := r.UTF16(size, binary.LittleEndian)
	r.Skip(size - used)
	if title != "" {
		s.Metadata.Set("title", title)
	}
	r.Skip(6) // The flags and the size.
	start := r.Tell()
	file, _ := r.Bytes(max(r.Size()-start, 0))
	in, err := avformat.NewInput(avformat.NewMemoryResource(file), "", avformat.InputOptions{HeaderOnly: true})
	if err != nil {
		return false
	}
	name := in.Format.Name
	if in.Score <= avformat.ProbeScoreExtension || name != "srt" && name != "ass" || len(in.Streams) != 1 {
		in.Close()
		return false
	}
	s.subtitles = &subtitles{in: in, start: start}
	s.subtitles.next()
	s.Parameters = in.Streams[0].Parameters
	s.SetTimeBase(64, int64(in.Streams[0].TimeBase.Num), int64(in.Streams[0].TimeBase.Den))
	s.Changed()
	return true
}

// next reads the next packet.
func (t *subtitles) next() {
	if t.packet != nil {
		t.packet.Release()
	}
	t.packet = &avcodec.Packet{}
	if t.in.ReadPacket(t.packet) != nil {
		t.packet = nil
		return
	}
	t.packet.Position += t.start
}

// seek goes to a time.
//
// Parameters:
//   - time: the time in the time base of the stream.
func (t *subtitles) seek(time int64) {
	s := t.in.Streams[0]
	if t.in.SeekRange(s, math.MinInt64, time, time, 0) == nil || t.in.SeekRange(s, time, time, math.MaxInt64, 0) == nil {
		t.next()
	}
}

// close releases the file.
func (t *subtitles) close() {
	if t.packet != nil {
		t.packet.Release()
	}
	t.in.Close()
}

// nextSubtitle reads the earliest subtitle if its time is not after the next packet.
//
// Parameters:
//   - p: the packet.
//
// The result is false if there is no such subtitle.
func (d *demuxer) nextSubtitle(p *avcodec.Packet) bool {
	next := d.streams[d.current]
	limit := avutil.RescaleTime(next.offset, next.TimeBase, avutil.Microseconds)
	var found *stream
	earliest := int64(math.MaxInt64)
	for _, s := range d.streams {
		if s.subtitles == nil || s.subtitles.packet == nil || s.Discard >= avcodec.DiscardAll {
			continue
		}
		if time := avutil.RescaleTime(s.subtitles.packet.DTS, s.TimeBase, avutil.Microseconds); time <= limit && time < earliest {
			earliest, found = time, s
		}
	}
	if found == nil {
		return false
	}
	*p = *found.subtitles.packet
	p.Stream = found.Index
	found.subtitles.packet = nil
	found.subtitles.next()
	return true
}
