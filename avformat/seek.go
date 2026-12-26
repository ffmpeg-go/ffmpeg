// Changes of the position in an input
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

// Ported to Go from libavformat/seek.c in FFmpeg 9.1.

package avformat

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Seeker is a demuxer that can go to a different time without help.
type Seeker interface {
	// Seek goes to a time.
	//
	// Parameters:
	//   - s: the stream that has the time.
	//   - time: the time in the time base of the stream.
	//   - flags: SeekBackward selects the nearest key frame before the time, and SeekAny also permits other frames.
	//
	// After an error, the program tries a different method.
	Seek(s *Stream, time int64, flags SeekFlags) error
}

// RangeSeeker is a demuxer that can go to a time in a range. The program then uses no other method.
type RangeSeeker interface {
	// SeekRange goes to a time.
	//
	// Parameters:
	//   - s: the stream that has the times. If it is nil, the file has several streams, and the times are in microseconds.
	//   - low, time, high: the range, and the best time in it.
	//   - flags: SeekAny and SeekByte.
	SeekRange(s *Stream, low, time, high int64, flags SeekFlags) error
}

// Repositioner is a demuxer with data that belongs to its position in the file.
type Repositioner interface {
	// Repositioned tells the demuxer that the program changed the position of the reader.
	Repositioned()
}

// Restarter is a demuxer that keeps information about the positions of the packets.
type Restarter interface {
	// Restarted tells the demuxer that the resource contains different data from its start. Refer to [Input.Restart].
	Restarted()
}

// Exported returns the additional values that the demuxer found in the file. The list is empty for most formats.
func (in *Input) Exported() []avcodec.ExportedValue {
	if d, supported := in.demuxer.(avcodec.Exporter); supported {
		return d.Exported()
	}
	return nil
}

// TimeReader is a demuxer that can find the time of the first frame after a position. The program uses it for a binary
// search in the file.
type TimeReader interface {
	// ReadTime finds the first frame of a stream after a position.
	//
	// Parameters:
	//   - s: the stream.
	//   - position: the position at which the search starts.
	//   - limit: the search can stop at this position.
	//
	// The result is the position and the decoding time of the frame. The time is avutil.NoTimestamp if there is no frame.
	ReadTime(s *Stream, position, limit int64) (at, time int64)
}

// errNoPosition is the error if no method can find a time in the file.
var errNoPosition = errors.New("cannot find the time in the file")

// SetNextTimes sets the decoding time of the next packet in all streams.
//
// Parameters:
//   - s: the stream that has the time.
//   - time: the time in its time base.
func (in *Input) SetNextTimes(s *Stream, time int64) {
	for _, other := range in.Streams {
		other.read.next = avutil.RescaleTime(time, s.TimeBase, other.TimeBase)
	}
}

// NextTime returns the decoding time that the program expects for the next packet, in the time base of the stream. It is
// avutil.NoTimestamp if it is not known.
func (s *Stream) NextTime() int64 { return s.read.next }

// flushQueues removes the packets that wait for the caller.
func (in *Input) flushQueues() {
	for _, queue := range []*[]*avcodec.Packet{&in.raw, &in.parsed, &in.ahead} {
		for _, p := range *queue {
			p.Release()
		}
		*queue = nil
	}
	in.rawSize = 0
}

// Flush removes all data from before a change of the position. Demuxers call it if they read packets during Seek.
func (in *Input) Flush() {
	in.flushQueues()
	for _, s := range in.Streams {
		r := &s.read
		r.parser = nil
		r.lastPTS, r.lastOrder = avutil.NoTimestamp, avutil.NoTimestamp
		if r.next = avutil.NoTimestamp; r.first == avutil.NoTimestamp {
			r.next = relativeBase
		}
		r.probePackets = in.options.probePackets
		r.clearReorder()
		r.skip = 0
	}
}

// Restart prepares the input for different data from the start of its resource. The streams stay. Demuxers use it for an
// input that they read, if its resource goes to a different time.
func (in *Input) Restart() {
	in.Reader.Restart()
	in.Flush()
	in.ForgetClock()
	if d, ok := in.demuxer.(Restarter); ok {
		d.Restarted()
	}
}

// ForgetClock removes the information about times that started at zero again. Thus a time before the present time is not a
// new start.
func (in *Input) ForgetClock() {
	for _, s := range in.Streams {
		s.read.wrap.reference = avutil.NoTimestamp
	}
}

// defaultStream returns the position of the best stream for a time without a stream. It is -1 if there is no stream.
func (in *Input) defaultStream() int {
	best, bestScore := -1, math.MinInt
	for i, s := range in.Streams {
		score := 0
		switch s.Type {
		case avcodec.Video:
			if s.Attached() {
				score -= 400
			}
			if s.Width != 0 && s.Height != 0 {
				score += 50
			}
			score += 25
		case avcodec.Audio:
			if s.SampleRate != 0 {
				score += 50
			}
		}
		if s.read.infoPackets > 0 {
			score += 12
		}
		if s.Discard != avcodec.DiscardAll {
			score += 200
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

// SeekTo goes to a time, or to the nearest possible time before it.
//
// Parameters:
//   - microseconds: the time from the start of the file.
func (in *Input) SeekTo(microseconds int64) error {
	return in.SeekRange(nil, math.MinInt64, microseconds, microseconds, 0)
}

// SeekRange goes to a time in a range.
//
// Parameters:
//   - s: the stream that has the times. If it is nil, the times are in microseconds.
//   - low, time, high: the range, and the best time in it.
//   - flags: SeekAny and SeekByte. The function ignores SeekBackward.
func (in *Input) SeekRange(s *Stream, low, time, high int64, flags SeekFlags) error {
	if low > time || high < time {
		return errors.New("the time is not in its range")
	}
	if flags &^= SeekBackward; in.options.seekAny {
		flags |= SeekAny
	}
	if d, ok := in.demuxer.(RangeSeeker); ok {
		return in.seekInRange(d, s, low, time, high, flags)
	}
	direction := SeekFlags(0)
	if uint64(time)-uint64(low) > uint64(high)-uint64(time) {
		direction = SeekBackward
	}
	err := in.Seek(s, time, flags|direction)
	if err != nil && time != low && time != high {
		other := low
		if direction == SeekBackward {
			other = high
		}
		if err = in.Seek(s, other, flags|direction); err == nil {
			err = in.Seek(s, time, flags|(direction^SeekBackward))
		}
	}
	return err
}

// RescaleRange converts a time and its limits to a different time base.
//
// Parameters:
//   - from, to: the time bases.
//   - low, time, high: the time and its limits.
func RescaleRange(from, to avutil.Rational, low, time, high int64) (int64, int64, int64) {
	time = avutil.RescaleTime(time, from, to)
	if low != math.MinInt64 {
		low = avutil.RescaleTimeRounded(low, from, to, avutil.RoundUp)
	}
	if high != math.MaxInt64 {
		high = avutil.RescaleTimeRounded(high, from, to, avutil.RoundDown)
	}
	return low, max(min(time, high), low), high // The rounding of the time can be different.
}

// seekInRange goes to a time with the method of the demuxer.
//
// Parameters:
//   - d: the demuxer.
//   - s, low, time, high, flags: refer to SeekRange.
func (in *Input) seekInRange(d RangeSeeker, s *Stream, low, time, high int64, flags SeekFlags) error {
	in.Flush()
	if s == nil && len(in.Streams) == 1 {
		s = in.Streams[0]
		low, time, high = RescaleRange(avutil.Microseconds, s.TimeBase, low, time, high)
	}
	if err := d.SeekRange(s, low, time, high, flags); err != nil {
		return fmt.Errorf("seek in format %s: %w", in.Format.Name, err)
	}
	in.queuePictures()
	return nil
}

// Seek goes to a time.
//
// Parameters:
//   - s: the stream that has the time. If it is nil, the time is in microseconds.
//   - time: the time, or a position in the file.
//   - flags: they tell how to find the position.
func (in *Input) Seek(s *Stream, time int64, flags SeekFlags) error {
	if d, ok := in.demuxer.(RangeSeeker); ok {
		low, high := time, int64(math.MaxInt64)
		if flags&SeekBackward != 0 {
			low, high = math.MinInt64, time
		}
		return in.seekInRange(d, s, low, time, high, flags&^SeekBackward)
	}
	if err := in.seek(s, time, flags); err != nil {
		return fmt.Errorf("seek in format %s: %w", in.Format.Name, err)
	}
	in.queuePictures()
	return nil
}

// seek selects the method to go to a time.
//
// Parameters: refer to Seek.
func (in *Input) seek(s *Stream, time int64, flags SeekFlags) error {
	if flags&SeekByte != 0 {
		if in.Format.NoByteSeek {
			return avutil.ErrUnsupported
		}
		in.Flush()
		return in.reposition(max(min(time, in.Size()-1), in.dataStart))
	}
	if s == nil {
		i := in.defaultStream()
		if i < 0 {
			return errNoPosition
		}
		s = in.Streams[i]
		time = avutil.RescaleTime(time, avutil.Microseconds, s.TimeBase)
	}
	// If there is no method, the program continues with the packets that it read before.
	if d, ok := in.demuxer.(Seeker); ok {
		if in.Flush(); d.Seek(s, time, flags) == nil {
			return nil
		}
	}
	if d, ok := in.demuxer.(TimeReader); ok && !in.Format.NoBinarySearch {
		in.Flush()
		return in.SeekBinary(d, s, time, flags)
	}
	if in.Format.NoGenericSeek || in.Format.NoFile {
		return errNoPosition
	}
	in.Flush()
	return in.seekGeneric(s, time, flags)
}

// timeAt calls a TimeReader and corrects the time.
//
// Parameters: refer to [TimeReader].
func timeAt(d TimeReader, s *Stream, position, limit int64) (at, time int64) {
	at, time = d.ReadTime(s, position, limit)
	if s == nil {
		return at, time
	}
	return at, s.unwrap(time)
}

// place is a position in the file and its time.
type place struct{ position, time int64 }

// SeekIndex goes to the position of a time in the index of a stream. It is for demuxers that fill the index from the header of
// the file. The result is the number of the entry.
//
// Parameters:
//   - s, time, flags: refer to Seek.
func (in *Input) SeekIndex(s *Stream, time int64, flags SeekFlags) (int, error) {
	i := s.Entries.Search(time, flags)
	if i < 0 {
		return 0, errNoPosition
	}
	return i, in.Reader.SeekTo(s.Entries[i].Position)
}

// SeekBinary finds a time with a binary search.
//
// Parameters:
//   - d: the demuxer.
//   - s, time, flags: refer to Seek.
func (in *Input) SeekBinary(d TimeReader, s *Stream, time int64, flags SeekFlags) error {
	low, high, limit := place{0, avutil.NoTimestamp}, place{0, avutil.NoTimestamp}, int64(-1)
	if x := s.Entries; len(x) > 0 {
		if e := x[max(x.Search(time, flags|SeekBackward), 0)]; e.Time <= time || e.Position == int64(e.Distance) {
			low = place{e.Position, e.Time}
		}
		if i := x.Search(time, flags&^SeekBackward); i >= 0 {
			high = place{x[i].Position, x[i].Time}
			limit = high.position - int64(x[i].Distance)
		}
	}
	found, err := in.search(d, s, time, low, high, limit, flags)
	if err != nil {
		return err
	}
	if err := in.Reader.SeekTo(found.position); err != nil {
		return err
	}
	in.Flush()
	in.SetNextTimes(s, found.time)
	return nil
}

// FindLastTime finds the last frame of a stream.
//
// Parameters:
//   - d: the demuxer.
//   - s: the stream.
//
// The result is the position and the time of the frame. The time is avutil.NoTimestamp if there is no frame.
func (in *Input) FindLastTime(d TimeReader, s *Stream) (position, time int64) {
	size := in.Size()
	position, time = size-1, avutil.NoTimestamp
	for step := int64(1024); ; {
		limit := position
		position, time = timeAt(d, s, max(0, position-step), limit)
		if step += step; time != avutil.NoTimestamp || 2*limit <= step {
			break
		}
	}
	if time == avutil.NoTimestamp {
		return position, time
	}
	for {
		nextPosition, next := timeAt(d, s, position+1, math.MaxInt64)
		if next == avutil.NoTimestamp || nextPosition <= position {
			return position, time
		}
		if position, time = nextPosition, next; position >= size {
			return position, time
		}
	}
}

// SearchBetween finds a time between two known positions. Demuxers can use it to search for a different value than the
// times of a stream.
//
// Parameters:
//   - d: finds the values. The function calls it without a stream.
//   - time: the time.
//   - low, high: the positions before and after the time. If a time is avutil.NoTimestamp, the position is not known.
//   - flags: they tell which position to use if no position has exactly this time.
//
// The result is the position.
func (in *Input) SearchBetween(d TimeReader, time int64, low, high IndexEntry, flags SeekFlags) (int64, error) {
	found, err := in.search(d, nil, time, place{low.Position, low.Time}, place{high.Position, high.Time}, high.Position, flags)
	return found.position, err
}

// search finds a time between two places.
//
// Parameters:
//   - d, s, time, flags: refer to SeekBinary.
//   - low, high: the places. Their times can be avutil.NoTimestamp.
//   - limit: the last position at which a search can find the place high.
func (in *Input) search(d TimeReader, s *Stream, time int64, low, high place, limit int64, flags SeekFlags) (place, error) {
	if low.time == avutil.NoTimestamp {
		if low.position, low.time = timeAt(d, s, in.dataStart, math.MaxInt64); low.time == avutil.NoTimestamp {
			return low, errNoPosition
		}
	}
	if low.time >= time {
		return low, nil
	}
	if high.time == avutil.NoTimestamp {
		if high.position, high.time = in.FindLastTime(d, s); high.time == avutil.NoTimestamp {
			return high, errNoPosition
		}
		limit = high.position
	}
	if high.time <= time {
		return high, nil
	}
	for unchanged := 0; low.position < limit; {
		var position int64
		switch unchanged {
		case 0: // Interpolate between the two places.
			distance := high.position - limit
			position = avutil.Rescale(time-low.time, high.position-low.position, high.time-low.time, avutil.RoundNearest) + low.position - distance
		case 1:
			position = (low.position + limit) >> 1
		default: // There are only a few key frames.
			position = low.position
		}
		start := min(max(position, low.position+1), limit)
		at, found := timeAt(d, s, start, math.MaxInt64)
		if at == high.position {
			unchanged++
		} else {
			unchanged = 0
		}
		if found == avutil.NoTimestamp {
			return low, errNoPosition
		}
		if time <= found {
			limit, high = start-1, place{at, found}
		}
		if time >= found {
			low = place{at, found}
		}
	}
	if flags&SeekBackward != 0 {
		return low, nil
	}
	return high, nil
}

// reposition goes to a position in the file and tells the demuxer about it.
//
// Parameters:
//   - position: the position.
func (in *Input) reposition(position int64) error {
	if err := in.Reader.SeekTo(position); err != nil {
		return err
	}
	if d, ok := in.demuxer.(Repositioner); ok {
		d.Repositioned()
	}
	return nil
}

// seekGeneric uses the index. If the index does not have the time, the function reads packets until it finds the time.
//
// Parameters: refer to Seek.
func (in *Input) seekGeneric(s *Stream, time int64, flags SeekFlags) error {
	i := s.Entries.Search(time, flags)
	if i < 0 && len(s.Entries) > 0 && time < s.Entries[0].Time {
		return errNoPosition
	}
	if i < 0 || i == len(s.Entries)-1 {
		if n := len(s.Entries); n > 0 {
			if err := in.reposition(s.Entries[n-1].Position); err != nil {
				return err
			}
			in.SetNextTimes(s, s.Entries[n-1].Time)
		} else if err := in.reposition(in.dataStart); err != nil {
			return err
		}
		for others := 0; ; {
			var p avcodec.Packet
			if in.ReadPacket(&p) != nil {
				break
			}
			after, key := p.Stream == s.Index && p.DTS > time, p.Key
			p.Release()
			if after && key {
				break
			}
			if after {
				if others++; others > 1001 && s.ID != "cdgraphics" {
					break
				}
			}
		}
		i = s.Entries.Search(time, flags)
	}
	if i < 0 {
		return errNoPosition
	}
	in.Flush()
	if d, ok := in.demuxer.(Seeker); ok && d.Seek(s, time, flags) == nil {
		return nil
	}
	e := s.Entries[i]
	if err := in.reposition(e.Position); err != nil {
		return err
	}
	in.SetNextTimes(s, e.Time)
	return nil
}
