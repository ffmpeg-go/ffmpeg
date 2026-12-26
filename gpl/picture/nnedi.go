// deinterlacer with a neural network
// Copyright (c) 2010-2011 Kevin Stone
// Copyright (c) 2016 Paul B Mahol
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_nnedi.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"io"
	"math"
	"os"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	sizes := map[string]int{}
	for i, name := range []string{"s8x6", "s16x6", "s32x6", "s48x6", "s8x4", "s16x4", "s32x4"} {
		sizes[name] = i
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "nnedi", Description: "Apply neural network edge directed interpolation intra-only deinterlacer.", Timeline: avfilter.InternalTimeline,
		Options: []string{"weights", "deint", "field", "planes", "nsize", "nns", "qual", "etype", "pscrn"}, Commands: avfilter.Only("deint", "field", "planes"),
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			n := &neuralDeinterlacer{
				FormatFilter: pixels.NewFormatFilter(c, pixels.YUVFormats8+"yuvj411p "+
					"gray gray9 gray10 gray12 gray14 gray16 gbrp gbrap yuv420p9 yuv422p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv440p10 "+
					"yuv420p12 yuv422p12 yuv444p12 yuv440p12 yuv420p14 yuv422p14 yuv444p14 yuv420p16 yuv422p16 yuv444p16 "+
					"gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 yuva444p9 yuva444p10 yuva444p12 yuva444p16 yuva422p9 yuva422p10 yuva422p12 yuva422p16 "+
					"yuva420p9 yuva420p10 yuva420p16 gbrap10 gbrap12 gbrap16"),
				onlyInterlaced: o.NamedInt("deint", 0, 0, 1, map[string]int{"all": 0, "interlaced": 1}) == 1,
				planes:         o.Int("planes", 7, 0, 15),
			}
			field := o.NamedInt("field", -1, -2, 3, map[string]int{"af": -2, "a": -1, "t": 0, "b": 1, "tf": 2, "bf": 3})
			n.eachField, n.parity = field == -2 || field > 1, field
			if field >= 0 {
				n.parity = field & 1
			}
			window := o.NamedInt("nsize", 6, 0, len(neuralWindows)-1, sizes)
			neurons := o.NamedInt("nns", 1, 0, 4, map[string]int{"n16": 0, "n32": 1, "n64": 2, "n128": 3, "n256": 4})
			networks := o.NamedInt("qual", 1, 1, 2, map[string]int{"fast": 1, "slow": 2})
			errorType := o.NamedInt("etype", 0, 0, 1, map[string]int{"a": 0, "abs": 0, "s": 1, "mse": 1})
			selector := o.NamedInt("pscrn", 2, 0, 4, map[string]int{"none": 0, "original": 1, "new": 2, "new2": 3, "new3": 4})
			data, err := os.ReadFile(o.String("weights", "nnedi3_weights.bin"))
			if err != nil {
				return nil, err
			}
			if len(data) != neuralFileSize {
				return nil, errors.New("the file with the weights does not have the correct size")
			}
			weights := neuralWeights(avutil.View[float32](data))
			n.selector = weights.readSelectors()[selector]
			n.predictor = weights.readPredictor(errorType, neurons, window, networks)
			return n, nil
		},
	})
}

const (
	neuralFileSize = 13574928
	neuralMargin   = 32 // The number of values on each side of a row that the networks can use.
)

// neuralWindows has the width and the height of the area that the predictor uses for one pixel.
var neuralWindows = [][2]int{{8, 6}, {16, 6}, {32, 6}, {48, 6}, {8, 4}, {16, 4}, {32, 4}}

// neuralDeinterlacer keeps one field of each picture. A neural network calculates the other field.
type neuralDeinterlacer struct {
	pixels.FormatFilter
	eachField      bool // Send a picture for each field, not for each frame.
	parity         int  // The first field: 0 for the top field, 1 for the bottom field. If it is negative, the frame tells it.
	onlyInterlaced bool // Do not change the frames without the mark for interlaced pictures.
	planes         int  // The planes to change, one bit for each plane.
	selector       pixelSelector
	predictor      *neuralPredictor

	last  *avutil.Frame // The filter sends a picture only after it has the time of the next one.
	ended bool
	rows  []float32 // The kept field.
	row   []float32 // The calculated row.
	easy  []bool    // The pixels for which the filter does not use the predictor.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (n *neuralDeinterlacer) ConfigureOutput(out *avfilter.Link) error {
	in := n.Context.Inputs[0]
	out.TimeBase = in.TimeBase.Mul(avutil.Rational{Num: 1, Den: 2})
	out.FrameRate = in.FrameRate
	if n.eachField {
		out.FrameRate = in.FrameRate.Mul(avutil.Rational{Num: 2, Den: 1})
	}
	n.row = make([]float32, in.Width)
	n.easy = make([]bool, in.Width)
	return nil
}

// Close implements [avfilter.Closer].
func (n *neuralDeinterlacer) Close() {
	if n.last != nil {
		n.last.Release()
		n.last = nil
	}
}

// Succeed implements [avfilter.Successor].
func (n *neuralDeinterlacer) Succeed(previous avfilter.Filter) {
	old := previous.(*neuralDeinterlacer)
	n.last, n.ended = old.last, old.ended
}

// FilterFrame implements [avfilter.FrameFilter].
func (n *neuralDeinterlacer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	last := n.last
	n.last = frame
	if last == nil {
		return nil
	}
	if n.Context.Disabled || n.onlyInterlaced && !last.Interlaced {
		last.PTS *= 2
		return n.Context.Outputs[0].Push(last)
	}
	defer last.Release()
	bottomFirst := n.parity == 1 || n.parity < 0 && last.Interlaced && !last.TopFieldFirst
	err := n.send(last, bottomFirst, 2*last.PTS)
	if err != nil || !n.eachField {
		return err
	}
	return n.send(last, !bottomFirst, last.PTS+frame.PTS)
}

// RequestFrame implements [avfilter.Requester].
func (n *neuralDeinterlacer) RequestFrame(out *avfilter.Link) error {
	if n.ended {
		return io.EOF
	}
	in := n.Context.Inputs[0]
	err := in.RequestFrame()
	if err != io.EOF || n.last == nil {
		return err
	}
	next := n.last.Share()
	next.PTS += avutil.RescaleTime(1, out.FrameRate.Inverse(), out.TimeBase)
	n.ended = true
	return n.FilterFrame(in, next)
}

// send makes a full picture from one field.
//
// Parameters:
//   - frame: the picture that has the field.
//   - bottom: use the bottom field.
//   - pts: the time of the new picture.
func (n *neuralDeinterlacer) send(frame *avutil.Frame, bottom bool, pts int64) error {
	link := n.Context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	out.Interlaced, out.PTS = false, pts
	sources, depth := pixels.PlaneRows(frame), frame.PixelFormat.Descriptor().Component[0].Depth
	for plane, dst := range pixels.PlaneRows(out) {
		src := sources[plane]
		kept := src.Field(bottom)
		if kept.Height == 0 { // The plane has only one row.
			kept = src
		}
		switch {
		case n.planes>>plane&1 == 0:
			dst.CopyFrom(src)
			continue
		case depth > 8:
			fillField[uint16](n, dst.Field(!bottom), kept, bottom, depth)
		default:
			fillField[uint8](n, dst.Field(!bottom), kept, bottom, depth)
		}
		dst.Field(bottom).CopyFrom(kept)
	}
	return link.Push(out)
}

// fillField calculates the missing field of a plane.
//
// Parameters:
//   - n: the filter.
//   - dst: receives the rows of the missing field.
//   - src: the rows of the other field.
//   - bottom: src is the bottom field.
//   - depth: the number of bits in a value.
func fillField[T uint8 | uint16](n *neuralDeinterlacer, dst, src pixels.RowSet, bottom bool, depth int) {
	const near = 3 // The number of rows above and below a pixel that the networks use.
	if dst.Height == 0 {
		return
	}
	scale, limit := float32(int(1)<<(depth-8)), 1<<depth-1
	values := func(row []byte) []T { return avutil.View[T](row) }
	width := len(values(src.Row(0)))
	stride := width + 2*neuralMargin
	count := dst.Height + 2*near - 1
	n.rows = append(n.rows[:0], make([]float32, stride*count)...)
	first := near // The number of rows of the kept field that are above the first missing row.
	if !bottom {
		first--
	}
	for i := range count {
		loadRow(n.rows[i*stride:][:stride], values(src.Row(min(max(i-first, 0), src.Height-1))), 1/scale)
	}
	easy, row := n.easy[:width], n.row[:width]
	for y := range dst.Height {
		area := neuralArea{n.rows[y*stride:][:2*near*stride], stride}
		clear(easy)
		if n.selector != nil {
			n.selector.selectPixels(easy, &area)
		}
		n.predictor.predict(row, easy, &area)
		area.interpolate(row, easy)
		out := values(dst.Row(y))
		for x := range out {
			out[x] = T(min(max(int(row[x]*scale), 0), limit))
		}
	}
}

// loadRow converts the values of a row, and repeats the values at the ends in the opposite sequence.
//
// Parameters:
//   - dst: receives the values and the margins.
//   - src: the values.
//   - scale: the factor for the values.
func loadRow[T uint8 | uint16](dst []float32, src []T, scale float32) {
	for x, v := range src {
		dst[neuralMargin+x] = float32(v) * scale
	}
	for x := range neuralMargin {
		dst[neuralMargin-1-x] = float32(src[min(x, len(src)-1)]) * scale
		dst[neuralMargin+len(src)+x] = float32(src[max(len(src)-1-x, 0)]) * scale
	}
}

// neuralArea has the three rows above and the three rows below a missing row.
type neuralArea struct {
	rows   []float32
	stride int
}

// window returns a part of a row.
//
// Parameters:
//   - y: the index of the row. The rows 2 and 3 are the nearest ones.
//   - x: the first value. A negative number is in the margin.
//   - width: the number of values.
func (a *neuralArea) window(y, x, width int) []float32 {
	return a.rows[y*a.stride+neuralMargin+x:][:width]
}

// interpolate calculates the pixels that are easy from four rows.
//
// Parameters:
//   - dst: receives the pixels.
//   - easy: tells which pixels to calculate.
func (a *neuralArea) interpolate(dst []float32, easy []bool) {
	const outer, inner = float32(-3. / 32), float32(19. / 32)
	r0, r1, r2, r3 := a.window(1, 0, len(dst)), a.window(2, 0, len(dst)), a.window(3, 0, len(dst)), a.window(4, 0, len(dst))
	for x := range dst {
		if easy[x] {
			dst[x] = float32(float32(outer*r0[x])+float32(inner*r1[x])) + float32(inner*r2[x]) + float32(outer*r3[x])
		}
	}
}

// neuralLayer is a layer of a neural network.
type neuralLayer struct {
	weights []float32 // For each input, the weights of all neurons.
	bias    []float32 // One value for each neuron.
}

// apply calculates the sums of the neurons.
//
// Parameters:
//   - dst: receives one value for each neuron.
//   - input: the input.
//   - scale: the factor for the products.
func (l *neuralLayer) apply(dst, input []float32, scale float32) {
	count := len(l.bias)
	dst = dst[:count]
	clear(dst)
	add := audiodsp.MulAdd.Best
	for i, v := range input {
		add(dst, l.weights[i*count:][:count], v)
	}
	l.finish(dst, scale)
}

// finish multiplies the sums by a factor and adds the bias.
//
// Parameters:
//   - sums: the sums.
//   - scale: the factor.
func (l *neuralLayer) finish(sums []float32, scale float32) {
	const small = 1e-20
	for i, v := range sums {
		sums[i] = float32(v*scale) + l.bias[i] + small
	}
}

// smallLayer is a layer with four neurons.
type smallLayer struct{ neuralLayer }

// apply calculates the sums of the neurons.
//
// Parameters:
//   - dst: receives four values.
//   - input: the input.
func (l *smallLayer) apply(dst, input []float32) {
	var s0, s1, s2, s3 float32
	for i, v := range input {
		w := (*[4]float32)(l.weights[i*4:])
		s0 += float32(w[0] * v)
		s1 += float32(w[1] * v)
		s2 += float32(w[2] * v)
		s3 += float32(w[3] * v)
	}
	copy(dst[:4], []float32{s0, s1, s2, s3})
	l.finish(dst[:4], 1)
}

// bound reduces the values to the range from -1 to 1.
//
// Parameters:
//   - values: the values.
func bound(values []float32) {
	for i, v := range values {
		values[i] = boundValue(v)
	}
}

// boundValue returns v/(1+|v|).
//
// Parameters:
//   - v: the value.
func boundValue(v float32) float32 {
	return v / (1 + math.Float32frombits(math.Float32bits(v)&^(1<<31)))
}

// pixelSelector finds the pixels that do not need the predictor.
type pixelSelector interface {
	// selectPixels sets the elements of easy for the pixels of a row.
	selectPixels(easy []bool, area *neuralArea)
}

// selectorStep is the number of pixels that a [groupSelector] examines together.
const selectorStep = 4

// singleSelector examines each pixel with three layers.
type singleSelector [3]smallLayer

// selectPixels implements [pixelSelector].
func (s *singleSelector) selectPixels(easy []bool, area *neuralArea) {
	const width = 12
	var input [4 * width]float32
	var state [12]float32
	for x := range easy {
		for y := range 4 {
			copy(input[y*width:][:width], area.window(1+y, x-5, width))
		}
		s[0].apply(state[:4], input[:])
		bound(state[1:4])
		s[1].apply(state[4:8], state[:4])
		bound(state[4:7])
		s[2].apply(state[8:], state[:8])
		easy[x] = max(state[10], state[11]) <= max(state[8], state[9])
	}
}

// groupSelector examines four pixels together with two layers.
type groupSelector [2]smallLayer

// selectPixels implements [pixelSelector].
func (s *groupSelector) selectPixels(easy []bool, area *neuralArea) {
	const width = 16
	var input [4 * width]float32
	var state, result [selectorStep]float32
	for x := 0; x < len(easy); x += selectorStep {
		for y := range 4 {
			copy(input[y*width:][:width], area.window(1+y, x-6, width))
		}
		s[0].apply(state[:], input[:])
		bound(state[:])
		s[1].apply(result[:], state[:])
		group := easy[x:min(x+selectorStep, len(easy))]
		for i := range group {
			group[i] = result[i] > 0
		}
	}
}

// neuralPredictor calculates a pixel from the area around it.
type neuralPredictor struct {
	width, height int           // The size of the area.
	networks      []neuralLayer // The result is the mean value of these networks.
	input         []float32
	sums          []float32
}

// predict calculates the pixels of a row that are not easy.
//
// Parameters:
//   - dst: receives the pixels.
//   - easy: tells which pixels not to calculate.
//   - area: the rows near the missing row.
func (p *neuralPredictor) predict(dst []float32, easy []bool, area *neuralArea) {
	for x := range dst {
		if easy[x] {
			continue
		}
		mean, deviation := p.load(area, x)
		scale := float32(0)
		if deviation != 0 {
			scale = 1 / deviation
		}
		result := float32(0)
		for i := range p.networks {
			p.networks[i].apply(p.sums, p.input, scale)
			result += float32(p.weightedMean()*deviation) + mean
		}
		dst[x] = result
		if len(p.networks) == 2 {
			dst[x] = result * 0.5
		}
	}
}

// load gets the input for a pixel and calculates its mean value and its standard deviation.
//
// Parameters:
//   - area: the rows near the missing row.
//   - x: the pixel.
func (p *neuralPredictor) load(area *neuralArea, x int) (mean, deviation float32) {
	const least = 0x1p-23 // The smallest variance that is not zero.
	var sum, squares float32
	for y := range p.height {
		row := p.input[y*p.width:][:p.width]
		copy(row, area.window(3-p.height/2+y, x-p.width/2+1, p.width))
		for _, v := range row {
			sum += v
			squares += float32(v * v)
		}
	}
	scale := 1 / float32(len(p.input))
	mean = sum * scale
	variance := float32(squares*scale) - float32(mean*mean)
	if variance < least {
		return mean, 0
	}
	return mean, float32(math.Sqrt(float64(variance)))
}

// weightedMean returns the mean value of the second half of the sums, multiplied by 5. The first half gives the weights.
func (p *neuralPredictor) weightedMean() float32 {
	const limit, least = 80, 1e-10
	weights, values := p.sums[:len(p.sums)/2], p.sums[len(p.sums)/2:]
	var sum, total float32
	for i, v := range weights {
		weight := float32(libm.FastExp(float64(min(max(v, -limit), limit))))
		sum += float32(weight * boundValue(values[i]))
		total += weight
	}
	if total <= least {
		return 0
	}
	return 5 * sum / total
}

// neuralWeights is the content of a file with weights. The functions remove the values that they read.
type neuralWeights []float32

// take returns the next values.
//
// Parameters:
//   - count: the number of values.
func (w *neuralWeights) take(count int) []float32 {
	values := (*w)[:count:count]
	*w = (*w)[count:]
	return values
}

// neurons returns a layer. The weights for one neuron after the other are the next values. The bias values are after them.
//
// Parameters:
//   - inputs, count: the number of inputs and the number of neurons.
func (w *neuralWeights) neurons(inputs, count int) smallLayer {
	weights := w.take(inputs * count)
	return smallLayer{neuralLayer{exchange(weights, inputs), w.take(count)}}
}

// exchange changes the sequence of the weights from one neuron after the other to one input after the other.
//
// Parameters:
//   - weights: the weights.
//   - inputs: the number of inputs.
func exchange(weights []float32, inputs int) []float32 {
	result, count := make([]float32, len(weights)), len(weights)/inputs
	for i, v := range weights {
		result[i%inputs*count+i/inputs] = v
	}
	return result
}

// readSelectors returns the selectors in the sequence of the values of the option pscrn. The first one is nil.
func (w *neuralWeights) readSelectors() (selectors [5]pixelSelector) {
	selectors[1] = &singleSelector{w.neurons(4*12, 4), w.neurons(4, 4), w.neurons(8, 4)}
	selectors[1].(*singleSelector)[0].normalize()
	for i := range selectors[2:] {
		first := smallLayer{neuralLayer{make([]float32, 4*64), nil}}
		for j, v := range w.take(4 * 64) {
			// The file has groups of eight inputs for each neuron.
			first.weights[(j/32*8+j%8)*4+j/8%4] = v
		}
		first.bias = w.take(4)
		first.normalize()
		second := smallLayer{neuralLayer{w.take(4 * 4), nil}}
		second.bias = w.take(4)
		selectors[2+i] = &groupSelector{first, second}
	}
	return selectors
}

// normalize subtracts the mean value from the weights of each neuron, and divides them by half of the largest pixel value.
func (l *smallLayer) normalize() {
	const half = float32(255. / 2)
	for neuron := range 4 {
		sum, count := float32(0), 0
		for i := neuron; i < len(l.weights); i += 4 {
			sum += l.weights[i]
			count++
		}
		mean := sum / float32(count)
		for i := neuron; i < len(l.weights); i += 4 {
			l.weights[i] = (l.weights[i] - mean) / half
		}
	}
}

// readPredictor returns a predictor. The file has all combinations of the parameters.
//
// Parameters:
//   - errorType: 0 or 1. The training of the networks used a different measure of the error.
//   - neurons: the number of neurons is 16<<neurons.
//   - window: the index in [neuralWindows].
//   - networks: the number of networks, 1 or 2.
func (w *neuralWeights) readPredictor(errorType, neurons, window, networks int) *neuralPredictor {
	const mostNetworks, sizes = 2, 5
	for i := range errorType + 1 {
		for j := range sizes {
			for k, size := range neuralWindows {
				inputs, count := size[0]*size[1], 16<<j
				if i != errorType || j != neurons || k != window {
					w.take(mostNetworks * 2 * count * (inputs + 1))
					continue
				}
				p := &neuralPredictor{width: size[0], height: size[1], input: make([]float32, inputs), sums: make([]float32, 2*count)}
				for range networks {
					layer := neuralLayer{w.take(2 * count * inputs), w.take(2 * count)}
					centerWeights(layer, inputs)
					layer.weights = exchange(layer.weights, inputs)
					p.networks = append(p.networks, layer)
				}
				return p
			}
		}
	}
	return nil
}

// centerWeights subtracts mean values from the weights of a predictor.
//
// Parameters:
//   - layer: the layer. The weights for one neuron after the other are in the sequence of the file.
//   - inputs: the number of inputs.
func centerWeights(layer neuralLayer, inputs int) {
	count := len(layer.bias) / 2
	means, common := make([]float64, 2*count), make([]float64, inputs)
	for i := range means {
		weights := layer.weights[i*inputs:][:inputs]
		means[i] = meanWeight(weights)
		if i < count {
			for j, v := range weights {
				common[j] += float64(v) - means[i]
			}
		}
	}
	bias := meanWeight(layer.bias[:count])
	scale := float64(1 / float32(count))
	for i := range common {
		common[i] *= scale
	}
	for i, mean := range means {
		if i == count {
			clear(common) // The second half of the neurons does not use these values.
		}
		weights := layer.weights[i*inputs:][:inputs]
		for j, v := range weights {
			weights[j] = float32(float64(v) - (mean + common[j]))
		}
	}
	for i, v := range layer.bias[:count] {
		layer.bias[i] = float32(float64(v) - bias)
	}
}

// meanWeight returns the mean value.
//
// Parameters:
//   - weights: the values.
func meanWeight(weights []float32) float64 {
	sum := float32(0)
	for _, v := range weights {
		sum += v
	}
	return float64(sum / float32(len(weights)))
}
