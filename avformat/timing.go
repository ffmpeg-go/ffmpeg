// Start times and durations of the streams of an input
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

// Ported to Go from libavformat/demux.c in FFmpeg 9.1.

package avformat

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// second is the number of microseconds in one second.
const second = 1_000_000

// hasDuration tells if the duration of the file or of a stream is known.
func (in *Input) hasDuration() bool {
	return in.length != avutil.NoTimestamp ||
		slices.ContainsFunc(in.Streams, func(s *Stream) bool { return s.Duration != avutil.NoTimestamp })
}

// span is the time from the first packet to the last packet of a set of streams, in microseconds.
type span struct {
	start    int64 // Or math.MaxInt64.
	end      int64 // Or math.MinInt64.
	duration int64 // The longest duration of a stream, or math.MinInt64.
}

// noSpan is the span of no stream.
var noSpan = span{math.MaxInt64, math.MinInt64, math.MinInt64}

// near tells if a value for text streams is so near to the value for the other streams that the program can use it.
//
// Parameters:
//   - low, high: the two values.
func near(low, high int64) bool { return low < high && uint64(high)-uint64(low) < second }

// joinText adds the span of the subtitles and the data. The function ignores a value that is far from the other streams.
//
// Parameters:
//   - text: the span of the subtitles and the data.
func (p *span) joinText(text span) {
	if p.start == math.MaxInt64 || near(text.start, p.start) {
		p.start = text.start
	}
	if p.end == math.MinInt64 || near(p.end, text.end) {
		p.end = text.end
	}
	if p.duration == math.MinInt64 || near(p.duration, text.duration) {
		p.duration = text.duration
	}
}

// updateTimings calculates the start time, the duration and the bit rate of the file from its streams.
func (in *Input) updateTimings() {
	all, text := noSpan, noSpan
	for i, s := range in.Streams {
		target := &all
		if s.Type == avcodec.Subtitle || s.Type == avcodec.Data {
			target = &text
		}
		duration := avutil.RescaleTime(s.Duration, s.TimeBase, avutil.Microseconds)
		if s.Start != avutil.NoTimestamp && s.TimeBase.Den != 0 {
			start := avutil.RescaleTime(s.Start, s.TimeBase, avutil.Microseconds)
			target.start = min(target.start, start)
			end := duration
			if end != avutil.NoTimestamp && avutil.AddSaturated(end, start) == end+start {
				end += start
				target.end = max(target.end, end)
			}
			for _, p := range in.ProgramsWith(i) {
				if p.Start == avutil.NoTimestamp || p.Start > start {
					p.Start = start
				}
				p.End = max(p.End, end)
			}
		}
		if duration != avutil.NoTimestamp {
			target.duration = max(target.duration, duration)
		}
	}
	all.joinText(text)

	duration := all.duration
	if all.start != math.MaxInt64 {
		in.Start = all.start
		if all.end != math.MinInt64 {
			if len(in.Programs) > 1 {
				for _, p := range in.Programs {
					if p.Start != avutil.NoTimestamp && p.End > p.Start && uint64(p.End)-uint64(p.Start) <= math.MaxInt64 {
						duration = max(duration, p.End-p.Start)
					}
				}
			} else if all.end >= all.start && uint64(all.end)-uint64(all.start) <= math.MaxInt64 {
				duration = max(duration, all.end-all.start)
			}
		}
	}
	if duration > 0 && in.length == avutil.NoTimestamp {
		in.length = duration
	}
	if size := in.Size(); size > 0 && in.length > 0 {
		if rate := float64(size) * 8 * second / float64(in.length); rate <= math.MaxInt64 {
			in.bitRate = int64(rate)
		}
	}
}

// shareTimings gives the times of the file to the streams that have no times.
func (in *Input) shareTimings() {
	in.updateTimings()
	for _, s := range in.Streams {
		if s.Start == avutil.NoTimestamp {
			s.Start = avutil.RescaleTime(in.Start, avutil.Microseconds, s.TimeBase)
			if in.length != avutil.NoTimestamp {
				s.Duration = avutil.RescaleTime(in.length, avutil.Microseconds, s.TimeBase)
			}
		}
	}
}

// usualBitRate is the rate of a codec before the program gives it the parameters of a stream, in bits in one second.
const usualBitRate = 128_000

// estimateFromBitRate calculates the durations from the bit rate and the size of the file.
func (in *Input) estimateFromBitRate() {
	if in.bitRate <= 0 {
		sum := int64(0)
		for _, s := range in.Streams {
			rate := s.read.codec.BitRate
			if !s.read.codecReady {
				rate = usualBitRate // As in FFmpeg, a stream without packets has the usual rate of a new codec.
			}
			if s.BitRate <= 0 && rate > 0 {
				s.BitRate = rate
			}
			if s.BitRate > 0 && s.BitRate <= math.MaxInt64-sum {
				sum += s.BitRate
			} else if s.BitRate > 0 || s.Type == avcodec.Video && s.read.infoPackets > 1 {
				sum = 0 // The sum without the video is not useful.
				break
			}
		}
		in.bitRate = sum
	}
	size := in.Size() - in.dataStart
	if in.length != avutil.NoTimestamp || in.bitRate == 0 || size <= 0 {
		return
	}
	estimated := false
	for _, s := range in.Streams {
		if int64(s.TimeBase.Num) <= math.MaxInt64/in.bitRate && s.Duration == avutil.NoTimestamp {
			s.Duration = avutil.Rescale(size, 8*int64(s.TimeBase.Den), in.bitRate*int64(s.TimeBase.Num), avutil.RoundNearest)
			estimated = true
		}
	}
	if estimated {
		in.Warn("Estimating duration from bitrate, this may be inaccurate")
	}
}

// findLastTimes calculates the durations from the times near the end of the file.
//
// Parameters:
//   - position: the position of the reader to restore.
func (in *Input) findLastTimes(position int64) {
	in.flushQueues()
	for _, s := range in.Streams {
		s.read.parser = nil
	}
	if !in.options.skipDuration {
		in.setPhase(PhaseEnd)
		defer in.setPhase(PhaseAnalysis)
		size, retries := int64(250_000), 6
		if in.options.durationProbe > 0 {
			size, retries = in.options.durationProbe>>1, 1
		}
		found := false
		for retry := 0; ; retry++ {
			offset := max(in.Size()-size<<retry, 0)
			last := found // Read more data one more time after the first result.
			if in.Reader.SeekTo(offset) != nil {
				break
			}
			if in.readLastTimes(size << max(retry-1, 0)) {
				found = true
			}
			if last || offset == 0 || retry >= retries || in.allDurations() {
				break
			}
		}
		for _, s := range in.Streams {
			if s.Duration == avutil.NoTimestamp && (s.Type == avcodec.Video || s.Type == avcodec.Audio) {
				in.Warn(fmt.Sprintf("stream %d : no times found, duration not set", s.Index))
			}
		}
	}
	in.shareTimings()
	in.flushQueues()
	_ = in.Reader.SeekTo(position) // The position was correct before, and the file is seekable.
	for _, s := range in.Streams {
		r := &s.read
		r.next, r.lastPTS, r.lastOrder = r.first, avutil.NoTimestamp, avutil.NoTimestamp
		r.clearReorder()
	}
}

// allDurations tells if the durations of all audio and video streams are known.
func (in *Input) allDurations() bool {
	return !slices.ContainsFunc(in.Streams, func(s *Stream) bool {
		return s.Duration == avutil.NoTimestamp && (s.Type == avcodec.Video || s.Type == avcodec.Audio)
	})
}

// readLastTimes reads packets and updates the durations from their times.
//
// Parameters:
//   - most: the number of bytes to read.
//
// The result is true if the function found a time.
func (in *Input) readLastTimes(most int64) (found bool) {
	for read := int64(0); read < most; {
		var p avcodec.Packet
		if in.readRaw(&p) != nil {
			break
		}
		read += int64(len(p.Data))
		s := in.Streams[p.Stream]
		start := s.Start
		if start == avutil.NoTimestamp {
			start = s.read.first
		}
		if p.PTS != avutil.NoTimestamp && start != avutil.NoTimestamp {
			if p.Duration == 0 {
				if l := in.frameLength(s, s.read.parser, len(p.Data)); l.Num != 0 && l.Den != 0 {
					p.Duration = avutil.Rescale(1, int64(l.Num)*int64(s.TimeBase.Den), int64(l.Den)*int64(s.TimeBase.Num), avutil.RoundDown)
				}
			}
			found = true
			if duration := p.PTS + p.Duration - start; duration > 0 {
				last := s.read.info.lastDuration
				change := max(duration-last, last-duration)
				if s.Duration == avutil.NoTimestamp || last <= 0 ||
					s.Duration < duration && change < 60*int64(s.TimeBase.Den)/int64(s.TimeBase.Num) {
					s.Duration = duration
				}
				s.read.info.lastDuration = duration
			}
		}
		p.Release()
	}
	return found
}

// Phase tells a demuxer why the program reads packets.
type Phase uint8

// These are the values of [Phase].
const (
	PhasePackets  Phase = iota // The program uses the packets.
	PhaseAnalysis              // The program collects information. Keep all streams, also those that end.
	PhaseEnd                   // The program finds the duration at the end of the file. Ignore changes to the streams.
)

// PhaseReader is a demuxer whose list of streams can change while it reads.
type PhaseReader interface {
	// SetPhase tells the demuxer that a different phase starts.
	SetPhase(phase Phase)
}

// setPhase tells the demuxer that a different phase starts.
//
// Parameters:
//   - phase: the new phase.
func (in *Input) setPhase(phase Phase) {
	if d, ok := in.demuxer.(PhaseReader); ok {
		d.SetPhase(phase)
	}
}

// estimateTimings calculates the start times and the durations that the header does not have.
//
// Parameters:
//   - position: the position of the reader before the search for the stream information.
func (in *Input) estimateTimings(position int64) {
	switch {
	case in.Format.TimesAtEnd && in.Size() > 0 && in.Reader.Seekable():
		in.findLastTimes(position)
	case in.hasDuration():
		in.shareTimings()
	default:
		in.estimateFromBitRate()
	}
	in.updateTimings()
}

// endChapters calculates the ends of the chapters that have no end.
func (in *Input) endChapters() {
	last := int64(0)
	if in.length > 0 && in.Start < math.MaxInt64-in.length {
		last = in.length
		if in.Start != avutil.NoTimestamp {
			last += in.Start
		}
	}
	order := slices.Clone(in.Chapters)
	slices.SortStableFunc(order, func(a, b *Chapter) int {
		if c := avutil.CompareTimes(a.Start, a.TimeBase, b.Start, b.TimeBase); c != 0 {
			return c
		}
		return cmp.Compare(a.Code, b.Code)
	})
	for i, c := range order {
		if c.End != avutil.NoTimestamp {
			continue
		}
		end := int64(math.MaxInt64)
		if last != 0 {
			end = avutil.RescaleTime(last, avutil.Microseconds, c.TimeBase)
		}
		if i+1 < len(order) {
			next := avutil.RescaleTime(order[i+1].Start, order[i+1].TimeBase, c.TimeBase)
			if next > c.Start && next < end {
				end = next
			}
		}
		if end == math.MaxInt64 || end < c.Start {
			end = c.Start
		}
		c.End = end
	}
}
