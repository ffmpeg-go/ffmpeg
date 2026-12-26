// Copyright (C) 2006 Jean-Marc Valin
// The file COPYING has the licence.

// Ported to Go from libspeexdsp/filterbank.c in SpeexDSP 1.2.1.

package speex

import "github.com/avsuite-go/ffmpeg/internal/libm"

// bandCount is the number of bands in a [bank].
const bandCount = 24

// bank divides a spectrum into bands that are equally wide for the human ear (the Bark scale). Adjacent bands overlap.
type bank struct {
	lines []line
}

// line shows how much one frequency is a part of a band and of the subsequent band.
type line struct {
	band       int
	this, next float32
}

// newBank makes the bands.
//
// Parameters:
//   - rate: the sample rate.
//   - n: the number of frequencies.
func newBank(rate, n int) *bank {
	b := &bank{lines: make([]line, n)}
	step := float32(rate) / float32(2*n)
	highest := bark(float32(rate) / 2)
	width := highest / (bandCount - 1)
	for i := range b.lines {
		position := bark(float32(i) * step)
		if position > highest {
			break
		}
		band, next := int(position/width), float32(1)
		if band > bandCount-2 {
			band = bandCount - 2
		} else {
			next = (position - float32(float32(band)*width)) / width
		}
		b.lines[i] = line{band, 1 - next, next}
	}
	return b
}

// bark returns the position of a frequency on the Bark scale.
//
// Parameters:
//   - f: the frequency in Hz.
func bark(f float32) float32 {
	low := float64(float32(13.1)) * libm.Atan2(float64(float32(.00074)*f), 1)
	high := float64(float32(2.24)) * libm.Atan2(float64(float32(f*f)*1.85e-8), 1)
	return float32(float64(low) + float64(high) + float64(float32(1e-4)*f))
}

// sum calculates the power in each band.
//
// Parameters:
//   - power: the power of each frequency.
//   - bands: receives the power of the bands.
func (b *bank) sum(power, bands []float32) {
	clear(bands)
	for i, l := range b.lines {
		bands[l.band] += float32(l.this * power[i])
		bands[l.band+1] += float32(l.next * power[i])
	}
}

// spread calculates a value for each frequency from the values of the bands.
//
// Parameters:
//   - bands: the values of the bands.
//   - values: receives the values of the frequencies.
func (b *bank) spread(bands, values []float32) {
	for i, l := range b.lines {
		values[i] = float32(bands[l.band]*l.this) + float32(bands[l.band+1]*l.next)
	}
}
