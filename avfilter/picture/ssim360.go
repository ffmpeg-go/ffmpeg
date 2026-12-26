// a filter that compares two spherical videos
// Copyright (c) 2015-2021 Facebook, Inc.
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

// Ported to Go from libavfilter/vf_ssim360.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	d := comparisonDescriptor("ssim360", "Calculate the SSIM between two 360 video streams.", []string{
		"stats_file", "compute_chroma", "frame_skip_ratio", "ref_projection", "main_projection", "ref_stereo", "main_stereo", "ref_pad", "main_pad",
		"use_tape", "heatmap_str", "default_heatmap_width", "default_heatmap_height",
	}, map[string]string{"f": "stats_file"}, newSphereSimilarity)
	d.Timeline = avfilter.NoTimeline
	avfilter.Register(d)
}

// similarityLevels is the number of levels in the histogram of the similarity.
const similarityLevels = 131072

// sphereSimilarity calculates the structural similarity of two spherical videos.
//
// If the two videos have the same projection, the filter compares their planes. Each block has a weight that agrees with its
// area on the sphere. For different projections, the filter puts a tape around the sphere, from one pole to the other. Then
// it compares the pixels on the tape.
type sphereSimilarity struct {
	comparison
	chroma          bool
	skip            int // The number of frames to ignore after each frame.
	count           int // The number of all frames.
	views           [2]sphereView
	useTape         bool
	heatmaps        [][]float64 // The weights of the directions for each frame.
	heatmapWidth    int
	heatmapHeight   int
	blockWeights    [][]float64 // The weight of each block for each plane.
	tapes           [][]sphereTape
	histogram       []float64
	percentiles     [4][11]float64 // For each plane, the sums of the similarity for the percentiles 100, 90, ... 0.
	percentileCount int
}

// newSphereSimilarity returns the filter ssim360.
//
// Parameters:
//   - c: the common part.
//   - o: the options.
func newSphereSimilarity(c comparison, o *avutil.Options) (avfilter.Filter, error) {
	projections := map[string]int{
		"c3x2": projectionCube32, "c2x3": projectionCube23, "barrel": projectionBarrel, "barrelsplit": projectionSplitBarrel,
		"e": projectionEquirect, "equirect": projectionEquirect,
	}
	layouts := map[string]int{"tb": stereoVertical, "lr": stereoHorizontal, "mono": stereoNone}
	s := &sphereSimilarity{
		comparison: c, chroma: o.Int("compute_chroma", 1, 0, 1) == 1, skip: o.Int("frame_skip_ratio", 0, 0, 1000000),
		useTape:      o.Int("use_tape", 0, 0, 1) == 1,
		heatmapWidth: o.Int("default_heatmap_width", 32, 1, 4096), heatmapHeight: o.Int("default_heatmap_height", 16, 1, 4096),
	}
	s.options.Shortest, s.options.RepeatLast = true, true
	s.Formats = "gray yuv420p yuv422p yuv444p yuv440p yuv411p yuv410p yuvj411p yuvj420p yuvj422p yuvj440p yuvj444p gbrp "
	for _, depth := range []string{"9", "10", "12", "14", "16"} {
		s.Formats += "yuv420p" + depth + " yuv422p" + depth + " yuv444p" + depth + " gbrp" + depth + " "
	}
	main, reference := &s.views[0], &s.views[1]
	reference.projection = o.NamedInt("ref_projection", projectionEquirect, 0, projectionEquirect, projections)
	main.projection = o.NamedInt("main_projection", projectionEquirect+1, 0, projectionEquirect+1, projections)
	reference.stereo = o.NamedInt("ref_stereo", stereoNone, 0, stereoNone, layouts)
	main.stereo = o.NamedInt("main_stereo", stereoNone+1, 0, stereoNone+1, layouts)
	reference.expansion = 1 + float32(o.Float("ref_pad", 0, 0, 10))
	main.expansion = 1 + float32(o.Float("main_pad", 0, 0, 10))
	if main.projection > projectionEquirect {
		main.projection = reference.projection
	}
	if main.stereo > stereoNone {
		main.stereo = reference.stereo
	}
	if text := o.String("heatmap_str", ""); text != "" && s.useTape {
		if err := s.readHeatmaps(text); err != nil {
			return nil, err
		}
	}
	var err error
	s.file, err = avfilter.OpenReport(o.String("stats_file", ""))
	return s, err
}

// readHeatmaps reads the weights. The first line is a title. Each subsequent line has the number of a frame and the weights.
//
// Parameters:
//   - text: the text.
func (s *sphereSimilarity) readHeatmaps(text string) error {
	_, text, found := strings.Cut(text, "\n")
	if !found {
		return errors.New("the text with the heat maps has only one line")
	}
	for text != "" {
		var line string
		line, text = avutil.NextToken(text, "\n")
		weights := make([]float64, s.heatmapWidth*s.heatmapHeight)
		fields := strings.FieldsFunc(line, func(c rune) bool { return c == ',' })
		for i, field := range fields[min(1, len(fields)):] {
			if i >= len(weights) {
				return errors.New("a heat map has too many values")
			}
			weights[i], _ = eval.ScanFloat(strings.TrimSpace(field))
		}
		s.heatmaps = append(s.heatmaps, weights)
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *sphereSimilarity) ConfigureOutput(out *avfilter.Link) error {
	main, reference := s.Context.Inputs[0], s.Context.Inputs[1]
	if err := s.measure([2]string{"YUV", "RGB"}); err != nil {
		return err
	}
	if !s.chroma && s.letters[0] == 'Y' {
		s.letters, s.planes, s.weights = s.letters[:1], s.planes[:1], []float64{1}
	}
	first, second := &s.views[0], &s.views[1]
	s.useTape = s.useTape || main.Width != reference.Width || main.Height != reference.Height ||
		first.projection != second.projection || first.stereo != second.stereo || second.projection == projectionSplitBarrel
	if s.useTape {
		s.histogram = make([]float64, similarityLevels)
	} else {
		density := newSphereDensity(second, main.Width, main.Height)
		s.blockWeights = make([][]float64, len(s.planes))
		for i := range s.blockWeights {
			d := main.PixelFormat.Descriptor()
			s.blockWeights[i] = density.blocks(int(s.sizes[i])/d.PlaneHeight(i, main.Height)/4-1, d.PlaneHeight(i, main.Height)/4-1)
		}
	}
	out.TimeBase = main.TimeBase
	return s.StartPair(s.Context, s.options, s.event(s.compare))
}

// compare compares two frames.
//
// Parameters:
//   - main, reference: the frames.
func (s *sphereSimilarity) compare(main, reference *avutil.Frame) error {
	s.count++
	if (s.count-1)%(s.skip+1) != 0 {
		return nil
	}
	wide := main.PixelFormat.Descriptor().Component[0].Depth > 8
	values, mean, median := make([]float64, len(s.planes)), 0.0, 0.0
	for i := range values {
		switch {
		case s.useTape:
			v, middle, err := s.comparePlane(main, reference, i)
			if err != nil {
				return err
			}
			values[i] = v
			median += float64(s.weights[i] * middle)
		case wide:
			values[i] = planeSimilarity[uint16](main, reference, i, s.blockWeights[i])
		default:
			values[i] = planeSimilarity[uint8](main, reference, i, s.blockWeights[i])
		}
		mean += float64(s.weights[i] * values[i])
	}
	if len(s.heatmaps) > 0 {
		s.heatmaps = s.heatmaps[1:]
	}
	s.add(values, mean)
	if !s.useTape {
		return nil
	}
	var line strings.Builder
	fmt.Fprintf(&line, "n:%d ", s.frames)
	set := func(name string, v float64) {
		main.Metadata.Set("lavfi.ssim360."+name, avutil.Format("%0.2f", float32(v)))
	}
	for i, plane := range s.planes {
		set(s.letters[i:i+1], values[plane])
		line.WriteString(avutil.Format("%c:%f ", s.letters[i], values[plane]))
	}
	set("All", median)
	set("dB", similarityDecibels(median, 1))
	if s.file == nil {
		return nil
	}
	_, err := io.WriteString(s.file, line.String()+avutil.Format("All:%f (%f)\n", median, similarityDecibels(median, 1)))
	return err
}

// similarityDecibels converts a similarity to a logarithmic scale. It is [decibels] without a limit.
//
// Parameters: refer to decibels.
func similarityDecibels(v, frames float64) float64 { return 10 * libm.Log10(frames/(frames-v)) }

// comparePlane compares a plane of two frames on the tape. It returns the mean similarity and the median.
//
// Parameters:
//   - main, reference: the frames.
//   - plane: the index of the plane.
func (s *sphereSimilarity) comparePlane(main, reference *avutil.Frame, plane int) (mean, median float64, err error) {
	if s.tapes == nil {
		s.tapes = make([][]sphereTape, len(s.planes))
	}
	if s.tapes[plane] == nil {
		if s.tapes[plane], err = newSphereTapes(&s.views, main, reference, plane); err != nil {
			return 0, 0, err
		}
	}
	clear(s.histogram)
	total := 0.0
	for i := range s.tapes[plane] {
		tape := &s.tapes[plane][i]
		var weight float64
		if main.PixelFormat.Descriptor().Component[0].Depth > 8 {
			v, sum := compareTape[uint16](s, tape, main, reference, plane)
			mean, weight = mean+v, sum
		} else {
			v, sum := compareTape[uint8](s, tape, main, reference, plane)
			mean, weight = mean+v, sum
		}
		total += weight
	}
	mean /= float64(len(s.tapes[plane]))

	level, above := similarityLevels-1, 0.0
	for p := range s.percentiles[plane] {
		// The float numbers for the percentiles are the same as in FFmpeg.
		target := max(float64((1-percentileList[p])*total), 1)
		for level >= 0 && above < target {
			above += s.histogram[level]
			level--
		}
		v := float64(level+1) / (similarityLevels - 1)
		if p == 5 {
			median = v
		}
		s.percentiles[plane][p] += v
	}
	return mean, median, nil
}

// percentileList has the percentiles that the filter shows.
var percentileList = [11]float64{1, .9, .8, .7, .6, .5, .4, .3, .2, .1, 0}

// heat returns the weight of a direction.
//
// Parameters:
//   - resolution: the angle between two pixels.
//   - position: the position on the tape, from -0.5 to 0.5.
func (s *sphereSimilarity) heat(resolution, position float32) float32 {
	if len(s.heatmaps) == 0 {
		return 1
	}
	pitch := libm.Asin32(position * 2)
	yaw := wrapAngle(float32(halfPi*pitch) / resolution)
	x, y := yaw/2/pi+.5, 1-(pitch/pi+.5)
	column := int(min(float32(s.heatmapWidth-1), max(0, float32(float32(s.heatmapWidth)*x))))
	row := int(min(float32(s.heatmapHeight-1), max(0, float32(float32(s.heatmapHeight)*y))))
	return float32(s.heatmaps[0][row*s.heatmapWidth+column])
}

// compareTape returns the mean similarity of the blocks on a tape and the sum of their weights. It also adds them to the
// histogram.
//
// Parameters:
//   - s: the filter.
//   - tape: the tape.
//   - main, reference: the frames.
//   - plane: the index of the plane.
func compareTape[T uint8 | uint16](s *sphereSimilarity, tape *sphereTape, main, reference *avutil.Frame, plane int) (mean, total float64) {
	depth := main.PixelFormat.Descriptor().Component[0].Depth
	limit := float64(int(1)<<depth - 1)
	c1, c2 := float64(.01*.01*64*limit*limit), float64(.03*.03*64*63*limit*limit)
	if depth == 8 {
		c1, c2 = math.Floor(c1+.5), math.Floor(c2+.5)
	}
	rows := tape.length / 4
	sum := 0.0
	previous := sampleTape[T](tape, main, reference, plane, 0)
	for y := 1; y < rows; y++ {
		next := sampleTape[T](tape, main, reference, plane, y)
		v := previous.add(next).preciseSimilarity(c1, c2)
		previous = next
		weight := float64(s.heat(tape.resolution, (float32(y)-.5)/(float32(rows)-1)-.5))
		s.histogram[min(max(int(float64(v*(similarityLevels-.5))), 0), similarityLevels-1)] += weight
		sum += float64(v * weight)
		total += weight
	}
	return sum / total, total
}

// preciseSimilarity is [blockSums.similarity] with numbers of 64 bits.
//
// Parameters: refer to similarity.
func (a blockSums) preciseSimilarity(c1, c2 float64) float64 {
	means, powers := a.first*a.second, a.first*a.first+a.second*a.second
	variances, covariance := 64*a.squares-powers, 64*a.products-means
	return float64((float64(2*means)+c1)*(float64(2*covariance)+c2)) / float64((float64(powers)+c1)*(float64(variances)+c2))
}

// Close implements [avfilter.Closer].
func (s *sphereSimilarity) Close() {
	if s.frames > 0 {
		count := float64(s.frames)
		var text strings.Builder
		for i, plane := range s.planes {
			text.WriteString(avutil.Format(" %c:%f (%f)", s.letters[i], s.sums[plane]/count, similarityDecibels(s.sums[plane], count)))
		}
		s.Context.Log("SSIM360%s %s", text.String(), avutil.Format("All:%f (%f)", s.sum/count, similarityDecibels(s.sum, count)))
		for p := range percentileList {
			if !s.useTape {
				break
			}
			text.Reset()
			for i, plane := range s.planes {
				// The order of the planes is the order in the frame.
				v := s.percentiles[i][p] / count
				text.WriteString(avutil.Format(" %c:%f (%f)", s.letters[plane], v, similarityDecibels(v, 1)))
			}
			s.Context.Log("SSIM360_p%d%s", 100-10*p, text.String())
		}
		s.frames = 0
	}
	s.closeFile()
	s.Synchronizer.Close()
}
