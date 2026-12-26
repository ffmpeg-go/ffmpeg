// Filter that divides sound into bands of frequencies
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

// Ported to Go from libavfilter/af_acrossover.c in FFmpeg 9.1.

package sound

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "acrossover", Description: "Split audio into per-bands streams.",
		Options: []string{"split", "order", "level", "gain", "precision"}, Inputs: avfilter.AudioPads, New: newCrossover,
	})
}

// maxSplits is the largest number of limits between the bands.
const maxSplits = 16

// crossover sends each band of the frequencies to a different output. The sum of all outputs has the same volume as the
// input.
type crossover struct {
	context   *avfilter.Context
	splits    []float32 // The limits between the bands in Hz.
	gains     []float32 // The gain of each band.
	level     float32
	pairs     int // Half of the order of the filters.
	precision int
	process   func(in *avutil.Frame, out []*avutil.Frame)
}

// newCrossover makes the filter acrossover.
func newCrossover(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	orders := map[string]int{}
	for i, name := range []string{"2nd", "4th", "6th", "8th", "10th", "12th", "14th", "16th", "18th", "20th"} {
		orders[name] = i
	}
	s := &crossover{
		context: c, level: float32(o.Float("level", 1, 0, 1)), pairs: o.NamedInt("order", 1, 0, 9, orders) + 1,
		precision: o.NamedInt("precision", 0, 0, 2, map[string]int{"auto": 0, "float": 1, "double": 2}),
	}
	parts := func(name, value string) []string {
		return strings.FieldsFunc(o.String(name, value), func(r rune) bool { return r == ' ' || r == '|' })
	}
	splits, gains := parts("split", "500"), parts("gain", "1.f")
	for i, text := range splits[:min(len(splits), maxSplits)] {
		split, _, ok := leadingNumber(text)
		if !ok || !(split > 0) || split > math.MaxFloat32 {
			return nil, fmt.Errorf("frequency %d: %q is not a positive number", i, text)
		}
		if i > 0 && split <= s.splits[i-1] {
			return nil, fmt.Errorf("frequency %d: %s is not larger than the frequency before it", i, text)
		}
		s.splits = append(s.splits, split)
	}
	for i := range len(s.splits) + 1 {
		gain := float32(1)
		if i < len(gains) {
			value, unit, ok := leadingNumber(gains[i])
			if gain = value; strings.HasPrefix(unit, "dB") {
				gain = libm.Exp32(float32(float64(value) * math.Ln10 / 20))
			}
			if !ok || !(max(gain, -gain) <= math.MaxFloat32) {
				return nil, fmt.Errorf("gain %d: %q is not a number", i, gains[i])
			}
		}
		s.gains = append(s.gains, gain)
	}
	c.SetOutputs(avfilter.NumberedPads("out", avutil.MediaAudio, len(s.gains)))
	return s, nil
}

// leadingNumber reads the number at the start of a text. The result rest is the text after the number.
//
// Parameters:
//   - text: the text.
func leadingNumber(text string) (value float32, rest string, ok bool) {
	for end := len(text); end > 0; end-- {
		if v, err := strconv.ParseFloat(text[:end], 32); err == nil {
			return float32(v), text[end:], true
		}
	}
	return 0, text, false
}

// Negotiate implements [avfilter.Negotiator].
func (s *crossover) Negotiate() error {
	formats := []avutil.SampleFormat{avutil.SampleFloatPlanar, avutil.SampleDoublePlanar}
	if s.precision > 0 {
		formats = formats[s.precision-1:][:1]
	}
	s.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(formats...)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *crossover) ConfigureInput(in *avfilter.Link) error {
	if in.SampleFormat == avutil.SampleFloatPlanar {
		s.process = newBandSplitter[float32](s, in).process
	} else {
		s.process = newBandSplitter[float64](s, in).process
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (s *crossover) Activate() error {
	var bands []*avutil.Frame
	return s.context.Distribute(func(output int, frame *avutil.Frame) (*avutil.Frame, error) {
		if bands == nil {
			bands = make([]*avutil.Frame, len(s.gains))
			for i, out := range s.context.Outputs {
				bands[i] = out.NewAudioFrame(frame.Samples)
				bands[i].PTS = frame.PTS
			}
			s.process(frame, bands)
		}
		return bands[output], nil
	})
}

// cascade is a sequence of filters of the second order with one limit frequency.
type cascade[F float32 | float64] []struct{ a, b [3]F }

// newCascade makes filters with the same type and with different qualities.
//
// Parameters:
//   - design: returns the coefficients for the sine divided by the double quality, and for the cosine.
//   - split: the limit frequency.
//   - rate: the sample rate.
//   - qualities: the quality of each filter.
func newCascade[F float32 | float64](design func(alpha, cosine float64) biquadCoefficients, split float32, rate int, qualities []float64) cascade[F] {
	omega := 2 * math.Pi * float64(split) / float64(rate)
	sine, cosine := libm.Sin(omega), libm.Cos(omega)
	filters := make(cascade[F], len(qualities))
	for i, q := range qualities {
		c := design(sine/(2*q), cosine)
		for j := range 3 {
			filters[i].a[j], filters[i].b[j] = F(c.a[j]/c.a[0]), F(c.b[j]/c.a[0])
		}
	}
	return filters
}

// process applies the filters to samples.
//
// Parameters:
//   - states: the state of each filter.
//   - in, out: the samples. They can be the same.
func (c cascade[F]) process(states [][4]F, in, out []F) {
	for i := range c {
		transposedForm2(c[i].a, c[i].b, &states[i], in, out)
		in = out
	}
}

// These functions design the three types of filters.
var (
	crossoverLowPass = func(alpha, cosine float64) biquadCoefficients {
		return biquadCoefficients{
			a: [3]float64{1 + alpha, -2 * cosine, 1 - alpha}, b: [3]float64{(1 - cosine) / 2, 1 - cosine, (1 - cosine) / 2},
		}
	}
	crossoverHighPass = func(alpha, cosine float64) biquadCoefficients {
		return biquadCoefficients{
			a: [3]float64{1 + alpha, -2 * cosine, 1 - alpha}, b: [3]float64{(1 + cosine) / 2, -1 - cosine, (1 + cosine) / 2},
		}
	}
	crossoverAllPass = func(alpha, cosine float64) biquadCoefficients {
		return biquadCoefficients{
			a: [3]float64{1 + alpha, -2 * cosine, 1 - alpha}, b: [3]float64{1 - alpha, -2 * cosine, 1 + alpha},
		}
	}
)

// crossoverQualities returns the qualities of a Linkwitz-Riley filter, which is a Butterworth filter that occurs two times.
//
// Parameters:
//   - pairs: half of the order of the filter.
//
// The result phase has the qualities of the all-pass filter with the same phase. For an odd number of pairs, this filter also
// has a part of the first order, which is not in the result.
func crossoverQualities(pairs int) (qualities, phase []float64) {
	if pairs%2 != 0 {
		qualities = []float64{0.5}
	}
	order := float64(pairs)
	for i := pairs/2 - 1; i >= 0; i-- {
		q := 1 / (-2 * libm.Cos(math.Pi*(2*float64(i+1)+order-1)/(2*order)))
		qualities, phase = append(qualities, q, q), append(phase, q)
	}
	return qualities, phase
}

// bandSplitter divides samples into bands.
type bandSplitter[F float32 | float64] struct {
	gains          []F
	level          F
	low, high, all []cascade[F]               // One for each limit.
	states         []map[splitterStage][][4]F // One for each channel.
}

// splitterStage identifies the use of a cascade.
type splitterStage struct {
	kind        splitterKind
	band, split int // The output, and the limit frequency.
}

// splitterKind is the type of a cascade.
type splitterKind int

const (
	splitterLow splitterKind = iota
	splitterHigh
	splitterAll
)

// newBandSplitter designs the filters.
//
// Parameters:
//   - s: the filter.
//   - in: the input.
func newBandSplitter[F float32 | float64](s *crossover, in *avfilter.Link) *bandSplitter[F] {
	b := &bandSplitter[F]{level: F(s.level)}
	odd := s.pairs%2 != 0
	for i, gain := range s.gains {
		if odd && i%2 != 0 { // These bands have the opposite phase.
			gain = -gain
		}
		b.gains = append(b.gains, F(gain))
	}
	qualities, phase := crossoverQualities(s.pairs)
	for _, split := range s.splits {
		all := newCascade[F](crossoverAllPass, split, in.SampleRate, phase)
		if odd {
			pole := libm.Exp(-(2 * math.Pi * float64(split) / float64(in.SampleRate)))
			first := make(cascade[F], 1)
			first[0].a, first[0].b = [3]F{1, F(-pole), 0}, [3]F{F(-pole), 1, 0}
			all = append(first, all...)
		}
		b.all = append(b.all, all)
		b.low = append(b.low, newCascade[F](crossoverLowPass, split, in.SampleRate, qualities))
		b.high = append(b.high, newCascade[F](crossoverHighPass, split, in.SampleRate, qualities))
	}
	b.states = make([]map[splitterStage][][4]F, in.Layout.Channels)
	for i := range b.states {
		b.states[i] = map[splitterStage][][4]F{}
	}
	return b
}

// state returns the state of a cascade.
//
// Parameters:
//   - channel: the channel.
//   - stage: the use of the cascade.
//   - c: the cascade.
func (b *bandSplitter[F]) state(channel int, stage splitterStage, c cascade[F]) [][4]F {
	states := b.states[channel][stage]
	if states == nil {
		states = make([][4]F, len(c))
		b.states[channel][stage] = states
	}
	return states
}

// process divides a frame.
//
// Parameters:
//   - in: the frame.
//   - out: the frames for the bands.
func (b *bandSplitter[F]) process(in *avutil.Frame, out []*avutil.Frame) {
	for c, plane := range in.Data {
		bands := make([][]F, len(out))
		for i, frame := range out {
			bands[i] = avutil.View[F](frame.Data[c])[:in.Samples]
		}
		for i, x := range avutil.View[F](plane)[:in.Samples] {
			bands[0][i] = x * b.level
		}
		for band, samples := range bands {
			// Each step divides the remaining frequencies into this band and the next bands.
			if band < len(b.low) {
				b.high[band].process(b.state(c, splitterStage{splitterHigh, band, band}, b.high[band]), samples, bands[band+1])
				b.low[band].process(b.state(c, splitterStage{splitterLow, band, band}, b.low[band]), samples, samples)
			}
			// The filters for the higher limits change the phase of the other bands. Do the same change here.
			for split := band + 1; split < len(b.all); split++ {
				b.all[split].process(b.state(c, splitterStage{splitterAll, band, split}, b.all[split]), samples, samples)
			}
			for i := range samples {
				samples[i] *= b.gains[band]
			}
		}
	}
}
