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

package aac

import (
	"math/rand/v2"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// syntheticCase is the format of a synthetic stream.
type syntheticCase struct {
	name          string
	object        mpeg4audio.ObjectType
	rateIndex     int
	channelConfig int
	isShort       bool
	replication   replicationMode
}

// replicationMode tells if a stream contains data for spectral band replication.
type replicationMode int

const (
	notReplicated    replicationMode = iota
	replicated                       // The configuration does not show that the stream contains the data.
	replicatedNarrow                 // The configuration shows it, and the output has the sample rate of the input.
)

// syntheticCases lists the formats of the synthetic streams.
var syntheticCases = []syntheticCase{
	{"main", mpeg4audio.AACMain, 4, 2, false, notReplicated},
	{"main 8 kHz", mpeg4audio.AACMain, 11, 1, false, notReplicated},
	{"low complexity", mpeg4audio.AACLC, 3, 6, false, notReplicated},
	{"scalable", mpeg4audio.AACSSR, 5, 2, false, notReplicated},
	{"long-term", mpeg4audio.AACLTP, 4, 2, false, notReplicated},
	{"long-term coupling", mpeg4audio.AACLTP, 4, 0, false, notReplicated},
	{"coupling", mpeg4audio.AACLC, 4, 0, false, notReplicated},
	{"960", mpeg4audio.AACLC, 3, 2, true, notReplicated},
	{"resilient", mpeg4audio.ERAACLC, 6, 2, false, notReplicated},
	{"resilient 960", mpeg4audio.ERAACLC, 3, 1, true, notReplicated},
	{"low delay", mpeg4audio.ERAACLD, 3, 2, false, notReplicated},
	{"low delay 480", mpeg4audio.ERAACLD, 4, 2, true, notReplicated},
	{"enhanced", mpeg4audio.ERAACELD, 3, 2, false, notReplicated},
	{"enhanced 480", mpeg4audio.ERAACELD, 6, 3, true, notReplicated},
	{"replicated", mpeg4audio.AACLC, 6, 2, false, replicated},
	{"replicated stereo", mpeg4audio.AACLC, 7, 1, false, replicated},
	{"replicated 5.1", mpeg4audio.AACLC, 7, 6, false, replicated},
	{"replicated 960", mpeg4audio.AACLC, 6, 1, true, replicated},
	{"replicated narrow", mpeg4audio.AACLC, 3, 2, false, replicatedNarrow},
}

// coupledPlacements is the program configuration of the streams with coupling channels.
var coupledPlacements = []placement{
	{singleElement, 0, front}, {pairElement, 0, front}, {pairElement, 1, back}, {lowElement, 0, low},
	{couplingElement, 0, coupled}, {couplingElement, 1, coupled},
}

// open starts a stream.
//
// Parameters:
//   - first, second: the start values of the random numbers.
func (c *syntheticCase) open(first, second uint64) *syntheticStream {
	return &syntheticStream{
		Rand: rand.New(rand.NewPCG(first, second)), object: c.object, rateIndex: c.rateIndex, channelConfig: c.channelConfig,
		isShort: c.isShort, isMultiplexed: c.object > mpeg4audio.AACLTP || c.isShort || c.replication == replicatedNarrow,
		replication: c.replication,
	}
}

// syntheticStream writes correct streams with random contents. FFmpeg has no encoder for most of the formats and tools.
type syntheticStream struct {
	*rand.Rand
	object        mpeg4audio.ObjectType
	rateIndex     int
	channelConfig int
	isShort       bool // The frames have 960 samples, or 480 samples for a low delay format.
	isMultiplexed bool // The stream uses LATM.
	isDamaged     bool // Half of the frames have an incorrect bit.
	isWild        bool // The gains have large changes.
	replication   replicationMode
	replicators   map[placement]*replicationStream // The present state of each element.

	w        bitio.Writer
	sequence windowSequence
}

// flag writes a random bit.
//
// Parameters:
//   - chance: the probability of the result true.
func (s *syntheticStream) flag(chance float64) bool {
	v := s.Float64() < chance
	s.put(v)
	return v
}

// put writes a bit.
func (s *syntheticStream) put(v bool) {
	if v {
		s.w.Bits(1, 1)
	} else {
		s.w.Bits(1, 0)
	}
}

// noise writes random bits.
//
// Parameters:
//   - n: the number of bits.
func (s *syntheticStream) noise(n int) {
	for ; n > 0; n -= 16 {
		s.w.Bits(min(n, 16), s.Uint32()>>(32-min(n, 16)))
	}
}

// number writes a random number and returns it.
//
// Parameters:
//   - bits: the size of the field.
//   - limit: the number must be smaller.
func (s *syntheticStream) number(bits, limit int) int {
	v := s.IntN(min(limit, 1<<bits))
	s.w.Bits(bits, uint32(v))
	return v
}

// isLowDelay tells if the format is a low delay format.
func (s *syntheticStream) isLowDelay() bool { return isLowDelay(s.object) }

// syntheticLayout is the layout of a synthetic channel.
type syntheticLayout struct {
	sequence     windowSequence
	bands        int
	groupLengths []int
	starts       []uint16
}

// config returns the configuration of the stream.
func (s *syntheticStream) config() []byte {
	w := bitio.NewWriter(nil)
	if s.replication == replicatedNarrow {
		w.Bits(5, uint32(mpeg4audio.SBR))
		w.Bits(4, uint32(s.rateIndex))
		w.Bits(4, uint32(s.channelConfig))
		w.Bits(4, uint32(s.rateIndex))
		w.Bits(5, uint32(s.object))
	} else if s.object >= 32 {
		w.Bits(5, 31)
		w.Bits(6, uint32(s.object-32))
	} else {
		w.Bits(5, uint32(s.object))
	}
	if s.replication != replicatedNarrow {
		w.Bits(4, uint32(s.rateIndex))
		w.Bits(4, uint32(s.channelConfig))
	}
	short := uint32(0)
	if s.isShort {
		short = 1
	}
	w.Bits(1, short)
	if s.object == mpeg4audio.ERAACELD {
		w.Bits(3, 0) // No tools for error resilience.
		w.Bits(1, 0) // No SBR.
		w.Bits(4, 0) // No extension.
		w.Bits(2, 0) // No protection.
	} else {
		w.Bits(2, 0)
		if s.channelConfig == 0 {
			s.w = w
			s.program(s.placements())
			w = s.w
		}
		if s.object >= mpeg4audio.ERAACLC {
			w.Bits(2, 0)
		}
	}
	w.Align()
	return w.Bytes()
}

// layout writes the layout of a channel.
//
// Parameters:
//   - isPair: true if two channels have the layout in common.
func (s *syntheticStream) layout(isPair bool) syntheticLayout {
	l := syntheticLayout{sequence: s.sequence, groupLengths: []int{1}}
	if s.object != mpeg4audio.ERAACELD {
		s.w.Bits(1, 0)
		s.w.Bits(2, uint32(s.sequence))
		s.noise(1)
	}
	tables := [2]*bandLayout{&layout1024, &layout960}
	if s.sequence == eightShort {
		tables = [2]*bandLayout{&layout128, &layout120}
	} else if s.isLowDelay() {
		tables = [2]*bandLayout{&layout512, &layout480}
	}
	index := 0
	if s.isShort {
		index = 1
	}
	l.starts = tables[index].starts[s.rateIndex]
	limit := len(l.starts)
	if s.sequence == eightShort {
		l.bands = s.number(4, limit)
		for range 7 {
			if s.flag(0.5) {
				l.groupLengths[len(l.groupLengths)-1]++
			} else {
				l.groupLengths = append(l.groupLengths, 1)
			}
		}
		return l
	}
	l.bands = limit - 1 - s.IntN(limit/3)
	s.w.Bits(6, uint32(l.bands))
	if s.object == mpeg4audio.ERAACELD {
		return l
	}
	switch s.object {
	case mpeg4audio.AACMain:
		if s.flag(0.7) {
			if s.flag(0.3) {
				s.w.Bits(5, uint32(1+s.IntN(30)))
			}
			for range min(l.bands, int(predictedBands[s.rateIndex])) {
				s.flag(0.5)
			}
		}
	case mpeg4audio.AACLTP:
		if s.flag(0.7) {
			s.longTerm(l.bands)
			if isPair {
				s.longTerm(l.bands)
			}
		}
	default:
		s.w.Bits(1, 0)
	}
	return l
}

// longTerm writes the data of the long-term prediction.
//
// Parameters:
//   - bands: the number of bands.
func (s *syntheticStream) longTerm(bands int) {
	if s.flag(0.8) {
		s.noise(11)
		s.noise(3)
		for range min(bands, maxLongTermBands) {
			s.flag(0.5)
		}
	}
}

// scale writes the difference between two gains.
//
// Parameters:
//   - difference: the difference.
func (s *syntheticStream) scale(difference int) {
	s.w.Bits(int(scaleLengths[difference+scaleZero]), uint32(scaleCodes[difference+scaleZero]))
}

// channel writes one channel.
//
// Parameters:
//   - common: the layout from the pair, or nil.
//   - isSecond: true if the channel can be a copy of the first channel of its pair.
//
// The result contains the types of the bands.
func (s *syntheticStream) channel(common *syntheticLayout, isSecond bool) []bandType {
	center := 125
	global := center + s.IntN(20) - 10
	s.w.Bits(8, uint32(global))
	var l syntheticLayout
	if common != nil {
		l = *common
	} else {
		l = s.layout(false)
	}
	types := s.types(&l, isSecond)

	// The gains stay near the center, because the fixed-point numbers have a limited range.
	gains, isFirst := [3]int{global, global - 90, 0}, true
	for _, kind := range types {
		index, middle := 0, center
		switch {
		case kind == bandZero:
			continue
		case kind == bandNoise:
			index, middle = 1, 20
		case kind >= bandIntensity2:
			index, middle = 2, 0
		}
		if kind == bandNoise && isFirst {
			isFirst = false
			gains[1] = 20 + s.IntN(9)
			s.w.Bits(9, uint32(gains[1]-(global-90)+256))
			continue
		}
		spread := 3
		if s.isWild {
			spread = 25
		}
		next := middle + s.IntN(2*spread+1) - spread
		difference := min(max(next-gains[index], -60), 60)
		gains[index] += difference
		s.scale(difference)
	}

	isEnhanced := s.object == mpeg4audio.ERAACELD
	if !isEnhanced && l.sequence != eightShort {
		if s.flag(0.2) {
			count := s.IntN(4)
			s.w.Bits(2, uint32(count))
			s.number(6, len(l.starts)-6)
			for range count + 1 {
				s.w.Bits(5, uint32(s.IntN(3)))
				s.noise(4)
			}
		}
	} else if !isEnhanced {
		s.w.Bits(1, 0)
	}
	hasShaping := s.flag(0.5)
	if hasShaping && s.object < mpeg4audio.ERAACLC {
		s.shaping(&l)
	}
	if !isEnhanced && s.flag(0.1) {
		s.gainControl(l.sequence)
	}
	if hasShaping && s.object >= mpeg4audio.ERAACLC {
		s.shaping(&l)
	}
	for i, kind := range types {
		band := i % l.bands
		size := int(l.starts[band+1]-l.starts[band]) * l.groupLengths[i/l.bands]
		if kind > bandZero && kind <= bandEscape {
			s.coefficients(kind, size)
		}
	}
	return types
}

// types writes the types of the bands.
//
// Parameters:
//   - l: the layout.
//   - isSecond: refer to channel.
func (s *syntheticStream) types(l *syntheticLayout, isSecond bool) []bandType {
	size := 5
	if l.sequence == eightShort {
		size = 3
	}
	var types []bandType
	for range l.groupLengths {
		for left := l.bands; left > 0; {
			kind := bandType(s.IntN(14))
			if isSecond {
				kind = bandType(s.IntN(16))
			}
			if kind == bandReserved {
				kind = bandNoise
			}
			length := 1 + s.IntN(min(left, 8))
			s.w.Bits(4, uint32(kind))
			rest := length
			for ; rest >= 1<<size-1; rest -= 1<<size - 1 {
				s.w.Bits(size, 1<<size-1)
			}
			s.w.Bits(size, uint32(rest))
			for range length {
				types = append(types, kind)
			}
			left -= length
		}
	}
	return types
}

// coefficients writes random coefficients.
//
// Parameters:
//   - kind: the codebook.
//   - count: the number of coefficients.
func (s *syntheticStream) coefficients(kind bandType, count int) {
	forms := [...]struct{ size, values, lowest int }{{4, 3, -1}, {4, 3, 0}, {2, 9, -4}, {2, 8, 0}, {2, 13, 0}, {2, 17, 0}}
	form := forms[(kind-1)/2]
	for ; count > 0; count -= form.size {
		symbol := s.IntN(len(spectralLengths[kind-1]))
		if s.IntN(2) == 0 { // Small values are more probable.
			symbol = min(symbol, s.IntN(len(spectralLengths[kind-1])))
		}
		s.w.Bits(int(spectralLengths[kind-1][symbol]), uint32(spectralCodes[kind-1][symbol]))
		var values [4]int
		for j, rest := form.size-1, symbol; j >= 0; j-- {
			values[j] = rest%form.values + form.lowest
			rest /= form.values
		}
		if form.lowest != 0 {
			continue
		}
		for _, v := range values {
			if v != 0 {
				s.noise(1)
			}
		}
		for _, v := range values {
			if v == escapeValue {
				ones := min(s.IntN(9), s.IntN(9), s.IntN(9))
				s.w.Bits(ones+1, 1<<(ones+1)-2)
				s.noise(ones + 4)
			}
		}
	}
}

// shaping writes the filters of the temporal noise shaping.
//
// Parameters:
//   - l: the layout.
func (s *syntheticStream) shaping(l *syntheticLayout) {
	windows, countSize, lengthSize, orderSize, highest := 1, 2, 6, 5, 12
	if l.sequence == eightShort {
		windows, countSize, lengthSize, orderSize, highest = 8, 1, 4, 3, 7
	} else if s.object == mpeg4audio.AACMain {
		highest = maxShapingOrder
	} else if s.object == mpeg4audio.USAC {
		orderSize, highest = 4, 15
	}
	for range windows {
		count := s.number(countSize, 4)
		if count == 0 {
			continue
		}
		resolution := s.number(1, 2)
		for range count {
			s.noise(lengthSize)
			order := s.number(orderSize, highest+1)
			if order == 0 {
				continue
			}
			s.noise(1)
			size := resolution + 3 - s.number(1, 2)
			for range order {
				// Small coefficients keep the filter stable.
				v := s.IntN(3) - 1
				s.w.Bits(size, uint32(v)&(1<<size-1))
			}
		}
	}
}

// gainControl writes the data of the gain control.
//
// Parameters:
//   - sequence: the sequence of the channel.
func (s *syntheticStream) gainControl(sequence windowSequence) {
	form := [4][3]int{onlyLong: {1, 5, 5}, longStart: {2, 4, 2}, eightShort: {8, 2, 2}, longStop: {2, 4, 5}}[sequence]
	for range s.number(2, 4) {
		size := form[1]
		for range form[0] {
			for range s.number(3, 8) {
				s.noise(4 + size)
			}
			size = form[2]
		}
	}
}

// pair writes an element with two channels.
func (s *syntheticStream) pair() {
	isCommon := s.object == mpeg4audio.ERAACELD || s.flag(0.7)
	if !isCommon {
		s.channel(nil, false)
		s.channel(nil, true)
		return
	}
	l := s.layout(true)
	mode := s.number(2, 3)
	if mode == 1 {
		s.noise(l.bands * len(l.groupLengths))
	}
	s.channel(&l, false)
	s.channel(&l, true)
}

// coupling writes a coupling channel.
//
// Parameters:
//   - targets: the elements that can be a target.
func (s *syntheticStream) coupling(targets []placement) {
	isLate := s.flag(0.4)
	count := s.number(3, 3) + 1
	lists := 0
	for range count {
		t := targets[s.IntN(len(targets))]
		lists++
		s.put(t.kind == pairElement)
		s.w.Bits(4, uint32(t.id))
		if t.kind == pairElement {
			if s.number(2, 4) == 3 {
				lists++
			}
		}
	}
	s.flag(0.5)
	hasSign := s.flag(0.5)
	scale := s.number(2, 4)
	sequence := s.sequence
	types := s.channel(nil, false)
	s.sequence = sequence
	limit := 8 >> scale
	for list := range lists {
		if list == 0 {
			continue
		}
		if isLate || s.flag(0.5) {
			s.scale(s.IntN(2*limit+1) - limit)
			continue
		}
		exponent := 0
		for _, kind := range types {
			if kind == bandZero {
				continue
			}
			next := s.IntN(2*limit+1) - limit
			if hasSign {
				next *= 2
			}
			s.scale(next - exponent)
			exponent = next
		}
	}
}

// nextSequence selects the sequence of the next frame.
func (s *syntheticStream) nextSequence() {
	if s.isLowDelay() {
		s.sequence = onlyLong
		return
	}
	switch s.sequence {
	case onlyLong, longStop:
		s.sequence = [2]windowSequence{onlyLong, longStart}[s.IntN(2)]
	default:
		s.sequence = [2]windowSequence{eightShort, longStop}[s.IntN(2)]
	}
	if s.IntN(20) == 0 {
		s.sequence = windowSequence(s.IntN(4)) // The decoder must accept incorrect transitions.
	}
}

// placements returns the elements of the stream.
func (s *syntheticStream) placements() []placement {
	if s.channelConfig == 0 {
		return coupledPlacements
	}
	return defaultPlacements[s.channelConfig]
}

// frames returns frames without a header, and the same frames with a header for ADTS or LATM.
//
// Parameters:
//   - count: the number of frames.
func (s *syntheticStream) frames(count int) (frames, packed [][]byte) {
	for range count {
		frame := s.frame(s.placements())
		if s.isDamaged && s.IntN(2) == 0 {
			frame[s.IntN(len(frame))] ^= 1 << s.IntN(8)
		}
		frames = append(frames, frame)
		if s.isMultiplexed {
			packed = append(packed, s.addMultiplex(frame))
		} else {
			packed = append(packed, s.addHeader(frame))
		}
	}
	return frames, packed
}

// frame returns the data of one frame without a header.
//
// Parameters:
//   - list: the elements.
func (s *syntheticStream) frame(list []placement) []byte {
	s.w = bitio.NewWriter(nil)
	s.nextSequence()
	if s.channelConfig == 0 {
		s.w.Bits(3, uint32(programElement))
		s.program(list)
	}
	isResilient := s.object >= mpeg4audio.ERAACLC
	element := func(kind elementType, id int) {
		if !isResilient {
			s.w.Bits(3, uint32(kind))
		}
		if s.object != mpeg4audio.ERAACELD {
			s.w.Bits(4, uint32(id))
		}
	}
	for _, p := range list {
		if p.kind == couplingElement {
			element(p.kind, p.id)
			s.coupling(slices.DeleteFunc(slices.Clone(list), func(p placement) bool { return p.kind >= couplingElement }))
			continue
		}
		if !isResilient && s.IntN(4) == 0 {
			s.extra()
		}
		element(p.kind, p.id)
		if p.kind == pairElement {
			s.pair()
		} else {
			s.channel(nil, false)
		}
		if s.replication != notReplicated && p.kind != lowElement {
			s.replicate(p)
		}
	}
	if !isResilient {
		s.w.Bits(3, uint32(endElement))
	}
	s.w.Align()
	return s.w.Bytes()
}

// program writes a program configuration.
//
// Parameters:
//   - list: the elements.
func (s *syntheticStream) program(list []placement) {
	s.w.Bits(4, 0)
	s.w.Bits(2, uint32(s.object-1))
	s.w.Bits(4, uint32(s.rateIndex))
	var counts [coupled + 1]uint32
	for _, p := range list {
		counts[p.at]++
	}
	s.w.Bits(4, counts[front])
	s.w.Bits(4, counts[side])
	s.w.Bits(4, counts[back])
	s.w.Bits(2, counts[low])
	s.w.Bits(3, 0)
	s.w.Bits(4, counts[coupled])
	s.w.Bits(3, 0)
	for at := range coupled + 1 {
		for _, p := range list {
			if p.at != at {
				continue
			}
			if at != low {
				s.put(p.kind == pairElement || p.kind == couplingElement)
			}
			s.w.Bits(4, uint32(p.id))
		}
	}
	s.w.Align()
	s.w.Bits(8, 0)
}

// extra writes an element that has no audio.
func (s *syntheticStream) extra() {
	if s.IntN(2) == 0 {
		s.w.Bits(3, uint32(dataElement))
		s.noise(4)
		isAligned := !s.isMultiplexed && s.flag(0.5) // The start of a frame in LATM is not the start of a byte.
		if s.isMultiplexed {
			s.w.Bits(1, 0)
		}
		count := s.IntN(20)
		s.w.Bits(8, uint32(count))
		if isAligned {
			s.w.Align()
		}
		s.noise(8 * count)
		return
	}
	s.w.Bits(3, uint32(fillElement))
	switch s.IntN(3) {
	case 0: // The dynamic range with two bands, and 3 more bytes.
		s.w.Bits(4, 6+3)
		s.w.Bits(4, extensionRange)
		s.w.Bits(3, 1)
		s.w.Bits(4, 1)
		s.noise(4 + 16)
		s.w.Bits(1, 0)
		s.noise(16)
		s.w.Bits(4, extensionFill)
		s.w.Bits(20, 0)
	case 1:
		s.w.Bits(4, 15)
		s.w.Bits(8, 30)
		s.w.Bits(4, extensionFill)
		s.noise(44*8 - 4)
	default:
		s.w.Bits(4, 0)
	}
}

// addHeader adds an ADTS header to a frame.
//
// Parameters:
//   - frame: the frame.
func (s *syntheticStream) addHeader(frame []byte) []byte {
	w := bitio.NewWriter(nil)
	w.Bits(12, 0xFFF)
	w.Bits(4, 1)
	w.Bits(2, uint32(s.object-1))
	w.Bits(4, uint32(s.rateIndex))
	w.Bits(1, 0)
	w.Bits(3, uint32(s.channelConfig))
	w.Bits(4, 0)
	w.Bits(13, uint32(len(frame)+ADTSHeaderSize))
	w.Bits(11, 0x7FF)
	w.Bits(2, 0)
	return append(w.Bytes(), frame...)
}

// addMultiplex puts a frame into LATM.
//
// Parameters:
//   - frame: the frame.
func (s *syntheticStream) addMultiplex(frame []byte) []byte {
	w := bitio.NewWriter(nil)
	w.Bits(2, 1) // The stream contains the configuration, and its format is version 1.
	w.Bits(1, 0)
	w.Bits(2, 0) // The state of the buffer.
	w.Bits(8, 255)
	w.Bits(7, 0x40)
	w.Bits(7, 0)
	config := s.config()
	w.Bits(2, 0) // The size of the configuration.
	w.Bits(8, uint32(8*len(config)))
	for _, b := range config {
		w.Bits(8, uint32(b))
	}
	w.Bits(3, 0)
	w.Bits(8, 255)
	w.Bits(2, 0)
	size := len(frame)
	for ; size >= 255; size -= 255 {
		w.Bits(8, 255)
	}
	w.Bits(8, uint32(size))
	for _, b := range frame {
		w.Bits(8, uint32(b))
	}
	w.Align()
	size = len(w.Bytes())
	return append([]byte{0x56, 0xE0 | byte(size>>8), byte(size)}, w.Bytes()...)
}
