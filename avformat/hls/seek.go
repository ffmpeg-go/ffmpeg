// Apple HTTP Live Streaming demuxer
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
// Lesser General Public License for more details.

// Ported to Go from libavformat/hls.c in FFmpeg 9.1.

package hls

import (
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// origin returns the time at the start of the playlists in microseconds.
func (d *demuxer) origin() int64 {
	if d.firstTime == avutil.NoTimestamp {
		return 0
	}
	return d.firstTime
}

// find returns the segment for a time.
//
// Parameters:
//   - time: the time in microseconds.
//
// The results are the number of the segment and the time of its start. If the last result is false, the time is after the end of
// the stream, and the number is that of the last segment.
func (pl *playlist) find(time int64) (number, start int64, found bool) {
	start = pl.origin()
	if time < start {
		return pl.sequence, start, true
	}
	for i := range pl.segments {
		end := start + pl.segments[i].duration
		if time < end {
			return pl.sequence + int64(i), start, true
		}
		start = end
	}
	if n := len(pl.segments); n > 0 {
		start -= pl.segments[n-1].duration
	}
	return pl.end() - 1, start, !pl.finished && len(pl.segments) > 0
}

// startSegment returns the number of the segment at which to start.
func (pl *playlist) startSegment() int64 {
	if !pl.finished && pl.started && time.Since(pl.loaded) >= pl.interval() {
		if err := pl.reload(); err != nil { // The program did not read the playlist while the user did not need it.
			pl.warn("Failed to reload playlist %d: %v", pl.index, err)
		}
	}
	if pl.finished {
		if pl.time == avutil.NoTimestamp {
			return pl.sequence
		}
		number, _, _ := pl.find(pl.time)
		return number
	}
	if pl.started && pl.at(pl.number) != nil {
		// The standard does not tell that all playlists have the same numbers. But they usually have, and the program cannot
		// know the times without a download of the segments.
		return pl.number
	}
	if pl.partTarget > 0 && pl.load.liveEdge {
		pl.startNearEnd(0)
		return pl.current
	}
	count := int64(len(pl.segments))
	if pl.start != nil && pl.load.preferStart {
		from, length := *pl.start, pl.duration(count)
		if from < 0 {
			from += length
		}
		base := pl.time
		if base == avutil.NoTimestamp {
			base = 0
		}
		number, _, _ := pl.find(base + min(max(from, 0), length))
		return number
	}
	if start := int64(pl.load.liveStart); start >= 0 {
		return pl.sequence + min(start, count-1)
	} else {
		return pl.sequence + max(count+start, 0)
	}
}

// refresh reads a playlist again if a time can be outside its present contents.
//
// Parameters:
//   - to: the time in microseconds.
func (pl *playlist) refresh(to int64) {
	elapsed := time.Since(pl.loaded)
	if pl.finished || elapsed < pl.interval() {
		return
	}
	start := pl.origin()
	if to >= start+pl.duration(int64(len(pl.segments))) || pl.growth == sliding && to < start+elapsed.Microseconds()+pl.target {
		if err := pl.reload(); err != nil {
			pl.warn("Failed to reload playlist %d: %v", pl.index, err)
		}
	}
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, to int64, flags avformat.SeekFlags) error {
	to = avutil.RescaleTimeRounded(to, s.TimeBase, avutil.Microseconds, avutil.RoundDown)
	var main *playlist
	stream := 0
	for _, pl := range d.playlists {
		for i, other := range pl.streams {
			if other == s {
				main, stream = pl, i
			}
		}
	}
	if main == nil || len(d.variants[0].playlists[0].segments) == 0 {
		return avutil.ErrUnsupported
	}
	main.refresh(to)
	number, start, found := main.find(to)
	if !found {
		return avutil.ErrUnsupported
	}
	atStart := s.Type == avcodec.Video && flags&avformat.SeekBackward != 0 && flags&avformat.SeekAny == 0
	if atStart {
		to = start // The first frame of a segment is usually a key frame.
	}
	d.firstLocked = true
	d.out.ForgetClock()
	for _, pl := range d.playlists {
		pl.packet.Release()
		pl.waiting, pl.first, pl.skipped = false, -1, 0
		if pl.source.restart(); pl.subtitles {
			pl.closeSubtitles()
		} else if pl.in != nil {
			pl.in.Restart()
		}
		pl.seek, pl.seekFlags = to, flags
		if pl.offset != avutil.NoTimestamp {
			pl.seek = avutil.AddSaturated(to, pl.offset)
		}
		if pl == main {
			pl.current, pl.seekStream = number, stream
			if atStart {
				// The decoding time of the first frame can be a little before the start of the segment.
				pl.seek = avutil.AddSaturated(pl.seek, -pl.at(number).duration)
			}
		} else {
			pl.current, _, _ = pl.find(to)
			pl.seekStream = -1
			pl.seekFlags |= avformat.SeekAny
		}
		pl.highest, pl.firstPart = pl.current, 0
	}
	d.time = to
	return nil
}
