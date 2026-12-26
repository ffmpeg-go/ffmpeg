// Muxing functions
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/mux.c and libavformat/rawenc.c in FFmpeg 9.1.

package avformat

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Output is a media file that the program makes.
//
// Call [NewOutput], AddStream, WriteHeader, WritePacket and Close in this order.
type Output struct {
	Format  *MuxerDescriptor
	Address string // The address of the file. It can be empty.
	Writer  *Writer
	Access  Access // It tells the muxer how to open more files.
	Contents
	GeneralOptions
	OutputOptions

	// BitExact removes data that depends on the version of the program or on the date.
	BitExact bool

	// InOrder tells that the packets already have the correct order. Then WritePacket writes each packet immediately.
	InOrder bool

	// Duration is the duration of the file in microseconds if it is known before the first packet. If not, it is zero.
	Duration int64

	// Warn gets messages about problems that do not stop the operation. It is never nil.
	Warn func(message string)

	muxer       Muxer
	queue       []waitingPacket // The packets that wait for the packets of other streams.
	interleaved int             // The number of streams that the program must put in the order of time.
	shifted     bool            // The value to prevent negative times is known.
	missingTime bool            // The program made a message about a packet without a time.
}

// waitingPacket is a packet in the queue of an output.
type waitingPacket struct {
	*avcodec.Packet
	startsChunk bool // The packet starts a part of the stream that stays together.
}

// writeState is the part of a [Stream] that only the output needs.
type writeState struct {
	last    int64 // The last decoding time, or avutil.NoTimestamp.
	made    fraction
	reorder [maxReorder + 1]int64
	offset  int64 // The value to add to the times to prevent negative times.
	lowest  int64 // The lowest permitted time.

	queued        int   // The number of packets in the queue.
	lastQueued    int64 // The decoding time of the last packet in the queue.
	chunkSize     int64
	chunkDuration int64

	filter     avcodec.BitstreamFilter // It changes the packets for the format. It can be nil.
	filterBase avutil.Rational         // The time base of the packets after the filter.
	examined   bool                    // The format needs no other filter.
}

// newWriteState returns the state of a stream before its first packet.
func newWriteState() writeState {
	w := writeState{last: avutil.NoTimestamp}
	for i := range w.reorder {
		w.reorder[i] = avutil.NoTimestamp
	}
	return w
}

// fraction is an integer with a fraction. It counts time without an error from the division.
type fraction struct{ value, numerator, denominator int64 }

// add increases a fraction.
//
// Parameters:
//   - increment: the value to add, multiplied by the denominator.
func (f *fraction) add(increment int64) {
	sum := f.numerator + increment
	whole := sum / f.denominator
	if sum %= f.denominator; sum < 0 {
		sum += f.denominator
		whole--
	}
	f.value, f.numerator = f.value+whole, sum
}

// StreamChecker is a muxer that examines the first packets of a stream, because the stream can need a bitstream filter.
type StreamChecker interface {
	// CheckStream examines a packet. It can call AddFilter of the output.
	//
	// Parameters:
	//   - s: the stream.
	//   - p: the packet.
	//
	// The first result is true if more packets of the stream are not necessary for the decision.
	CheckStream(s *Stream, p *avcodec.Packet) (bool, error)
}

// PacketFlusher is a muxer that can write its internal data before the end of the file.
type PacketFlusher interface {
	// FlushPackets writes the data that the muxer has.
	FlushPackets() error
}

// Interleaver is a muxer that has its own order for the packets of different streams.
type Interleaver interface {
	// PreparePacket changes a packet, such as its times, before it goes into the queue.
	PreparePacket(p *avcodec.Packet)
	// Before tells if packet a must be before packet b in the file. The packets are from the queue.
	Before(a, b *avcodec.Packet) bool
}

// UnitMuxer is an [Interleaver] for a format that has units with a packet of each stream. At the end of the file, the output
// removes the units that are not complete.
type UnitMuxer interface {
	Interleaver
	// StartsUnit tells if a packet from the queue is the first one of a unit.
	StartsUnit(p *avcodec.Packet) bool
}

// FrameMuxer is a muxer that accepts frames without compression.
type FrameMuxer interface {
	// WriteFrame writes a frame.
	//
	// Parameters:
	//   - stream: the position of the stream.
	//   - f: the frame. The function does not keep it.
	WriteFrame(stream int, f *avutil.Frame) error
}

// EncoderName is the metadata tag that shows which program made the file. It has the same contents as in
// FFmpeg, because the port must make the same files.
const EncoderName = "Lavf63.16.100"

// Vendor returns the name of the program for formats that always need a name.
func (out *Output) Vendor() string {
	if out.BitExact {
		return "ffmpeg"
	}
	return EncoderName
}

// NewOutput makes an output.
//
// Parameters:
//   - resource: the open file. Close closes it. It can be nil if the format does not use a file.
//   - format: the file format.
func NewOutput(resource Resource, format *MuxerDescriptor) *Output {
	if resource == nil {
		resource = nowhere{}
	}
	return &Output{Format: format, Writer: NewWriter(resource), Access: Access{Direction: ForWriting}, Warn: func(string) {}}
}

// Muxer returns the muxer of an output after WriteHeader. A muxer that contains a different one uses it to call the methods
// that only some formats have.
func (out *Output) Muxer() Muxer { return out.muxer }

// AddStream adds a stream to the output.
//
// Parameters:
//   - parameters: the format of the stream.
//   - timeBase: the time base that the caller has. The muxer can select a different one.
func (out *Output) AddStream(parameters avcodec.Parameters, timeBase avutil.Rational) *Stream {
	s := newStream(parameters, timeBase)
	s.Index = len(out.Streams)
	out.Streams = append(out.Streams, s)
	return s
}

// checkCodec examines if the format can have a stream.
//
// Parameters:
//   - s: the stream.
//   - before: the streams before it.
func (out *Output) checkCodec(s *Stream, before []*Stream) error {
	d := out.Format
	usual := d.UsualCodec(s.Type)
	switch {
	case !d.OnlyUsualCodecs && !d.OneStreamPerType:
		return nil
	case d.OnlyUsualCodecs && usual != "" && s.ID != usual:
		return fmt.Errorf("format %s supports only the codec %s for %s streams", d.Name, usual, s.Type)
	case usual == "":
		return fmt.Errorf("format %s cannot have %s streams", d.Name, s.Type)
	case d.OneStreamPerType && slices.ContainsFunc(before, func(other *Stream) bool { return other.Type == s.Type }):
		return fmt.Errorf("format %s supports only one %s stream", d.Name, s.Type)
	}
	return nil
}

// aspectsDiffer tells if the file and the codec have different shapes of the pixels.
//
// Parameters:
//   - s: the stream.
func aspectsDiffer(s *Stream) bool {
	file, codec := s.Aspect, s.SampleAspect
	return file.Num != 0 && file.Den != 0 && codec.Num != 0 && codec.Den != 0 &&
		math.Abs(file.Float()-codec.Float()) > float64(0.004*file.Float())
}

// checkStream examines a stream and completes its properties.
//
// Parameters:
//   - s: the stream.
func (out *Output) checkStream(s *Stream) error {
	if s.TimeBase.Num == 0 {
		if s.Type == avcodec.Audio && s.SampleRate != 0 {
			s.SetTimeBase(64, 1, int64(s.SampleRate))
		} else {
			s.SetTimeBase(33, 1, 90000)
		}
	}
	switch s.Type {
	case avcodec.Audio:
		if s.SampleRate <= 0 {
			return errors.New("sample rate not set")
		}
		if s.BlockAlign == 0 {
			s.BlockAlign = s.Layout.Channels * s.ID.BitsPerSample() >> 3
		}
	case avcodec.Video:
		if (s.Width <= 0 || s.Height <= 0) && !out.Format.NoDimensions {
			return errors.New("dimensions not set")
		}
		if aspectsDiffer(s) {
			return fmt.Errorf("aspect ratio mismatch between muxer (%v) and encoder layer (%v)", s.Aspect, s.SampleAspect)
		}
	}
	if err := out.checkCodec(s, out.Streams[:s.Index]); err != nil {
		return err
	}
	if tags := out.Format.Tags; len(tags) > 0 {
		usual, _ := tags.Tag(s.ID)
		if s.Tag != 0 && !tags.accepts(&s.Parameters, out.Strict) {
			// The code of raw video in a different format can be incorrect here.
			if s.ID != avcodec.RawVideo || usual != 0 && usual != MakeTag("raw ") {
				return fmt.Errorf("tag %#08x incompatible with output codec %s (%#08x)", s.Tag, s.ID, usual)
			}
			s.Tag = 0
		}
		if s.Tag == 0 {
			s.Tag = usual
		}
	}
	if s.Type != avcodec.Attachment && s.ID != smpte2038 {
		out.interleaved++
	}
	return nil
}

// smpte2038 is a codec for data that does not wait for the other streams.
const smpte2038 avcodec.ID = "smpte_2038"

// WriteHeader starts the file.
//
// Parameters:
//   - private: the options of the muxer, and the general options. Refer to [OutputOptionNames]. The map can be nil.
func (out *Output) WriteHeader(private map[string]string) error {
	if len(out.Streams) == 0 && !out.Format.NoStreams {
		return errors.New("output file does not contain any stream")
	}
	options := avutil.NewOptions(private)
	out.GeneralOptions.read(options)
	out.OutputOptions.read(options)
	out.BitExact = out.BitExact || out.Flags&FlagBitExact != 0
	for _, s := range out.Streams {
		if err := out.checkStream(s); err != nil {
			return fmt.Errorf("stream %d: %w", s.Index, err)
		}
	}
	for key := range maps.Collect(out.Metadata.All()) {
		if strings.HasPrefix(strings.ToLower(key), "encoder-") {
			out.Metadata.Delete(key)
		}
	}
	if out.BitExact {
		out.Metadata.Delete("encoder")
	} else {
		out.Metadata.Set("encoder", EncoderName)
	}
	muxer, err := out.Format.New(out, options)
	if err := errors.Join(options.Err(), err); err != nil {
		return err
	}
	if err := muxer.WriteHeader(); err != nil {
		return err
	}
	for _, s := range out.Streams {
		if err := s.startTimes(); err != nil {
			return err
		}
	}
	if out.Avoid == AvoidAuto {
		out.Avoid = AvoidNegative
		if out.Format.NegativeTimes || out.Format.NoTimestamps {
			out.Avoid = AvoidNothing
		}
	}
	out.muxer = muxer
	return out.flushIfNecessary()
}

// startTimes prepares the times that the program makes for packets without times.
func (s *Stream) startTimes() error {
	unit := int64(0)
	switch s.Type {
	case avcodec.Audio:
		unit = int64(s.TimeBase.Num) * int64(s.SampleRate)
	case avcodec.Video:
		unit = int64(s.TimeBase.Num) * int64(s.TimeBase.Den)
	default:
		return nil
	}
	if unit <= 0 {
		return fmt.Errorf("stream %d: the time base %v is not correct", s.Index, s.TimeBase)
	}
	s.write.made = fraction{0, unit >> 1, unit}
	return nil
}

// flushIfNecessary sends the data to the file if the user wants this after each packet.
func (out *Output) flushIfNecessary() error {
	always := out.flushPackets == 1 || out.Flags&FlagFlushPackets != 0
	// The receiver of a live stream must get each packet immediately.
	live := out.flushPackets < 0 && out.Writer.resource != nil && !out.Writer.Seekable()
	if always || live {
		return out.Writer.Flush()
	}
	return out.Writer.Err()
}

// SetLowestTime sets the lowest time that a stream can have in the file. The usual value is zero.
//
// Parameters:
//   - time: the time in the time base of the stream.
func (s *Stream) SetLowestTime(time int64) { s.write.lowest = time }

// LowestTime returns the value of [Stream.SetLowestTime].
func (s *Stream) LowestTime() int64 { return s.write.lowest }

// TimeShift returns the value that the program adds to the times of a stream.
//
// Parameters:
//   - s: the stream.
func (out *Output) TimeShift(s *Stream) int64 {
	return s.write.offset + avutil.RescaleTime(out.TimeOffset, avutil.Microseconds, s.TimeBase)
}

// NextQueued returns the next packet of a stream that waits for other streams, or nil. The packet must not change.
//
// Parameters:
//   - stream: the position of the stream.
func (out *Output) NextQueued(stream int) *avcodec.Packet {
	for _, p := range out.queue {
		if p.Stream == stream {
			return p.Packet
		}
	}
	return nil
}

// AddFilter sends the packets of a stream through a bitstream filter.
//
// Parameters:
//   - s: the stream.
//   - name: the name of the filter.
//   - options: the options of the filter. The map can be nil.
func (out *Output) AddFilter(s *Stream, name string, options map[string]string) error {
	format := avcodec.BitstreamFormat{Parameters: s.Parameters, TimeBase: s.TimeBase, Warn: out.Warn}
	filter, err := avcodec.NewBitstreamFilter(name, &format, options)
	if err == nil {
		s.write.filter, s.write.filterBase = filter, format.TimeBase
	}
	return err
}

// WritePacket writes one packet. The times must be in the time base of the stream.
//
// If the output has several streams, the function puts the packets in the order of time. It keeps a packet until each
// other stream has a packet too, or until the difference of the times is too large.
//
// Parameters:
//   - p: the packet. The function can move its contents.
func (out *Output) WritePacket(p *avcodec.Packet) error {
	if p.Stream < 0 || p.Stream >= len(out.Streams) || out.Streams[p.Stream].Type == avcodec.Attachment {
		return fmt.Errorf("a packet for stream %d is not possible", p.Stream)
	}
	s := out.Streams[p.Stream]
	if s.ID.IsIntraOnly() {
		p.Key = true
	}
	if checker, ok := out.muxer.(StreamChecker); ok && !s.write.examined && out.Flags&FlagAutoFilters != 0 {
		var err error
		if s.write.examined, err = checker.CheckStream(s, p); err != nil {
			return err
		}
	}
	if s.write.filter != nil {
		return out.filter(s, p)
	}
	return out.add(s, p)
}

// filter sends a packet through the bitstream filter of a stream.
//
// Parameters:
//   - s: the stream.
//   - p: the packet, or nil at the end of the stream.
func (out *Output) filter(s *Stream, p *avcodec.Packet) error {
	var writeErr error
	err := s.write.filter.Filter(p, func(p *avcodec.Packet) error {
		p.Stream = s.Index
		p.Rescale(s.write.filterBase, s.TimeBase)
		writeErr = out.add(s, p)
		return writeErr
	})
	if err != nil && writeErr == nil {
		// The packet is probably damaged. The other packets can be good.
		out.Warn(fmt.Sprintf("Error applying bitstream filters to an output packet for stream #%d: %v", s.Index, err))
		if out.Detection&DetectExplode == 0 {
			return nil
		}
	}
	return err
}

// add completes the times of a packet and puts it in the queue.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (out *Output) add(s *Stream, p *avcodec.Packet) error {
	s.guessDuration(p)
	if err := out.completeTimes(s, p); err != nil && !out.Format.NoTimestamps {
		return err
	}
	if p.DTS == avutil.NoTimestamp && !out.Format.NoTimestamps {
		return fmt.Errorf("a packet in stream %d has no time", s.Index)
	}
	if i, ok := out.muxer.(Interleaver); ok {
		i.PreparePacket(p)
	} else if out.interleaved <= 1 || out.InOrder {
		return out.mux(p)
	}
	out.enqueue(s, p)
	for len(out.queue) > 0 && out.canWrite() {
		if err := out.writeQueued(); err != nil {
			return err
		}
	}
	return nil
}

// guessDuration calculates the duration of a packet that has no duration.
//
// Parameters:
//   - p: the packet.
func (s *Stream) guessDuration(p *avcodec.Packet) {
	if p.Duration < 0 && s.Type != avcodec.Subtitle {
		p.Duration = 0
	}
	if p.Duration != 0 {
		return
	}
	switch s.Type {
	case avcodec.Video:
		if s.AverageRate.Num > 0 && s.AverageRate.Den > 0 {
			p.Duration = avutil.RescaleTime(1, s.AverageRate.Inverse(), s.TimeBase)
		} else if int64(s.TimeBase.Num)*1000 > int64(s.TimeBase.Den) {
			p.Duration = 1
		}
	case avcodec.Audio:
		if samples := s.SamplesIn(len(p.Data)); samples > 0 && s.SampleRate > 0 {
			p.Duration = avutil.RescaleTime(samples, avutil.Rational{Num: 1, Den: s.SampleRate}, s.TimeBase)
		}
	}
}

// completeTimes calculates the times that a packet does not have, and examines the order of the times.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (out *Output) completeTimes(s *Stream, p *avcodec.Packet) error {
	w, delay := &s.write, s.VideoDelay
	picture := s.Attached() && s.Disposition&DispositionTimedThumbnails == 0
	if !out.missingTime && !out.Format.NoTimestamps && !picture && (p.PTS == avutil.NoTimestamp || p.DTS == avutil.NoTimestamp) {
		out.missingTime = true
		out.Warn(fmt.Sprintf("Timestamps are unset in a packet for stream %d", s.Index))
	}
	if p.PTS == avutil.NoTimestamp && p.DTS != avutil.NoTimestamp && delay == 0 {
		p.PTS = p.DTS
	}
	if (p.PTS == 0 || p.PTS == avutil.NoTimestamp) && p.DTS == avutil.NoTimestamp && delay == 0 {
		p.PTS, p.DTS = w.made.value, w.made.value
	}
	if p.PTS != avutil.NoTimestamp && p.DTS == avutil.NoTimestamp && delay <= maxReorder {
		w.reorder[0] = p.PTS
		for i := 1; i <= delay && w.reorder[i] == avutil.NoTimestamp; i++ {
			w.reorder[i] = p.PTS + int64(i-delay-1)*p.Duration
		}
		insertTime(&w.reorder, p.PTS, delay)
		p.DTS = w.reorder[0]
	}
	equal := out.Format.EqualTimes || s.Type == avcodec.Subtitle || s.Type == avcodec.Data
	if w.last != 0 && w.last != avutil.NoTimestamp && (p.DTS < w.last || p.DTS == w.last && !equal) {
		return fmt.Errorf("time %d of a packet in stream %d is not after the time %d of the last packet", p.DTS, s.Index, w.last)
	}
	if p.DTS != avutil.NoTimestamp && p.PTS != avutil.NoTimestamp && p.PTS < p.DTS {
		return fmt.Errorf("presentation time %d is before decoding time %d in stream %d", p.PTS, p.DTS, s.Index)
	}
	w.last, w.made.value = p.DTS, p.DTS
	switch s.Type {
	case avcodec.Audio:
		// An empty packet at the start is usually the delay of the encoder.
		if len(p.Data) > 0 || w.made.numerator != w.made.denominator>>1 || w.made.value != 0 {
			w.made.add(int64(s.TimeBase.Den) * s.SamplesIn(len(p.Data)))
		}
	case avcodec.Video:
		w.made.add(int64(s.TimeBase.Den) * int64(s.TimeBase.Num))
	}
	return nil
}

// startsChunk tells if a packet starts a new part of its stream. The packets of a part stay together in the file.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (out *Output) startsChunk(s *Stream, p *avcodec.Packet) bool {
	w := &s.write
	most := avutil.RescaleTimeRounded(out.chunkDuration, avutil.Microseconds, s.TimeBase, avutil.RoundUp)
	w.chunkSize += int64(len(p.Data))
	w.chunkDuration += p.Duration
	tooLong := most > 0 && w.chunkDuration > most
	if !tooLong && (out.chunkSize == 0 || w.chunkSize <= int64(out.chunkSize)) {
		return false
	}
	w.chunkSize = 0
	if !tooLong {
		w.chunkDuration = 0
		return true
	}
	// Put the starts of the parts of all streams near the same times.
	half := int64(0)
	if s.Type == avcodec.Video {
		half = most / 2
	}
	start := avutil.Rescale(p.DTS+half, 1, most, avutil.RoundNearest)*most - half
	w.chunkDuration += (p.DTS-start)/8 - most
	return true
}

// enqueue puts a packet into the queue in the order of time.
//
// Parameters:
//   - s: the stream.
//   - p: the packet. The function moves its contents.
func (out *Output) enqueue(s *Stream, p *avcodec.Packet) {
	chunked := out.chunkSize > 0 || out.chunkDuration > 0
	added := waitingPacket{Packet: p.Take()}
	if chunked {
		added.startsChunk = out.startsChunk(s, added.Packet)
	}
	at, end := 0, len(out.queue)
	if s.write.queued > 0 { // The packets of one stream keep their order.
		for at = end; out.queue[at-1].Stream != s.Index; at-- {
		}
	}
	switch {
	case chunked && !added.startsChunk && at < end:
	case end > 0 && !out.before(added.Packet, out.queue[end-1].Packet):
		at = end
	default:
		for at < end && (chunked && !out.queue[at].startsChunk || !out.before(added.Packet, out.queue[at].Packet)) {
			at++
		}
	}
	out.queue = slices.Insert(out.queue, at, added)
	s.write.queued++
	s.write.lastQueued = added.DTS
}

// before tells if a packet must be before a different packet in the file.
//
// Parameters:
//   - a, b: the packets.
func (out *Output) before(a, b *avcodec.Packet) bool {
	if i, ok := out.muxer.(Interleaver); ok {
		return i.Before(a, b)
	}
	sa, sb := out.Streams[a.Stream], out.Streams[b.Stream]
	c := avutil.CompareTimes(a.DTS, sa.TimeBase, b.DTS, sb.TimeBase)
	if out.audioPreload > 0 && (sa.Type == avcodec.Audio) != (sb.Type == avcodec.Audio) {
		c = cmp.Compare(out.preloadTime(sa, a.DTS), out.preloadTime(sb, b.DTS))
	}
	return c < 0 || c == 0 && a.Stream < b.Stream
}

// preloadTime returns the time that gives the position of a packet if the audio must come earlier, in microseconds.
//
// Parameters:
//   - s: the stream.
//   - time: the decoding time of the packet.
func (out *Output) preloadTime(s *Stream, time int64) int64 {
	time = avutil.RescaleTime(time, s.TimeBase, avutil.Microseconds)
	if s.Type == avcodec.Audio {
		time -= out.audioPreload
	}
	return time
}

// canWrite tells if the first packet in the queue can go to the file.
func (out *Output) canWrite() bool {
	filled, missing := 0, 0
	for _, s := range out.Streams {
		if s.write.queued > 0 {
			filled++
		} else if s.Type != avcodec.Attachment && s.ID != avcodec.VP8 && s.ID != avcodec.VP9 && s.ID != smpte2038 {
			missing++
		}
	}
	if filled == out.interleaved {
		return true
	}
	if out.longestWait <= 0 || out.queue[0].DTS == avutil.NoTimestamp || filled+missing != out.interleaved {
		return false
	}
	first := avutil.RescaleTime(out.queue[0].DTS, out.Streams[out.queue[0].Stream].TimeBase, avutil.Microseconds)
	return slices.ContainsFunc(out.Streams, func(s *Stream) bool {
		return s.write.queued > 0 && s.Type != avcodec.Subtitle &&
			avutil.RescaleTime(s.write.lastQueued, s.TimeBase, avutil.Microseconds)-first > out.longestWait
	})
}

// writeQueued writes the first packet in the queue.
func (out *Output) writeQueued() error {
	p := out.queue[0].Packet
	out.queue[0].Packet = nil
	out.queue = out.queue[1:]
	out.Streams[p.Stream].write.queued--
	defer p.Release()
	return out.mux(p)
}

// removeUnits removes the packets of units that are not complete, if the format has units. It keeps the packets that end the
// present unit, with a maximum of one for each stream that has packets.
func (out *Output) removeUnits() {
	m, ok := out.muxer.(UnitMuxer)
	if !ok {
		return
	}
	filled := 0
	for _, s := range out.Streams {
		if s.write.queued > 0 {
			filled++
		}
	}
	end := slices.IndexFunc(out.queue, func(p waitingPacket) bool { return m.StartsUnit(p.Packet) })
	if end < 0 || end > filled {
		end = min(filled, len(out.queue))
	}
	for _, p := range out.queue[end:] {
		out.Streams[p.Stream].write.queued--
		p.Release()
	}
	out.queue = out.queue[:end]
}

// WriteFrame writes a frame without compression. Only some formats support this. The function does not change the order of the frames.
//
// Parameters:
//   - stream: the position of the stream.
//   - f: the frame. Its time must be in the time base of the stream.
func (out *Output) WriteFrame(stream int, f *avutil.Frame) error {
	m, ok := out.muxer.(FrameMuxer)
	if !ok {
		return fmt.Errorf("format %s does not support frames without compression", out.Format.Name)
	}
	s := out.Streams[stream]
	if err := out.completeTimes(s, &avcodec.Packet{Stream: stream, PTS: f.PTS, DTS: f.PTS, Duration: f.Duration}); err != nil {
		return err
	}
	if err := m.WriteFrame(stream, f); err != nil {
		return err
	}
	s.Frames++
	return out.flushIfNecessary()
}

// mux corrects the times of a packet and gives it to the muxer.
//
// Parameters:
//   - p: the packet.
func (out *Output) mux(p *avcodec.Packet) error {
	s := out.Streams[p.Stream]
	if out.TimeOffset != 0 {
		p.Shift(avutil.RescaleTime(out.TimeOffset, avutil.Microseconds, s.TimeBase))
	}
	if out.Avoid != AvoidNothing {
		out.avoidNegative(s, p)
	}
	if err := out.muxer.WritePacket(p); err != nil {
		return err
	}
	s.Frames++
	return out.flushIfNecessary()
}

// avoidTime returns the time of a packet that must not be negative.
//
// Parameters:
//   - p: the packet.
func (out *Output) avoidTime(p *avcodec.Packet) int64 {
	if out.AvoidByPTS {
		return p.PTS
	}
	return p.DTS
}

// avoidNegative changes the times of a packet to prevent negative times. The first packet selects the change for all streams.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (out *Output) avoidNegative(s *Stream, p *avcodec.Packet) {
	if !out.shifted {
		lowest, base := out.avoidTime(p), s.TimeBase
		if lowest == avutil.NoTimestamp {
			return
		}
		lowest -= s.write.lowest
		// The packets that wait can have a lower time.
		for _, waiting := range out.queue {
			other, time := out.Streams[waiting.Stream], out.avoidTime(waiting.Packet)
			if time == avutil.NoTimestamp {
				continue
			}
			time += avutil.RescaleTime(out.TimeOffset, avutil.Microseconds, other.TimeBase) - other.write.lowest
			if avutil.CompareTimes(time, other.TimeBase, lowest, base) < 0 {
				lowest, base = time, other.TimeBase
			}
		}
		if lowest < 0 || lowest > 0 && out.Avoid == AvoidNonZero {
			for _, other := range out.Streams {
				other.write.offset = avutil.RescaleTimeRounded(-lowest, base, other.TimeBase, avutil.RoundUp)
			}
		}
		out.shifted = true
	}
	p.Shift(s.write.offset)
	if time := out.avoidTime(p); time != avutil.NoTimestamp && time < s.write.lowest {
		out.Warn(fmt.Sprintf("failed to avoid negative time %d in stream %d. Try -avoid_negative_ts 1 or "+
			"-max_interleave_delta 0 as a possible workaround.", time, s.Index))
	}
}

// FlushPackets writes the data that the muxer keeps to the file.
func (out *Output) FlushPackets() error {
	if flusher, ok := out.muxer.(PacketFlusher); ok {
		if err := flusher.FlushPackets(); err != nil {
			return err
		}
	}
	return out.Writer.Flush()
}

// Close completes the file and closes it. If WriteHeader was not successful, it only closes the file.
func (out *Output) Close() error { return errors.Join(out.Finish(), out.Writer.Close()) }

// Finish completes the file, but does not close it. If WriteHeader was not successful, it does nothing.
func (out *Output) Finish() error {
	var err error
	if out.muxer != nil {
		for _, s := range out.Streams {
			if s.write.filter != nil {
				err = cmp.Or(err, out.filter(s, nil))
			}
		}
		for trimmed := false; err == nil && len(out.queue) > 0; {
			if !trimmed && !out.canWrite() {
				out.removeUnits()
				trimmed = true
				continue
			}
			err = out.writeQueued()
		}
		err = errors.Join(err, out.muxer.WriteTrailer())
	}
	for _, p := range out.queue {
		p.Release()
	}
	out.queue = nil
	return err
}

// RawMuxer writes only the data of the packets. Formats without a header use it. Other muxers can embed it
// and replace some of its methods.
type RawMuxer struct{ Out *Output }

// NewRawMuxer is the New function of a [MuxerDescriptor] for a format without a header.
func NewRawMuxer(out *Output, _ *avutil.Options) (Muxer, error) { return &RawMuxer{out}, nil }

// WriteHeader does nothing.
func (m *RawMuxer) WriteHeader() error { return nil }

// WritePacket writes the data of a packet.
func (m *RawMuxer) WritePacket(p *avcodec.Packet) error {
	m.Out.Writer.Write(p.Data)
	return nil
}

// WriteTrailer does nothing.
func (m *RawMuxer) WriteTrailer() error { return nil }

// creationKey is the name of the creation time in the metadata.
const creationKey = "creation_time"

// CreationTime returns the creation time from the metadata. The second result is false if there is no correct time.
func (out *Output) CreationTime() (time.Time, bool) {
	text, found := out.Metadata.Get(creationKey)
	if !found {
		return time.Time{}, false
	}
	date, err := avutil.ParseDate(text)
	if err != nil {
		out.Warn("Failed to parse " + creationKey + " " + text)
	}
	return date, err == nil
}

// NormalizeCreationTime changes the creation time in the metadata to the usual form with the time zone UTC.
func (out *Output) NormalizeCreationTime() {
	if date, found := out.CreationTime(); found {
		out.Metadata.Set(creationKey, avutil.FormatDate(date))
	}
}
