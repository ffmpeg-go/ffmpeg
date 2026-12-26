// Parts of the segments for a low delay
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2013 Anssi Hannula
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

package hls

import (
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/m3u8"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

// FFmpeg does not write parts. Refer to lowlatency.go for the function of the parts.

// partOptions has the options for a low delay.
type partOptions struct {
	partLength int64  // The duration of a part in microseconds, or zero to write only segments.
	server     string // The address of the web server for the players, or empty.
	serverCert string
	serverKey  string
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (h *partOptions) read(o *avutil.Options) {
	h.partLength, h.server = max(o.Duration("hls_part_time", 0), 0), o.String("hls_server", "")
	h.serverCert, h.serverKey = o.String("hls_server_cert", ""), o.String("hls_server_key", "")
}

// checkParts tells if the other options are possible together with the options for a low delay.
func (m *muxer) checkParts() error {
	if m.keys.given() && (m.partLength > 0 || m.server != "") {
		return errors.New("the options hls_part_time and hls_server are not possible with encryption")
	}
	if m.server != "" {
		if _, _, err := net.SplitHostPort(m.server); err != nil {
			return fmt.Errorf("the option hls_server: %w", err)
		}
		if !publish.IsFile(m.out.Address) {
			return errors.New("the option hls_server needs a playlist on this computer")
		}
	}
	if m.partLength > 0 && (m.ranges() || m.kind == m3u8.Fixed || m.has(sizeInName|durationInName)) {
		return errors.New("the option hls_part_time needs a live playlist, one file for each segment, and names without the size and the duration")
	}
	return nil
}

// piece is a part in the playlist.
type piece struct {
	address     string
	duration    float64 // In seconds.
	independent bool    // The part has a key frame.
}

// pieces divides the present segment into parts.
type pieces struct {
	list         []piece // The complete parts of the present segment.
	owners       []*entry
	partPosition int             // The position of the present part in the data of the segment.
	length       int64           // The largest duration of a part in the units of base, or zero if it is not known yet.
	base         avutil.Rational // The time base of the stream that gives the duration.

	partStart, partEnd int64 // The time of the first packet in the present part, and the time after its last packet.
	independent        bool
}

// partSeconds returns the largest duration of a part in seconds.
func (p *pieces) partSeconds() float64 { return float64(p.length) * p.base.Float() }

// divide completes the present part if the next packet makes it too long.
//
// Parameters:
//   - p: the next packet.
//   - s: its stream.
func (r *feed) divide(p *avcodec.Packet, s *avformat.Stream) error {
	if r.m.partLength == 0 || p.DTS == avutil.NoTimestamp || !r.givesParts(s) {
		return nil
	}
	if r.length == 0 {
		// The players want parts of a constant duration. Thus each part has the same number of frames.
		frame := float64(p.Duration) * s.TimeBase.Float()
		if s.AverageRate.Num > 0 {
			frame = 1 / s.AverageRate.Float()
		}
		seconds := float64(r.m.partLength) / second
		if frame > 0 {
			seconds = max(math.Round(seconds/frame), 1) * frame
		}
		const tolerance = 0.002 // Some files have times in milliseconds, which are not exact.
		r.length, r.base = max(int64((seconds+tolerance)/s.TimeBase.Float()), 1), s.TimeBase
		r.partStart, r.partEnd = p.DTS, p.DTS
	}
	if p.DTS+p.Duration-r.partStart <= r.length || p.DTS <= r.partStart {
		return nil
	}
	r.endFragment(p)
	if err := r.flushHeader(); err != nil {
		return err
	}
	if err := r.storePart(p.DTS); err != nil {
		return err
	}
	if !r.written {
		return nil // The playlist starts with the first complete segment.
	}
	return r.publishSegments(false)
}

// givesParts tells if a stream gives the duration of the parts. It is the first stream if there is no video.
//
// Parameters:
//   - s: the stream.
func (r *feed) givesParts(s *avformat.Stream) bool {
	return r.reference == s || r.reference == nil && r.streams[0] == s
}

// measurePart adds a packet to the present part.
//
// Parameters:
//   - p: the packet.
//   - s: its stream.
func (r *feed) measurePart(p *avcodec.Packet, s *avformat.Stream) {
	if r.length > 0 && r.givesParts(s) && p.DTS != avutil.NoTimestamp {
		r.partEnd = p.DTS + p.Duration
		r.independent = r.independent || p.Key
	}
}

// endFragment tells the muxer for the segments the packet after the present fragment. Then the muxer knows the exact duration of the last
// frame.
//
// Parameters:
//   - p: the packet.
func (r *feed) endFragment(p *avcodec.Packet) {
	if m, ok := r.inner.Muxer().(interface{ SetFragmentEnd(*avcodec.Packet) }); ok {
		m.SetFragmentEnd(p)
	}
}

// storePart writes the present part to its file. The data of the segment must be complete.
//
// Parameters:
//   - end: the time of the next packet.
func (r *feed) storePart(end int64) error {
	data := r.inner.Writer.Contents()[r.partPosition:]
	if r.length == 0 || len(data) == 0 {
		return nil
	}
	p := piece{
		address: partName(r.file, len(r.list)), duration: float64(min(end-r.partStart, r.length)) * r.base.Float(), independent: r.independent,
	}
	var header []byte
	if r.m.mp4 && len(r.list) == 0 {
		header = []byte(segmentType) // All parts together have the same data as the segment.
	}
	if err := r.m.Write(p.address, false, header, data); err != nil {
		return err
	}
	r.list = append(r.list, p)
	r.partPosition += len(data)
	r.partStart, r.independent = end, false
	return nil
}

// moveParts gives the parts of the present segment to its entry in the playlist. Then a new segment starts.
//
// Parameters:
//   - e: the entry.
func (r *feed) moveParts(e *entry) {
	if len(r.list) > 0 {
		e.parts = r.list
		r.owners = append(r.owners, e)
	}
	r.list, r.partPosition = nil, 0
}

// partName returns the name of the file for a part.
//
// Parameters:
//   - segment: the name of the segment.
//   - index: the index of the part.
func partName(segment string, index int) string {
	short := withoutExtension(segment)
	return fmt.Sprintf("%s.part%d%s", short, index, strings.TrimPrefix(segment, short))
}

// firstWithParts returns the index of the first segment that shows its parts. A player needs only the parts near the end.
//
// Parameters:
//   - target: the largest duration of a segment in seconds.
func (r *feed) firstWithParts(target int) int {
	const targets = 3
	left := float64(targets * target)
	first := len(r.segments)
	for ; first > 0 && left > 0; first-- {
		left -= r.segments[first-1].duration
	}
	return first
}

// writeParts adds parts to a playlist.
//
// Parameters:
//   - w: the playlist.
//   - list: the parts.
func (m *muxer) writeParts(w *m3u8.Writer, list []piece) {
	for _, p := range list {
		w.Part(m.shownName(p.address), p.duration, p.independent)
	}
}

// writeIncomplete adds the parts of the present segment, and the name of the next part. A player can ask the server for the next part before
// it exists.
//
// Parameters:
//   - w: the playlist.
func (r *feed) writeIncomplete(w *m3u8.Writer) {
	r.m.writeParts(w, r.list)
	if next := r.nextPart(); next != "" {
		w.Hint(r.m.shownName(next))
	}
}

// nextPart returns the address of the next part, or an empty text. Only the web server of the muxer can wait for a file.
func (r *feed) nextPart() string {
	if r.m.site == nil || r.m.useDate || r.length == 0 {
		return ""
	}
	file, _ := expandNumber(r.pattern, 'd', r.sequence)
	return partName(file, len(r.list))
}

// deleteParts deletes the files of the parts that players do not need.
//
// Parameters:
//   - keep: the number of segments that keep their parts.
func (r *feed) deleteParts(keep int) error {
	for len(r.owners) > keep {
		for _, p := range r.owners[0].parts {
			if err := r.m.remove(p.address); err != nil {
				return r.m.Tolerate(err)
			}
		}
		r.owners = slices.Delete(r.owners, 0, 1)
	}
	return nil
}

// largestDuration returns the largest duration of a segment for a playlist with parts, in seconds. It must not change during the stream.
//
// Parameters:
//   - listed: the largest duration of the segments in the playlist.
func (m *muxer) largestDuration(listed int) int {
	return max(listed, int(math.Ceil(float64(m.length)/second)))
}
