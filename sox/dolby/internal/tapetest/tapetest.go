// Tests for noise reduction systems
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Package tapetest examines the effects for the noise reduction of tapes that have no C version. It compares their response with
// published values, and checks that the decoder is the opposite of the encoder.
package tapetest

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/soxtest"
)

// scale is the amplitude of a sine wave at the reference level of the tape, as a sample.
const scale = compander.Reference * math.Sqrt2 / compander.FullScale * effect.MaxSample

// Point is a published value: the change of the level of a sine wave.
type Point struct {
	Frequency float64 // In Hz.
	Level     float64 // The level of the input, compared with the reference level, in dB.
	Boost     float64 // In dB.
	Tolerance float64 // In dB.
	Beside    Tone    // A second sine wave that the input has at the same time.
}

// Tone is a sine wave. Its level is compared with the reference level, in dB. A tone with the frequency 0 has no sound.
type Tone struct{ Frequency, Level float64 }

// add adds the tone to a sound.
//
// Parameters:
//   - sound: the sound.
//   - rate: the sample rate.
func (tone Tone) add(sound []int32, rate int) {
	amplitude := scale * math.Pow(10, tone.Level/20)
	step := 2 * math.Pi * tone.Frequency / float64(rate)
	for i := range sound {
		sound[i] += int32(amplitude * math.Sin(step*float64(i)))
	}
}

// Curve returns the points for one level of the input.
//
// Parameters:
//   - level: the level in dB.
//   - tolerance: the tolerance in dB.
//   - boosts: the boost in dB for each frequency.
func Curve(level, tolerance float64, boosts map[float64]float64) []Point {
	points := make([]Point, 0, len(boosts))
	for frequency, boost := range boosts {
		points = append(points, Point{Frequency: frequency, Level: level, Boost: boost, Tolerance: tolerance})
	}
	return points
}

// Benchmark measures the encoder and the decoder of an effect that SoX does not have.
//
// Parameters:
//   - b: the benchmark.
//   - name: the name of the effect.
func Benchmark(b *testing.B, name string) {
	b.Setenv(soxtest.EnvSoX, "")
	soxtest.Benchmark(b, []string{name + " -e", name})
}

// CheckEncoder compares the response of an encoder with published values.
//
// Parameters:
//   - t: the test.
//   - name: the name of the effect.
//   - rates: the sample rates.
//   - points: the values.
func CheckEncoder(t *testing.T, name string, rates []int, points []Point) {
	t.Helper()
	CheckResponse(t, name+" -e", rates, points)
}

// CheckResponse compares the response of an effect with published values.
//
// Parameters:
//   - t: the test.
//   - text: the effect with its arguments.
//   - rates: the sample rates.
//   - points: the values.
func CheckResponse(t *testing.T, text string, rates []int, points []Point) {
	t.Helper()
	for _, rate := range rates {
		t.Run(fmt.Sprint(rate), func(t *testing.T) {
			t.Parallel()
			sum := 0.
			for _, p := range points {
				got := response(t, text, rate, p)
				sum += float64((got - p.Boost) * (got - p.Boost))
				if math.Abs(got-p.Boost) > p.Tolerance {
					t.Errorf("%g Hz at %g dB beside %v: the boost is %.1f dB, want %.1f dB", p.Frequency, p.Level, p.Beside, got, p.Boost)
				}
			}
			t.Logf("the mean error is %.2f dB", math.Sqrt(sum/float64(len(points))))
		})
	}
}

// response returns the change of the level of a sine wave in dB.
//
// Parameters:
//   - t: the test.
//   - text: the effect with its arguments.
//   - rate: the sample rate.
//   - p: the sine wave.
func response(t *testing.T, text string, rate int, p Point) float64 {
	t.Helper()
	const settle = 1. // The time for the control to become stable, in seconds.
	duration := .05   // The minimum duration of the measurement.
	if p.Beside.Frequency > 0 {
		duration = .4
	}
	start := int(settle * float64(rate))
	period := math.Ceil(duration*p.Frequency) / p.Frequency
	in := make([]int32, start+int(math.Round(period*float64(rate))))
	Tone{p.Frequency, p.Level}.add(in, rate)
	p.Beside.add(in, rate)
	out, _ := soxtest.Run(t, soxtest.Case{Effects: text, Rate: rate, Channels: 1}, in)

	var re, im float64
	step := 2 * math.Pi * p.Frequency / float64(rate)
	for i := start; i < len(out); i++ {
		sin, cos := math.Sincos(step * float64(i))
		// This window removes the second sine wave from the result.
		window := 1 - math.Cos(2*math.Pi*float64(i-start)/float64(len(out)-start))
		re += float64(float64(out[i]) * sin * window)
		im += float64(float64(out[i]) * cos * window)
	}
	return float64(20*math.Log10(2*math.Hypot(re, im)/float64(len(out)-start)/scale)) - p.Level
}

// CheckOvershoot checks that the control follows a sudden sine wave at the reference level in less than 1 ms.
//
// Parameters:
//   - t: the test.
//   - system: makes the stages of the encoder.
//   - limits: the largest permitted change of the peak in dB for each frequency.
func CheckOvershoot(t *testing.T, system compander.System, limits map[float64]float64) {
	t.Helper()
	const rate = 48000
	for frequency, limit := range limits {
		stages := system(rate, 1)
		peak := 0.
		for i := range rate / 10 {
			v := compander.Reference * math.Sqrt2 * math.Sin(2*math.Pi*frequency*float64(i)/rate)
			for _, stage := range stages {
				v = stage.Encode(v)
			}
			if i > rate/1000 {
				peak = max(peak, math.Abs(v))
			}
		}
		if change := 20 * math.Log10(peak/compander.Reference/math.Sqrt2); change > limit {
			t.Errorf("%g Hz: the peak is %.1f dB above the input", frequency, change)
		} else {
			t.Logf("%g Hz: %.1f dB", frequency, change)
		}
	}
}

// CheckDecoder checks that the decoder gives the input of the encoder, also for sudden and loud sounds.
//
// Parameters:
//   - t: the test.
//   - name: the name of the effect.
//   - gain: a factor for the sound, to prevent that the encoded sound is too loud.
func CheckDecoder(t *testing.T, name string, gain float64) {
	t.Helper()
	for _, rate := range []int{8000, 22050, 44100, 48000, 96000, 192000} {
		for _, options := range []string{"", " -t 6"} {
			c := soxtest.Case{Rate: rate, Half: true, Effects: name + " -e" + options}
			t.Run(fmt.Sprint(rate, options), func(t *testing.T) {
				t.Parallel()
				in := c.Input()
				for i, v := range in {
					in[i] = int32(float64(v) * gain)
				}
				encoded, _ := soxtest.Run(t, c, in)
				c.Effects = name + " -d" + options
				decoded, _ := soxtest.Run(t, c, encoded)
				largest := 0.
				for i, v := range decoded {
					if encoded[i] == math.MaxInt32 || encoded[i] == math.MinInt32 {
						t.Fatal("the encoded sound is too loud")
					}
					largest = max(largest, math.Abs(float64(v)-float64(in[i])))
				}
				if largest > 1<<10 { // This is less than 2 % of a step of 16 bits.
					t.Errorf("the largest error is %g steps of 32 bits", largest)
				}
			})
		}
	}
}

// CheckInverse checks that the decoder gives the input of the encoder for sounds that become louder than full scale.
//
// Parameters:
//   - t: the test.
//   - system: makes the stages of the encoder.
func CheckInverse(t *testing.T, system compander.System) {
	t.Helper()
	for _, rate := range []float64{8000, 44100, 192000} {
		t.Run(fmt.Sprint(rate), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(1, 2))
			encoder, decoder := system(rate, 1), system(rate, 1)
			slices.Reverse(decoder)
			level, largest := 0., 0.
			for i := range int(3 * rate) {
				if i%int(rate/20) == 0 {
					level = compander.FullScale * math.Pow(10, -4*random.Float64()) // A sudden change.
				}
				in := float64(level * random.NormFloat64())
				v := in
				for _, stage := range encoder {
					v = stage.Encode(v)
				}
				for _, stage := range decoder {
					v = stage.Decode(v)
				}
				largest = max(largest, math.Abs(v-in))
			}
			if !(largest < 1e-9) {
				t.Errorf("the largest error is %g V", largest)
			}
		})
	}
}

// CheckNoise checks that the system decreases the noise of a tape during a quiet sound.
//
// Parameters:
//   - t: the test.
//   - name: the name of the effect.
//   - want: the minimum change of the level of the noise in dB.
func CheckNoise(t *testing.T, name string, want float64) {
	t.Helper()
	const rate = 48000
	random := rand.New(rand.NewPCG(1, 2))
	noise := make([]int32, 2*rate)
	power := func(samples []int32) float64 {
		sum := 0.
		for _, v := range samples[rate:] {
			sum += float64(float64(v) * float64(v))
		}
		return sum
	}
	for i := range noise {
		noise[i] = int32(scale * 3e-4 * random.NormFloat64())
	}
	decoded, _ := soxtest.Run(t, soxtest.Case{Rate: rate, Channels: 1, Effects: name}, noise)
	if change := 10 * math.Log10(power(noise)/power(decoded)); change < want {
		t.Errorf("the noise decreases by %.1f dB, want %.1f dB", change, want)
	} else {
		t.Logf("the noise decreases by %.1f dB", change)
	}
}

// CheckArguments checks arguments that are not correct, and the size of the buffers.
//
// Parameters:
//   - t: the test.
//   - name: the name of the effect.
func CheckArguments(t *testing.T, name string) {
	t.Helper()
	for _, args := range [][]string{{"x"}, {"-t", "101"}, {"-t", "x"}, {"-k"}, {"-t"}} {
		if err := soxtest.NewChain(t, soxtest.Case{}, 88200).Add(name, args...); err == nil {
			t.Errorf("%q: want an error", args)
		}
	}
	for _, text := range []string{name + " -e", name} {
		for _, frames := range []int{1, 2, 3000} {
			soxtest.CheckBufferSizes(t, soxtest.Case{Effects: text, Frames: frames})
		}
		soxtest.Run(t, soxtest.Case{Effects: text}, nil) // A sound without samples must not cause a failure.
	}
}
