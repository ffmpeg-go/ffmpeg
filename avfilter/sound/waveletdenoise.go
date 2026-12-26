// the filter afwtdn, which removes noise with wavelets
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavfilter/af_afwtdn.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// The wavelets for the filter afwtdn.
const (
	waveletSym2 = iota
	waveletSym4
	waveletRbior68
	waveletDeb10
	waveletSym10
	waveletCoif5
	waveletBl3
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "afwtdn", Description: "Denoise audio stream using Wavelets.",
		Options: []string{"sigma", "levels", "wavet", "percent", "profile", "adaptive", "samples", "softness"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			names := map[string]int{"sym2": waveletSym2, "sym4": waveletSym4, "rbior68": waveletRbior68, "deb10": waveletDeb10,
				"sym10": waveletSym10, "coif5": waveletCoif5, "bl3": waveletBl3}
			return &waveletDenoiser{
				context: c, sigma: o.Float("sigma", 0, 0, 1), levels: o.Int("levels", 10, 1, 12), profile: o.Bool("profile", false),
				wavelet: newWaveletFilters(o.NamedInt("wavet", waveletSym10, waveletSym2, waveletBl3, names)), percent: o.Float("percent", 85, 0, 100),
				adaptive: o.Bool("adaptive", false), size: o.Int("samples", 8192, 512, 65536), softness: o.Float("softness", 1, 0, 10),
			}, nil
		},
	})
}

// waveletFilterSet has the four filters of a wavelet.
type waveletFilterSet struct{ low, high, inverseLow, inverseHigh []float64 }

// newWaveletFilters calculates the filters of a wavelet from its low-pass filter.
//
// Parameters:
//   - wavelet: the wavelet.
func newWaveletFilters(wavelet int) (f waveletFilterSet) {
	f.low = waveletFilters[wavelet]
	f.high, f.inverseHigh = alternated(f.low, 1), alternated(f.low, 1)
	slices.Reverse(f.high)
	if wavelet == waveletRbior68 {
		f.high = biorthogonalFilter
	}
	f.inverseLow = alternated(f.high, -1)
	return f
}

// alternated returns a filter in which each second coefficient has a different sign.
//
// Parameters:
//   - in: the filter.
//   - sign: the factor for the first coefficient, which is 1 or -1.
func alternated(in []float64, sign float64) []float64 {
	out := make([]float64, len(in))
	for i, v := range in {
		out[i], sign = v*sign, -sign
	}
	return out
}

// waveletDenoiser is the filter afwtdn. It divides each block into bands with a wavelet, and makes small values smaller.
type waveletDenoiser struct {
	context                  *avfilter.Context
	wavelet                  waveletFilterSet
	levels, size             int // The number of divisions, and the number of samples in a block.
	sigma, percent, softness float64
	profile, adaptive        bool
	position                 int // The number of samples before the block, plus one.
	delay                    int
	skip                     int   // The number of samples to remove from the start of the output.
	missing                  int   // The number of samples that the output does not have yet.
	next                     int64 // The time after the end of the input.
	ended                    bool
	channels                 []waveletChannel
	low, high                []float64 // Temporary bands.
}

// waveletChannel is the state of a channel.
type waveletChannel struct {
	input  []float64 // The samples before the block, and the block.
	output []float64 // The sum of the results. The first samples are ready.
	bands  []waveletBand
}

// waveletBand has the values for a range of frequencies. The first band has the highest frequencies.
type waveletBand struct {
	values    []float64
	start     int     // The number of zeros before the first value.
	deviation float64 // The standard deviation of the noise.
	mean      float64 // The mean absolute value of the noise.
}

// Negotiate implements [avfilter.Negotiator].
func (d *waveletDenoiser) Negotiate() error {
	d.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDoublePlanar), Layouts: avfilter.AnyLayout(), Rates: avfilter.AnyRate()})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *waveletDenoiser) ConfigureInput(in *avfilter.Link) error {
	length := len(d.wavelet.low)
	d.levels = min(d.levels, int(math.RoundToEven(libm.FastLog(float64(d.size)/float64(length-1))/math.Ln2)))
	d.delay = (1<<d.levels - 1) * (length - 1)
	d.skip, d.position, d.next = d.delay, 1, avutil.NoTimestamp
	d.channels = make([]waveletChannel, in.Layout.Channels)
	for i := range d.channels {
		channel := waveletChannel{make([]float64, d.delay+d.size), make([]float64, d.delay+d.size), make([]waveletBand, d.levels+1)}
		for j := range channel.bands {
			channel.bands[j].values = make([]float64, d.delay+d.size)
		}
		d.channels[i] = channel
	}
	d.low, d.high = make([]float64, d.size+d.delay), make([]float64, d.size+d.delay)
	return nil
}

// Activate implements [avfilter.Activator].
func (d *waveletDenoiser) Activate() error {
	if d.context.StopIfClosed() {
		return nil
	}
	in, out := d.context.Inputs[0], d.context.Outputs[0]
	if frame := in.NextSamples(d.size, d.size); frame != nil {
		defer frame.Release()
		for i := range d.channels {
			block := d.channels[i].input[d.delay:]
			clear(block[copy(block, avutil.View[float64](frame.Data[i])[:frame.Samples]):])
		}
		if d.next == avutil.NoTimestamp {
			d.next = frame.PTS
		}
		d.missing += frame.Samples
		return d.send(frame.SampleRate)
	}
	if status, pts := in.Status(); errors.Is(status, io.EOF) {
		d.ended = true
	} else if status != nil {
		out.Finish(status, pts)
		return nil
	}
	if d.ended && d.missing > 0 {
		for i := range d.channels {
			clear(d.channels[i].input[d.delay:])
		}
		return d.send(in.SampleRate)
	} else if d.ended {
		out.Finish(io.EOF, d.next)
		return nil
	}
	return d.context.ForwardRequest()
}

// send calculates the output for the new block and sends it.
//
// Parameters:
//   - rate: the sample rate.
func (d *waveletDenoiser) send(rate int) error {
	for i := range d.channels {
		channel := &d.channels[i]
		copy(channel.output, channel.output[d.size:])
		clear(channel.output[d.delay:])
		d.divide(channel)
		d.reduceNoise(channel.bands, rate)
		d.combine(channel)
		copy(channel.input, channel.input[d.size:])
	}
	d.position += d.size
	d.context.SetReady() // There can be more samples.
	skip := min(d.skip, d.size)
	d.skip -= skip
	samples := min(d.size-skip, d.missing)
	if samples == 0 {
		return nil
	}
	out := d.context.Outputs[0]
	frame := out.NewAudioFrame(samples)
	for i := range d.channels {
		copy(avutil.View[float64](frame.Data[i]), d.channels[i].output[skip:])
	}
	frame.PTS, frame.Duration = d.next, avutil.RescaleTime(int64(samples), avutil.Rational{Num: 1, Den: rate}, out.TimeBase)
	d.next += frame.Duration
	d.missing -= samples
	return out.Push(frame)
}

// overlap returns the number of values that a band must have before the values for the block.
//
// Parameters:
//   - level: the number of divisions before the band.
func (d *waveletDenoiser) overlap(level int) int {
	return (1<<(d.levels-level)-1)*(len(d.wavelet.low)-2) + d.position&(1<<d.levels-1)>>level
}

// divide calculates the bands of the new block.
//
// Parameters:
//   - channel: the channel.
func (d *waveletDenoiser) divide(channel *waveletChannel) {
	samples := channel.input[d.delay-d.overlap(0):]
	for level := 1; level <= d.levels; level++ {
		band := &channel.bands[level-1]
		band.start = d.overlap(level)
		count := band.start + (d.position+d.size)>>level - d.position>>level
		divideBand(d.low[:count], d.high[:count], samples, d.wavelet)
		band.values = append(band.values[:0], d.high[:count]...)
		clear(band.values[:band.start])
		samples = d.low[:count]
	}
	last := &channel.bands[d.levels]
	last.values = append(last.values[:0], samples...)
}

// combine adds the sound of the bands to the output.
//
// Parameters:
//   - channel: the channel.
func (d *waveletDenoiser) combine(channel *waveletChannel) {
	low, other := channel.bands[d.levels].values, d.high
	out := d.low
	for level := d.levels; level > 0; level-- {
		count := d.size + d.delay
		if level > 1 {
			count = len(channel.bands[level-2].values)
		}
		combineBands(out[:count], low, channel.bands[level-1].values, d.wavelet)
		low, out, other = out[:count], other, out
	}
	output := channel.output[d.delay-d.overlap(0):]
	for i := range output {
		output[i] += low[i]
	}
}

// divideBand divides samples into two bands with half of the sample rate.
//
// Parameters:
//   - low, high: the bands. The function can write the low band to the memory of the samples.
//   - samples: the samples.
//   - wavelet: the filters.
func divideBand(low, high, samples []float64, wavelet waveletFilterSet) {
	high = high[:len(low)]
	for i := range low {
		part := samples[2*i:][:len(wavelet.low)]
		lowSum, highSum := 0.0, 0.0
		for j, v := range wavelet.low {
			x := part[len(part)-1-j]
			lowSum += float64(x * v)
			highSum += float64(x * wavelet.high[j])
		}
		low[i], high[i] = lowSum, highSum
	}
}

// combineBands calculates samples from two bands.
//
// Parameters:
//   - out: the samples.
//   - low, high: the bands.
//   - wavelet: the filters.
func combineBands(out, low, high []float64, wavelet waveletFilterSet) {
	high = high[:len(low)]
	for i := range out {
		position, odd := i/2, i&1
		sum := 0.0
		for j := max(0, position-len(low)+1); j < min(len(wavelet.low)/2, position+1); j++ {
			sum += float64(low[position-j]*wavelet.inverseLow[2*j+odd]) + float64(high[position-j]*wavelet.inverseHigh[2*j+odd])
		}
		out[i] = sum
	}
}

// reduceNoise makes the values of the bands smaller.
//
// Parameters:
//   - bands: the bands.
//   - rate: the sample rate.
func (d *waveletDenoiser) reduceNoise(bands []waveletBand, rate int) {
	first := d.position == 1
	difference := 0.0 // This is a small number if the block contains only noise.
	statistics := make([][2]float64, len(bands))
	for i := range bands {
		band := &bands[i]
		scale := noiseScale(band)
		deviation, mean := measureBand(band.values[band.start:])
		statistics[i] = [2]float64{deviation, mean}
		switch {
		case first && d.profile:
			band.deviation, band.mean = deviation*scale, mean*scale
		case !d.profile && !d.adaptive:
			band.deviation = 0.5 * d.sigma * scale
			band.mean = band.deviation
		}
		if i < len(bands)-1 {
			activity := 1.0
			if mean > 0x1p-23 {
				activity = deviation / mean
			}
			difference += float64((activity - 1.232) * (activity - 1.232))
		}
	}
	part := d.percent * 0.01
	if d.context.Disabled {
		part = 0
	}
	for i := range bands {
		band := &bands[i]
		if d.adaptive && difference*float64(rate)/float64(d.size) < 0.05 {
			scale := noiseScale(band)
			band.deviation, band.mean = statistics[i][0]*scale, statistics[i][1]*scale
		}
		silent := statistics[i][0] <= band.deviation
		for j, v := range band.values[band.start:] {
			level, reduced := math.Abs(v), 0.0
			if !silent && level > band.mean {
				reduced = v - math.Copysign(band.mean, v)/libm.FastExp(3*d.softness*(level-band.mean)/band.mean)
			}
			band.values[band.start+j] = float64(part*reduced) + float64(v*(1-part))
		}
	}
}

// noiseScale returns the factor for the limits of a band. It increases with the number of values.
//
// Parameters:
//   - band: the band.
func noiseScale(band *waveletBand) float64 {
	return math.Sqrt(2 * libm.FastLog(float64(len(band.values)-band.start)))
}

// measureBand returns the standard deviation and the mean absolute value.
//
// Parameters:
//   - values: the values.
func measureBand(values []float64) (deviation, mean float64) {
	sum, squares, count := 0.0, 0.0, float64(len(values))
	for _, v := range values {
		sum += v
		mean += math.Abs(v)
	}
	average := sum / count
	for _, v := range values {
		squares += float64((v - average) * (v - average))
	}
	return math.Sqrt(squares / count), mean / count
}

// waveletFilters has the low-pass filter of each wavelet.
var waveletFilters = [...][]float64{
	waveletSym2: {
		-0.12940952255092145, 0.22414386804185735, 0.836516303737469, 0.48296291314469025,
	},
	waveletSym4: {
		-0.07576571478927333, -0.02963552764599851, 0.49761866763201545, 0.8037387518059161, 0.29785779560527736,
		-0.09921954357684722, -0.012603967262037833, 0.0322231006040427,
	},
	waveletRbior68: {
		0.0, 0.0, 0.0, 0.0, 0.014426282505624435, 0.014467504896790148, -0.07872200106262882, -0.04036797903033992,
		0.41784910915027457, 0.7589077294536541, 0.41784910915027457, -0.04036797903033992, -0.07872200106262882,
		0.014467504896790148, 0.014426282505624435, 0.0, 0.0, 0.0,
	},
	waveletDeb10: {
		-1.326420300235487e-05, 9.358867000108985e-05, -0.0001164668549943862, -0.0006858566950046825, 0.00199240529499085,
		0.0013953517469940798, -0.010733175482979604, 0.0036065535669883944, 0.03321267405893324, -0.02945753682194567,
		-0.07139414716586077, 0.09305736460380659, 0.12736934033574265, -0.19594627437659665, -0.24984642432648865,
		0.2811723436604265, 0.6884590394525921, 0.5272011889309198, 0.18817680007762133, 0.026670057900950818,
	},
	waveletSym10: {
		0.0007701598091144901, 9.563267072289475e-05, -0.008641299277022422, -0.0014653825813050513, 0.0459272392310922,
		0.011609893903711381, -0.15949427888491757, -0.07088053578324385, 0.47169066693843925, 0.7695100370211071,
		0.38382676106708546, -0.03553674047381755, -0.0319900568824278, 0.04999497207737669, 0.005764912033581909,
		-0.02035493981231129, -0.0008043589320165449, 0.004593173585311828, 5.7036083618494284e-05, -0.0004593294210046588,
	},
	waveletCoif5: {
		-9.517657273819165e-08, -1.6744288576823017e-07, 2.0637618513646814e-06, 3.7346551751414047e-06,
		-2.1315026809955787e-05, -4.134043227251251e-05, 0.00014054114970203437, 0.00030225958181306315,
		-0.0006381313430451114, -0.0016628637020130838, 0.0024333732126576722, 0.006764185448053083, -0.009164231162481846,
		-0.01976177894257264, 0.03268357426711183, 0.0412892087501817, -0.10557420870333893, -0.06203596396290357,
		0.4379916261718371, 0.7742896036529562, 0.4215662066908515, -0.05204316317624377, -0.09192001055969624,
		0.02816802897093635, 0.023408156785839195, -0.010131117519849788, -0.004159358781386048, 0.0021782363581090178,
		0.00035858968789573785, -0.00021208083980379827,
	},
	waveletBl3: {
		0.000146098, -0.000232304, -0.000285414, 0.000462093, 0.000559952, -0.000927187, -0.001103748, 0.00188212, 0.002186714,
		-0.003882426, -0.00435384, 0.008201477, 0.008685294, -0.017982291, -0.017176331, 0.042068328, 0.032080869,
		-0.110036987, -0.050201753, 0.433923147, 0.766130398, 0.433923147, -0.050201753, -0.110036987, 0.032080869,
		0.042068328, -0.017176331, -0.017982291, 0.008685294, 0.008201477, -0.00435384, -0.003882426, 0.002186714, 0.00188212,
		-0.001103748, -0.000927187, 0.000559952, 0.000462093, -0.000285414, -0.000232304, 0.000146098, 0.0,
	},
}

// biorthogonalFilter is the high-pass filter of the wavelet rbior68. For the other wavelets, the filter comes from the low-pass filter.
var biorthogonalFilter = []float64{
	-0.0019088317364812906, -0.0019142861290887667, 0.016990639867602342, 0.01193456527972926, -0.04973290349094079,
	-0.07726317316720414, 0.09405920349573646, 0.4207962846098268, -0.8259229974584023, 0.4207962846098268,
	0.09405920349573646, -0.07726317316720414, -0.04973290349094079, 0.01193456527972926, 0.016990639867602342,
	-0.0019142861290887667, -0.0019088317364812906, 0.0,
}
