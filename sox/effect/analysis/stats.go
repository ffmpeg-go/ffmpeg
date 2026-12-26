// libSoX effect: stats   (c) 2009 robs@users.sourceforge.net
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

// Ported to Go from src/stats.c in sox_ng 14.9.0.1.

package analysis

import (
	"bytes"
	"fmt"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/ctext"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "stats", Usage: "[-b bits|-x bits|-s scale] [-w window-time] [-j]", New: newStats})
}

// stats is the effect "stats".
type stats struct {
	context  *effect.Context
	bits     int  // Show the levels as whole numbers with this number of bits, if it is not zero.
	hex      bool // Show the whole numbers with the base 16.
	window   float64
	scale    float64
	json     bool
	channels []*levels
}

// newStats makes the effect "stats".
func newStats(args []string) (effect.Effect, error) {
	s := &stats{window: .05, scale: 1}
	a := effect.Arguments{List: args}
	hexBits := 0
	for {
		option, value := a.Option("x:b:w:s:j")
		switch option {
		case 'x':
			hexBits = int(a.Limited("number of bits", value, 2, 32))
		case 'b':
			s.bits = int(a.Limited("number of bits", value, 2, 32))
		case 'w':
			s.window = a.Limited("window", value, .01, 10)
		case 's':
			s.scale = a.Limited("scale", value, -99, 99)
		case 'j':
			s.json = true
		case 0:
			if hexBits > 0 {
				s.bits, s.hex = hexBits, true
			}
			return s, a.Finish()
		}
	}
}

// Start implements [effect.Effect].
func (s *stats) Start(c *effect.Context) ([]effect.Processor, error) {
	s.context = c
	c.Out.Precision = c.In.Precision
	return effect.PerChannel(c, func(int) effect.Processor {
		l := &levels{
			owner: s, decay: libm.Exp(-1 / s.window / c.In.Rate), settled: int64(float64(5*s.window*c.In.Rate) + .5),
			low: peak{value: 2}, high: peak{value: -2}, quietest: 2,
		}
		s.channels = append(s.channels, l)
		return l
	}), nil
}

// peak is the minimum or the maximum of a signal.
type peak struct {
	value float64
	count int64   // The number of samples with this value.
	run   float64 // The number of samples with this value in the current or the last sequence.
	runs  float64 // The sum of the squares of the lengths of the sequences.
}

// add examines a sample.
//
// Parameters:
//   - v: the sample.
//   - last: the sample before it.
//   - exceeds: true if the sample is past the peak.
func (p *peak) add(v, last float64, exceeds bool) {
	switch {
	case exceeds:
		*p = peak{v, 1, 1, 0}
	case v == p.value:
		p.count++
		if v != last {
			p.run = 0
		}
		p.run++
	default:
		p.finish(last)
	}
}

// finish completes a sequence.
//
// Parameters:
//   - last: the last sample.
func (p *peak) finish(last float64) {
	if last == p.value {
		p.runs += float64(p.run * p.run)
	}
}

// levels has the statistics of one channel, or of all channels together. It is the processor for the effect "stats".
type levels struct {
	owner    *stats
	last     float64
	samples  int64
	settled  int64   // The number of samples before the mean power is correct.
	decay    float64 // The factor for the mean power after each sample.
	power    float64 // The mean power of the last samples.
	quietest float64 // The minimum and the maximum of the mean power.
	loudest  float64

	low, high    peak
	sum, squares float64
	ones, used   uint32 // The bits that are 1 in a sample, and the bits that are different from the sign.
}

// Flow implements [effect.Processor].
func (l *levels) Flow(in, out []int32) (int, int, error) {
	n := copy(out, in)
	for _, sample := range in[:n] {
		v := float64(float64(sample) * (1. / effect.Scale))
		l.low.add(v, l.last, v < l.low.value)
		l.high.add(v, l.last, v > l.high.value)
		square := float64(v * v)
		l.sum += v
		l.squares += square
		l.power = float64(l.power*l.decay) + float64((1-l.decay)*square)
		if l.samples >= l.settled {
			l.loudest, l.quietest = max(l.loudest, l.power), min(l.quietest, l.power)
		}
		l.last = v
		l.samples++
		l.ones |= uint32(sample)
		l.used |= uint32(sample ^ sample>>31)
	}
	return n, n, nil
}

// Stop implements [effect.Stopper]. The first channel writes the report for all channels.
func (l *levels) Stop() error {
	if s := l.owner; s.channels[0] == l {
		return s.report()
	}
	return nil
}

// peakLevel returns the largest magnitude.
func (l *levels) peakLevel() float64 { return max(-l.low.value, l.high.value) }

// offset returns the mean of the samples.
func (l *levels) offset() float64 { return l.sum / float64(l.samples) }

// effective returns the root of the mean power.
func (l *levels) effective() float64 { return math.Sqrt(l.squares / float64(l.samples)) }

// crest returns the ratio of the peak to the effective level.
func (l *levels) crest() float64 {
	if l.squares == 0 {
		return 1
	}
	return l.peakLevel() / l.effective()
}

// flatness returns the mean length of the sequences of samples that stay at a peak, in dB.
func (l *levels) flatness() float64 {
	return ctext.Decibels((l.low.runs + l.high.runs) / float64(l.low.count+l.high.count))
}

// depth returns the number of bits that the level uses, and the number of bits without the zeros at the end.
func (l *levels) depth() (used, total int) {
	total = 32
	for ones := l.ones; total > 0 && ones&1 == 0; ones >>= 1 {
		total--
	}
	used = total
	for bits := l.used << 1; int32(bits) > 0; bits <<= 1 {
		used--
	}
	return used, total
}

// combine returns the statistics of all channels together.
func (s *stats) combine() *levels {
	all := &levels{low: peak{value: 2}, high: peak{value: -2}, quietest: 2}
	for _, l := range s.channels {
		l.low.finish(l.last)
		l.high.finish(l.last)
		if l.samples <= l.settled {
			l.quietest = l.squares / float64(l.samples)
			l.loudest = l.quietest
		}
		all.quietest, all.loudest = min(all.quietest, l.quietest), max(all.loudest, l.loudest)
		all.low.value, all.high.value = min(all.low.value, l.low.value), max(all.high.value, l.high.value)
		all.low.count, all.high.count = all.low.count+l.low.count, all.high.count+l.high.count
		all.low.runs, all.high.runs = all.low.runs+l.low.runs, all.high.runs+l.high.runs
		all.samples += l.samples
		all.squares += l.squares
		all.ones |= l.ones
		all.used |= l.used
		if math.Abs(l.sum) > math.Abs(all.sum) {
			all.sum = l.sum
		}
	}
	return all
}

// report writes the statistics.
func (s *stats) report() error {
	if s.channels[0].samples == 0 {
		s.context.Warn("there is no sound")
		return nil
	}
	all := s.combine()
	var b bytes.Buffer
	if s.json {
		s.writeJSON(&b, all)
	} else {
		s.writeTable(&b, all)
	}
	_, err := b.WriteTo(s.context.Report)
	return err
}

// level returns the text for a level, in the format that the user selected.
//
// Parameters:
//   - v: the level.
func (s *stats) level(v float64) string {
	if s.bits == 0 {
		digits := 6
		if math.Abs(s.scale) >= 10 {
			digits = 5
		}
		return fmt.Sprintf(" %9.*f", digits, s.scale*v)
	}
	full := float64(int64(1) << (s.bits - 1))
	whole := int64(min(math.Floor(float64(v*full)+.5), full-1))
	if s.hex {
		return fmt.Sprintf(" %9s", strconv.FormatInt(whole, 16))
	}
	return fmt.Sprintf(" %9d", whole)
}

// writeTable writes the statistics as text. It has a column for each channel if there is more than one.
//
// Parameters:
//   - b: the destination.
//   - all: the statistics of all channels together.
func (s *stats) writeTable(b *bytes.Buffer, all *levels) {
	channels := s.channels
	switch len(channels) {
	case 1:
		channels = nil
	case 2:
		b.WriteString("             Overall     Left      Right\n")
	default:
		b.WriteString("             Overall")
		for i := range channels {
			fmt.Fprintf(b, "     Ch%-3d", i+1)
		}
		b.WriteByte('\n')
	}
	row := func(title string, value func(l *levels) string) {
		b.WriteString(title + value(all))
		for _, l := range channels {
			b.WriteString(value(l))
		}
		b.WriteByte('\n')
	}
	decimal := func(v float64) string {
		var text bytes.Buffer
		ctext.Printf(&text, "%10.2f", v)
		return text.String()
	}
	power := func(v float64) string { return decimal(ctext.Decibels(math.Sqrt(v))) }

	frames := s.channels[0].samples
	row("DC offset ", func(l *levels) string {
		if l == all {
			return s.level(all.sum / float64(frames))
		}
		return s.level(l.offset())
	})
	row("Min level ", func(l *levels) string { return s.level(l.low.value) })
	row("Max level ", func(l *levels) string { return s.level(l.high.value) })
	row("Pk lev dB ", func(l *levels) string { return decimal(ctext.Decibels(l.peakLevel())) })
	row("RMS lev dB", func(l *levels) string { return decimal(ctext.Decibels(l.effective())) })
	row("RMS Pk dB ", func(l *levels) string { return power(l.loudest) })
	row("RMS Tr dB ", func(l *levels) string {
		if l.quietest == 1 {
			return "         -"
		}
		return power(l.quietest)
	})
	row("Crest factor", func(l *levels) string {
		if l != all {
			return decimal(l.crest())
		}
		if len(channels) > 0 {
			return "       -"
		}
		return decimal(l.crest())[2:]
	})
	row("Flat factor", func(l *levels) string {
		if l == all {
			return decimal(l.flatness())[1:]
		}
		return decimal(l.flatness())
	})
	row("Pk count  ", func(l *levels) string {
		count := float64(l.low.count + l.high.count)
		if l == all {
			count /= float64(len(s.channels))
		}
		return fmt.Sprintf(" %9s", ctext.Compact(count))
	})
	row("Bit-depth ", func(l *levels) string {
		used, total := l.depth()
		width := 2
		if total < 10 {
			width = 3
		}
		return fmt.Sprintf("     %*d/%d", width, used, total)
	})
	fmt.Fprintf(b, "Num samples%9s\n", ctext.Compact(float64(frames)))
	fmt.Fprintf(b, "Length s   %9.3f\n", float64(frames)/s.context.In.Rate)
	fmt.Fprintf(b, "Scale max %s\n", s.level(1))
	fmt.Fprintf(b, "Window s   %9.3f\n", s.window)
}

// writeJSON writes the statistics as JSON. If there is no level, the result does not have the values that need a logarithm.
//
// Parameters:
//   - b: the destination.
//   - all: the statistics of all channels together.
func (s *stats) writeJSON(b *bytes.Buffer, all *levels) {
	print := func(format string, args ...any) { ctext.Printf(b, format, args...) }
	common := func(indent string, l *levels, offset float64) {
		print("%s\"dc_offset\": %g,\n", indent, offset)
		print("%s\"min_level\": %g,\n", indent, l.low.value)
		print("%s\"max_level\": %g,\n", indent, l.high.value)
		if all.peakLevel() != 0 {
			print("%s\"peak_level_db\": %g,\n", indent, ctext.Decibels(l.peakLevel()))
		}
		if all.squares != 0 {
			print("%s\"rms_level_db\": %g,\n", indent, ctext.Decibels(l.effective()))
		}
		if all.loudest != 0 {
			print("%s\"rms_peak_db\": %g,\n", indent, ctext.Decibels(math.Sqrt(l.loudest)))
		}
		if l.quietest != 0 {
			print("%s\"rms_trough_db\": %g,\n", indent, ctext.Decibels(math.Sqrt(l.quietest)))
		}
	}
	frames := s.channels[0].samples
	print("{\n  \"channel_count\": %d,\n  \"overall\": {\n", len(s.channels))
	common("    ", all, all.sum/float64(frames))
	print("    \"flat_factor\": %g,\n", all.flatness())
	used, total := all.depth()
	print("    \"bit_depth\": [%d, %d],\n", used, total)
	print("    \"num_samples\": %d,\n", frames)
	print("    \"length\": %g,\n", float64(frames)/s.context.In.Rate)
	print("    \"scale_max\": 1.0,\n    \"window\": %g\n  },\n  \"channels\": [\n", s.window)
	for i, l := range s.channels {
		print("    {\n")
		common("      ", l, l.offset())
		print("      \"crest_factor\": %g,\n", l.crest())
		print("      \"flat_factor\": %g,\n", l.flatness())
		print("      \"peak_count\": %d,\n", l.low.count+l.high.count)
		used, total := l.depth()
		print("      \"bit_depth\": [%d, %d]\n    }", used, total)
		if i < len(s.channels)-1 {
			print(",")
		}
		print("\n")
	}
	print("  ]\n}\n")
}
