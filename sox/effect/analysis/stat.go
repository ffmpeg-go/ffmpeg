// libSoX statistics "effect" file.
//
// July 5, 1991
// Copyright 1991 Lance Norskog And Sundry Contributors
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Lance Norskog And Sundry Contributors are not responsible for
// the consequences of using this software.

// Ported to Go from src/stat.c in sox_ng 14.9.0.1.

// Package analysis has the effects that measure a sound and do not change it.
package analysis

import (
	"bytes"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/ctext"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "stat", Usage: "[-s scale] [-rms] [-freq] [-v] [-d] [-a] [-j]", New: newStat})
}

// spectrumSize is the number of samples in each spectrum of the effect "stat".
const spectrumSize = 4096

// stat is the effect "stat". It is also its processor.
type stat struct {
	context    *effect.Context
	scale      float64
	relative   bool // Divide the results by the effective level.
	spectrum   bool // Write the spectrum of each block.
	volumeOnly bool // Write only the factor for the maximum volume.
	dump       bool // Write the samples with the base 16.
	json       bool

	samples    int64
	last       float64
	low, high  float64
	sum        float64
	absolute   float64 // The sum of the magnitudes.
	squares    float64
	delta      float64 // The sum of the differences between adjacent samples.
	deltas     float64 // The sum of the squares of the differences.
	deltaLow   float64 // The minimum difference. It is 0, because the first sample is compared with itself.
	deltaHigh  float64
	block      []float64 // The samples for the next spectrum.
	text       bytes.Buffer
	dumpColumn int
}

// newStat makes the effect "stat".
func newStat(args []string) (effect.Effect, error) {
	s := &stat{scale: effect.MaxSample}
	for ; len(args) > 0; args = args[1:] {
		switch args[0] {
		case "-v":
			s.volumeOnly, s.dump = true, false
		case "-d":
			s.volumeOnly, s.dump = false, true
		case "-rms":
			s.relative = true
		case "-freq":
			s.spectrum = true
		case "-j":
			s.json = true
		case "-a": // This option has no result in sox_ng.
		case "-s":
			if len(args) < 2 {
				return nil, effect.ErrUsage
			}
			var err error
			if s.scale, err = effect.ParseNumber("scale", args[1]); err != nil {
				return nil, err
			}
			args = args[1:]
		default:
			return nil, fmt.Errorf("%w: the option %s does not exist", effect.ErrUsage, args[0])
		}
	}
	return s, nil
}

// Start implements [effect.Effect].
func (s *stat) Start(c *effect.Context) ([]effect.Processor, error) {
	s.context = c
	c.Out.Precision = c.In.Precision
	return effect.Together(s), nil
}

// print adds text to the report.
//
// Parameters: refer to [ctext.Printf].
func (s *stat) print(format string, args ...any) { ctext.Printf(&s.text, format, args...) }

// Flow implements [effect.Processor].
func (s *stat) Flow(in, out []int32) (int, int, error) {
	n := copy(out, in)
	in = in[:n]
	if n > 0 && s.samples == 0 {
		s.last = float64(in[0]) / s.scale
		s.low, s.high = s.last, s.last
	}
	if s.spectrum {
		for _, sample := range in {
			s.block = append(s.block, float64(effect.ToFloat32(sample, &s.context.Clips)))
			if len(s.block) == spectrumSize {
				s.writeSpectrum()
			}
		}
	}
	if s.dump {
		s.writeSamples(in)
	}
	for _, sample := range in {
		v := float64(sample) / s.scale
		s.low, s.high = min(s.low, v), max(s.high, v)
		s.sum += v
		s.squares += float64(v * v)
		s.absolute += math.Abs(v)
		delta := math.Abs(v - s.last)
		s.deltaHigh = max(s.deltaHigh, delta)
		s.delta += delta
		s.deltas += float64(delta * delta)
		s.last = v
	}
	s.samples += int64(n)
	return n, n, s.flush()
}

// flush moves the text to the report.
func (s *stat) flush() error {
	_, err := s.text.WriteTo(s.context.Report)
	return err
}

// writeSamples writes samples with the base 16.
//
// Parameters:
//   - samples: the samples.
func (s *stat) writeSamples(samples []int32) {
	for _, v := range samples {
		fmt.Fprintf(&s.text, "%08x ", uint64(int64(v)))
		if s.dumpColumn++; s.dumpColumn == 6 {
			s.text.WriteByte('\n')
			s.dumpColumn = 0
		}
	}
}

// writeSpectrum writes the frequencies of the block and their power, and empties the block.
func (s *stat) writeSpectrum() {
	width := float32(s.context.In.Rate / spectrumSize)
	for i, power := range dsp.PowerSpectrum(s.block)[:spectrumSize/2] {
		s.print("%f  %f\n", float64(width*float32(i)), float64(float32(power)))
	}
	s.block = s.block[:0]
}

// Stop implements [effect.Stopper]. It writes the report.
func (s *stat) Stop() error {
	if len(s.block) > 0 {
		s.block = append(s.block, make([]float64, spectrumSize-len(s.block))...)
		s.writeSpectrum()
	}
	middle, effective := float64(s.low/2)+float64(s.high/2), 0.
	count := float64(s.samples)
	if s.relative {
		effective = math.Sqrt(s.squares / count)
		factor := 1 / effective
		for _, v := range []*float64{&s.low, &s.high, &middle, &s.absolute, &s.sum, &s.deltaLow, &s.deltaHigh, &s.delta} {
			*v *= factor
		}
		s.squares *= float64(factor * factor)
		s.deltas *= float64(factor * factor)
		s.scale *= effective
	}
	r := results{stat: s, middle: middle, effective: effective, count: count, peak: max(-s.low, s.high)}
	if r.volume = effect.MaxSample / float64(r.peak*s.scale); r.peak <= 0 {
		r.volume = 0
	}
	frequency := math.Sqrt(s.deltas/s.squares) * s.context.In.Rate / (2 * math.Pi)
	if r.frequency = math.MinInt32; frequency < math.MaxInt32 { // SoX shows this value for silence too.
		r.frequency = int(frequency)
	}
	switch {
	case s.json:
		r.writeJSON()
	case s.volumeOnly && r.peak > 0:
		s.print("%.3f\n", r.volume)
	default:
		if s.dump {
			s.print("\n\n")
		}
		r.writeText()
	}
	return s.flush()
}

// results has the values that the effect calculates at the end.
type results struct {
	*stat
	middle    float64 // The middle between the minimum and the maximum.
	effective float64 // The root of the mean power, if the results are relative to it.
	count     float64
	peak      float64
	volume    float64 // The factor for the maximum volume without clipping, or 0 for silence.
	frequency int     // An approximate frequency.
}

// mean divides a sum by the number of samples.
//
// Parameters:
//   - sum: the sum.
func (r *results) mean(sum float64) float64 {
	if r.count == 0 {
		return 0
	}
	return sum / r.count
}

// seconds returns the length of the sound.
func (r *results) seconds() float64 {
	return r.count / r.context.In.Rate / float64(r.context.In.Channels)
}

// writeText writes the results as text.
func (r *results) writeText() {
	r.print("Samples read:      %12d\n", r.samples)
	r.print("Length (seconds):  %12.6f\n", r.seconds())
	if r.relative {
		r.print("Scaled by rms:     %12.6f\n", r.effective)
	} else {
		r.print("Scaled by:         %12.1f\n", r.scale)
	}
	for _, row := range []struct {
		title string
		value float64
	}{
		{"Maximum amplitude:", r.high},
		{"Minimum amplitude:", r.low},
		{"Midline amplitude:", r.middle},
		{"Mean    norm:     ", r.mean(r.absolute)},
		{"Mean    amplitude:", r.mean(r.sum)},
		{"RMS     amplitude:", math.Sqrt(r.mean(r.squares))},
		{"Maximum delta:    ", r.deltaHigh},
		{"Minimum delta:    ", r.deltaLow},
		{"Mean    delta:    ", r.delta / (r.count - 1)},
		{"RMS     delta:    ", math.Sqrt(r.deltas / (r.count - 1))},
	} {
		r.print("%s %12.6f\n", row.title, row.value)
	}
	r.print("Rough   frequency: %12d\n", r.frequency)
	if r.peak > 0 {
		r.print("Volume adjustment: %12.3f\n", r.volume)
	}
}

// writeJSON writes the results as JSON.
func (r *results) writeJSON() {
	r.print("{\n  \"samples_read\": %d,\n", r.samples)
	row := func(name string, value float64) { r.print("  \"%s\": %g,\n", name, value) }
	row("length", r.seconds())
	if r.relative {
		row("scaled_by_rms", r.effective)
	} else {
		row("scaled_by", r.scale)
	}
	row("maximum_amplitude", r.high)
	row("minimum_amplitude", r.low)
	row("midline_amplitude", r.middle)
	if r.count > 0 {
		row("mean_norm", r.absolute/r.count)
		// Without the rounding to the size of a sample, the mean of a symmetrical wave is a very small number, not 0.
		row("mean_amplitude", math.Round(r.sum/r.count*-effect.Scale)/-effect.Scale)
		row("rms_amplitude", math.Sqrt(r.squares/r.count))
	}
	if r.count > 1 {
		row("maximum_delta", r.deltaHigh)
		row("minimum_delta", r.deltaLow)
		row("mean_delta", r.delta/(r.count-1))
		row("rms_delta", math.Sqrt(r.deltas/(r.count-1)))
	}
	if r.peak > 0 {
		r.print("  \"rough_frequency\": %d,\n  \"volume_adjustment\": %g\n}\n", r.frequency, r.volume)
	} else {
		r.print("  \"rough_frequency\": %d\n}\n", r.frequency)
	}
}
