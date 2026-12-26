// Bitstream filter trim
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

// Ported to Go from libavcodec/bsf/trim.c in FFmpeg 9.1.

package bsf

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register("trim", []string{
		"start", "start_type", "start_rel", "end", "end_type", "end_rel", "trim_packets", "preroll", "preroll_size",
	}, newTrim)
}

// trimAxis is the property of a packet that the filter compares with a limit.
type trimAxis int

const (
	axisPTS trimAxis = iota
	axisDTS
	axisIndex       // The number of packets that the filter got before this packet.
	axisOutputIndex // The number of packets that the filter sent before this packet.
)

// isTime tells if the axis is a time. Only a time can be inside a packet.
func (a trimAxis) isTime() bool { return a <= axisDTS }

// monotonic returns an axis that does not decrease. The DTS replaces the PTS, because it is never larger.
func (a trimAxis) monotonic() trimAxis {
	if a == axisPTS {
		return axisDTS
	}
	return a
}

// trimType gives the meaning of an option.
type trimType int

const (
	trimPTS trimType = iota
	trimDTS
	trimPacketIndex
	trimMillisecondsPTS
	trimMillisecondsDTS
	trimDuration
	trimDurationMilliseconds
)

// trimTypes describes each [trimType].
var trimTypes = [...]struct {
	axis         trimAxis
	milliseconds bool
	relative     bool
}{
	trimPTS:                  {axis: axisPTS},
	trimDTS:                  {axis: axisDTS},
	trimPacketIndex:          {axis: axisIndex},
	trimMillisecondsPTS:      {axis: axisPTS, milliseconds: true},
	trimMillisecondsDTS:      {axis: axisDTS, milliseconds: true},
	trimDuration:             {axis: axisPTS, relative: true},
	trimDurationMilliseconds: {axis: axisPTS, milliseconds: true, relative: true},
}

// trimLimit is the start or the end of the part to keep.
type trimLimit struct {
	name     string
	active   bool // True if the user set the option.
	axis     trimAxis
	relative bool // True if offset starts at a reference packet.
	offset   int64

	value   int64
	pending bool // True until the filter gets the reference packet. Then value is not complete.
}

// newTrimLimit reads the options for a limit.
//
// Parameters:
//   - options: the options of the filter.
//   - name: the name of the option.
//   - none: the default value, which is not a limit.
//   - types: the names of the types that the option supports.
//   - base: the time base of the stream.
func newTrimLimit(options *avutil.Options, name string, none int, types map[string]trimType, base avutil.Rational) (l trimLimit, err error) {
	value := options.Int(name, none, math.MinInt64, math.MaxInt64)
	t := trimTypes[avutil.Choice(options, name+"_type", trimPTS, types)]
	l = trimLimit{
		name: name, active: value != none, axis: t.axis, relative: options.Bool(name+"_rel", false) || t.relative, offset: int64(value),
	}
	if !l.active {
		return l, nil
	}
	if t.relative && value < 0 {
		return l, fmt.Errorf("the duration in the option %s must not be negative", name)
	}
	if t.milliseconds {
		l.offset = avutil.Rescale(l.offset, int64(base.Den), 1000*int64(base.Num), avutil.RoundNearest)
		if l.offset == avutil.NoTimestamp {
			return l, fmt.Errorf("option %s: %w", name, errTrimRange)
		}
	}
	return l, nil
}

// reset sets the state for the start of a stream.
func (l *trimLimit) reset() { l.value, l.pending = l.offset, l.relative }

// resolve completes a relative limit.
//
// Parameters:
//   - reference: the value for the reference packet.
func (l *trimLimit) resolve(reference int64) error {
	if err := addTime(&l.value, reference); err != nil {
		return err
	}
	l.pending = false
	return nil
}

var errTrimRange = errors.New("the time is too large")

// addTime adds a number to a time. The result is an error if the sum is too large.
//
// Parameters:
//   - time: the time.
//   - delta: the number.
func addTime(time *int64, delta int64) error {
	if delta > 0 && *time > math.MaxInt64-delta || delta < 0 && *time < math.MinInt64-delta {
		return errTrimRange
	}
	*time += delta
	return nil
}

// convertTime converts a time that is not negative to a different time base.
//
// Parameters:
//   - time: the time.
//   - from, to: the time bases.
func convertTime(time int64, from, to avutil.Rational) (int64, error) {
	if time = avutil.RescaleTime(time, from, to); time < 0 {
		return 0, errTrimRange
	}
	return time, nil
}

// trim removes the packets before the start and after the end. It can also remove a part of a packet: for sound, it tells the
// decoder to skip samples; for other streams, it changes the times.
type trim struct {
	format  avcodec.BitstreamFormat // The format of the input.
	samples avutil.Rational         // The duration of one sample.

	start, end  trimLimit
	trimPackets bool
	isAudio     bool // True if the filter skips samples.

	in, out  int64 // The number of packets that the filter got and sent.
	carry    int64 // The number of samples to skip that the removed packets did not have.
	finished bool  // True after the last packet.

	// These packets are necessary to decode the first packet after the start. They begin with a key packet.
	preroll     []*avcodec.Packet
	hasPreroll  bool
	mostPreroll int
	isFull      bool // True if there were too many packets after the last key packet.
}

// newTrim makes the filter trim.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newTrim(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	types := map[string]trimType{
		"pts": trimPTS, "dts": trimDTS, "pkt_index": trimPacketIndex, "msec_pt": trimMillisecondsPTS, "msec_dt": trimMillisecondsDTS,
	}
	f := &trim{format: *format}
	var err error
	if f.start, err = newTrimLimit(options, "start", math.MinInt64, types, format.TimeBase); err != nil {
		return nil, err
	}
	types["dur_ts"], types["dur_t_msec"] = trimDuration, trimDurationMilliseconds
	if f.end, err = newTrimLimit(options, "end", math.MaxInt64, types, format.TimeBase); err != nil {
		return nil, err
	}
	if !f.start.active && !f.end.active {
		return nil, errors.New("the filter needs one of the options start and end")
	}
	if f.end.axis == axisIndex && f.end.relative {
		f.end.axis = axisOutputIndex // The option gives the number of packets in the output.
	}

	f.trimPackets = options.Bool("trim_packets", true)
	if f.trimPackets && format.Type == avcodec.Audio {
		if format.SampleRate <= 0 || format.TimeBase.Num <= 0 || format.TimeBase.Den <= 0 {
			return nil, errors.New("the stream must have a sample rate and a time base")
		}
		f.isAudio, f.samples = true, avutil.Rational{Num: 1, Den: format.SampleRate}
	}
	f.hasPreroll = options.Bool("preroll", false) && f.start.active && format.Type == avcodec.Video
	f.mostPreroll = options.Int("preroll_size", 300, 1, math.MaxInt32)
	f.reset()
	return f, nil
}

// reset sets the state for the start of a stream.
func (f *trim) reset() {
	f.start.reset()
	f.end.reset()
	f.in, f.out, f.carry, f.finished, f.isFull = 0, 0, 0, false, false
	f.clearPreroll()
}

// clearPreroll releases the packets before the start.
func (f *trim) clearPreroll() {
	for _, p := range f.preroll {
		p.Release()
	}
	f.preroll = f.preroll[:0]
}

// Flush implements [avcodec.Flusher].
func (f *trim) Flush() {
	f.finish()
	f.reset()
}

// finish shows a warning if the output has no packets.
func (f *trim) finish() {
	if !f.finished && f.in > 0 && f.out == 0 {
		f.format.Warn("no packet was in range, the output is empty")
	}
	f.finished = true
}

// Filter implements [avcodec.BitstreamFilter].
func (f *trim) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil || f.finished {
		f.finish()
		if p == nil {
			return nil
		}
		return io.EOF
	}
	if f.hasPreroll && p.Key {
		// Only the group of packets around the start is necessary.
		f.clearPreroll()
		f.isFull = false
	}
	err := f.trim(p)
	f.in++
	switch err {
	case nil:
	case avcodec.ErrDropped:
		return nil
	case io.EOF:
		f.finish()
		return err
	default:
		return err
	}
	f.out++
	for _, held := range f.preroll {
		held.Discard = true
		if err := emit(held); err != nil {
			return err
		}
	}
	f.clearPreroll()
	return emit(p)
}

// trim changes one packet. The error is [avcodec.ErrDropped] if no part of the packet is in the range, and [io.EOF] if
// also no later packet can be in the range.
//
// Parameters:
//   - p: the packet.
func (f *trim) trim(p *avcodec.Packet) error {
	head, err := f.trimHead(p)
	switch {
	case err != nil && err != avcodec.ErrDropped:
		return err
	case f.isAudio:
		return f.skipSamples(p, head, err == nil)
	case err == nil:
		return f.shift(p, head)
	case f.hasPreroll:
		f.hold(p)
	}
	return err
}

// axis returns the property of a packet for an axis.
//
// Parameters:
//   - p: the packet.
//   - axis: the axis.
func (f *trim) axis(p *avcodec.Packet, axis trimAxis) int64 {
	switch axis {
	case axisPTS:
		return p.PTS
	case axisDTS:
		return p.DTS
	case axisOutputIndex:
		return f.out
	}
	return f.in
}

// span returns how far a packet reaches after its value on an axis.
//
// Parameters:
//   - p: the packet.
//   - axis: the axis.
func (f *trim) span(p *avcodec.Packet, axis trimAxis) (int64, error) {
	switch {
	case !axis.isTime():
		return 0, nil
	case f.isAudio:
		// The duration can also contain a gap after the samples. Thus do not use it.
		return convertTime(f.format.SamplesIn(len(p.Data)), f.samples, f.format.TimeBase)
	}
	return max(p.Duration, 0), nil
}

// trimHead calculates which part of a packet is before the start. The error is [avcodec.ErrDropped] if this is the full
// packet.
//
// Parameters:
//   - p: the packet.
func (f *trim) trimHead(p *avcodec.Packet) (head int64, err error) {
	if !f.start.active {
		return 0, nil
	}
	v := f.axis(p, f.start.axis)
	if v == avutil.NoTimestamp {
		return 0, avcodec.ErrDropped
	}
	if f.start.pending {
		if err := f.start.resolve(v); err != nil {
			return 0, err
		}
	}
	if v >= f.start.value {
		return 0, nil
	}
	span, err := f.span(p, f.start.axis)
	if err != nil {
		return 0, err
	}
	if !f.trimPackets || avutil.AddSaturated(v, span) <= f.start.value {
		return 0, avcodec.ErrDropped
	}
	return f.start.value - v, nil
}

// trimTail calculates which part of a packet is after the end. Refer to [trim.trim] for the errors.
//
// Parameters:
//   - p: the packet.
//   - head: the part of the packet that is before the start.
func (f *trim) trimTail(p *avcodec.Packet, head int64) (tail int64, err error) {
	if !f.end.active {
		return 0, nil
	}
	if f.end.pending {
		reference := f.axis(p, f.end.axis)
		if reference == avutil.NoTimestamp {
			return 0, avcodec.ErrDropped
		}
		if f.end.axis.isTime() {
			if err := addTime(&reference, head); err != nil {
				return 0, err
			}
		}
		if err := f.end.resolve(reference); err != nil {
			return 0, err
		}
	}
	// The PTS of a later packet can be smaller. Thus the PTS alone cannot stop the stream.
	if v := f.axis(p, f.end.axis.monotonic()); v != avutil.NoTimestamp && v >= f.end.value {
		return 0, io.EOF
	}
	v := f.axis(p, f.end.axis)
	if v == avutil.NoTimestamp || v >= f.end.value {
		return 0, avcodec.ErrDropped
	}
	if !f.trimPackets {
		return 0, nil
	}
	span, err := f.span(p, f.end.axis)
	return max(avutil.AddSaturated(v, span)-f.end.value, 0), err
}

// skipSamples tells the decoder to remove samples from a packet. The times do not change.
//
// Parameters:
//   - p: the packet.
//   - head: the part of the packet that is before the start.
//   - keep: false if the full packet is before the start.
func (f *trim) skipSamples(p *avcodec.Packet, head int64, keep bool) error {
	base, count := f.format.TimeBase, f.format.SamplesIn(len(p.Data))
	head, err := convertTime(head, base, f.samples)
	if err != nil {
		return err
	}
	// The packet can already have samples to skip, or a packet before it. They start at the same position, thus the larger
	// number has priority.
	isTrimmed := head != 0
	if p.SkipStart > 0 {
		head = max(head, int64(p.SkipStart))
	} else {
		head = max(head, f.carry)
	}
	if !keep || isTrimmed && count > 0 && head >= count {
		return f.drop(p, head)
	}

	start, err := convertTime(head, f.samples, base)
	if err != nil {
		return err
	}
	tail, err := f.trimTail(p, start)
	if err == avcodec.ErrDropped {
		return f.drop(p, head)
	} else if err != nil {
		return err
	}
	isTrimmed = isTrimmed || tail != 0
	if tail, err = convertTime(tail, base, f.samples); err != nil {
		return err
	}
	tail = max(tail, int64(p.SkipEnd))
	if isTrimmed && count > 0 && head >= count-tail {
		return f.drop(p, head)
	}
	f.carry = 0
	if max(head, tail) > math.MaxUint32 {
		return errTrimRange
	}
	p.SkipStart, p.SkipEnd = int(head), int(tail)
	return nil
}

// drop removes a packet with sound. The next packet gets the samples to skip that this packet does not have.
//
// Parameters:
//   - p: the packet.
//   - head: the number of samples to skip.
func (f *trim) drop(p *avcodec.Packet, head int64) error {
	if head > 0 {
		count := f.format.SamplesIn(len(p.Data))
		if count == 0 {
			count = avutil.RescaleTime(p.Duration, f.format.TimeBase, f.samples)
		}
		if count <= 0 {
			return fmt.Errorf("the filter cannot remove a packet with an unknown number of samples, because %d samples must be skipped", head)
		}
		f.carry = max(head-count, 0)
	}
	return avcodec.ErrDropped
}

// shift removes a part of a packet from its times.
//
// Parameters:
//   - p: the packet.
//   - head: the part of the packet that is before the start.
func (f *trim) shift(p *avcodec.Packet, head int64) error {
	tail, err := f.trimTail(p, head)
	if err != nil || head == 0 && tail == 0 {
		return err
	}
	if head >= p.Duration-tail {
		return avcodec.ErrDropped
	}
	for _, time := range []*int64{&p.PTS, &p.DTS} {
		if *time != avutil.NoTimestamp {
			if err := addTime(time, head); err != nil {
				return err
			}
		}
	}
	p.Duration -= head + tail
	return nil
}

// hold keeps a packet that is before the start. A decoder can need it for the packets after the start.
//
// Parameters:
//   - p: the packet. The function moves its contents.
func (f *trim) hold(p *avcodec.Packet) {
	if f.isFull {
		return
	}
	if len(f.preroll) >= f.mostPreroll {
		// A decoder cannot start with a part of a group.
		f.format.Warn(fmt.Sprintf("preroll exceeds %d packets, the first packets in range will not be decodable", f.mostPreroll))
		f.clearPreroll()
		f.isFull = true
		return
	}
	f.preroll = append(f.preroll, p.Take())
}
