// noisered - Noise Reduction Effect.
//
// Written by Ian Turner (vectro@vectro.org)
//
// Copyright 1999 Ian Turner
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Authors are not responsible for the consequences of using this software.

// Ported to Go from src/noisered.c in sox_ng 14.9.0.1.

package noise

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "noisered", Usage: "[profile-file(-) [amount(0.5)]]", New: newReduction})
}

// hann returns the factors of the window.
var hann = sync.OnceValue(func() []float64 {
	w := make([]float64, windowSize)
	for i := range w {
		w[i] = 1
	}
	dsp.Hann(w)
	return w
})

// reduction is the effect "noisered".
type reduction struct {
	name   string
	amount float64
}

// newReduction makes the effect "noisered".
func newReduction(args []string) (effect.Effect, error) {
	r := &reduction{name: "-"}
	if len(args) > 0 {
		r.name, args = args[0], args[1:]
	}
	a := effect.Arguments{List: args}
	r.amount = float64(float32(a.Number("amount", .5, 0, 1)))
	return r, a.Finish()
}

// readProfile reads the output of the effect "noiseprof". It returns the levels of the noise for each channel.
//
// Parameters:
//   - name: the name of the file.
func readProfile(name string) ([][]float32, error) {
	file, err := effect.OpenText(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	var channels [][]float32
	for line := range strings.Lines(string(data)) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		title, values, ok := strings.Cut(line, ":")
		if !ok || strings.Join(strings.Fields(title), " ") != fmt.Sprintf("Channel %d", len(channels)) {
			return nil, fmt.Errorf("the noise profile does not have the line for channel %d", len(channels))
		}
		levels := make([]float32, 0, frequencies)
		for text := range strings.SplitSeq(values, ",") {
			level, err := strconv.ParseFloat(strings.TrimSpace(text), 32)
			if err != nil {
				return nil, fmt.Errorf("the noise profile for channel %d: %w", len(channels), err)
			}
			levels = append(levels, float32(level))
		}
		if len(levels) != frequencies {
			return nil, fmt.Errorf("the noise profile for channel %d has %d values, not %d", len(channels), len(levels), frequencies)
		}
		channels = append(channels, levels)
	}
	return channels, nil
}

// Start implements [effect.Effect].
func (r *reduction) Start(c *effect.Context) ([]effect.Processor, error) {
	c.Out.Length = effect.UnknownLength
	noise, err := readProfile(r.name)
	if err != nil {
		return nil, err
	}
	if len(noise) != c.In.Channels {
		return nil, fmt.Errorf("the noise profile has %d channels, but the sound has %d", len(noise), c.In.Channels)
	}
	return effect.PerChannel(c, func(channel int) effect.Processor {
		p := &reducer{context: c, limits: make([]float64, frequencies), fft: dsp.NewFFT(2 * windowSize)}
		for i, level := range noise[channel] {
			p.limits[i] = float64(level) + float64(r.amount*8)
		}
		return p
	}), nil
}

// reducer removes the noise from one channel. The blocks overlap by one half.
type reducer struct {
	context *effect.Context
	fft     *dsp.FFT
	limits  []float64 // The logarithm of the power of the noise for each frequency.

	block    [windowSize]float32
	place    int                     // The number of samples in the block.
	overlap  [windowSize / 2]float32 // The second half of the last output block.
	gains    [frequencies]float32
	ready    []int32 // The output that is not written.
	space    [windowSize / 2]int32
	complete bool // The last block is in the output.
}

// Flow implements [effect.Processor].
func (r *reducer) Flow(in, out []int32) (read, written int, err error) {
	for {
		n := copy(out[written:], r.ready)
		written, r.ready = written+n, r.ready[n:]
		if len(r.ready) > 0 || read == len(in) {
			return read, written, nil
		}
		n = min(len(in)-read, windowSize-r.place)
		for _, v := range in[read:][:n] {
			r.block[r.place] = effect.ToFloat32(v, &r.context.Clips)
			r.place++
		}
		if read += n; r.place == windowSize {
			r.finish(windowSize / 2)
		}
	}
}

// Drain implements [effect.Drainer]. As in SoX, the last 1024 samples of the sound are not in the output.
func (r *reducer) Drain(out []int32) (int, error) {
	if !r.complete {
		r.complete = true
		clear(r.block[r.place:])
		r.finish(max(r.place-windowSize/2, 0))
	}
	n := copy(out, r.ready)
	r.ready = r.ready[n:]
	return n, nil
}

// finish removes the noise from the block, makes the output, and moves the second half to the start for the next block.
//
// Parameters:
//   - n: the number of output samples.
func (r *reducer) finish(n int) {
	result := r.reduce()
	for i := range n {
		r.space[i] = effect.FromFloat32(result[i]+r.overlap[i], &r.context.Clips)
	}
	r.ready = r.space[:n]
	copy(r.overlap[:], result[windowSize/2:])
	copy(r.block[:], r.block[windowSize/2:])
	r.place = windowSize / 2
}

// updateGains calculates the gain for each frequency of the block. It is 0 for noise and 1 for other sounds, and does not
// change immediately.
func (r *reducer) updateGains() {
	window := hann()
	signal := make([]float64, windowSize)
	for i, v := range r.block {
		signal[i] = float64(float32(float64(v) * window[i]))
	}
	g := &r.gains
	for i, power := range dsp.PowerSpectrum(signal) {
		var gain float32
		v := float32(power)
		if v == 0 || !(float64(float32(math.Log(float64(v)))) < r.limits[i]) {
			gain = .5
		}
		g[i] = gain + float32(g[i]*.5)
	}
	// A frequency that is alone and short is noise too.
	for i := 2; i < frequencies-2; i++ {
		if g[i] >= .5 && float64(g[i]) <= .55 &&
			float64(max(g[i-1], g[i-2], g[i+1], g[i+2])) < .1 {
			g[i] = 0
		}
	}
}

// reduce returns the block without the noise.
func (r *reducer) reduce() []float32 {
	r.updateGains()
	work := make([]float64, 2*windowSize)
	for i, v := range r.block {
		work[2*i] = float64(v)
	}
	r.fft.Complex(work)
	for i := range windowSize {
		gain := r.gains[min(i, windowSize-i)]
		work[2*i] = float64(float32(work[2*i]) * gain)
		work[2*i+1] = float64(float32(work[2*i+1]) * gain)
	}
	r.fft.InverseComplex(work)
	result := make([]float32, windowSize)
	for i, w := range hann() {
		result[i] = float32(float64(float32(work[2*i]/windowSize)) * w)
	}
	return result
}
