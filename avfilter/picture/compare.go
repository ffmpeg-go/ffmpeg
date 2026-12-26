// filters that measure the difference between two videos
// Copyright (c) 2003 Loren Merritt
// Copyright (c) 2011 Roger Pau Monné <roger.pau@entel.upc.edu>
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2015 Paul B Mahol
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_psnr.c, libavfilter/vf_ssim.c, libavfilter/vf_identity.c and libavfilter/vf_corr.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	file := map[string]string{"f": "stats_file"}
	registerComparison("psnr", "Calculate the PSNR between two video streams.", []string{"stats_file", "stats_version", "output_max"}, file, newNoiseRatio)
	registerComparison("ssim", "Calculate the SSIM between two video streams.", []string{"stats_file"}, file, newSimilarity)
	score := func(formats string, score planeScore) func(c comparison, _ *avutil.Options) (avfilter.Filter, error) {
		return func(c comparison, _ *avutil.Options) (avfilter.Filter, error) {
			c.Formats = formats
			return &meanScore{c, score}, nil
		}
	}
	registerComparison("identity", "Calculate the Identity between two video streams.", nil, nil, score(blurFormats, rowScores(func(a, b []byte, depth int) float64 {
		if depth > 8 {
			return float64(countEqual(avutil.View[uint16](a), avutil.View[uint16](b)))
		}
		return float64(countEqual(a, b))
	})))
	differences := rowScores(func(a, b []byte, depth int) float64 { return float64(pixels.SumDifferences(a, b, depth)) })
	registerComparison("msad", "Calculate the MSAD between two video streams.", nil, nil,
		score(blurFormats, func(a, b pixels.RowSet, depth int, size float64) float64 {
			return differences(a, b, depth, size) / float64(int(1)<<depth-1)
		}))
	registerComparison("corr", "Calculate the correlation between two video streams.", nil, nil,
		score(withoutFormats(blurFormats, "yuv440p10 yuv440p12 yuva422p12 yuva444p12"), func(a, b pixels.RowSet, depth int, size float64) float64 {
			if depth > 8 {
				return correlation[uint16](a, b, depth, size)
			}
			return correlation[uint8](a, b, depth, size)
		}))
}

// registerComparison registers a filter that compares two videos.
//
// Parameters:
//   - name, description: the name and the description of the filter.
//   - options: the names of its options, without the options for the synchronization.
//   - aliases: the other names of the options.
//   - create: returns the filter. Its parameter c is the common part, with all formats that the filters for comparisons support.
func registerComparison(name, description string, options []string, aliases map[string]string,
	create func(c comparison, o *avutil.Options) (avfilter.Filter, error)) {
	avfilter.Register(comparisonDescriptor(name, description, options, aliases, create))
}

// comparisonDescriptor returns the description of a filter that compares two videos.
//
// Parameters: refer to registerComparison.
func comparisonDescriptor(name, description string, options []string, aliases map[string]string,
	create func(c comparison, o *avutil.Options) (avfilter.Filter, error)) *avfilter.Descriptor {
	return &avfilter.Descriptor{
		Name: name, Description: description, Timeline: avfilter.InternalTimeline,
		Options: append(options, avfilter.SyncOptionNames...), Aliases: aliases,
		Inputs:  []avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}, {Name: "reference", Type: avutil.MediaVideo}},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return create(comparison{
				FormatFilter: pixels.NewFormatFilter(c, blurFormats), options: avfilter.ParseSyncOptions(o),
				low: math.Inf(1), high: math.Inf(-1),
			}, o)
		},
	}
}

// comparison is the common part of the filters that compare two videos. The output is the first video, with the result in its metadata.
type comparison struct {
	pixels.FormatFilter
	avfilter.Synchronizer
	options avfilter.SyncOptions
	common  bool           // Compare only while each input has frames, and keep the time base of the first input.
	file    io.WriteCloser // Receives the result of each frame, or nil.

	letters   string    // The name of each component.
	planes    []int     // The plane of each component.
	sizes     []float64 // The number of values in each plane.
	weights   []float64 // The part of all values that is in each plane.
	frames    int
	sums      [4]float64 // For each plane, the sum of the results of all frames.
	sum       float64    // The sum of the mean results of all frames.
	low, high float64    // The smallest and the largest mean result.
}

// closeFile closes the file. It shows a message if some results are not in the file.
func (c *comparison) closeFile() {
	if c.file != nil {
		if err := c.file.Close(); err != nil {
			c.Context.Log("the results are not complete: %v", err)
		}
		c.file = nil
	}
}

// start prepares the comparison.
//
// Parameters:
//   - out: the output.
//   - letters: the names of the components of YUV pictures and of RGB pictures.
//   - compare: compares two frames and puts the result in the metadata of the first one.
func (c *comparison) start(out *avfilter.Link, letters [2]string, compare func(main, second *avutil.Frame) error) error {
	if err := errors.Join(checkSizes(c.Context), c.measure(letters)); err != nil {
		return err
	}
	event := c.event(compare)
	if c.common {
		return c.Start(c.Context, c.options, event, avfilter.SyncInput{Level: 2}, avfilter.SyncInput{Level: 1})
	}
	err := c.StartPair(c.Context, c.options, event)
	out.TimeBase = c.TimeBase
	if first, second := c.Context.Inputs[0].TimeBase, c.Context.Inputs[1].TimeBase; first.Compare(out.TimeBase) != 0 || second.Compare(out.TimeBase) != 0 {
		c.Context.Log("not matching timebases found between first input: %d/%d and second input %d/%d, results may be incorrect!",
			first.Num, first.Den, second.Num, second.Den)
	}
	return err
}

// measure sets the letters, the sizes and the weights of the planes.
//
// Parameters:
//   - letters: refer to start.
func (c *comparison) measure(letters [2]string) error {
	in := c.Context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	c.letters = letters[0]
	if d.Flags&avutil.PixelRGB != 0 {
		c.letters = letters[1]
	}
	c.letters = c.letters[:d.Components]
	widths, err := avutil.ImageLinesizes(in.PixelFormat, in.Width)
	if err != nil {
		return err
	}
	total := 0.0
	c.planes, c.sizes, c.weights = nil, make([]float64, d.Components), make([]float64, d.Components)
	for i := range d.Components {
		c.planes = append(c.planes, d.Component[i].Plane)
		c.sizes[i] = float64(widths[i] / d.Component[i].Step * d.PlaneHeight(i, in.Height))
		total += c.sizes[i]
	}
	for i, size := range c.sizes {
		c.weights[i] = size / total
	}
	return nil
}

// event returns the function that processes a pair of frames.
//
// Parameters:
//   - compare: refer to start.
func (c *comparison) event(compare func(main, second *avutil.Frame) error) func() error {
	return func() error {
		main, second := c.TakePair()
		if second != nil {
			if err := compare(main, second); err != nil {
				return err
			}
		}
		return c.Context.Outputs[0].Push(main)
	}
}

// add adds the results of a frame to the sums.
//
// Parameters:
//   - values: the result for each plane.
//   - mean: the result for the frame.
func (c *comparison) add(values []float64, mean float64) {
	for i, v := range values {
		c.sums[i] += v
	}
	c.sum += mean
	c.low, c.high = min(c.low, mean), max(c.high, mean)
	c.frames++
}

// warnRanges shows a message if the frames have different color ranges.
//
// Parameters:
//   - main, second: the frames.
func (c *comparison) warnRanges(main, second *avutil.Frame) {
	if a, b := main.Color.Range, second.Color.Range; a != b {
		c.Context.Log("master and reference frames use different color ranges (%v != %v)", a, b)
	}
}

// note puts a number in the metadata of a frame.
//
// Parameters:
//   - frame: the frame.
//   - key: the name of the number.
//   - value: the number.
func note(frame *avutil.Frame, key string, value float64) {
	frame.Metadata.Set("lavfi."+key, avutil.Format("%f", float32(value)))
}

// countEqual returns the number of equal values in two rows.
//
// Parameters:
//   - a, b: the rows.
func countEqual[T uint8 | uint16](a, b []T) (count int) {
	b = b[:len(a)]
	for x, v := range a {
		if v == b[x] {
			count++
		}
	}
	return count
}

// planeScore compares two planes.
//
// Parameters:
//   - a, b: the planes.
//   - depth: the number of bits in a value.
//   - size: the number of values in a plane.
type planeScore func(a, b pixels.RowSet, depth int, size float64) float64

// rowScores returns a function that calculates the mean score of all values.
//
// Parameters:
//   - score: returns the sum of the scores of a row.
func rowScores(score func(a, b []byte, depth int) float64) planeScore {
	return func(a, b pixels.RowSet, depth int, size float64) float64 {
		sum := 0.0
		for y := range a.Height {
			sum += score(a.Row(y), b.Row(y), depth)
		}
		return sum / size
	}
}

// correlation compares the differences from the mean value. The result is 1 if the planes have the same picture, also if the contrast
// is different. It is -1 if one of the planes is negative.
//
// Parameters: refer to [planeScore].
func correlation[T uint8 | uint16](a, b pixels.RowSet, depth int, size float64) float64 {
	var sums [2]int
	for y := range a.Height {
		rowA, rowB := avutil.View[T](a.Row(y)), avutil.View[T](b.Row(y))
		rowB = rowB[:len(rowA)]
		for x, v := range rowA {
			sums[0] += int(v)
			sums[1] += int(rowB[x])
		}
	}
	scale := 1 / float32(int(1)<<depth-1)
	meanA, meanB := float32(float64(scale)*(float64(sums[0])/size)), float32(float64(scale)*(float64(sums[1])/size))
	var products, squaresA, squaresB float32
	for y := range a.Height {
		rowA, rowB := avutil.View[T](a.Row(y)), avutil.View[T](b.Row(y))
		rowB = rowB[:len(rowA)]
		for x, v := range rowA {
			first, second := float32(scale*float32(v))-meanA, float32(scale*float32(rowB[x]))-meanB
			products += float32(first * second)
			squaresA += float32(first * first)
			squaresB += float32(second * second)
		}
	}
	size = math.Sqrt(float64(squaresA) * float64(squaresB))
	if size <= 0 {
		return 0
	}
	return min(max(float64(products)/size, -1), 1)
}

// meanScore calculates a score for each plane. The result is the mean score.
type meanScore struct {
	comparison
	score planeScore
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *meanScore) ConfigureOutput(out *avfilter.Link) error {
	return m.start(out, [2]string{"YUVA", "RGBA"}, m.compare)
}

// compare compares two frames.
//
// Parameters:
//   - main, second: the frames.
func (m *meanScore) compare(main, second *avutil.Frame) error {
	depth := main.PixelFormat.Descriptor().Component[0].Depth
	values, mean := make([]float64, len(m.planes)), 0.0
	others := pixels.PlaneRows(second)
	for i, rows := range pixels.PlaneRows(main) {
		values[i] = m.score(rows, others[i], depth, m.sizes[i])
		mean += values[i]
	}
	mean /= float64(len(values))
	m.add(values, mean)
	name := m.Context.Type.Name
	for i, plane := range m.planes {
		note(main, name+"."+name+"."+m.letters[i:i+1], values[plane])
	}
	note(main, name+"."+name+"_avg", mean)
	return nil
}

// Close implements [avfilter.Closer].
func (m *meanScore) Close() {
	if m.frames > 0 {
		var text strings.Builder
		count := float64(m.frames)
		for i, plane := range m.planes {
			text.WriteString(avutil.Format(" %c:%f", m.letters[i], m.sums[plane]/count))
		}
		m.Context.Log("%s%s average:%f min:%f max:%f", m.Context.Type.Name, text.String(), m.sum/count, m.low, m.high)
		m.frames = 0
	}
	m.Synchronizer.Close()
}

// noiseRatio calculates the peak signal-to-noise ratio.
type noiseRatio struct {
	comparison
	version int     // The version of the format of the file.
	limits  bool    // Also write the largest possible values to the file.
	limit   float64 // The largest possible value.
}

// newNoiseRatio returns the filter psnr.
//
// Parameters:
//   - c: the common part.
//   - o: the options.
func newNoiseRatio(c comparison, o *avutil.Options) (avfilter.Filter, error) {
	n := &noiseRatio{comparison: c, version: o.Int("stats_version", 1, 1, 2), limits: o.Bool("output_max", false)}
	name := o.String("stats_file", "")
	if name != "" && n.limits && n.version < 2 {
		return nil, fmt.Errorf("the option output_max needs the option stats_version=2")
	}
	var err error
	n.file, err = avfilter.OpenReport(name)
	return n, err
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (n *noiseRatio) ConfigureOutput(out *avfilter.Link) error {
	n.limit = float64(int(1)<<out.PixelFormat.Descriptor().Component[0].Depth - 1)
	return n.start(out, [2]string{"yuva", "rgba"}, n.compare)
}

// ratio converts a mean squared error to decibels.
//
// Parameters:
//   - squared: the mean squared error.
func (n *noiseRatio) ratio(squared float64) float64 { return 10 * libm.Log10(n.limit*n.limit/squared) }

// compare compares two frames.
//
// Parameters:
//   - main, second: the frames.
func (n *noiseRatio) compare(main, second *avutil.Frame) error {
	n.warnRanges(main, second)
	depth := main.PixelFormat.Descriptor().Component[0].Depth
	values, mean := make([]float64, len(n.planes)), 0.0
	others := pixels.PlaneRows(second)
	for i, rows := range pixels.PlaneRows(main) {
		sum := uint64(0)
		for y := range rows.Height {
			sum += pixels.SumSquares(rows.Row(y), others[i].Row(y), depth)
		}
		values[i] = float64(sum) / n.sizes[i]
		mean += float64(values[i] * n.weights[i])
	}
	n.add(values, mean)
	for i, plane := range n.planes {
		note(main, "psnr.mse."+n.letters[i:i+1], values[plane])
		note(main, "psnr.psnr."+n.letters[i:i+1], n.ratio(values[plane]))
	}
	note(main, "psnr.mse_avg", mean)
	note(main, "psnr.psnr_avg", n.ratio(mean))
	if n.file == nil {
		return nil
	}
	return n.write(values, mean)
}

// write writes the result of a frame to the file.
//
// Parameters:
//   - values: the mean squared error of each plane.
//   - mean: the mean squared error of the frame.
func (n *noiseRatio) write(values []float64, mean float64) error {
	var line strings.Builder
	limit := n.limits && n.version == 2
	if n.version == 2 && n.frames == 1 {
		line.WriteString("psnr_log_version:2 fields:n")
		names := []string{"mse", "psnr"}
		if limit {
			names = append(names, "max")
		}
		for _, name := range names {
			line.WriteString("," + name + "_avg")
			for _, letter := range n.letters {
				line.WriteString("," + name + "_" + string(letter))
			}
		}
		line.WriteString("\n")
	}
	line.WriteString(fmt.Sprintf("n:%d mse_avg:%0.2f ", n.frames, mean))
	for i, plane := range n.planes {
		line.WriteString(fmt.Sprintf("mse_%c:%0.2f ", n.letters[i], values[plane]))
	}
	line.WriteString(avutil.Format("psnr_avg:%0.2f ", n.ratio(mean)))
	for i, plane := range n.planes {
		line.WriteString(avutil.Format("psnr_%c:%0.2f ", n.letters[i], n.ratio(values[plane])))
	}
	if limit {
		line.WriteString(fmt.Sprintf("max_avg:%.0f ", n.limit))
		for _, letter := range n.letters {
			line.WriteString(fmt.Sprintf("max_%c:%.0f ", letter, n.limit))
		}
	}
	_, err := io.WriteString(n.file, line.String()+"\n")
	return err
}

// Close implements [avfilter.Closer].
func (n *noiseRatio) Close() {
	if n.frames > 0 {
		var text strings.Builder
		count := float64(n.frames)
		for i, plane := range n.planes {
			text.WriteString(avutil.Format(" %c:%f", n.letters[i], n.ratio(n.sums[plane]/count)))
		}
		n.Context.Log("PSNR%s %s", text.String(), avutil.Format("average:%f min:%f max:%f", n.ratio(n.sum/count), n.ratio(n.high), n.ratio(n.low)))
		n.frames = 0
	}
	n.closeFile()
	n.Synchronizer.Close()
}
