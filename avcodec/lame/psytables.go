// LAME, tables of the psychoacoustic model
// Copyright (c) 1999-2000 Mark Taylor
// Copyright (c) 2001-2002 Naoki Shibata
// Copyright (c) 2000-2003 Takehiro Tominaga
// Copyright (c) 2000-2012 Robert Hegemann
// Copyright (c) 2000-2005 Gabriel Bouvigne
// Copyright (c) 2000-2005 Alexander Leidinger
// Copyright (c) 1999 Albert L Faber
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

// Ported to Go from libmp3lame/psymodel.c, libmp3lame/quantize_pvt.c and libmp3lame/util.c in LAME 3.100.

package lame

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const maxPartitions = 64 // The psychoacoustic model combines the frequencies into this number of partitions or less.

// partitions describes the partitions of a transform. Each one is approximately one third of a critical band. It is
// PsyConst_CB2SB_t in LAME.
type partitions struct {
	count   int
	lines   [maxPartitions]int     // The number of frequencies.
	inverse [maxPartitions]float32 // The inverse of this number.
	demask  [maxPartitions]float32 // The decrease of the masking between the mid and side channels.
	quiet   [maxPartitions]float32 // The threshold in quiet.
	slope   [maxPartitions]float32 // The correction of the threshold for the frequency.
	tonal   [maxPartitions]float32 // The largest threshold for the energy of the loudest frequency. It is minval in LAME.

	// The masking of a partition is a sum of the energies from first to last. The factors for all partitions are in spread.
	first, last [maxPartitions]int
	spread      []float32
}

// bark converts a frequency to the Bark scale. It is freq2bark in LAME.
//
// Parameters:
//   - frequency: the frequency in Hz.
func bark(frequency float32) float32 {
	f := float32(float64(max(frequency, 0)) * 0.001)
	return float32(float64(13.0*math.Atan(.76*float64(f))) + float64(3.5*math.Atan(float64(f*f)/(7.5*7.5))))
}

// stereoDemask calculates the decrease of the masking between the mid and side channels.
//
// Parameters:
//   - frequency: the frequency in Hz.
func stereoDemask(frequency float32) float32 {
	x := min(float64(bark(frequency)), 15.5) / 15.5
	return float32(math.Pow(10.0, float64(1.25*(1-libm.Cos(math.Pi*x)))-2.5))
}

// spreading returns the masking at a distance from a frequency. It is s3_func in LAME.
//
// Parameters:
//   - distance: the distance in Bark.
func spreading(distance float32) float32 {
	d := distance
	if d >= 0 {
		d *= 3
	} else {
		d *= 1.5
	}
	x := float32(0)
	if d >= 0.5 && d <= 2.5 {
		t := d - 0.5
		x = float32(8.0 * (float64(t*t) - float64(2.0*float64(t))))
	}
	d = float32(float64(d) + 0.474)
	y := float32(15.811389 + float64(7.5*float64(d)) - float64(17.5*math.Sqrt(1.0+float64(d*d))))
	if y <= -60 {
		return 0
	}
	return float32(float64(float32(libm.Exp(float64(x+y)*(math.Ln10/10)))) / .6609193)
}

// bandMap tells how the partitions are divided between the scale factor bands.
type bandMap struct {
	partitions int
	ends       []int     // The partition that contains the end of each band.
	weights    []float32 // The part of this partition that is in the band.
}

// divide finds the partitions, and their relation to the scale factor bands. It is init_numline in LAME.
//
// Parameters:
//   - rate: the sample rate.
//   - size: the number of samples in the transform.
//   - lines: the number of lines of the MDCT.
//   - edges: the first line of each band.
func (p *partitions) divide(rate, size, lines int, edges []int) *bandMap {
	const width = .34 // The width of a partition in Bark.
	each := float32(rate) / float32(size)
	starts := []float32{}
	partition := make([]int, size/2+1)
	for start := 0; start <= size/2; p.count++ {
		first := bark(each * float32(start))
		starts = append(starts, each*float32(start))
		end := start
		for end <= size/2 && float64(bark(each*float32(end))-first) < width {
			partition[end] = p.count
			end++
		}
		n := end - start
		p.lines[p.count], p.inverse[p.count] = n, 1/float32(n)
		p.demask[p.count] = stereoDemask(each * float32(start+n/2))
		start = end
	}
	starts = append(starts, each*float32(size/2))

	m := &bandMap{partitions: p.count}
	for _, edge := range edges[1:] {
		last := min(int(math.Floor(.5+float64(float64(float32(size)/float32(2*lines))*(float64(edge)-.5)))), size/2)
		end := partition[last]
		weight := (float32(float32(rate)/float32(2*lines)*float32(edge)) - starts[end]) / (starts[end+1] - starts[end])
		m.ends, m.weights = append(m.ends, end), append(m.weights, min(max(weight, 0), 1))
	}
	return m
}

// newPartitions makes the tables for the partitions. It is a part of psymodel_init in LAME.
//
// Parameters:
//   - s: the settings of the encoder.
//   - short: true for the short transform.
func newPartitions(s *settings, short bool) (*partitions, *bandMap) {
	p := new(partitions)
	size, lines, edges := longTransform, granuleSize, s.long[:]
	if short {
		size, lines, edges = shortTransform, granuleSize/3, s.short[:]
	}
	m := p.divide(s.sampleRate, size, lines, edges)

	var centers, widths [maxPartitions]float32
	each := float32(s.sampleRate) / float32(size)
	at := 0
	for i := range p.count {
		end := at + p.lines[i]
		centers[i] = float32(.5 * float64(bark(each*float32(at))+bark(each*float32(end-1))))
		widths[i] = bark(float32(float64(each)*(float64(end)-.5))) - bark(float32(float64(each)*(float64(at)-.5)))

		least := math.MaxFloat32
		for ; at < end; at++ {
			frequency := float32(float64(float32(s.sampleRate)*float32(at)) / (1000 * float64(size)))
			level := float32(math.Pow(10, 0.1*float64(s.quietLevel(frequency*1000)-20)))
			least = min(least, float64(level*float32(p.lines[i])))
		}
		p.quiet[i] = float32(least)
		p.tonal[i] = float32(math.Pow(10, s.tonalLevel(centers[i], short)/10) * float64(p.lines[i]))
		p.slope[i] = libm.Pow32(10, s.maskSlope*(float32(p.count-i)/float32(p.count))*0.1)
	}

	for i := range p.count {
		norm := float32(1)
		if short {
			const low, high, levelLow, levelHigh float32 = 13, 24, -8.25, -4.5
			level := levelLow
			if v := centers[i]; v >= low {
				level = float32(levelHigh*(v-low))/(high-low) + float32(levelLow*(high-v))/(high-low)
			}
			norm = float32(math.Pow(10, float64(level)/10))
		}
		var row [maxPartitions]float32
		p.first[i] = -1
		for j := range p.count {
			if row[j] = float32(spreading(centers[i]-centers[j])*widths[j]) * norm; row[j] > 0 {
				if p.first[i] < 0 {
					p.first[i] = j
				}
				p.last[i] = j
			}
		}
		p.spread = append(p.spread, row[p.first[i]:p.last[i]+1]...)
	}
	return p, m
}

// tonalLevel calculates the level of the field tonal of partitions in dB.
//
// Parameters:
//   - center: the center of the partition in Bark.
//   - short: true for the short transform.
func (s *settings) tonalLevel(center float32, short bool) float64 {
	if s.sampleRate < 44000 {
		return 30 - 8
	}
	x := 20 * (float64(center/10) - 1)
	if short {
		x = float64(7 * (float64(center/12) - 1))
		if center > 12 {
			x *= 1 + float64(math.Log(1+x)*3.1)
		} else if center < 12 {
			x *= 1 + float64(math.Log(1-x)*2.3)
		}
	}
	if x > 6 {
		x = 30
	}
	return max(x, float64(-s.minValue)) - 8
}

// newEqualLoudness calculates the weight of each frequency for the loudness.
//
// Parameters:
//   - s: the settings of the encoder.
func newEqualLoudness(s *settings) *[longTransform / 2]float32 {
	w := new([longTransform / 2]float32)
	each := float32(float32(s.sampleRate) / longTransform)
	frequency, sum := float32(0), float32(0)
	for i := range w {
		frequency += each
		w[i] = float32(1 / math.Pow(10, float64(s.quietLevel(frequency)/10)))
		sum += w[i]
	}
	sum = 1 / sum
	for i := range w {
		w[i] *= sum
	}
	return w
}
