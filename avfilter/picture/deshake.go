// The filter deshake.
// Copyright (c) 2010 Georg Martius <georg.martius@web.de>
// Copyright (c) 2010 Daniel G. Taylor <dan@programmer-art.org>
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

// Ported to Go from libavfilter/vf_deshake.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "deshake", Description: "Stabilize shaky video.",
		Options: []string{"x", "y", "w", "h", "rx", "ry", "edge", "blocksize", "contrast", "search", "filename", "opencl"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newStabilizer,
	})
}

// Constants for the filter deshake.
const (
	shakeBlock     = 16  // The width and the height of the blocks that the filter compares.
	shakeLimit     = 512 // The largest difference of two similar blocks.
	shakeMost      = 64  // The largest value of the options rx and ry.
	shakeSmoothing = 20  // The number of frames for the mean movement.
)

// cameraMove is the movement of a camera between two frames.
type cameraMove struct {
	x, y  float64
	angle float64
}

// stabilizer removes the movement of a camera that shakes.
type stabilizer struct {
	pixels.FormatFilter
	x, y, width, height int // The area for the search, or a negative number for the full picture.
	reachX, reachY      int // The largest movement.
	edge                turnEdge
	step                int  // The vertical distance between two blocks.
	contrast            int  // The filter ignores the blocks with less contrast.
	quick               bool // Do not examine all positions.
	report              io.WriteCloser

	last       pixels.RowSet // The first plane of the last frame. It has empty rows below the picture.
	mean, move cameraMove    // The mean movement, and the correction for the last frame.
}

// newStabilizer returns the filter deshake.
//
// Parameters:
//   - c: the context.
//   - o: the options.
func newStabilizer(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &stabilizer{
		FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuv422p yuv444p yuv410p yuv411p yuv440p yuvj420p yuvj422p yuvj444p yuvj440p"),
		x:            o.Int("x", -1, -1, math.MaxInt32), y: o.Int("y", -1, -1, math.MaxInt32),
		width: o.Int("w", -1, -1, math.MaxInt32), height: o.Int("h", -1, -1, math.MaxInt32),
		reachX: o.Int("rx", 16, 0, shakeMost), reachY: o.Int("ry", 16, 0, shakeMost),
		edge: turnEdge(o.NamedInt("edge", int(turnEdgeMirror), 0, 3, map[string]int{"blank": 0, "original": 1, "clamp": 2, "mirror": 3})),
		step: max(o.Int("blocksize", 8, 4, 128)/2, 4) * 2, contrast: o.Int("contrast", 125, 1, 255),
		quick: o.NamedInt("search", 0, 0, 1, map[string]int{"exhaustive": 0, "less": 1}) == 1,
	}
	o.Bool("opencl", false) // FFmpeg ignores this option too.
	if s.reachX%16 != 0 {
		return nil, errors.New("the option rx must be a multiple of 16")
	}
	if s.x > 0 { // The area starts at a multiple of 16. The right edge stays at the same position.
		s.width += s.x % 16
		s.x -= s.x % 16
	}
	var err error
	if s.report, err = avfilter.OpenReport(o.String("filename", "")); s.report != nil {
		fmt.Fprintln(s.report, "Ori x, Avg x, Fin x, Ori y, Avg y, Fin y, Ori angle, Avg angle, Fin angle, Ori zoom, Avg zoom, Fin zoom")
	}
	return s, err
}

// Close implements [avfilter.Closer].
func (s *stabilizer) Close() {
	if s.report != nil {
		s.report.Close()
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *stabilizer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	out, err := s.Context.Outputs[0].NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	planes := pixels.PlaneRows(frame)
	now := withEmptyRows(planes[0], shakeBlock)
	if s.last.Data == nil {
		s.last = now
	}
	s.correct(s.findMove(s.last, now))
	s.last = now

	for i, dst := range pixels.PlaneRows(out) {
		ratioX, ratioY := frame.Width/planes[i].Width, frame.Height/planes[i].Height
		turn := newCornerTurn(float32(s.move.x/float64(ratioX)), float32(s.move.y/float64(ratioY)), float32(s.move.angle))
		for y := range dst.Height {
			turn.row(dst.Row(y), planes[i], y, s.edge)
		}
	}
	return s.Context.Outputs[0].Push(out)
}

// withEmptyRows returns a copy of a plane with more rows. The new rows contain zeros.
//
// Parameters:
//   - rows: the plane.
//   - count: the number of new rows.
func withEmptyRows(rows pixels.RowSet, count int) pixels.RowSet {
	result := pixels.RowSet{Data: make([]byte, rows.Width*(rows.Height+count)), Stride: rows.Width, Width: rows.Width, Height: rows.Height}
	result.CopyFrom(rows)
	return result
}

// correct calculates the correction for a frame. A slow movement stays, because it is not an error.
//
// Parameters:
//   - found: the movement from the last frame to this frame.
func (s *stabilizer) correct(found cameraMove) {
	// change calculates one value of the correction.
	change := func(found float64, mean, move *float64) (difference float64) {
		const part = float64(float32(2.0 / shakeSmoothing))
		*mean = float64(part*found) + float64((1-part)**mean)
		difference = -(found - *mean)
		// The decrease moves the picture slowly back to the center.
		*move = (*move + difference) * 0.9
		return difference
	}
	x := change(found.x, &s.mean.x, &s.move.x)
	y := change(found.y, &s.mean.y, &s.move.y)
	angle := change(found.angle, &s.mean.angle, &s.move.angle)
	if s.report != nil {
		fmt.Fprintf(s.report, "%f, %f, %f, %f, %f, %f, %f, %f, %f, %f, %f, %f\n", found.x, s.mean.x, x, found.y, s.mean.y, y, found.angle, s.mean.angle, angle, 0.0, 0.0, 0.0)
	}
}

// findMove finds the movement of the camera. It is the most frequent movement of the blocks with a high contrast.
//
// Parameters:
//   - last, now: the first planes of the two frames. They have empty rows below the picture.
func (s *stabilizer) findMove(last, now pixels.RowSet) (result cameraMove) {
	start, width, height := position{}, now.Width, now.Height
	if s.x >= 0 && s.y >= 0 && s.width >= 0 && s.height >= 0 {
		start = position{min(s.x, width), min(s.y, height)}
		width, height = min(s.width, width-start.x)&^15, min(s.height, height-start.y)
	}
	var counts [2*shakeMost + 1][2*shakeMost + 1]int
	var angles []float64
	center := position{}
	for y := s.reachY; y < height-s.reachY-s.step; y += s.step {
		for x := s.reachX; x < width-s.reachX-shakeBlock; x += shakeBlock {
			block := start.add(position{x, y})
			if !s.useful(now, block) {
				continue
			}
			move := s.findBlock(last, now, block)
			if move.x == -1 || move.y == -1 { // As in FFmpeg, this means that there is no similar block.
				continue
			}
			counts[move.y+s.reachY][move.x+s.reachX]++
			center = center.add(move)
			if x > s.reachX && y > s.reachY {
				angles = append(angles, turnAngle(x, y, move))
			}
		}
	}
	if len(angles) > 0 {
		center = position{center.x / len(angles), center.y / len(angles)}
		if result.angle = cleanMean(angles); result.angle < 0.001 {
			result.angle = 0
		}
	}
	most := 0
	for y := 2 * s.reachY; y >= 0; y-- {
		for x := range 2*s.reachX + 1 {
			if count := counts[y][x]; count > most {
				most, result.x, result.y = count, float64(x-s.reachX), float64(y-s.reachY)
			}
		}
	}
	// The rotation is around the center of the picture.
	centerX, centerY := float64(center.x)-float64(float64(width)/2), float64(center.y)-float64(float64(height)/2)
	sine, cosine := libm.Sin(result.angle), libm.Cos(result.angle)-1
	result.x += float64(cosine*centerX) - float64(sine*centerY)
	result.y += float64(sine*centerX) + float64(cosine*centerY)
	result.x = limitSingle(result.x, float32(2*s.reachX))
	result.y = limitSingle(result.y, float32(2*s.reachY))
	result.angle = limitSingle(result.angle, 0.1)
	return result
}

// limitSingle rounds a number to 32 bits and limits its distance from zero.
//
// Parameters:
//   - v: the number.
//   - limit: the largest distance.
func limitSingle(v float64, limit float32) float64 {
	return float64(min(max(float32(v), -limit), limit))
}

// turnAngle returns the angle of a movement around the top left corner of the picture.
//
// Parameters:
//   - x, y: the position of the block.
//   - move: the movement of the block.
func turnAngle(x, y int, move position) float64 {
	angle := libm.Atan2(float64(y+move.y), float64(x+move.x)) - libm.Atan2(float64(y), float64(x))
	switch {
	case angle > math.Pi:
		return angle - 2*math.Pi
	case angle < -math.Pi:
		return angle + 2*math.Pi
	}
	return angle
}

// cleanMean returns the mean value without the largest and the smallest numbers. It ignores 20% of the numbers at each end.
//
// Parameters:
//   - values: the numbers. The function sorts them.
func cleanMean(values []float64) float64 {
	slices.Sort(values)
	cut := len(values) / 5
	sum := 0.0
	for _, v := range values[cut : len(values)-cut] {
		sum += v
	}
	return sum / float64(len(values)-2*cut)
}

// useful tells if a block has sufficient contrast.
//
// Parameters:
//   - rows: the plane.
//   - block: the position of the block.
func (s *stabilizer) useful(rows pixels.RowSet, block position) bool {
	lowest, highest := 255, 0
	for y := range s.step + 1 {
		for _, v := range rows.Data[(block.y+y)*rows.Stride+block.x:][:shakeBlock] {
			// As in FFmpeg, a new lowest value is never the highest value.
			if int(v) < lowest {
				lowest = int(v)
			} else if int(v) > highest {
				highest = int(v)
			}
		}
		if highest-lowest > s.contrast {
			return true
		}
	}
	return false
}

// findBlock finds the movement of a block. The two parts of the result are -1 if there is no similar block.
//
// Parameters:
//   - last, now: the planes of the two frames.
//   - block: the position of the block in the last frame.
func (s *stabilizer) findBlock(last, now pixels.RowSet, block position) (best position) {
	smallest := uint64(shakeLimit + 1)
	try := func(x, y int) {
		if difference := compareBlocks(last, now, block, position{block.x - x, block.y - y}, shakeBlock, smallest); difference < smallest {
			smallest, best = difference, position{x, y}
		}
	}
	if s.quick {
		smallest = math.MaxInt32
		for y := 1 - s.reachY; y < s.reachY; y += 2 {
			for x := 1 - s.reachX; x < s.reachX; x += 2 {
				try(x, y)
			}
		}
		center := best
		for y := max(center.y-1, -s.reachY); y <= min(center.y+1, s.reachY); y++ {
			for x := max(center.x-1, -s.reachX); x <= min(center.x+1, s.reachX); x++ {
				try(x, y)
			}
		}
	} else {
		for y := -s.reachY; y <= s.reachY; y++ {
			for x := -s.reachX; x <= s.reachX; x++ {
				try(x, y)
			}
		}
	}
	if smallest > shakeLimit {
		return position{-1, -1}
	}
	return best
}
