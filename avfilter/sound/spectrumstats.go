// the filter aspectralstats, which measures the spectrum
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

// Ported to Go from libavfilter/af_aspectralstats.c in FFmpeg 9.1.

package sound

import (
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "aspectralstats", Description: "Show frequency domain statistics about audio frames.",
		Options: []string{"win_size", "win_func", "overlap", "measure"}, Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads,
		New: newSpectrumStatistics,
	})
}

// spectrumMeasures has the names of the values that the filter aspectralstats measures.
var spectrumMeasures = []string{
	"mean", "variance", "centroid", "spread", "skewness", "kurtosis", "entropy", "flatness", "crest", "flux", "slope", "decrease", "rolloff",
}

// spectrumStatistics is the filter aspectralstats. It puts data about the spectrum into the metadata.
type spectrumStatistics struct {
	overlapped
	measured int // The bit i is for the name i in [spectrumMeasures].
	forward  *tx.Transform[float32]
	block    []tx.Complex[float32]
	spectrum []tx.Complex[float32]
	levels   []float32
	previous [][]float32 // The levels of the previous block, for each channel.
}

// newSpectrumStatistics makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newSpectrumStatistics(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	const allMeasures = math.MaxUint32
	names := map[string]int{"none": 0, "all": allMeasures}
	for i, name := range spectrumMeasures {
		names[name] = 1 << i
	}
	s := &spectrumStatistics{measured: avutil.Flags(o, "measure", allMeasures, names)}
	s.context, s.push = c, s.measure
	return s, s.setWindow(window.Function(o.NamedInt("win_func", int(window.Hann), 0, int(window.Kaiser), window.Names)), o.Int("win_size", 2048, 32, 65536),
		single(o, "overlap", 0.5, 0, 1))
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *spectrumStatistics) ConfigureOutput(out *avfilter.Link) (err error) {
	s.makeBlocks()
	s.block, s.spectrum, s.levels = make([]tx.Complex[float32], s.size), make([]tx.Complex[float32], s.size), make([]float32, s.size/2)
	s.previous = make([][]float32, out.Layout.Channels)
	for i := range s.previous {
		s.previous[i] = make([]float32, s.size/2)
	}
	s.forward, err = tx.New[float32](tx.FFT, s.size, false, 1, 0)
	return err
}

// measure puts the values into the metadata of a frame and sends the frame.
//
// Parameters:
//   - frame: the frame.
func (s *spectrumStatistics) measure(frame *avutil.Frame) error {
	s.receive(frame)
	scale := 1 / float32(s.size)
	for c, input := range s.inputs {
		for i, v := range input {
			s.block[i] = tx.Complex[float32]{Re: v * s.window[i]}
		}
		s.forward.Complex(s.spectrum, s.block, 1)
		for i := range s.levels {
			v := s.spectrum[i]
			s.levels[i] = libm.Hypot32(v.Re*scale, v.Im*scale)
		}
		for i, value := range measureSpectrum(s.levels, s.previous[c], frame.SampleRate/2) {
			if s.measured>>i&1 != 0 {
				frame.Metadata.Set("lavfi.aspectralstats."+strconv.Itoa(c+1)+"."+spectrumMeasures[i], avutil.Format("%.6g", float64(value)))
			}
		}
		copy(s.previous[c], s.levels)
	}
	return s.context.Outputs[0].Push(frame)
}

// ratio returns the quotient of two numbers, or a different value if the denominator is too small.
//
// Parameters:
//   - a, b: the numbers.
//   - other: the different value.
func ratio(a, b, other float32) float32 {
	if b <= singleEpsilon {
		return other
	}
	return a / b
}

// singleEpsilon is the distance between 1 and the next number with 32 bits.
const singleEpsilon = 0x1p-23

// measureSpectrum calculates the values for [spectrumMeasures].
//
// Parameters:
//   - levels: the level for each frequency.
//   - previous: the levels of the previous block.
//   - limit: the frequency in Hz after the last level.
func measureSpectrum(levels, previous []float32, limit int) (out [13]float32) {
	m, size := mathOf[float32](), float32(len(levels))
	step := float32(limit) / size
	var sum, moment, entropy, logarithms, raised, largest, change, decrease, rest float32
	for i, v := range levels {
		sum += v
		moment += float32(float32(v*float32(i)) * step)
		logarithm := m.log(v + singleEpsilon)
		entropy += float32(v * logarithm)
		logarithms += logarithm
		raised += v + singleEpsilon
		largest = max(largest, v)
		change += square(v - previous[i])
		if i > 0 {
			decrease += (v - levels[0]) / float32(i)
			rest += v
		}
	}
	mean, centroid := sum/size, ratio(moment, sum, 1)

	// These sums use the mean value and the centroid.
	var variance, second, third, fourth, slope, squares, part float32
	middle, edge, rolloff := float32(size*0.5), sum*0.85, -1
	for i, v := range levels {
		distance := float32(float32(i)*step) - centroid
		variance += square(v - mean)
		second += float32(v * square(distance))
		third += float32(v * float32(square(distance)*distance))
		fourth += float32(v * square(square(distance)))
		position := (float32(i) - middle) / middle
		slope += float32(position * (v - mean))
		squares += square(position)
		if part += v; part >= edge && rolloff < 0 {
			rolloff = i
		}
	}
	spread := float32(1)
	if sum > singleEpsilon {
		spread = m.sqrt(second / sum)
	}
	return [13]float32{
		mean, variance / size, centroid, spread, ratio(third, float32(sum*float32(square(spread)*spread)), 1),
		ratio(fourth, float32(sum*square(square(spread))), 1), ratio(-entropy, m.log(size), 1),
		ratio(m.exp(logarithms/size), raised/size, 0), ratio(largest, mean, 0), m.sqrt(change), ratio(slope, squares, 0),
		ratio(decrease, rest, 0), float32(max(rolloff, 0)) * step,
	}
}

// square returns the square of a number.
//
// Parameters:
//   - x: the number.
func square(x float32) float32 { return float32(x * x) }
