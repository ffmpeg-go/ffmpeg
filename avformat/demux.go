// Conversion of the packets of a demuxer to frames with correct times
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

// Ported to Go from libavformat/demux.c and libavformat/demux_utils.c in FFmpeg 9.1.

package avformat

import (
	"errors"
	"fmt"
	"io"
	"iter"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// relativeBase is the first time of a stream while its real start is not known. Such times are relative to the start.
const relativeBase = math.MaxInt64 - 1<<48

// isRelative tells if a time is relative to a start that is not known.
//
// Parameters:
//   - time: the time.
func isRelative(time int64) bool { return time > relativeBase-1<<48 }

// absoluteTime removes the base of relative times.
//
// Parameters:
//   - time: the time. It can be relative or not.
func absoluteTime(time int64) int64 {
	if isRelative(time) {
		return time - relativeBase
	}
	return time
}

// maxReorder is the largest number of frames that a decoder can keep to put the frames in the correct order.
const maxReorder = 16

// wrapMode tells how to correct times that started at zero again.
type wrapMode int

const (
	wrapIgnore   wrapMode = iota
	wrapAdd               // Add the range to the times before the reference.
	wrapSubtract          // Subtract the range from the times after the reference.
)

// wrapState is the information to correct times that started at zero again.
type wrapState struct {
	reference int64 // Or avutil.NoTimestamp.
	mode      wrapMode
}

// probeState tells if the program must find the codec of a stream from its data.
type probeState int

const (
	probeDone probeState = -1
	probeOff  probeState = 0 // Larger values are the smallest score that is sufficient.
)

// readState is the part of a [Stream] that only the input needs.
type readState struct {
	// codec is a copy of the parameters that the parser and the decoder can change. It is AVCodecContext in FFmpeg.
	codec       avcodec.Parameters
	codecReady  bool // The parameters are in codec.
	codecStale  bool // The demuxer changed the parameters after the header.
	parser      *avcodec.Parser
	lastParser  *avcodec.Parser // It is equal to parser, but it stays after the end of the stream.
	extra       packetExtra     // The side data for the next packet of the parser.
	noParser    bool            // There is no parser for the codec.
	describer   *avcodec.Parser // It finds the properties of a stream without a parser and without a decoder.
	info        *streamInfo
	hasPackets  bool                    // The demuxer found a packet of the stream.
	infoPackets int                     // The number of packets that the search for the stream information read.
	decoded     int                     // The number of frames that the search for the stream information decoded.
	described   int                     // The number of packets from which a decoder would make a frame.
	extractor   avcodec.BitstreamFilter // It finds the extradata in the packets. Nil if it is not necessary.

	probe        probeState
	probePackets int    // The number of packets that the program can still use to find the codec.
	probeData    []byte // The data from these packets.

	wrap     wrapState
	first    int64 // The first decoding time, or avutil.NoTimestamp.
	next     int64 // The decoding time of the next packet. It can be relative.
	lastPTS  int64 // The presentation time of the last frame that is not bidirectional.
	lastLong int64 // The duration of that frame.

	filled bool // The durations of the first packets are complete.

	// These fields calculate decoding times from presentation times.
	reorder       [maxReorder + 1]int64
	reorderErrors [maxReorder + 1]int64
	reorderCounts [maxReorder + 1]uint8

	// These fields find streams that have the same value for the decoding time and the presentation time by mistake.
	lastOrder           int64
	ordered, misordered uint8

	skip      int // The number of samples to remove from the start of the next packet.
	startSkip int // The number of samples to remove from the packet at the time zero.
	// The samples between these numbers are not a part of the audio. Zero has no effect.
	firstDiscard, lastDiscard int64

	skipToKey bool // Discard all packets before the next key frame.

	displayAspect avutil.Rational
}

// packetExtra is the information that a parser moves from the first packet with data of a frame to the full frame.
type packetExtra struct {
	sideData           avcodec.SideDataList
	skipStart, skipEnd int
}

// present tells if there is information.
func (e *packetExtra) present() bool {
	return len(e.sideData) > 0 || e.skipStart != 0 || e.skipEnd != 0
}

// newReadState returns the state of a stream before its first packet.
func newReadState() readState {
	r := readState{
		wrap: wrapState{reference: avutil.NoTimestamp}, first: avutil.NoTimestamp, next: relativeBase,
		lastPTS: avutil.NoTimestamp, lastOrder: avutil.NoTimestamp, codecStale: true,
	}
	r.clearReorder()
	return r
}

// clearReorder removes the times of earlier packets.
func (r *readState) clearReorder() {
	for i := range r.reorder {
		r.reorder[i] = avutil.NoTimestamp
	}
}

// ProbeCodec asks the program to find the codec from the data of the stream.
//
// Parameters:
//   - score: the smallest probe score that is sufficient to replace the present codec.
func (s *Stream) ProbeCodec(score int) { s.read.probe = probeState(score) }

// LimitProbe sets the largest number of packets that the program can use to find the codec. It does not increase the number.
//
// Parameters:
//   - packets: the number of packets.
func (s *Stream) LimitProbe(packets int) { s.read.probePackets = min(s.read.probePackets, packets) }

// Probing tells if the program still examines the data of the stream to find its codec.
func (s *Stream) Probing() bool { return s.read.probe > 0 }

// ProbeScore returns the value of [Stream.ProbeCodec]. It is negative after the program completed the examination.
func (s *Stream) ProbeScore() int { return int(s.read.probe) }

// CanProbe tells if the program can still examine packets to find the codec.
func (s *Stream) CanProbe() bool { return s.read.probePackets > 0 }

// ShareClock tells the program that two streams have the same clock. Thus the times of both streams start at zero again
// together.
//
// Parameters:
//   - other: the stream with the times that are known.
func (s *Stream) ShareClock(other *Stream) { s.read.wrap = other.read.wrap }

// HasParser tells if a parser divides the data of the stream into packets.
func (s *Stream) HasParser() bool { return s.read.parser != nil }

// Changed tells the program that the demuxer changed the parameters after the header.
func (s *Stream) Changed() { s.read.codecStale = true }

// IsChanged tells if the demuxer changed the parameters after the program used them. It is also true before the first use.
func (s *Stream) IsChanged() bool { return s.read.codecStale }

// SkipSamples removes samples from the start of the next packet.
//
// Parameters:
//   - count: the number of samples.
func (s *Stream) SkipSamples(count int) { s.read.skip = count }

// TrimSamples removes samples that are not a part of the audio.
//
// Parameters:
//   - start: the number of samples to remove at the time zero.
//   - first, last: the limits of the samples to remove at the end. If last is zero, all samples stay.
func (s *Stream) TrimSamples(start int, first, last int64) {
	s.read.startSkip, s.read.firstDiscard, s.read.lastDiscard = start, first, last
}

// TrimEnd removes samples at the end. It has no effect on the limits that [Stream.TrimSamples] set.
//
// Parameters:
//   - first, last: the limits of the samples to remove.
func (s *Stream) TrimEnd(first, last int64) {
	if s.read.firstDiscard == 0 {
		s.read.firstDiscard = first
	}
	if s.read.lastDiscard == 0 {
		s.read.lastDiscard = last
	}
}

// SetDisplayAspect sets the shape of the full image. The program calculates the shape of a pixel from it.
//
// Parameters:
//   - aspect: the width of the image divided by its height.
func (s *Stream) SetDisplayAspect(aspect avutil.Rational) { s.read.displayAspect = aspect }

// FirstTime returns the first decoding time of the stream, or avutil.NoTimestamp.
func (s *Stream) FirstTime() int64 { return s.read.first }

// DropToKey tells the program to discard the packets of the stream until the next key frame.
//
// Parameters:
//   - drop: true to discard the packets.
func (s *Stream) DropToKey(drop bool) { s.read.skipToKey = drop }

// DropsToKey tells if the program discards the packets of the stream until the next key frame.
func (s *Stream) DropsToKey() bool { return s.read.skipToKey }

// unwrap corrects a time that started at zero again.
//
// Parameters:
//   - time: the time.
func (s *Stream) unwrap(time int64) int64 {
	w := s.read.wrap
	if w.mode == wrapIgnore || s.WrapBits >= 64 || w.reference == avutil.NoTimestamp || time == avutil.NoTimestamp {
		return time
	}
	switch {
	case w.mode == wrapAdd && time < w.reference:
		return time + 1<<s.WrapBits
	case w.mode == wrapSubtract && time >= w.reference:
		return time - 1<<s.WrapBits
	}
	return time
}

// setWrapReference selects the method to correct times that start at zero again, from the first packet.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
//
// The result is false if the method is already known.
func (in *Input) setWrapReference(s *Stream, p *avcodec.Packet) bool {
	first := p.DTS
	if first == avutil.NoTimestamp {
		first = p.PTS
	}
	if s.read.wrap.reference != avutil.NoTimestamp || s.WrapBits >= 63 || first == avutil.NoTimestamp || !in.options.correctOverflow {
		return false
	}
	limit := int64(1) << s.WrapBits
	first &= limit - 1
	// The reference is one minute before the first time.
	minute := avutil.Rescale(60, int64(s.TimeBase.Den), int64(s.TimeBase.Num), avutil.RoundNearest)
	w := wrapState{reference: first - minute, mode: wrapSubtract}
	if first < limit-limit>>3 || first < limit-minute {
		w.mode = wrapAdd
	}

	programs := in.ProgramsWith(s.Index)
	if len(programs) == 0 {
		usual := in.Streams[in.defaultStream()]
		if usual.read.wrap.reference != avutil.NoTimestamp {
			s.read.wrap = usual.read.wrap
			return true
		}
		for i, other := range in.Streams {
			if len(in.ProgramsWith(i)) == 0 {
				other.read.wrap = w
			}
		}
		return true
	}
	for _, program := range programs {
		if program.wrap.reference != avutil.NoTimestamp {
			w = program.wrap
			break
		}
	}
	for _, program := range programs {
		if program.wrap.reference != w.reference {
			for _, i := range program.Streams {
				in.Streams[i].read.wrap = w
			}
			program.wrap = w
		}
	}
	return true
}

// correctTimes corrects the times of a packet from the demuxer.
//
// Parameters:
//   - s: the stream of the packet.
//   - p: the packet.
func (in *Input) correctTimes(s *Stream, p *avcodec.Packet) {
	if in.setWrapReference(s, p) && s.read.wrap.mode == wrapSubtract {
		for _, t := range []*int64{&s.read.first, &s.Start, &s.read.next} {
			if !isRelative(*t) {
				*t = s.unwrap(*t)
			}
		}
	}
	p.DTS, p.PTS = s.unwrap(p.DTS), s.unwrap(p.PTS)
	if in.options.wallClock {
		p.PTS = avutil.RescaleTime(in.now(), avutil.Microseconds, s.TimeBase)
		p.DTS = p.PTS
	}
}

// HasTimes tells if the times of the packets are from the file or from the clock. If not, they are only an estimate.
func (in *Input) HasTimes() bool { return in.options.wallClock || !in.Format.NoTimestamps }

// probedCodecs gives the codec for the names of the demuxers of elementary streams.
var probedCodecs = map[string]avcodec.ID{
	"aac": avcodec.AAC, "ac3": avcodec.AC3, "aptx": "aptx", "av1": avcodec.AV1, "dts": avcodec.DTS,
	"dvbsub": "dvb_subtitle", "dvbtxt": "dvb_teletext", "eac3": avcodec.EAC3, "h264": avcodec.H264, "hevc": avcodec.HEVC,
	"loas": "aac_latm", "m4v": avcodec.MPEG4, "mjpeg_2000": "jpeg2000", "mp3": avcodec.MP3, "mpegvideo": avcodec.MPEG2Video,
	"truehd": avcodec.TrueHD, "evc": "evc", "vvc": avcodec.VVC,
}

// probeCodec examines the data of a stream to find its codec.
//
// Parameters:
//   - s: the stream.
//   - p: the next packet of the stream, or nil if there is no more data for the examination.
func (in *Input) probeCodec(s *Stream, p *avcodec.Packet) {
	r := &s.read
	if r.probe <= 0 {
		return
	}
	r.probePackets--
	before := len(r.probeData)
	if p != nil {
		r.probeData = append(r.probeData, p.Data...)
	} else {
		r.probePackets = 0
		if before == 0 {
			in.Warn(fmt.Sprintf("nothing to probe for stream %d", s.Index))
		}
	}
	last := in.rawSize >= in.options.probeSize || r.probePackets <= 0
	// Examine the data again each time its size doubles.
	if !last && bits.Len(uint(len(r.probeData))) == bits.Len(uint(before)) {
		return
	}
	score := in.codecFromData(s)
	if s.ID != avcodec.None && score > ProbeScoreStreamRetry || last {
		r.probeData, r.probe = nil, probeDone
		if s.ID == avcodec.None {
			in.Warn(fmt.Sprintf("probed stream %d failed", s.Index))
		}
	}
}

// codecFromData sets the codec of a stream from the data that the stream has.
//
// Parameters:
//   - s: the stream.
//
// The result is the probe score, or zero if the codec is not known.
func (in *Input) codecFromData(s *Stream) int {
	d, score, _ := probe("", "", s.read.probeData)
	if d == nil {
		return 0
	}
	id, known := probedCodecs[d.Name]
	if !known {
		return 0
	}
	kind := id.Info().Type
	if kind != avcodec.Audio && s.SampleRate != 0 || int(s.read.probe) > score && s.ID != id {
		return 0
	}
	s.ID, s.Type = id, kind
	s.Changed()
	return score
}

// ErrAgain is the error of a demuxer that read data, but found no packet. The program then calls the demuxer again.
var ErrAgain = errors.New("no packet yet")

// addRaw examines a new packet from the demuxer.
//
// Parameters:
//   - p: the packet.
//   - direct: true if the caller can use the packet immediately. If not, the function always puts it in the queue.
//
// The result is true if the function did not move the packet to the queue.
func (in *Input) addRaw(p *avcodec.Packet, direct bool) bool {
	if p.Corrupt {
		in.Warn(fmt.Sprintf("Packet corrupt (stream = %d, dts = %d).", p.Stream, p.DTS))
		if in.Flags&FlagDiscardCorrupt != 0 {
			p.Release()
			return false
		}
	}
	s := in.Streams[p.Stream]
	in.correctTimes(s, p)
	if s.read.probe <= 0 && direct && len(in.raw) == 0 {
		return true
	}
	own := p.Take()
	in.raw = append(in.raw, own)
	in.rawSize += len(own.Data)
	in.probeCodec(s, own)
	return false
}

// QueuePacket adds a packet that the program must return before the next packet of the demuxer.
//
// Parameters:
//   - p: the packet. The function moves its contents.
func (in *Input) QueuePacket(p *avcodec.Packet) { in.addRaw(p, false) }

// readRaw gets the next packet of the demuxer. It keeps the packets of a stream until the codec is known.
//
// Parameters:
//   - p: the packet. It must be empty.
func (in *Input) readRaw(p *avcodec.Packet) error {
	for {
		waiting := len(in.raw) > 0
		if waiting {
			s := in.Streams[in.raw[0].Stream]
			if in.rawSize >= in.options.probeSize {
				in.probeCodec(s, nil)
			}
			if s.read.probe <= 0 {
				*p, in.raw = *in.raw[0], in.raw[1:]
				in.rawSize -= len(p.Data)
				return nil
			}
		}
		*p = avcodec.Packet{PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: -1}
		if err := in.demuxer.ReadPacket(p); err != nil {
			p.Release()
			if err == ErrAgain {
				continue
			}
			if !waiting {
				return err
			}
			for _, s := range in.Streams {
				in.probeCodec(s, nil)
			}
			continue
		}
		if in.fault != nil {
			p.Release()
			return in.fault
		}
		if in.addRaw(p, true) {
			return nil
		}
	}
}

// queued returns the packets of a stream that wait for the caller, in their order.
//
// Parameters:
//   - stream: the position of the stream.
func (in *Input) queued(stream int) iter.Seq[*avcodec.Packet] {
	return func(yield func(*avcodec.Packet) bool) {
		for _, queue := range [][]*avcodec.Packet{in.ahead, in.parsed} {
			for _, p := range queue {
				if p.Stream == stream && !yield(p) {
					return
				}
			}
		}
	}
}

// frameLength returns the duration of a packet in seconds. The numerator is zero if the duration is not known.
//
// Parameters:
//   - s: the stream.
//   - parser: the parser of the stream, or nil.
//   - size: the number of bytes in the packet.
func (in *Input) frameLength(s *Stream, parser *avcodec.Parser, size int) avutil.Rational {
	codecRate := s.read.codec.FrameRate
	switch s.Type {
	case avcodec.Video:
		switch {
		case s.BaseRate.Num != 0 && (parser == nil || codecRate.Num == 0):
			return s.BaseRate.Inverse()
		case in.Format.NoTimestamps && codecRate.Num == 0 && s.AverageRate.Num != 0 && s.AverageRate.Den != 0:
			return s.AverageRate.Inverse()
		case int64(s.TimeBase.Num)*1000 > int64(s.TimeBase.Den):
			return s.TimeBase
		case int64(codecRate.Den)*1000 > int64(codecRate.Num):
			fields := s.read.codec.ID.Has(avcodec.Fields)
			if fields && parser == nil {
				return avutil.Rational{} // Only a parser can find the number of fields in the packet.
			}
			length, ticks := avutil.Rational{}, int64(1)
			if fields {
				ticks = 2
			}
			length, _ = avutil.Reduce(int64(codecRate.Den), int64(codecRate.Num)*ticks, math.MaxInt32)
			if parser != nil && parser.RepeatPict != 0 {
				length, _ = avutil.Reduce(int64(length.Num)*int64(1+parser.RepeatPict), int64(length.Den), math.MaxInt32)
			}
			return length
		}
	case avcodec.Audio:
		format := &s.Parameters
		if s.read.codecReady {
			format = &s.read.codec
		}
		if samples := format.SamplesIn(size); samples > 0 && format.SampleRate > 0 {
			return avutil.Rational{Num: int(samples), Den: format.SampleRate}
		}
	}
	return avutil.Rational{}
}

// delayKnown tells if the number of frames that a decoder keeps is reliable.
func (s *Stream) delayKnown() bool {
	r := &s.read
	if s.ID != avcodec.H264 || r.info == nil {
		return true
	}
	if r.info.delayExact {
		return true
	}
	switch delay := r.codec.VideoDelay; {
	case delay < 3:
		return r.decoded >= 7
	case delay < 4:
		return r.decoded >= 18
	}
	return r.decoded >= 20
}

// ordersFreely tells if the order of the frames of a codec can be so complex that the program cannot calculate it from
// the types of the pictures.
//
// Parameters:
//   - id: the codec.
func ordersFreely(id avcodec.ID) bool {
	return id == avcodec.H264 || id == avcodec.HEVC || id == avcodec.VVC
}

// insertTime puts a presentation time into a sorted window.
//
// Parameters:
//   - window: the times of the frames in the decoder.
//   - time: the new time.
//   - delay: the number of frames that the decoder keeps.
func insertTime(window *[maxReorder + 1]int64, time int64, delay int) {
	window[0] = time
	for i := 0; i < delay && window[i] > window[i+1]; i++ {
		window[i], window[i+1] = window[i+1], window[i]
	}
}

// decodingTime selects the decoding time of a packet from the presentation times of the last packets.
//
// Parameters:
//   - window: the sorted times.
//   - dts: the time from the file, or avutil.NoTimestamp.
func (s *Stream) decodingTime(window *[maxReorder + 1]int64, dts int64) int64 {
	r := &s.read
	if ordersFreely(s.ID) {
		delay := r.codec.VideoDelay
		if dts == avutil.NoTimestamp {
			// Use the position in the window that was the best for the earlier packets.
			best := int64(math.MaxInt64)
			for i := range delay {
				if count := int64(r.reorderCounts[i]); count > 0 && r.reorderErrors[i]/count < best {
					best, dts = r.reorderErrors[i]/count, window[i]
				}
			}
		} else {
			for i := range delay {
				if window[i] == avutil.NoTimestamp {
					continue
				}
				difference := uint64(max(window[i], dts)) - uint64(min(window[i], dts))
				if difference > uint64(math.MaxInt64-r.reorderErrors[i]) {
					r.reorderErrors[i] = math.MaxInt64
				} else {
					r.reorderErrors[i] += int64(difference)
				}
				if r.reorderCounts[i]++; r.reorderCounts[i] > 250 {
					r.reorderErrors[i] >>= 1
					r.reorderCounts[i] >>= 1
				}
			}
		}
	}
	if dts == avutil.NoTimestamp {
		return window[0]
	}
	return dts
}

// reorderQueued calculates the decoding times of the packets that wait, from their presentation times.
//
// Parameters:
//   - s: the stream.
func (in *Input) reorderQueued(s *Stream) {
	delay := s.read.codec.VideoDelay
	if delay > maxReorder {
		return
	}
	var window [maxReorder + 1]int64
	for i := range window {
		window[i] = avutil.NoTimestamp
	}
	for p := range in.queued(s.Index) {
		if p.PTS != avutil.NoTimestamp {
			insertTime(&window, p.PTS, delay)
			p.DTS = s.decodingTime(&window, p.DTS)
		}
	}
}

// setStart sets the start time of a stream.
//
// Parameters:
//   - time: the presentation time of the first packet.
func (s *Stream) setStart(time int64) {
	s.Start = time
	if s.Type == avcodec.Audio && s.SampleRate > 0 && time != avutil.NoTimestamp {
		skip := avutil.RescaleTime(int64(s.read.skip), avutil.Rational{Num: 1, Den: s.SampleRate}, s.TimeBase)
		s.Start = avutil.AddSaturated(time, skip)
	}
}

// fixRelative corrects the relative times of the packets that wait, after the first real time is known.
//
// Parameters:
//   - s: the stream.
//   - dts, pts: the times of the packet.
//   - p: the packet. It is not in a queue yet.
func (in *Input) fixRelative(s *Stream, dts, pts int64, p *avcodec.Packet) {
	r := &s.read
	if r.first != avutil.NoTimestamp || dts == avutil.NoTimestamp || r.next == avutil.NoTimestamp ||
		r.next < math.MinInt32+relativeBase || dts < math.MinInt32+(r.next-relativeBase) || isRelative(dts) {
		return
	}
	r.first = dts - (r.next - relativeBase)
	r.next = dts
	shift := r.first - relativeBase
	if isRelative(pts) {
		pts += shift
	}
	for waiting := range in.queued(s.Index) {
		if isRelative(waiting.PTS) {
			waiting.PTS += shift
		}
		if isRelative(waiting.DTS) {
			waiting.DTS += shift
		}
		if s.Start == avutil.NoTimestamp && waiting.PTS != avutil.NoTimestamp {
			s.setStart(waiting.PTS)
		}
	}
	if s.delayKnown() {
		in.reorderQueued(s)
	}
	if s.Start == avutil.NoTimestamp && (s.Type == avcodec.Audio || !p.Discard) {
		s.setStart(pts)
	}
}

// fillDurations gives the packets that wait a duration, after the first duration is known.
//
// Parameters:
//   - s: the stream.
//   - duration: the duration.
func (in *Input) fillDurations(s *Stream, duration int64) {
	r := &s.read
	next := int64(relativeBase)
	if r.first != avutil.NoTimestamp {
		if r.filled {
			return
		}
		r.filled = true
		next = r.first
		var known *avcodec.Packet
		for p := range in.queued(s.Index) {
			if p.PTS != p.DTS || p.DTS != avutil.NoTimestamp || p.Duration != 0 {
				known = p
				break
			}
			next -= duration
		}
		if known == nil || known.DTS != r.first {
			return
		}
		r.first = next
	} else if r.next != relativeBase {
		return
	}
	for p := range in.queued(s.Index) {
		usable := (p.PTS == p.DTS || p.PTS == avutil.NoTimestamp) &&
			(p.DTS == avutil.NoTimestamp || p.DTS == r.first || p.DTS == relativeBase) &&
			p.Duration == 0 && next <= math.MaxInt64-duration
		if !usable {
			return
		}
		p.DTS = next
		if r.codec.VideoDelay == 0 {
			p.PTS = next
		}
		p.Duration = duration
		next += duration
	}
	r.next = next
}

// checkOrder removes the decoding time of video packets if the stream has only presentation times.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (in *Input) checkOrder(s *Stream, p *avcodec.Packet) {
	r := &s.read
	if s.Type != avcodec.Video || p.DTS == avutil.NoTimestamp {
		return
	}
	if p.DTS == p.PTS && r.lastOrder != avutil.NoTimestamp {
		if r.lastOrder <= p.DTS {
			r.ordered++
		} else {
			if r.misordered == 0 {
				in.Warn(fmt.Sprintf("DTS %d < %d out of order", p.DTS, r.lastOrder))
			}
			r.misordered++
		}
		if int(r.ordered)+int(r.misordered) > 250 {
			r.ordered >>= 1
			r.misordered >>= 1
		}
	}
	r.lastOrder = p.DTS
	if int(r.ordered) < 8*int(r.misordered) && p.DTS == p.PTS {
		p.DTS = avutil.NoTimestamp
	}
}

// completeTimes calculates the times and the duration that a packet does not have.
//
// Parameters:
//   - s: the stream.
//   - parser: the parser that made the packet, or nil.
//   - p: the packet.
//   - nextDTS, nextPTS: the times of the demuxer packet in which the parser found the end of the frame.
func (in *Input) completeTimes(s *Stream, parser *avcodec.Parser, p *avcodec.Packet, nextDTS, nextPTS int64) {
	if in.Flags&FlagNoFill != 0 {
		return
	}
	r := &s.read
	in.checkOrder(s, p)
	if in.Flags&FlagIgnoreDTS != 0 && p.PTS != avutil.NoTimestamp {
		p.DTS = avutil.NoTimestamp
	}
	if parser != nil && parser.Picture == avutil.PictureB && r.codec.VideoDelay == 0 {
		r.codec.VideoDelay = 1
	}
	delay := r.codec.VideoDelay
	delayed := delay > 0 && parser != nil && parser.Picture != avutil.PictureB

	// One of the times can start at zero again before the other.
	if p.PTS != avutil.NoTimestamp && p.DTS != avutil.NoTimestamp && s.WrapBits < 63 {
		half := int64(1) << (s.WrapBits - 1)
		if p.DTS > math.MinInt64+2*half && p.DTS-half > p.PTS {
			if isRelative(r.next) || p.DTS-half > r.next {
				p.DTS -= 2 * half
			} else {
				p.PTS += 2 * half
			}
		}
	}

	// Some MPEG files have only presentation times, and the demuxer gives the same value for the two times.
	if delay == 1 && p.DTS == p.PTS && p.DTS != avutil.NoTimestamp && delayed && !in.Format.TrustTimes {
		p.DTS = avutil.NoTimestamp
	}

	length := avutil.Rational{Num: 0, Den: 1}
	if p.Duration > 0 {
		// As in FFmpeg, this calculation uses only the lowest 32 bits of the duration.
		length, _ = avutil.Reduce(int64(int32(p.Duration))*int64(s.TimeBase.Num), int64(s.TimeBase.Den), math.MaxInt32)
	} else if l := in.frameLength(s, parser, len(p.Data)); l.Num != 0 && l.Den != 0 {
		length = l
		p.Duration = avutil.Rescale(1, int64(l.Num)*int64(s.TimeBase.Den), int64(l.Den)*int64(s.TimeBase.Num), avutil.RoundDown)
	}
	if p.Duration > 0 && len(in.ahead)+len(in.parsed) > 0 {
		in.fillDurations(s, p.Duration)
	}

	if parser != nil && s.Parsing == ParseTimestamps && len(p.Data) > 0 {
		offset := avutil.Rescale(parser.Offset, p.Duration, int64(len(p.Data)), avutil.RoundNearest)
		if p.PTS != avutil.NoTimestamp {
			p.PTS += offset
		}
		if p.DTS != avutil.NoTimestamp {
			p.DTS += offset
		}
	}
	if p.DTS != avutil.NoTimestamp && p.PTS != avutil.NoTimestamp && p.PTS > p.DTS {
		delayed = true
	}

	free := ordersFreely(s.ID)
	if (delay == 0 || delay == 1 && parser != nil) && !free && s.ID != "imm6" {
		if delayed {
			in.interpolateDelayed(s, p, nextDTS, nextPTS)
		} else if p.PTS != avutil.NoTimestamp || p.DTS != avutil.NoTimestamp || p.Duration > 0 {
			// The two times are the same.
			if p.PTS == avutil.NoTimestamp {
				p.PTS = p.DTS
			}
			in.fixRelative(s, p.PTS, p.PTS, p)
			if p.PTS == avutil.NoTimestamp {
				p.PTS = r.next
			}
			if p.DTS = p.PTS; p.PTS != avutil.NoTimestamp && length.Num >= 0 {
				r.next = avutil.AddTime(p.PTS, s.TimeBase, length)
			}
		}
	}

	if p.PTS != avutil.NoTimestamp && delay <= maxReorder {
		insertTime(&r.reorder, p.PTS, delay)
		if s.delayKnown() {
			p.DTS = s.decodingTime(&r.reorder, p.DTS)
		}
	}
	if free || s.ID == "imm6" {
		in.fixRelative(s, p.DTS, p.PTS, p)
	}
	r.next = max(r.next, p.DTS)
	if s.Type == avcodec.Data || s.ID.IsIntraOnly() {
		p.Key = true
	}
}

// interpolateDelayed calculates the times of a frame that the decoder does not show immediately.
//
// Parameters: refer to completeTimes.
func (in *Input) interpolateDelayed(s *Stream, p *avcodec.Packet, nextDTS, nextPTS int64) {
	r := &s.read
	if p.DTS == avutil.NoTimestamp {
		p.DTS = r.lastPTS
	}
	in.fixRelative(s, p.DTS, p.PTS, p)
	if p.DTS == avutil.NoTimestamp {
		p.DTS = r.next
	}
	// The decoding time increases by the duration of the frame that is shown at this time.
	short := p.Duration >= 0 && p.Duration <= math.MaxInt32
	if r.lastLong == 0 && short {
		r.lastLong = p.Duration
	}
	if p.DTS != avutil.NoTimestamp {
		r.next = avutil.AddSaturated(p.DTS, r.lastLong)
		if p.PTS == avutil.NoTimestamp && r.lastLong > 0 && uint64(r.next)-uint64(nextDTS)+1 <= 2 &&
			nextDTS != nextPTS && nextPTS != avutil.NoTimestamp {
			p.PTS = nextDTS
		}
	}
	if short {
		r.lastLong = p.Duration
	}
	r.lastPTS = p.PTS
}

// parse finds the frames in a packet of the demuxer and puts them in the queue.
//
// Parameters:
//   - s: the stream.
//   - p: the packet, or nil at the end of the stream. The function releases it.
func (in *Input) parse(s *Stream, p *avcodec.Packet) {
	r := &s.read
	parser := r.parser
	flush := p == nil
	if flush {
		p = &avcodec.Packet{PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: -1}
	}
	defer p.Release()
	if len(p.Data) == 0 && !flush && parser.Complete {
		in.completeTimes(s, parser, p, p.DTS, p.PTS)
		if s.ID == avcodec.Theora { // An empty packet repeats the last image.
			in.parsed = append(in.parsed, p.Take())
			return
		}
	}
	if extradata := p.SideData.Get(avcodec.SideNewExtradata); extradata != nil {
		old := r.codec.Extradata
		r.codec.Extradata = extradata
		defer func() { r.codec.Extradata = old }()
	}
	data, more := p.Data, flush
	for len(data) > 0 || flush && more {
		nextPTS, nextDTS := p.PTS, p.DTS
		parser.TimeBase = s.TimeBase
		frame, used := parser.Parse(&r.codec, data, p.PTS, p.DTS, p.Position)
		p.PTS, p.DTS, p.Position = avutil.NoTimestamp, avutil.NoTimestamp, -1
		shared := len(frame) > 0 && len(data) > 0 && &frame[0] == &p.Data[0] && p.Buffer() != nil
		data = data[min(used, len(data)):]
		if !r.extra.present() {
			r.extra = packetExtra{p.SideData, p.SkipStart, p.SkipEnd}
		}
		if more = len(frame) > 0; !more {
			continue
		}
		out := &avcodec.Packet{
			SideData: r.extra.sideData, SkipStart: r.extra.skipStart, SkipEnd: r.extra.skipEnd, Stream: s.Index,
			Discard: p.Discard, Corrupt: p.Corrupt, PTS: parser.PTS, DTS: parser.DTS, Position: parser.Position,
		}
		r.extra = packetExtra{}
		if shared {
			out.SetBuffer(p.Buffer(), frame)
		} else {
			out.Allocate(len(frame))
			copy(out.Data, frame)
		}
		if parser.Complete {
			out.Duration = p.Duration
		}
		switch {
		case s.Type == avcodec.Audio && r.codec.SampleRate > 0 && out.Duration == 0 && parser.Duration > 0:
			out.Duration = avutil.RescaleTimeRounded(int64(parser.Duration), avutil.Rational{Num: 1, Den: r.codec.SampleRate}, s.TimeBase, avutil.RoundDown)
		case s.ID == "gif" && parser.Duration != 0:
			out.Duration = int64(parser.Duration)
		}
		if s.Parsing == ParseRaw {
			out.Position = parser.Frame
		}
		out.Key = parser.Key == avcodec.KeyYes ||
			parser.Key == avcodec.KeyUnknown && (parser.Picture == avutil.PictureI || parser.Picture == avutil.PictureUnknown && p.Key)
		in.completeTimes(s, parser, out, nextDTS, nextPTS)
		in.parsed = append(in.parsed, out)
	}
	if flush {
		r.parser = nil
	}
}

// refreshCodec copies the parameters again after the demuxer changed them.
//
// Parameters:
//   - s: the stream.
//   - restart: true if the parser must start again.
func (in *Input) refreshCodec(s *Stream, restart bool) {
	r := &s.read
	if r.info != nil {
		r.info.closeDecoder()
	}
	if r.parser != nil && (r.codec.ID != s.ID || restart) {
		r.parser = nil
	}
	if r.codec.ID != s.ID {
		r.noParser = false
	}
	r.codec, r.codecStale = s.Parameters, false
}

// openParser makes the parser for a stream, if it needs one.
//
// Parameters:
//   - s: the stream.
func (in *Input) openParser(s *Stream) {
	r := &s.read
	if r.parser != nil || r.noParser || in.Flags&FlagNoParse != 0 {
		return
	}
	r.parser = avcodec.NewParser(s.ID)
	if r.lastParser = r.parser; r.parser == nil {
		r.noParser = true
		return
	}
	switch s.Parsing {
	case ParseHeaders:
		r.parser.Complete = true
	case ParseOnce:
		r.parser.Once = true
	case ParseRaw:
		r.parser.CodecTimes = true
	}
}

// readFrame reads the next frame. Its times can be relative.
//
// Parameters:
//   - p: the packet. It must be empty.
func (in *Input) readFrame(p *avcodec.Packet) error {
	defer in.updateMetadata()
	for len(in.parsed) == 0 {
		if err := in.readRaw(p); err != nil {
			// Get the last frames from the parsers.
			for _, s := range in.Streams {
				if s.read.parser != nil && s.Parsing != ParseNone {
					in.parse(s, nil)
				}
			}
			if len(in.parsed) > 0 {
				break
			}
			if readErr := in.Reader.Err(); err == io.EOF && readErr != nil {
				return readErr
			}
			return err
		}
		s := in.Streams[p.Stream]
		r := &s.read
		r.hasPackets = true
		newExtradata := p.SideData.Has(avcodec.SideNewExtradata)
		if newExtradata || r.codecStale {
			in.refreshCodec(s, newExtradata)
			if len(r.codec.Extradata) == 0 {
				r.extractor = nil
				if err := in.extractExtradata(s, p); err != nil {
					p.Release()
					return err
				}
			}
		}
		if p.PTS != avutil.NoTimestamp && p.DTS != avutil.NoTimestamp && p.PTS < p.DTS {
			in.Warn(fmt.Sprintf("Invalid timestamps stream=%d, pts=%d, dts=%d, size=%d", p.Stream, p.PTS, p.DTS, len(p.Data)))
		}
		if s.Parsing != ParseNone {
			in.openParser(s)
		}
		key := p.Key
		if s.Parsing == ParseNone || r.parser == nil {
			in.completeTimes(s, nil, p, avutil.NoTimestamp, avutil.NoTimestamp)
			in.indexPacket(s, p)
			if r.skipToKey = r.skipToKey && !p.Key; r.skipToKey {
				p.Release()
				continue
			}
			return in.finishFrame(p)
		}
		if s.Discard >= avcodec.DiscardAll {
			p.Release()
		} else {
			in.parse(s, p)
			s.SampleRate, s.BitRate, s.Layout, s.ID = r.codec.SampleRate, r.codec.BitRate, r.codec.Layout, r.codec.ID
		}
		if key {
			r.skipToKey = false
		}
	}
	*p, in.parsed = *in.parsed[0], in.parsed[1:]
	return in.finishFrame(p)
}

// samplesAt converts a time to a number of samples.
//
// Parameters:
//   - time: the time in the time base of the stream.
func (s *Stream) samplesAt(time int64) int64 {
	return avutil.Rescale(time, int64(s.TimeBase.Num)*int64(s.SampleRate), int64(s.TimeBase.Den), avutil.RoundNearest)
}

// finishFrame marks the samples that a decoder must remove.
//
// Parameters:
//   - p: the packet.
func (in *Input) finishFrame(p *avcodec.Packet) error {
	s := in.Streams[p.Stream]
	r := &s.read
	end := int64(0)
	if r.firstDiscard != 0 && p.PTS != avutil.NoTimestamp {
		start := s.samplesAt(absoluteTime(p.PTS))
		duration := max(int64(s.FrameSize), s.samplesAt(p.Duration))
		last := avutil.AddSaturated(start, duration)
		if duration > 0 && last >= r.firstDiscard && start < r.lastDiscard {
			end = min(last-r.firstDiscard, duration)
		}
	}
	if r.startSkip != 0 && (p.PTS == 0 || p.PTS == relativeBase) {
		r.skip = r.startSkip
	}
	if r.skip = max(r.skip, 0); r.skip > 0 || end > 0 {
		p.SkipStart, p.SkipEnd = r.skip, int(end)
		r.skip = 0
	}
	return nil
}

// indexPacket adds a key frame to the index, if the demuxer does not do this.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (in *Input) indexPacket(s *Stream, p *avcodec.Packet) {
	if in.Format.GenericIndex && p.Key && p.DTS != avutil.NoTimestamp {
		s.Entries.reduce(in.options.indexEntries)
		s.AddEntry(IndexEntry{Position: p.Position, Time: p.DTS, Key: true})
	}
}

// ReadPacket reads the next packet. It contains one frame if the program knows the codec.
//
// Parameters:
//   - p: the packet. It must be empty, and the caller must release it.
//
// The error is io.EOF at the end of the file.
func (in *Input) ReadPacket(p *avcodec.Packet) error {
	var err error
	if in.Flags&FlagMakePTS != 0 {
		err = in.readWithPTS(p)
	} else if len(in.ahead) > 0 {
		*p, in.ahead = *in.ahead[0], in.ahead[1:]
	} else {
		err = in.readFrame(p)
	}
	if err != nil {
		return err
	}
	in.indexPacket(in.Streams[p.Stream], p)
	p.PTS, p.DTS = absoluteTime(p.PTS), absoluteTime(p.DTS)
	return nil
}

// compareWrapped compares two times that can start at zero again. The result has the sign of a-b.
//
// Parameters:
//   - a, b: the times.
//   - wrapBits: the number of bits of the times.
func compareWrapped(a, b int64, wrapBits int) int64 {
	modulo := uint64(2) << (wrapBits - 1)
	c := (uint64(a) - uint64(b)) & (modulo - 1)
	if c > modulo>>1 {
		c -= modulo
	}
	return int64(c)
}

// updateMetadata gets the new metadata of the resource, for example the title of a song on an internet radio station.
func (in *Input) updateMetadata() {
	if tagged, ok := in.Reader.resource.(TaggedResource); ok {
		if tags := tagged.TakeMetadata(); tags.Len() > 0 {
			for key, value := range tags.All() {
				in.Metadata.Set(key, value)
			}
			in.MetadataUpdated = true
		}
	}
}

// readWithPTS is ReadPacket for the option genpts. It reads future packets to find a presentation time.
//
// Parameters:
//   - p: the packet.
func (in *Input) readWithPTS(p *avcodec.Packet) error {
	atEnd := false
	for {
		if len(in.ahead) > 0 {
			next := in.ahead[0]
			s := in.Streams[next.Stream]
			if next.DTS != avutil.NoTimestamp {
				last := next.DTS // It is avutil.NoTimestamp after a packet without a decoding time.
				for _, later := range in.ahead {
					if next.PTS != avutil.NoTimestamp {
						break
					}
					if later.Stream != next.Stream || compareWrapped(next.DTS, later.DTS, s.WrapBits) >= 0 {
						continue
					}
					if compareWrapped(later.PTS, later.DTS, s.WrapBits) != 0 {
						next.PTS = later.DTS // The later packet is not a bidirectional frame.
					}
					if last != avutil.NoTimestamp {
						last = later.DTS
					}
				}
				if atEnd && next.PTS == avutil.NoTimestamp && last != avutil.NoTimestamp {
					next.PTS = last + next.Duration
				}
			}
			if atEnd || next.PTS != avutil.NoTimestamp || s.Discard >= avcodec.DiscardAll || next.DTS == avutil.NoTimestamp {
				*p, in.ahead = *next, in.ahead[1:]
				return nil
			}
		}
		var read avcodec.Packet
		if err := in.readFrame(&read); err != nil {
			if len(in.ahead) == 0 {
				return err
			}
			atEnd = true
			continue
		}
		in.ahead = append(in.ahead, &read)
	}
}

// queuePictures puts the attached pictures into the queue, because they come before the other packets.
func (in *Input) queuePictures() {
	for _, s := range in.Streams {
		if !s.Attached() || s.Discard >= avcodec.DiscardAll {
			continue
		}
		if s.Picture == nil || len(s.Picture.Data) == 0 {
			in.Warn(fmt.Sprintf("Attached picture on stream %d has invalid size, ignoring", s.Index))
			continue
		}
		p := s.Picture.Share()
		p.Stream = s.Index
		in.raw = append(in.raw, p)
	}
}

// AddPicture adds a stream that is one picture.
//
// Parameters:
//   - id: the codec.
//   - picture: the encoded picture.
func (in *Input) AddPicture(id avcodec.ID, picture []byte) *Stream {
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: id}, avutil.Rational{Num: 1, Den: 90000})
	s.WrapBits = 33
	s.SetPicture(picture)
	return s
}

// SetPicture makes a stream that is one picture.
//
// Parameters:
//   - picture: the encoded picture.
func (s *Stream) SetPicture(picture []byte) {
	s.Type = avcodec.Video
	s.Disposition |= DispositionAttachedPicture
	s.Picture = &avcodec.Packet{
		Data: picture, PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: -1, Stream: s.Index, Key: true,
	}
}
