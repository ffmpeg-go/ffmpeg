// Opus encoder
// Copyright (c) 2017 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/opus/enc_psy.c and libavcodec/opus/enc_utils.h in FFmpeg 9.1.

package opus

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	analysisSize  = 3 // The analysis always uses the largest transform. This is the logarithm of its number of short blocks.
	encoderSteps  = 145
	silentPackets = 48 // The largest number of short blocks in a packet.
)

// analysisStep contains the properties of one frame of the input for each band.
type analysisStep struct {
	isSilent bool
	energy   [2][maxBands]float32
	tone     [2][maxBands]float32 // It is large if a few frequencies have most of the energy.
	change   [2][maxBands]float32 // The increase of the energy.
	stereo   [maxBands]float32    // The difference between the channels.
	total    float32              // The sum of all changes.
}

// excitation is the effect of the last sounds in a band. It becomes smaller with the time.
type excitation struct{ level, initial, age float32 }

// analyzer looks at the next frames to find the best parameters for the encoder.
type analyzer struct {
	channels int
	size     int // The number of samples in a frame of the input, and in a step.
	bitRate  int
	lambda   float32 // The correction of the bit rate.

	excitations [2][maxBands]excitation
	filters     [2][maxBands][2]besselFilter
	window      [maxCeltFrame]float32 // The first half of the window.
	transform   *tx.Transform[float32]
	block       [2 * maxCeltFrame]float32
	spectrum    [2][maxCeltFrame]float32

	steps    []analysisStep
	ready    int   // The number of steps with a frame.
	waiting  int   // The number of frames after the last analysis.
	inflects []int // The steps with a large change.
}

// newAnalyzer makes an analyzer.
//
// Parameters:
//   - channels: the number of channels.
//   - size: the number of samples in a frame of the input.
//   - bitRate: the bit rate.
//   - delay: the largest delay in milliseconds.
func newAnalyzer(channels, size, bitRate int, delay float32) (*analyzer, error) {
	steps := math.Ceil(float64(float32(delay*SampleRate) / float32(1000*size)))
	a := &analyzer{channels: channels, size: size, bitRate: bitRate, lambda: 1, steps: make([]analysisStep, int(steps))}
	for i := range a.window {
		a.window[i] = float32(libm.Sin(math.Pi * float64(i) / (2*maxCeltFrame - 1)))
	}
	for c := range a.filters {
		for i := range a.filters[c] {
			a.filters[c][i] = [2]besselFilter{newBesselFilter(20, 100, false), newBesselFilter(19, 100, true)}
		}
	}
	var err error
	a.transform, err = newEncoderTransform(analysisSize)
	return a, err
}

// add analyzes the next frame. The result is true if a packet can start.
//
// Parameters:
//   - frames: the last frame of the last packet, and then the frames that are not in a packet.
func (a *analyzer) add(frames []inputFrame) bool {
	if a.ready == len(a.steps) {
		return true
	}
	count := maxCeltFrame / a.size
	if a.waiting++; a.waiting >= count {
		a.analyze(frames, a.ready-count+1)
		a.waiting = 0
	}
	a.ready++
	return a.ready == len(a.steps)
}

// analyze fills one step.
//
// Parameters:
//   - frames: refer to add.
//   - number: the number of the step.
func (a *analyzer) analyze(frames []inputFrame, number int) {
	s := &a.steps[number]
	for c := range a.channels {
		clear(a.block[:])
		// The step starts in the middle of the window.
		half := maxCeltFrame / a.size
		for i := max(number+1-half, 0); i < min(number+1+half, len(frames)); i++ {
			copy(a.block[(i-number-1+half)*a.size:], frames[i][c])
		}
		audiodsp.Window.Best(a.block[:], a.block[:maxCeltFrame], a.block[maxCeltFrame:], a.window[:])
		a.transform.Real(a.spectrum[c][:], a.block[:], 1)
	}

	s.isSilent = true
	for i, size := range celtRanges {
		size := int(size) << analysisSize
		start := int(celtBands[i]) << analysisSize
		for c := range a.channels {
			x := a.spectrum[c][start:][:size]
			energy, deviation := float32(0), float32(0)
			for _, v := range x {
				energy += float32(v * v)
			}
			average := energy / float32(size)
			for _, v := range x {
				d := average - float32(v*v)
				deviation += float32(d * d)
			}
			s.energy[c][i], s.tone[c][i] = sqrt32(energy), sqrt32(deviation)
			s.isSilent = s.isSilent && s.energy[c][i] == 0
		}
		if a.channels > 1 {
			sum, right := float32(0), a.spectrum[1][start:][:size]
			for j, v := range a.spectrum[0][start:][:size] {
				d := v - right[j]
				sum += float32(d * d)
			}
			s.stereo[i] = sqrt32(sum)
		}
	}
	for c := range a.channels {
		for i := range maxBands {
			energy := s.energy[c][i]
			for j := range a.filters[c][i] {
				energy = a.filters[c][i][j].filter(energy)
			}
			s.change[c][i] = a.excitations[c][i].add(float32(energy * energy))
			s.total += s.change[c][i]
		}
	}
}

// add adds a sound. The result is the increase of the level, or zero.
//
// Parameters:
//   - level: the square of the energy.
func (e *excitation) add(level float32) (change float32) {
	if level > e.level {
		change = level - e.level
		*e = excitation{level: level, initial: level}
	}
	if e.level > 0 {
		fall := min(max(1/libm.Exp32(e.age), e.initial/20), float32(float64(e.initial)/1.09))
		e.level = max(e.level-fall, 0)
		e.age++
	}
	return change
}

// findChanges finds the steps at which large changes occur. It divides the steps at the half of the change again and again.
//
// Parameters:
//   - target: the sum of the changes before the step to find.
//   - start, end: the range of steps.
func (a *analyzer) findChanges(target float32, start, end int) {
	if end-start <= 1 {
		return
	}
	sum := float32(0)
	for i := start; i < end; i++ {
		if sum += a.steps[i].total; sum > target {
			a.findChanges(target/2, start, i)
			a.inflects = append(a.inflects, i)
			a.findChanges(target/2, i+1, end)
			return
		}
	}
}

// packet selects the contents of the next packet. The usual packet contains one frame.
//
// Parameters:
//   - size: the logarithm of the number of short blocks in a usual frame.
//
// The results are the logarithm of the number of short blocks in a frame, and the number of frames in the packet. All frames of
// the packet are silent if isSilent is true.
func (a *analyzer) packet(size int) (frameSize, frames int, isSilent bool) {
	total := float32(0)
	for i := range a.steps[:a.ready] {
		total += a.steps[i].total
	}
	a.findChanges(total/2, 0, a.ready)

	if !a.steps[0].isSilent {
		return size, 1, false
	}
	silent := 0
	for silent < a.ready && a.steps[silent].isSilent {
		silent++
	}
	// As in FFmpeg, the last silent step does not go into a long packet.
	silent--
	for i := analysisSize; i > 0; i-- {
		samples := shortBlock << i
		if steps := samples / a.size; steps >= 1 && silent >= steps {
			return i, min(silent/steps, silentPackets*shortBlock/samples), true
		}
	}
	return size, 1, true
}

// hasChange tells if a large change occurs in the next frame. A frame that is not silent has one step.
func (a *analyzer) hasChange() bool {
	return len(a.inflects) > 0 && a.inflects[0] < 1
}

// remove removes the steps of a packet.
//
// Parameters:
//   - steps: the number of steps.
//   - frameSize: the number of samples in each frame of the packet.
//   - bits: the number of bits in the frame, or 0 for silent frames.
func (a *analyzer) remove(steps, frameSize, bits int) {
	clear(a.steps[copy(a.steps, a.steps[min(steps, len(a.steps)):]):])
	if bits > 0 {
		a.lambda *= float32(a.bitRate/(SampleRate/frameSize)) / float32(bits)
	}
	a.waiting = 0
	a.ready = max(a.ready-steps, 0)
	a.inflects = a.inflects[:0]
}

// besselFilter is a recursive filter of the second order.
type besselFilter struct {
	forward  [3]float32
	backward [2]float32
	input    [2]float32 // The last values.
	output   [2]float32
}

// newBesselFilter makes a filter.
//
// Parameters:
//   - frequency, rate: the limit frequency and the sample rate.
//   - isHighPass: true for a filter that removes the low frequencies.
func newBesselFilter(frequency, rate float32, isHighPass bool) besselFilter {
	const root = 1.7320508075688772 // The square root of 3.
	c := sqrt32(sqrt32(1.25) - 0.5)
	relative := float32(float32(1/c/float32(root))*frequency) / rate
	if isHighPass {
		relative = 0.5 - float32(float32(float32(root)*c)*frequency)/rate
	}
	w := float32(3 * float32(math.Tan(float64(float32(math.Pi*float64(relative))))))

	var f besselFilter
	f.forward[0] = w / (1 + w + w)
	f.forward[1] = 2 * f.forward[0]
	f.forward[2] = f.forward[0]
	f.backward[0] = float32(float32(2*f.forward[0]) * (1/w - 1))
	f.backward[1] = 1 - (f.forward[0] + f.forward[1] + f.forward[2] + f.backward[0])
	if isHighPass {
		f.forward[1] = -f.forward[1]
		f.backward[0] = -f.backward[0]
	}
	return f
}

// filter returns the next value of the output.
//
// Parameters:
//   - x: the next value of the input.
func (f *besselFilter) filter(x float32) float32 {
	y := float32(f.forward[0]*x) + float32(f.forward[1]*f.input[0]) + float32(f.forward[2]*f.input[1]) +
		float32(f.backward[0]*f.output[0]) + float32(f.backward[1]*f.output[1])
	f.input = [2]float32{x, f.input[0]}
	f.output = [2]float32{y, f.output[0]}
	return y
}
