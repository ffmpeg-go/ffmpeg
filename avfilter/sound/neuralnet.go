// neural networks for the filter arnndn
//
// Copyright (c) 2018 Gregor Richards
// Copyright (c) 2017 Mozilla
// Copyright (c) 2005-2009 Xiph.Org Foundation
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2008-2011 Octasic Inc.
// Copyright (c) Jean-Marc Valin
// Copyright (c) 2019 Paul B Mahol
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions
// are met:
//
// - Redistributions of source code must retain the above copyright
//   notice, this list of conditions and the following disclaimer.
//
// - Redistributions in binary form must reproduce the above copyright
//   notice, this list of conditions and the following disclaimer in the
//   documentation and/or other materials provided with the distribution.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// ``AS IS'' AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED.  IN NO EVENT SHALL THE FOUNDATION OR
// CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL,
// EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO,
// PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR
// PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF
// LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING
// NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS
// SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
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

// Ported to Go from libavfilter/af_arnndn.c in FFmpeg 9.1.

package sound

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// weightScale is the factor for all numbers in a file with a network.
const weightScale = 1. / 256

// activation is the function after the sums of a layer.
type activation int

// These are the functions. The values are the numbers in the file.
const (
	activationTanh activation = iota
	activationSigmoid
	activationPositive
)

// tanhTable has the hyperbolic tangent of the multiples of 0.04, with 6 decimals.
var tanhTable = func() (table [201]float32) {
	for i := range table {
		table[i] = float32(math.Round(libm.Tanh(float64(i)*0.04)*1e6) / 1e6)
	}
	table[70], table[170], table[190] = 0.992631, 0.999997, 1 // These numbers are not accurate in FFmpeg.
	return table
}()

// apply returns the result of the function. It is not accurate, but the result is the same as in FFmpeg.
//
// Parameters:
//   - x: the number.
func (a activation) apply(x float32) float32 {
	switch a {
	case activationPositive:
		return max(x, 0)
	case activationSigmoid:
		return 0.5 + float32(0.5*activationTanh.apply(0.5*x))
	}
	sign := float32(1)
	if !(x < 8) {
		return 1
	} else if !(x > -8) {
		return -1
	} else if x < 0 {
		x, sign = -x, -1
	}
	i := int(0.5 + float32(25*x))
	x -= float32(0.04 * float32(i))
	y := tanhTable[i]
	return sign * (y + float32(x*(1-float32(y*y))*(1-float32(y*x))))
}

// layer has the weights of a part of a neural network.
type layer struct {
	inputs, neurons int
	activation      activation
	weights         []float32 // For each input, the weights of all sums.
	recurrent       []float32 // For each neuron, the weights of all sums for the last state. A dense layer has none.
	bias            []float32 // The first number of each sum.
}

// addColumns adds the products of the inputs and their weights to the sums.
//
// Parameters:
//   - sums: the sums.
//   - weights: the weights of all sums for the first input, and then for the next inputs.
//   - input: the inputs.
func addColumns(sums, weights, input []float32) {
	for i, v := range input {
		audiodsp.MulAdd.Best(sums, weights[i*len(sums):][:len(sums)], v)
	}
}

// dense calculates a layer without a state.
//
// Parameters:
//   - out: the results, one for each neuron.
//   - input: the inputs.
func (l *layer) dense(out, input []float32) {
	copy(out, l.bias)
	addColumns(out, l.weights, input)
	for i, v := range out {
		out[i] = l.activation.apply(weightScale * v)
	}
}

// gated calculates a layer with gated recurrent units.
//
// Parameters:
//   - state: the last results, one for each neuron. The function replaces them.
//   - input: the inputs.
//   - buffer: temporary numbers, 7 for each neuron.
func (l *layer) gated(state, input, buffer []float32) {
	// Each neuron has three sums: two for the gates, and one for the result.
	n := l.neurons
	sums, past, product := buffer[:3*n], buffer[3*n:6*n], buffer[6*n:7*n]
	clear(buffer)
	addColumns(sums, l.weights, input)
	addColumns(past, l.recurrent, state)
	update, reset, result := sums[:n], sums[n:2*n], sums[2*n:]
	for i := range 2 * n {
		sums[i] = activationSigmoid.apply(weightScale * (l.bias[i] + sums[i] + past[i]))
	}
	for i := range result {
		result[i] += l.bias[2*n+i]
	}
	for i, v := range state {
		audiodsp.Scale.Best(product, l.recurrent[(3*i+2)*n:][:n], v)
		audiodsp.MulAdd.Best(result, product, reset[i])
	}
	for i, v := range result {
		state[i] = float32(update[i]*state[i]) + float32((1-update[i])*l.activation.apply(weightScale*v))
	}
}

// voiceNetwork is a neural network that finds the gain of each band for speech without noise.
type voiceNetwork struct {
	first, last            layer // The layers for the input and for the output.
	voice, noise, denoiser layer // The layers with a state.
}

// newVoiceNetwork reads a network.
//
// Parameters:
//   - data: the text of the file.
//   - features: the necessary number of inputs.
//   - gains: the necessary number of outputs.
func newVoiceNetwork(data []byte, features, gains int) (*voiceNetwork, error) {
	n, voiceOutput := &voiceNetwork{}, layer{}
	r := &networkReader{data: data}
	const title = "rnnoise-nu model file version 1"
	if r.data = bytes.TrimPrefix(data, []byte(title)); len(r.data) == len(data) {
		return nil, fmt.Errorf("the file does not start with %q", title)
	}
	for _, l := range []struct {
		*layer
		sums int
	}{{&n.first, 1}, {&n.voice, 3}, {&n.noise, 3}, {&n.denoiser, 3}, {&n.last, 1}, {&voiceOutput, 1}} {
		r.read(l.layer, l.sums)
	}
	if r.err != nil {
		return nil, r.err
	}
	voice := n.voice.neurons
	if n.first.inputs != features || n.voice.inputs != n.first.neurons || n.noise.inputs != n.first.neurons+voice+features ||
		n.denoiser.inputs != voice+n.noise.neurons+features || n.last.inputs != n.denoiser.neurons || n.last.neurons != gains ||
		voiceOutput.inputs != voice || voiceOutput.neurons != 1 {
		return nil, errors.New("the sizes of the layers do not agree")
	}
	return n, nil
}

// networkReader reads the numbers of a network. After an error, it returns zeros.
type networkReader struct {
	data []byte
	err  error
}

// number returns the next number.
//
// Parameters:
//   - low, high: the limits of the number.
func (r *networkReader) number(low, high int) int {
	r.data = bytes.TrimLeft(r.data, " \t\r\n")
	end := bytes.IndexAny(r.data, " \t\r\n")
	if end < 0 {
		end = len(r.data)
	}
	v, err := strconv.Atoi(string(r.data[:end]))
	r.data = r.data[end:]
	if err == nil && (v < low || v > high) {
		err = fmt.Errorf("the number %d is not between %d and %d", v, low, high)
	}
	if err != nil && r.err == nil {
		r.err = fmt.Errorf("the network is not correct: %w", err)
	}
	return v
}

// numbers returns the numbers of an array. It ignores the remaining text on the last line.
//
// Parameters:
//   - count: the length of the array.
func (r *networkReader) numbers(count int) []float32 {
	out := make([]float32, count)
	for i := range out {
		if r.err != nil {
			break
		}
		out[i] = float32(r.number(math.MinInt32, math.MaxInt32))
	}
	r.endLine()
	return out
}

// endLine ignores the remaining text on the line.
func (r *networkReader) endLine() {
	_, r.data, _ = bytes.Cut(r.data, []byte{'\n'})
}

// read reads a layer.
//
// Parameters:
//   - l: the layer.
//   - sums: the number of sums for each neuron. A layer with more than one sum has a state.
func (r *networkReader) read(l *layer, sums int) {
	const most = 128 // The largest number of inputs and neurons.
	l.inputs, l.neurons = r.number(1, most), r.number(1, most)
	if l.activation = activation(r.number(0, most)); !slices.Contains([]activation{activationSigmoid, activationPositive}, l.activation) {
		l.activation = activationTanh
	}
	r.endLine()
	if r.err != nil {
		return
	}
	l.weights = r.numbers(l.inputs * l.neurons * sums)
	if sums > 1 {
		l.recurrent = r.numbers(l.neurons * l.neurons * sums)
	}
	l.bias = r.numbers(l.neurons * sums)
}

// voiceState is the state of a network for one channel.
type voiceState struct {
	*voiceNetwork
	voiceValues, noiseValues, denoiserValues []float32 // The states of the layers.
	input, buffer                            []float32
}

// newVoiceState makes an empty state.
//
// Parameters:
//   - n: the network.
func newVoiceState(n *voiceNetwork) *voiceState {
	most := max(n.voice.neurons, n.noise.neurons, n.denoiser.neurons)
	return &voiceState{
		n, make([]float32, n.voice.neurons), make([]float32, n.noise.neurons), make([]float32, n.denoiser.neurons), nil, make([]float32, 7*most),
	}
}

// gains calculates the outputs of the network and updates the state.
//
// Parameters:
//   - out: the outputs.
//   - features: the inputs.
func (s *voiceState) gains(out, features []float32) {
	first := slices.Grow(s.input[:0], s.first.neurons)[:s.first.neurons]
	s.first.dense(first, features)
	s.voice.gated(s.voiceValues, first, s.buffer[:7*s.voice.neurons])
	s.input = append(append(first, s.voiceValues...), features...)
	s.noise.gated(s.noiseValues, s.input, s.buffer[:7*s.noise.neurons])
	s.input = append(append(append(s.input[:0], s.voiceValues...), s.noiseValues...), features...)
	s.denoiser.gated(s.denoiserValues, s.input, s.buffer[:7*s.denoiser.neurons])
	s.last.dense(out, s.denoiserValues)
}
