// Bitstream filters that make errors, set times and change the ends of packets
// Copyright (c) 2010 Alex Converse <alex.converse@gmail.com>
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavcodec/bsf/chomp.c, libavcodec/bsf/dump_extradata.c, libavcodec/bsf/noise.c and
// libavcodec/bsf/setts.c in FFmpeg 9.1.

package bsf

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	register("chomp", nil, newChomp)
	register("dump_extra", []string{"freq"}, newDumpExtra)
	register("noise", []string{"amount", "drop", "dropamount"}, newNoise)
	register("setts", []string{"ts", "pts", "dts", "duration", "time_base", "prescale"}, newSetTimes)
}

// newChomp makes a filter that removes the zero bytes at the end of each packet. It does not use its
// parameters.
func newChomp(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) {
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		p.Data = bytes.TrimRight(p.Data, "\x00")
		return nil
	}), nil
}

// newDumpExtra makes a filter that puts the global header of the stream before the packets.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newDumpExtra(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	all := avutil.Choice(options, "freq", 0, map[string]int{"k": 0, "keyframe": 0, "e": 1, "all": 1}) == 1
	header := format.Extradata
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		if (all || p.Key) && !bytes.HasPrefix(p.Data, header) {
			p.SetBuffer(nil, slices.Concat(header, p.Data))
		}
		return nil
	}), nil
}

// The constants in the expressions of the filter noise.
const (
	noiseNumber = iota
	noiseTimeBase
	noisePTS
	noiseDTS
	noiseNoTimestamp
	noiseStartPTS
	noiseStartDTS
	noiseDuration
	noiseD
	noisePosition
	noiseSize
	noiseKey
	noiseState
	noiseConstants
)

// noiseNames contains the names of the constants for the filter noise.
var noiseNames = []string{
	"n", "tb", "pts", "dts", "nopts", "startpts", "startdts", "duration", "d", "pos", "size", "key", "state",
}

// noise changes bytes and removes packets. The result depends only on the input, thus a test can use it.
type noise struct {
	amount, drop *eval.Expression // The expression drop is nil if the option is not given.
	dropEach     uint32           // One of this number of packets is removed. It is zero to keep all packets.
	values       [noiseConstants]float64
	number       uint32
	state        uint32
}

// newNoise makes the filter noise.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newNoise(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	n := &noise{dropEach: uint32(options.Int("dropamount", 0, 0, math.MaxInt32))}
	drop := options.String("drop", "")
	amount := "0"
	if drop == "" && n.dropEach == 0 {
		amount = "-1"
	}
	amount = options.String("amount", amount)
	if format.ID == avcodec.WrappedFrame && amount != "0" {
		return nil, errors.New("frames without an encoder cannot have noise")
	}
	var err error
	if n.amount, err = eval.Parse(amount, noiseNames); err != nil {
		return nil, fmt.Errorf("option amount: %w", err)
	}
	if drop != "" {
		n.dropEach = 0 // The expression has priority.
		if n.drop, err = eval.Parse(drop, noiseNames); err != nil {
			return nil, fmt.Errorf("option drop: %w", err)
		}
	}
	n.values[noiseTimeBase] = seconds(format.TimeBase)
	for _, i := range []int{noiseNoTimestamp, noiseStartPTS, noiseStartDTS} {
		n.values[i] = avutil.NoTimestamp
	}
	return avcodec.PacketFilter(n.filter), nil
}

// filter changes or removes one packet.
//
// Parameters:
//   - p: the packet.
func (n *noise) filter(p *avcodec.Packet) error {
	v := &n.values
	v[noiseNumber] = float64(n.number)
	n.number++
	v[noisePTS], v[noiseDTS] = float64(p.PTS), float64(p.DTS)
	v[noiseDuration], v[noiseD] = float64(p.Duration), float64(p.Duration)
	v[noiseSize], v[noisePosition], v[noiseKey] = float64(len(p.Data)), float64(p.Position), 0
	if p.Key {
		v[noiseKey] = 1
	}
	setStart(&v[noiseStartPTS], p.PTS)
	setStart(&v[noiseStartDTS], p.DTS)

	amount := uint32(0)
	if result := n.amount.Eval(v[:]); result < 0 {
		amount = n.state%10001 + 1
	} else if !math.IsNaN(result) {
		amount = uint32(toInt32(result))
	}
	if n.drops() {
		n.state++
		v[noiseState] = float64(n.state)
		return avcodec.ErrDropped
	}
	if amount != 0 {
		// Other packets can use the same memory.
		p.SetBuffer(nil, slices.Clone(p.Data))
	}
	for i, b := range p.Data {
		n.state += uint32(b) + 1
		if amount != 0 && n.state%amount == 0 {
			p.Data[i] = byte(n.state)
		}
	}
	v[noiseState] = float64(n.state)
	return nil
}

// drops tells if the filter removes the current packet.
func (n *noise) drops() bool {
	each := n.dropEach
	if n.drop != nil {
		result := n.drop.Eval(n.values[:])
		if !(result < 0) {
			return result != 0 && !math.IsNaN(result)
		}
		each = uint32(-toInt32(result))
	}
	return each != 0 && n.state%each == 0
}

// toInt32 removes the fraction of a number. The result for a number that is too large is the smallest integer.
//
// Parameters:
//   - v: the number.
func toInt32(v float64) int32 {
	if !(v > math.MinInt32 && v < math.MaxInt32+1) {
		return math.MinInt32
	}
	return int32(v)
}

// setStart sets the first time of a stream.
//
// Parameters:
//   - start: the constant with the first time. The function changes it only if the time is not known.
//   - time: the time of the current packet.
func setStart(start *float64, time int64) {
	if *start == avutil.NoTimestamp {
		*start = float64(time)
	}
}

// seconds returns the duration of one unit of a time base, or zero if the time base is not known.
//
// Parameters:
//   - base: the time base.
func seconds(base avutil.Rational) float64 {
	if base.Den == 0 {
		return 0
	}
	return base.Float()
}

// The constants in the expressions of the filter setts.
const (
	setNumber = iota
	setTime
	setPosition
	setPreviousInput  // The PTS, the DTS and the duration.
	setPreviousOutput = setPreviousInput + 3
	setNext           = setPreviousOutput + 3
	setCurrent        = setNext + 3
	setStartPTS       = setCurrent + 3
	setStartDTS       = setStartPTS + 1
	setTimeBase       = setStartDTS + 1
	setTimeBaseOut    = setTimeBase + 1
	setSampleRate     = setTimeBaseOut + 1
	setNoTimestamp    = setSampleRate + 1
	setConstants      = setNoTimestamp + 1
)

// setNames contains the names of the constants for the filter setts.
var setNames = []string{
	"N", "TS", "POS", "PREV_INPTS", "PREV_INDTS", "PREV_INDURATION", "PREV_OUTPTS", "PREV_OUTDTS", "PREV_OUTDURATION",
	"NEXT_PTS", "NEXT_DTS", "NEXT_DURATION", "PTS", "DTS", "DURATION", "STARTPTS", "STARTDTS", "TB", "TB_OUT", "SR", "NOPTS",
}

// packetTimes contains the PTS, the DTS and the duration of a packet.
type packetTimes [3]int64

// noTimes is the value for a packet that does not exist.
var noTimes = packetTimes{avutil.NoTimestamp, avutil.NoTimestamp, 0}

// setTimes calculates new times for each packet. It keeps one packet, because the expressions can use the times of the next
// packet.
type setTimes struct {
	time, duration   *eval.Expression
	pts, dts         *eval.Expression // An expression is nil if the filter uses the expression time.
	in, out          avutil.Rational
	before, after    bool // True if the filter converts the time base before or after the calculation.
	values           [setConstants]float64
	number           int64
	current          *avcodec.Packet
	previous, result packetTimes // The times of the previous packet, before and after the filter.
}

// newSetTimes makes the filter setts.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newSetTimes(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	s := &setTimes{in: format.TimeBase, previous: noTimes, result: noTimes}
	for _, option := range []struct {
		name, value string
		expression  **eval.Expression
	}{{"ts", "TS", &s.time}, {"duration", "DURATION", &s.duration}, {"pts", "", &s.pts}, {"dts", "", &s.dts}} {
		text := options.String(option.name, option.value)
		if text == "" && option.value == "" {
			continue
		}
		var err error
		if *option.expression, err = eval.Parse(text, setNames); err != nil {
			return nil, fmt.Errorf("option %s: %w", option.name, err)
		}
	}
	prescale := options.Bool("prescale", false)
	if base := avutil.Option(options, "time_base", avutil.Rational{}, avutil.ParseRational); base.Num > 0 {
		format.TimeBase = base
		s.before, s.after = prescale, !prescale
	}
	s.out = format.TimeBase

	s.values[setTimeBase], s.values[setTimeBaseOut] = seconds(s.in), seconds(s.out)
	if s.before {
		s.values[setTimeBase] = s.values[setTimeBaseOut]
	}
	s.values[setSampleRate] = float64(format.SampleRate)
	for _, i := range []int{setStartPTS, setStartDTS, setNoTimestamp} {
		s.values[i] = avutil.NoTimestamp
	}
	return s, nil
}

// Filter implements [avcodec.BitstreamFilter].
func (s *setTimes) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	next := noTimes
	var kept *avcodec.Packet
	if p != nil {
		next, kept = packetTimes{p.PTS, p.DTS, p.Duration}, p.Share()
	}
	current := s.current
	s.current = kept
	if current == nil {
		return nil
	}
	defer current.Release()
	s.calculate(current, next)
	return emit(current)
}

// calculate sets the times of a packet.
//
// Parameters:
//   - p: the packet.
//   - next: the times of the packet after it.
func (s *setTimes) calculate(p *avcodec.Packet, next packetTimes) {
	v := &s.values
	times := packetTimes{p.PTS, p.DTS, p.Duration}
	s.store(setCurrent, times, s.before)
	s.store(setNext, next, s.before)
	s.store(setPreviousInput, s.previous, s.before)
	s.store(setPreviousOutput, s.result, false)
	if v[setStartPTS] == avutil.NoTimestamp {
		v[setStartPTS] = v[setCurrent]
	}
	if v[setStartDTS] == avutil.NoTimestamp {
		v[setStartDTS] = v[setCurrent+1]
	}
	v[setNumber], v[setPosition] = float64(s.number), float64(p.Position)
	s.number++

	v[setTime] = v[setCurrent+1]
	time := toInt64(s.time.Eval(v[:]))
	result := packetTimes{time, time, toInt64(s.duration.Eval(v[:]))}
	for i, expression := range []*eval.Expression{s.pts, s.dts} {
		if expression != nil {
			v[setTime] = v[setCurrent+i]
			result[i] = toInt64(expression.Eval(v[:]))
		}
	}
	if s.after {
		for i := range result {
			result[i] = avutil.RescaleTime(result[i], s.in, s.out)
		}
	}
	s.previous, s.result = times, result
	p.PTS, p.DTS, p.Duration = result[0], result[1], result[2]
}

// store writes the times of a packet to the constants.
//
// Parameters:
//   - first: the index of the constant for the PTS.
//   - times: the times.
//   - convert: true to convert the times to the time base of the output.
func (s *setTimes) store(first int, times packetTimes, convert bool) {
	for i, time := range times {
		if convert {
			time = avutil.RescaleTime(time, s.in, s.out)
		}
		s.values[first+i] = float64(time)
	}
}

// toInt64 rounds a number to an integer. The result for a number that is too large is [avutil.NoTimestamp].
//
// Parameters:
//   - v: the number.
func toInt64(v float64) int64 {
	if v = math.RoundToEven(v); !(v >= math.MinInt64 && v < math.MaxInt64) {
		return avutil.NoTimestamp
	}
	return int64(v)
}
