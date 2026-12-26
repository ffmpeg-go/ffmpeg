// SILK decoder of Opus
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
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

// Ported to Go from libavcodec/opus/silk.c in FFmpeg 9.1.

package opus

const (
	silkHistory  = 322 // The number of samples to keep for the filters.
	silkMaxFrame = 320 // The largest number of samples in a frame: 20 ms.
	pitchTaps    = 5
	silkMaxLag   = 288 + pitchTaps/2
	silkMaxOrder = 16
	silkMaxSubs  = 4 // The largest number of subframes, which have 5 ms.
)

// silkChannel contains the data that the decoder keeps for one channel.
type silkChannel struct {
	isCoded     bool // There is a frame before this one.
	isVoiced    bool // That frame had a pitch.
	gain        int  // The logarithm of the last gain.
	lag         int
	frequencies [silkMaxOrder]int16 // The line spectral frequencies.
	filter      [silkMaxOrder]float32

	// The samples before and after the limiter. The first silkHistory samples belong to the frames before this one.
	output, unlimited [silkHistory + silkMaxFrame]float32
}

// flush prepares for a frame that does not follow the last one.
func (c *silkChannel) flush() { *c = silkChannel{} }

// silkDecoder decodes the part of a stream for a voice.
type silkDecoder struct {
	*rangeDecoder
	outputChannels int
	codedChannels  int // The number of channels in the last packet.

	// These fields are for the present packet.
	bandwidth bandwidth
	subframes int // The number of subframes in a frame.
	subSize   int // The number of samples in a subframe.

	channels    [2]silkChannel
	isMidOnly   bool // The frame has no data for the side channel.
	weights     [2]float32
	lastWeights [2]float32
	residual    [silkMaxLag + silkMaxFrame]float32
}

// flush prepares for a packet that does not follow the last one.
func (s *silkDecoder) flush() {
	s.channels[0].flush()
	s.channels[1].flush()
	s.lastWeights = [2]float32{}
}

// silkSubframe contains the parameters of a subframe.
type silkSubframe struct {
	gain float32
	lag  int
	taps [pitchTaps]float32
}

// silkFrame contains the parameters of a frame.
type silkFrame struct {
	isVoiced     bool
	highOffset   int // The index for silkOffsets.
	signal       int // 0 for a frame without a voice, 1 for a frame without a pitch, or 2.
	subs         [silkMaxSubs]silkSubframe
	filterScale  float32
	filter       []float32 // The filter for the frame.
	firstFilter  []float32 // The filter for the first two subframes.
	interpolated int       // The factor of the interpolation for firstFilter. It is 4 if there is no interpolation.
	filterMemory [2][silkMaxOrder]float32
}

// decode decodes the voice part of an Opus frame, which contains one to three SILK frames.
//
// Parameters:
//   - r: the reader.
//   - output: the function writes the samples there.
//   - band: the bandwidth.
//   - codedChannels: the number of channels in the packet.
//   - duration: the number of milliseconds.
//
// The result is the number of samples in each channel.
func (s *silkDecoder) decode(r *rangeDecoder, output *[2][960]float32, band bandwidth, codedChannels, duration int) int {
	frames := (duration + 19) / 20
	s.rangeDecoder, s.bandwidth = r, band
	s.subframes, s.subSize = duration/frames/5, 20*(int(band)+2)
	size := s.subframes * s.subSize
	if codedChannels > s.codedChannels {
		s.channels[1].flush()
	}
	s.codedChannels = codedChannels

	// The packet starts with the flags for all frames.
	var active [2][3]bool
	var repeats [2]int // One bit for each frame of which the packet has a second copy.
	for i := range codedChannels {
		for j := range frames {
			active[i][j] = r.flag(false, 1)
		}
		if r.flag(false, 1) {
			repeats[i] = 1
		}
	}
	for i := range codedChannels {
		if repeats[i] != 0 && frames > 1 {
			model := silkModelRepeats40
			if frames == 3 {
				model = silkModelRepeats60
			}
			repeats[i] = r.symbol(0, model)
		}
	}
	// The second copies are for lost packets. Read them, but do not use them.
	for i := range frames {
		for j := range codedChannels {
			if repeats[j]>>i&1 != 0 {
				s.decodeFrame(i, j, true, j != 0 || repeats[1]>>i&1 != 0, true)
			}
		}
		s.isMidOnly = false
	}

	for i := range frames {
		for j := 0; j < codedChannels && !s.isMidOnly; j++ {
			s.decodeFrame(i, j, active[j][i], codedChannels > 1 && active[1][i], false)
		}
		if s.isMidOnly && s.channels[1].isCoded {
			s.channels[1].flush()
		}
		left, right := output[0][i*size:][:size], output[1][i*size:][:size]
		if codedChannels == 1 || s.outputChannels == 1 {
			// The delay is the same as for stereo sound.
			copy(left, s.channels[0].output[silkHistory-size-2:])
			if s.outputChannels == 2 {
				copy(right, left)
			}
		} else {
			s.separate(left, right)
		}
		s.isMidOnly = false
	}
	return frames * size
}

// decodeFrame decodes one channel of a frame.
//
// Parameters:
//   - number: the number of the frame in the packet.
//   - channel: the channel: 0 for the middle, or 1 for the side.
//   - isActive: the frame contains a voice.
//   - isSideActive: the side channel of the frame contains a voice.
//   - isRepeat: the frame is a second copy of an earlier frame.
func (s *silkDecoder) decodeFrame(number, channel int, isActive, isSideActive, isRepeat bool) {
	c := &s.channels[channel]
	if s.codedChannels == 2 && channel == 0 {
		s.readWeights()
		s.isMidOnly = !isSideActive && s.symbol(0, silkModelMidOnly) != 0
	}

	var f silkFrame
	if isActive {
		kind := s.symbol(0, silkModelTypeActive)
		f.highOffset, f.isVoiced, f.signal = kind&1, kind > 1, 1+kind>>1
	} else {
		f.highOffset = s.symbol(0, silkModelTypeInactive)
	}
	s.readGains(c, &f, number == 0)
	s.readFilters(c, &f)
	f.filterScale = 15565.0 / 16384
	if f.isVoiced {
		s.readPitch(c, &f, number == 0)
		if number == 0 {
			f.filterScale = float32(silkFilterScale[s.symbol(0, silkModelScale)]) / 16384
		}
	}
	s.readExcitation(&f, s.residual[silkMaxLag:])
	if channel == s.outputChannels || isRepeat {
		return
	}

	s.synthesize(c, &f)
	c.isVoiced, c.isCoded = f.isVoiced, true
	size := s.subframes * s.subSize
	copy(c.unlimited[:silkHistory], c.unlimited[size:])
	copy(c.output[:silkHistory], c.output[size:])
}

// readWeights reads the weights for the prediction of the side channel from the middle channel.
func (s *silkDecoder) readWeights() {
	joint := s.symbol(0, silkModelStereo1)
	var w [2]int
	for i, high := range [2]int{joint / 5, joint % 5} {
		index := s.symbol(0, silkModelStereo2) + 3*high
		step := s.symbol(0, silkModelStereo3)
		low := int(silkStereoWeights[index])
		w[i] = low + (int(silkStereoWeights[index+1])-low)*6554>>16*(step*2+1)
	}
	s.weights = [2]float32{float32(w[0]-w[1]) / 8192, float32(w[1]) / 8192}
}

// readGains reads the gain of each subframe.
//
// Parameters:
//   - c: the channel.
//   - f: the frame.
//   - isFirst: true for the first frame in a packet.
func (s *silkDecoder) readGains(c *silkChannel, f *silkFrame, isFirst bool) {
	for i := range s.subframes {
		var gain int
		if i == 0 && (isFirst || !c.isCoded) {
			gain = s.symbol(0, silkModelGainHigh[f.signal]) << 3
			gain |= s.symbol(0, silkModelGainLow)
			if c.isCoded {
				gain = max(gain, c.gain-16)
			}
		} else {
			change := s.symbol(0, silkModelGainDelta)
			gain = min(max(change<<1-16, c.gain+change-4, 0), 63)
		}
		c.gain = gain

		// Calculate an approximation of the power of 2.
		logarithm := gain*0x1D1C71>>16 + 2090
		whole, fraction := logarithm>>7, logarithm&127
		linear := 1<<whole + (-174*fraction*(128-fraction)>>16+fraction)*(1<<whole>>7)
		f.subs[i].gain = float32(linear) / 65536
	}
}

// readPitch reads the lag and the filter for the pitch of each subframe.
//
// Parameters: refer to readGains.
func (s *silkDecoder) readPitch(c *silkChannel, f *silkFrame, isFirst bool) {
	band := s.bandwidth
	change := 0
	if !isFirst && c.isVoiced {
		change = s.symbol(0, silkModelPitchDelta)
	}
	if change > 0 {
		c.lag += change - 9
	} else {
		high := s.symbol(0, silkModelPitchHigh)
		c.lag = int(silkPitchMinimum[band]) + high*int(silkPitchScale[band]) + s.symbol(0, silkModelPitchLow[band])
	}

	var contour []int8
	switch {
	case s.subframes == 2 && band == narrowBand:
		contour = silkContourNarrow10[s.symbol(0, silkModelContourNarrow10)]
	case s.subframes == 2:
		contour = silkContour10[s.symbol(0, silkModelContour10)]
	case band == narrowBand:
		contour = silkContourNarrow20[s.symbol(0, silkModelContourNarrow20)]
	default:
		contour = silkContour20[s.symbol(0, silkModelContour20)]
	}
	for i, offset := range contour {
		f.subs[i].lag = min(max(c.lag+int(offset), int(silkPitchMinimum[band])), int(silkPitchMaximum[band]))
	}

	group := s.symbol(0, silkModelFilter)
	for i := range s.subframes {
		for j, v := range silkTaps[group][s.symbol(0, silkModelTaps[group])] {
			f.subs[i].taps[j] = float32(v) / 128
		}
	}
}

// readExcitation reads the pulses that are the input of the filters.
//
// Parameters:
//   - f: the frame.
//   - output: the function writes the samples there.
func (s *silkDecoder) readExcitation(f *silkFrame, output []float32) {
	seed := uint32(s.symbol(0, silkModelSeed))
	blocks := int(silkBlocks[s.bandwidth][s.subframes>>2])
	voice := f.signal >> 1
	rate := s.symbol(0, silkModelRate[voice])

	var counts, lowBits [20]int // The number of pulses in each block, and the number of low bits that each one has.
	for i := range blocks {
		counts[i] = s.symbol(0, silkModelPulseCount[rate])
		for counts[i] == 17 && lowBits[i] < 10 {
			lowBits[i]++
			counts[i] = s.symbol(0, silkModelPulseCount[9+lowBits[i]/10])
		}
	}
	var pulses [20 * 16]int32
	for i := range blocks {
		s.placePulses(pulses[i*16:][:16], counts[i], 0)
	}
	for i := range pulses[:blocks*16] {
		for range lowBits[i>>4] {
			pulses[i] = pulses[i]<<1 | int32(s.symbol(0, silkModelLowBit))
		}
	}

	offset := int32(silkOffsets[voice][f.highOffset])
	for i, v := range pulses[:blocks*16] {
		if v != 0 && s.symbol(0, silkModelSign[f.signal][f.highOffset][min(counts[i>>4], 6)]) == 0 {
			pulses[i] = -v
		}
	}
	for i, v := range pulses[:blocks*16] {
		sample := v*256 | offset
		if v < 0 {
			sample += 20
		} else if v > 0 {
			sample -= 20
		}
		// Change the sign of samples at random.
		seed = 196314165*seed + 907633515
		if seed&(1<<31) != 0 {
			sample = -sample
		}
		seed += uint32(v)
		output[i] = float32(sample) / (1 << 23)
	}
}

// placePulses reads the positions of the pulses in a block. The stream has the number of pulses in the first half, and then
// the same for each half.
//
// Parameters:
//   - y: the function adds the pulses.
//   - count: the number of pulses.
//   - depth: the number of divisions of the block.
func (s *silkDecoder) placePulses(y []int32, count, depth int) {
	if count == 0 {
		return
	}
	if len(y) == 1 {
		y[0] = int32(count)
		return
	}
	first := s.symbol(0, silkModelPulseLocation[depth][(count+4)*(count-1)>>1:])
	half := len(y) / 2
	s.placePulses(y[:half], first, depth+1)
	s.placePulses(y[half:], count-first, depth+1)
}

// synthesize applies the filter for the pitch and the filter for the spectrum.
//
// Parameters:
//   - c: the channel.
//   - f: the frame.
func (s *silkDecoder) synthesize(c *silkChannel, f *silkFrame) {
	for i := range s.subframes {
		sub, filter := &f.subs[i], f.filter
		if i < 2 && f.firstFilter != nil {
			filter = f.firstFilter
		}
		if f.isVoiced {
			s.applyPitch(c, f, filter, i)
		}

		start := silkHistory + i*s.subSize
		residual := s.residual[silkMaxLag+i*s.subSize:][:s.subSize]
		order := len(filter)
		for j, v := range residual {
			sum := float32(v * sub.gain)
			history := c.unlimited[start+j-order:][:order]
			for k, a := range filter {
				sum += float32(a * history[order-1-k])
			}
			c.unlimited[start+j] = sum
			c.output[start+j] = limit(sum)
		}
	}
}

// applyPitch adds the filtered samples of the last periods to the residual of a subframe.
//
// Parameters:
//   - c: the channel.
//   - f: the frame.
//   - filter: the filter for the spectrum.
//   - number: the number of the subframe.
func (s *silkDecoder) applyPitch(c *silkChannel, f *silkFrame, filter []float32, number int) {
	sub := &f.subs[number]
	start := silkMaxLag + number*s.subSize
	output := c.output[silkHistory-silkMaxLag:] // Now the indexes are the same as those of the residual.

	// The spectrum filter can be different from that of the samples in the last frame. Calculate their residual again.
	end, scale := silkMaxLag, f.filterScale
	if number >= 2 && f.interpolated != 4 {
		end, scale = silkMaxLag+2*s.subSize, 1
	}
	for j := start - sub.lag - pitchTaps/2; j < end; j++ {
		sum := output[j]
		for k, a := range filter {
			sum -= float32(a * c.output[silkHistory-silkMaxLag+j-k-1])
		}
		s.residual[j] = limit(sum) * scale / sub.gain
	}
	if end < start {
		change := f.subs[number-1].gain / sub.gain
		for j := end; j < start; j++ {
			s.residual[j] *= change
		}
	}
	for j := start; j < start+s.subSize; j++ {
		sum := s.residual[j]
		period := s.residual[j-sub.lag-pitchTaps/2:][:pitchTaps]
		for k, a := range sub.taps {
			sum += float32(a * period[pitchTaps-1-k])
		}
		s.residual[j] = sum
	}
}

// separate converts the middle channel and the side channel of the last frame to the left channel and the right channel.
//
// Parameters:
//   - left, right: the output.
func (s *silkDecoder) separate(left, right []float32) {
	// The filter needs two samples before the frame.
	first := silkHistory - len(left) - 2
	middle, side := s.channels[0].output[first:], s.channels[1].output[first:]
	last, next := s.lastWeights, s.weights
	change := silkStereoLength[s.bandwidth]
	for i := range left {
		w := next
		if i < change {
			for j := range w {
				w[j] = last[j] + float32(float32(i)*(next[j]-last[j]))/float32(change)
			}
		}
		m, d := middle[i+1], side[i+1]
		low := float32(w[0] * float32(0.25*(middle[i]+2*m+middle[i+2])))
		left[i] = limit(float32((1+w[1])*m) + d + low)
		right[i] = limit(float32((1-w[1])*m) - d - low)
	}
	s.lastWeights = next
}

// limit limits a sample to the range from -1 to 1.
//
// Parameters:
//   - v: the sample.
func limit(v float32) float32 { return min(max(v, -1), 1) }
