// Filter that shows statistics of the samples
// Copyright (c) 2009 Rob Sykes <robs@users.sourceforge.net>
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/af_astats.c in FFmpeg 9.1.

package sound

import (
	"math"
	"math/bits"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "astats", Description: "Show time domain statistics about audio frames.",
		Options: []string{"length", "metadata", "reset", "measure_perchannel", "measure_overall"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, KeepsSamples: true, New: newStatistics,
	})
}

// levels is the number of parts in the histogram of the absolute values.
const levels = 8192

// channelStatistics has the statistics of one channel, or of all channels together.
type channelStatistics struct {
	channels uint64 // The number of channels.
	depth    int    // The number of bits in a sample.

	last, lastNonZero, smallestNonZero float64
	lastInteger                        int64
	sum, squares                       float64 // The sums of the samples and of their squares.
	power, lowPower, highPower         float64 // The present mean power, and its smallest and largest values.
	low, high                          float64 // The smallest and the largest sample.
	normalLow, normalHigh              float64 // The same samples with a full scale of 1.
	lowRun, highRun, lowRuns, highRuns float64 // The lengths of the parts with only the smallest or the largest sample.
	lowStep, highStep                  float64 // The smallest and the largest difference between two samples.
	steps, squaredSteps                float64 // The sums of the differences.
	peak                               float64
	anyBits, positiveBits, commonBits  uint64 // The bits in the samples, in the absolute values and in all samples.
	changedBits                        uint64
	lowCount, highCount, peakCount     uint64
	crossings, samples                 uint64
	notNumbers, infinities, denormals  uint64
	floor                              float64 // The smallest of the peak values in the window.
	floorCount                         uint64
	entropy                            float64
}

// emptyStatistics returns the statistics before the first sample.
//
// Parameters:
//   - depth: the number of bits in a sample.
func emptyStatistics(depth int) channelStatistics {
	const largest = math.MaxFloat64
	return channelStatistics{
		depth: depth, last: math.NaN(), smallestNonZero: largest, commonBits: math.MaxUint64, floor: math.NaN(),
		low: largest, normalLow: largest, lowPower: largest, lowStep: largest,
		high: -largest, normalHigh: -largest, highPower: -largest,
	}
}

// smaller and larger are the macros FFMIN and FFMAX of FFmpeg. The second value is the result if a value is not a number
// in larger, and the first value is the result in smaller.
func smaller(a, b float64) float64 {
	if a > b {
		return b
	}
	return a
}

// larger returns the larger value. Refer to [smaller].
func larger(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// merge adds the statistics of one channel to those of all channels.
//
// Parameters:
//   - c: the statistics of the channel.
func (s *channelStatistics) merge(c *channelStatistics) {
	s.channels++
	if math.Abs(c.sum) > math.Abs(s.sum) { // The result is the largest offset of all channels.
		s.sum = c.sum
	}
	s.squares += c.squares
	s.lowPower, s.highPower = smaller(s.lowPower, c.lowPower), larger(s.highPower, c.highPower)
	s.low, s.high = smaller(s.low, c.low), larger(s.high, c.high)
	s.normalLow, s.normalHigh = smaller(s.normalLow, c.normalLow), larger(s.normalHigh, c.normalHigh)
	s.lowRuns += c.lowRuns
	s.highRuns += c.highRuns
	s.lowStep, s.highStep = smaller(s.lowStep, c.lowStep), larger(s.highStep, c.highStep)
	s.steps += c.steps
	s.squaredSteps += c.squaredSteps
	s.anyBits |= c.anyBits
	s.positiveBits |= c.positiveBits
	s.commonBits &= c.commonBits
	s.changedBits |= c.changedBits
	s.lowCount += c.lowCount
	s.highCount += c.highCount
	s.peakCount += c.peakCount
	s.samples += c.samples
	s.notNumbers += c.notNumbers
	s.infinities += c.infinities
	s.denormals += c.denormals
	s.floor = larger(s.floor, c.floor)
	s.floorCount += c.floorCount
	s.entropy += c.entropy
}

// perChannel divides a count by the number of channels.
//
// Parameters:
//   - count: the count.
func (s *channelStatistics) perChannel(count uint64) float64 {
	return float64(count) / float64(s.channels)
}

// meanStep divides a sum of differences by the number of differences.
//
// Parameters:
//   - sum: the sum.
func (s *channelStatistics) meanStep(sum float64) float64 { return sum / float64(s.samples-s.channels) }

// meanPower returns the mean of the squares of the samples.
func (s *channelStatistics) meanPower() float64 { return s.squares / float64(s.samples) }

// crest returns the ratio of the peak to the effective value.
//
// Parameters:
//   - low, high: the smallest and the largest sample.
func (s *channelStatistics) crest(low, high float64) float64 {
	if s.squares == 0 {
		return 1
	}
	return larger(-low, high) / math.Sqrt(s.meanPower())
}

// dynamicRange returns the ratio of the largest to the smallest absolute value in decibels.
func (s *channelStatistics) dynamicRange() float64 {
	return toDecibels(float64(2*larger(math.Abs(s.low), math.Abs(s.high))) / s.smallestNonZero)
}

// bitDepths returns the number of bits that the samples use, for each of the four methods of FFmpeg.
func (s *channelStatistics) bitDepths() (depths [4]int) {
	mask := uint64(math.MaxUint64) >> (64 - s.depth)
	unused := min(bits.TrailingZeros64(s.anyBits&^s.commonBits), s.depth)
	return [4]int{
		bits.OnesCount64(s.positiveBits & mask), bits.OnesCount64(s.anyBits & mask),
		s.depth - unused, bits.OnesCount64(s.changedBits & mask),
	}
}

// toDecibels converts a ratio of amplitudes to decibels.
//
// Parameters:
//   - ratio: the ratio.
func toDecibels(ratio float64) float64 { return libm.Log10(ratio) * 20 }

// measurement is a bit for each value that the filter astats can show.
type measurement int

const (
	measureOffset measurement = 1 << iota
	measureLow
	measureHigh
	measureLowStep
	measureHighStep
	measureMeanStep
	measureEffectiveStep
	measurePeak
	measureEffective
	measureEffectivePeak
	measureEffectiveTrough
	measureCrest
	measureFlatness
	measurePeakCount
	measureDepth
	measureDynamicRange
	measureCrossings
	measureCrossingRate
	measureSamples
	measureNotNumbers
	measureInfinities
	measureDenormals
	measureFloor
	measureFloorCount
	measureEntropy
	measureAbsolutePeakCount

	measureAll   measurement = math.MaxUint32
	measureLimit             = measureLow | measureHigh | measurePeak // These values need no other statistics.
)

// statistic describes one value that the filter astats can show.
type statistic struct {
	bit    measurement
	name   string // The name in the options and in the metadata.
	label  string // The name in the messages.
	value  func(s *channelStatistics) float64
	count  func(s *channelStatistics) uint64 // This replaces value for a number of samples.
	where  statisticPlace
	number bool // The value is only for samples with a floating point.
}

// statisticPlace tells if a value is for one channel or for all channels.
type statisticPlace int

const (
	everywhere statisticPlace = iota
	onlyChannel
	onlyOverall
)

// statistics has all values in the order in which the filter shows them.
var statistics = []statistic{
	{bit: measureOffset, name: "DC_offset", label: "DC offset", value: func(s *channelStatistics) float64 {
		return s.sum / float64(s.samples/s.channels)
	}},
	{bit: measureLow, name: "Min_level", label: "Min level", value: func(s *channelStatistics) float64 { return s.low }},
	{bit: measureHigh, name: "Max_level", label: "Max level", value: func(s *channelStatistics) float64 { return s.high }},
	{bit: measureLowStep, name: "Min_difference", label: "Min difference", value: func(s *channelStatistics) float64 {
		return s.lowStep
	}},
	{bit: measureHighStep, name: "Max_difference", label: "Max difference", value: func(s *channelStatistics) float64 {
		return s.highStep
	}},
	{bit: measureMeanStep, name: "Mean_difference", label: "Mean difference", value: func(s *channelStatistics) float64 {
		return s.meanStep(s.steps)
	}},
	{bit: measureEffectiveStep, name: "RMS_difference", label: "RMS difference", value: func(s *channelStatistics) float64 {
		return math.Sqrt(s.meanStep(s.squaredSteps))
	}},
	{bit: measurePeak, name: "Peak_level", label: "Peak level dB", value: func(s *channelStatistics) float64 {
		return toDecibels(larger(-s.normalLow, s.normalHigh))
	}},
	{bit: measureEffective, name: "RMS_level", label: "RMS level dB", value: func(s *channelStatistics) float64 {
		return toDecibels(math.Sqrt(s.meanPower()))
	}},
	{bit: measureEffectivePeak, name: "RMS_peak", label: "RMS peak dB", value: func(s *channelStatistics) float64 {
		return toDecibels(math.Sqrt(s.highPower))
	}},
	{bit: measureEffectiveTrough, name: "RMS_trough", label: "RMS through dB", value: func(s *channelStatistics) float64 {
		return toDecibels(math.Sqrt(s.lowPower))
	}},
	{bit: measureCrest, name: "Crest_factor", label: "Crest factor", where: onlyChannel, value: func(s *channelStatistics) float64 {
		return s.crest(s.normalLow, s.normalHigh)
	}},
	{bit: measureFlatness, name: "Flat_factor", label: "Flat factor", value: func(s *channelStatistics) float64 {
		return toDecibels((s.lowRuns + s.highRuns) / float64(s.lowCount+s.highCount))
	}},
	{bit: measurePeakCount, name: "Peak_count", label: "Peak count", count: func(s *channelStatistics) uint64 {
		return s.lowCount + s.highCount
	}},
	{bit: measureAbsolutePeakCount, name: "Abs_Peak_count", label: "Abs Peak count", count: func(s *channelStatistics) uint64 {
		return s.peakCount
	}},
	{bit: measureFloor, name: "Noise_floor", label: "Noise floor dB", value: func(s *channelStatistics) float64 {
		return toDecibels(s.floor)
	}},
	{bit: measureFloorCount, name: "Noise_floor_count", label: "Noise floor count", count: func(s *channelStatistics) uint64 {
		return s.floorCount
	}},
	{bit: measureEntropy, name: "Entropy", label: "Entropy", value: func(s *channelStatistics) float64 {
		return s.entropy / float64(s.channels)
	}},
	{bit: measureDepth, name: "Bit_depth", label: "Bit depth"}, // This is a set of numbers. Refer to show and annotate.
	{bit: measureDynamicRange, name: "Dynamic_range", label: "Dynamic range", where: onlyChannel,
		value: (*channelStatistics).dynamicRange},
	{bit: measureCrossings, name: "Zero_crossings", label: "Zero crossings", where: onlyChannel,
		count: func(s *channelStatistics) uint64 { return s.crossings }},
	{bit: measureCrossingRate, name: "Zero_crossings_rate", label: "Zero crossings rate", where: onlyChannel,
		value: func(s *channelStatistics) float64 { return float64(s.crossings) / float64(s.samples) }},
	{bit: measureSamples, name: "Number_of_samples", label: "Number of samples", where: onlyOverall,
		count: func(s *channelStatistics) uint64 { return s.samples }},
	{bit: measureNotNumbers, name: "Number_of_NaNs", label: "Number of NaNs", number: true,
		count: func(s *channelStatistics) uint64 { return s.notNumbers }},
	{bit: measureInfinities, name: "Number_of_Infs", label: "Number of Infs", number: true,
		count: func(s *channelStatistics) uint64 { return s.infinities }},
	{bit: measureDenormals, name: "Number_of_denormals", label: "Number of denormals", number: true,
		count: func(s *channelStatistics) uint64 { return s.denormals }},
}

// eachStatistic calls a function for each value that the user selected.
//
// Parameters:
//   - selected: the selection.
//   - real: the samples have a floating point.
//   - overall: the values are for all channels.
//   - show: gets the description of the value.
func eachStatistic(selected measurement, real, overall bool, show func(d *statistic)) {
	hidden := onlyOverall
	if overall {
		hidden = onlyChannel
	}
	for i := range statistics {
		d := &statistics[i]
		if selected&d.bit != 0 && d.where != hidden && (real || !d.number) {
			show(d)
		}
	}
}

// loudWindow finds the largest absolute value of the last samples. It keeps only the values that can become the largest
// one, in descending order, in a ring. The value -1 shows that a position is not in use.
type loudWindow struct {
	samples     []float64 // All samples of the window.
	position    int       // The position of the oldest sample.
	ring        []float64
	front, back int
	used        int  // The filter uses only this number of positions in the ring.
	keepEqual   bool // The ring can contain equal values.
}

// newLoudWindow makes a window.
//
// Parameters:
//   - size: the number of samples in the window.
func newLoudWindow(size int) loudWindow {
	w := loudWindow{samples: make([]float64, size), ring: make([]float64, size), used: size}
	for i := range w.ring {
		w.ring[i] = -1
	}
	return w
}

// before returns the position before another one in the ring.
//
// Parameters:
//   - i: the position.
func (w *loudWindow) before(i int) int {
	if i == 0 {
		return w.used - 1
	}
	return i - 1
}

// replaces tells if a new value makes an older one unnecessary.
//
// Parameters:
//   - x: the new value.
//   - old: the older value.
func (w *loudWindow) replaces(x, old float64) bool { return x > old || x == old && !w.keepEqual }

// add replaces the oldest sample. It returns the largest absolute value.
//
// Parameters:
//   - x: the sample.
func (w *loudWindow) add(x float64) float64 {
	oldest := math.Abs(w.samples[w.position])
	w.samples[w.position] = x
	if w.position++; w.position == len(w.samples) {
		w.position = 0
	}

	x = math.Abs(x)
	empty := w.front == w.back && w.ring[w.front] == -1
	if !empty && oldest == w.ring[w.front] {
		w.ring[w.front] = -1
		if w.back != w.front {
			w.front = w.before(w.front)
		}
		empty = w.front == w.back
	}
	if !empty && w.replaces(x, w.ring[w.front]) {
		for w.back != w.front {
			w.ring[w.front] = -1
			w.front = w.before(w.front)
		}
		w.ring[w.front] = -1
		empty = true
	}
	for !empty && w.replaces(x, w.ring[w.back]) {
		w.ring[w.back] = -1
		if w.back == w.front {
			empty = true
		} else if w.back++; w.back == w.used {
			w.back = 0
		}
	}
	if !empty {
		w.back = w.before(w.back)
	}
	w.ring[w.back] = x
	return w.ring[w.front]
}

// channelMeter measures one channel.
type channelMeter struct {
	channelStatistics
	window    loudWindow
	histogram [levels]uint64
}

// add measures one sample.
//
// Parameters:
//   - x: the sample.
//   - normal: the sample with a full scale of 1.
//   - integer: the sample as an integer.
//   - decay: the part of the mean power that stays after one sample.
func (m *channelMeter) add(x, normal float64, integer int64, decay float64) {
	size := math.Abs(x)
	if m.peak < size {
		m.peak, m.peakCount = size, 1
	} else if m.peak == size {
		m.peakCount++
	}
	if x < m.low {
		m.low, m.normalLow = x, normal
		m.lowRun, m.lowRuns, m.lowCount = 1, 0, 1
	} else if x == m.low {
		m.lowCount++
		if m.lowRun++; x != m.last {
			m.lowRun = 1
		}
	} else if m.last == m.low {
		m.lowRuns += float64(m.lowRun * m.lowRun)
	}
	if x > m.high {
		m.high, m.normalHigh = x, normal
		m.highRun, m.highRuns, m.highCount = 1, 0, 1
	} else if x == m.high {
		m.highCount++
		if m.highRun++; x != m.last {
			m.highRun = 1
		}
	} else if m.last == m.high {
		m.highRuns += float64(m.highRun * m.highRun)
	}
	if x != 0 {
		if size < m.smallestNonZero {
			m.smallestNonZero = size
		}
		if (x > 0) != (m.lastNonZero > 0) {
			m.crossings++
		}
		m.lastNonZero = x
	}

	m.sum += normal
	m.squares += float64(normal * normal)
	m.power = float64(m.power*decay) + float64(float64((1-decay)*normal)*normal)
	if m.last == m.last {
		step := math.Abs(x - m.last)
		m.lowStep, m.highStep = smaller(m.lowStep, step), larger(m.highStep, step)
		m.steps += step
		m.squaredSteps += float64(step * step)
		m.changedBits |= uint64(integer ^ m.lastInteger)
	}
	m.last, m.lastInteger = x, integer
	m.positiveBits |= uint64(max(integer, -integer))
	m.anyBits |= uint64(integer)
	m.commonBits &= uint64(integer)

	level := 1.
	if size := math.Abs(normal); size < 1 {
		level = size
	}
	m.histogram[int(math.RoundToEven(level*(levels-1)))]++
	window := uint64(len(m.window.samples))
	if m.samples >= window {
		m.lowPower, m.highPower = smaller(m.lowPower, m.power), larger(m.highPower, m.power)
	}
	m.samples++
	if floor := m.window.add(normal); m.samples >= window {
		if m.floor != m.floor || floor < m.floor {
			m.floor, m.floorCount = floor, 1
		} else if floor == m.floor {
			m.floorCount++
		}
	}
}

// addLimits updates only the smallest and the largest sample.
//
// Parameters:
//   - x: the sample.
func (m *channelMeter) addLimits(x float64) {
	if x < m.low {
		m.low = x
	}
	if x > m.high {
		m.high = x
	}
}

// classify counts special numbers.
//
// Parameters:
//   - x: the sample.
//   - smallest: the smallest normal number.
func (m *channelMeter) classify(x, smallest float64) {
	switch size := math.Abs(x); {
	case x != x:
		m.notNumbers++
	case size > math.MaxFloat64:
		m.infinities++
	case size < smallest && x != 0:
		m.denormals++
	}
}

// finish calculates the values that depend on all samples.
func (m *channelMeter) finish() {
	if m.samples < uint64(len(m.window.samples)) {
		m.lowPower = m.meanPower()
		m.highPower = m.lowPower
	}
	entropy := 0.
	for _, n := range m.histogram {
		if part := float64(n) / float64(m.samples); part > 1e-8 {
			entropy += float64(part * libm.Log2(part))
		}
	}
	m.entropy = -entropy / 13 // This is the base-2 logarithm of the number of levels.
}

// statisticsFilter measures the samples of each channel.
type statisticsFilter struct {
	context             *avfilter.Context
	length              float64 // The length of the window in seconds.
	metadata            bool
	reset, frames       int
	perChannel, overall measurement

	decay    float64
	channels []*channelMeter
	measure  func(frame *avutil.Frame)
	used     bool // The filter got samples.
	real     bool // The samples have a floating point.
}

// newStatistics makes the filter astats.
func newStatistics(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	names := map[string]measurement{"none": 0, "all": measureAll}
	for _, d := range statistics {
		names[d.name] = d.bit
	}
	return &statisticsFilter{
		context: c, length: o.Float("length", 0.05, 0, 10), metadata: o.Bool("metadata", false),
		reset:      o.Int("reset", 0, 0, math.MaxInt32),
		perChannel: avutil.Flags(o, "measure_perchannel", measureAll, names),
		overall:    avutil.Flags(o, "measure_overall", measureAll, names),
	}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (s *statisticsFilter) Negotiate() error {
	s.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(
		avutil.SampleS16, avutil.SampleS16Planar, avutil.SampleS32, avutil.SampleS32Planar, avutil.SampleS64,
		avutil.SampleS64Planar, avutil.SampleFloat, avutil.SampleFloatPlanar, avutil.SampleDouble, avutil.SampleDoublePlanar)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *statisticsFilter) ConfigureInput(in *avfilter.Link) error {
	s.decay = libm.Exp(-1 / s.length / float64(in.SampleRate))
	s.channels = make([]*channelMeter, in.Layout.Channels)
	s.restart()
	switch in.SampleFormat.Packed() {
	case avutil.SampleS16:
		s.measure = func(frame *avutil.Frame) { measureSamplesOf[int16](s, frame, math.MaxInt16, 1, 0) }
	case avutil.SampleS32:
		s.measure = func(frame *avutil.Frame) { measureSamplesOf[int32](s, frame, math.MaxInt32, 1, 0) }
	case avutil.SampleS64:
		s.measure = func(frame *avutil.Frame) { measureSamplesOf[int64](s, frame, math.MaxInt64, 1, 0) }
	case avutil.SampleFloat:
		s.real = true
		s.measure = func(frame *avutil.Frame) { measureSamplesOf[float32](s, frame, 1, 1<<31, 0x1p-126) }
	default:
		s.real = true
		s.measure = func(frame *avutil.Frame) { measureSamplesOf[float64](s, frame, 1, 1<<63, 0x1p-1022) }
	}
	return nil
}

// restart removes all measurements.
func (s *statisticsFilter) restart() {
	in := s.context.Inputs[0]
	size := int(max(float64(s.length*float64(in.SampleRate))+0.5, 1))
	for i, old := range s.channels {
		m := &channelMeter{channelStatistics: emptyStatistics(in.SampleFormat.Size() * 8), window: newLoudWindow(size)}
		m.channels = 1
		if old != nil {
			m.lastNonZero = old.lastNonZero
		}
		s.channels[i] = m
	}
}

// measureSamplesOf measures the samples of a frame.
//
// Parameters:
//   - s: the filter.
//   - frame: the frame.
//   - full: the value that becomes 1.
//   - scale: the factor for the conversion to an integer.
//   - smallest: the smallest normal number, or 0 for integers.
func measureSamplesOf[T int16 | int32 | int64 | float32 | float64](s *statisticsFilter, frame *avutil.Frame, full, scale, smallest float64) {
	views, step := channelViews[T](frame)
	onlyLimits := (s.perChannel|s.overall)&^measureLimit == 0
	for c, samples := range views {
		m := s.channels[c]
		if onlyLimits {
			for i := range frame.Samples {
				m.addLimits(float64(samples[i*step]))
			}
			m.normalLow, m.normalHigh = m.low/full, m.high/full
			continue
		}
		for i := range frame.Samples {
			x := samples[i*step]
			value, integer := float64(x), int64(x)
			if s.real {
				integer = int64(math.RoundToEven(value * scale))
				m.classify(value, smallest)
			}
			m.add(value, value/full, integer, s.decay)
		}
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *statisticsFilter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if s.reset > 0 {
		if s.frames >= s.reset {
			s.restart()
			s.frames = 0
		}
		s.frames++
	}
	s.used = s.used || frame.Samples > 0
	s.measure(frame)
	if s.metadata {
		s.annotate(&frame.Metadata)
	}
	return s.context.Outputs[0].Push(frame)
}

// finish calculates the results of all channels. It returns the statistics of all channels together.
func (s *statisticsFilter) finish() *channelStatistics {
	all := emptyStatistics(s.channels[0].depth)
	all.floor = 0
	for _, m := range s.channels {
		m.finish()
		all.merge(&m.channelStatistics)
	}
	return &all
}

// annotate writes the results in the metadata.
//
// Parameters:
//   - metadata: the metadata of the present frame.
func (s *statisticsFilter) annotate(metadata *avutil.Dict) {
	set := func(key string, value float64) { metadata.Set(key, avutil.Format("%f", value)) }
	all := s.finish()
	write := func(c *channelStatistics, selected measurement, prefix string, overall bool) {
		eachStatistic(selected, s.real, overall, func(d *statistic) {
			key := prefix + d.name
			switch {
			case d.number && overall: // FFmpeg has different names for these values.
				key = "lavfi.astats." + d.label
			case d.number:
				key = prefix + d.label
			case d.bit == measureAbsolutePeakCount && !overall:
				key = prefix + "Peak_count"
			}
			switch {
			case d.bit == measureDepth:
				for i, depth := range c.bitDepths() {
					set(key+[]string{"", "2", "3", "4"}[i], float64(depth))
				}
			case d.bit == measureCrest:
				set(key, c.crest(c.low, c.high))
			case d.count != nil:
				set(key, c.perChannel(d.count(c)))
			default:
				set(key, d.value(c))
			}
		})
	}
	for i, m := range s.channels {
		write(&m.channelStatistics, s.perChannel, "lavfi.astats."+strconv.Itoa(i+1)+".", false)
	}
	write(all, s.overall, "lavfi.astats.Overall.", true)
}

// show shows results in messages.
//
// Parameters:
//   - c: the statistics.
//   - selected: the values to show.
//   - overall: the values are for all channels.
func (s *statisticsFilter) show(c *channelStatistics, selected measurement, overall bool) {
	eachStatistic(selected, s.real, overall, func(d *statistic) {
		switch {
		case d.bit == measureDepth:
			depths := c.bitDepths()
			s.context.Log("%s: %d/%d/%d/%d", d.label, depths[0], depths[1], depths[2], depths[3])
		case d.bit == measureSamples || d.count != nil && !overall:
			s.context.Log("%s: %d", d.label, d.count(c)/c.channels)
		case d.count != nil:
			s.context.Log("%s: %f", d.label, c.perChannel(d.count(c)))
		case d.bit != measureEffectiveTrough || c.lowPower != 1:
			s.context.Log("%s: %s", d.label, avutil.Format("%f", d.value(c)))
		}
	})
}

// Close implements [avfilter.Closer]. It shows the results.
func (s *statisticsFilter) Close() {
	if !s.used {
		return
	}
	all := s.finish()
	for i, m := range s.channels {
		if s.perChannel != 0 {
			s.context.Log("Channel: %d", i+1)
		}
		s.show(&m.channelStatistics, s.perChannel, false)
	}
	if s.overall != 0 {
		s.context.Log("Overall")
	}
	s.show(all, s.overall, true)
}
