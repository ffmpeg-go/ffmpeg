// The filter minterpolate.
// Copyright (c) 2014-2015 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2016 Davinder Singh (DSM_)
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

// Ported to Go from libavfilter/vf_minterpolate.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "minterpolate", Description: "Frame rate conversion using Motion Interpolation.",
		Options: []string{"fps", "mi_mode", "mc_mode", "me_mode", "me", "mb_size", "search_param", "vsbmc", "scd", "scd_threshold"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &frameInterpolator{
				FormatFilter: pixels.NewFormatFilter(c, pixels.YUVFormats8+"yuvj411p gray"),
				rate:         avutil.Option(o, "fps", avutil.Rational{Num: 60, Den: 1}, avutil.ParseFrameRate),
				mode:         o.NamedInt("mi_mode", interpolateMovement, 0, 2, map[string]int{"dup": interpolateNearest, "blend": interpolateMixture, "mci": interpolateMovement}),
				adapts:       o.NamedInt("mc_mode", 0, 0, 1, map[string]int{"obmc": 0, "aobmc": 1}) == 1,
				symmetric:    o.NamedInt("me_mode", 1, 0, 1, map[string]int{"bidir": 0, "bilat": 1}) == 1,
				method:       o.NamedInt("me", searchZones, 1, 9, searchNames), size: o.Int("mb_size", 16, 4, 16),
				reach: o.Int("search_param", 32, 4, math.MaxInt32), divides: o.Int("vsbmc", 0, 0, 1) == 1,
				detects: o.NamedInt("scd", 1, 0, 1, map[string]int{"none": 0, "fdiff": 1}) == 1, limit: o.Float("scd_threshold", 10, 0, 100),
			}, nil
		},
	})
}

// These are the methods to make a frame between two frames.
const (
	interpolateNearest  = iota // Use the nearest frame.
	interpolateMixture         // Mix the two frames.
	interpolateMovement        // Move the blocks of the two frames.
)

// frameInterpolator changes the frame rate. It calculates the new frames from the movement in the video.
type frameInterpolator struct {
	pixels.FormatFilter
	rate      avutil.Rational
	mode      int
	adapts    bool // Change the weights of the blocks to agree with the quality of the movement.
	symmetric bool // Look for the movement through each block of the new picture, and not for the movement of the blocks of the input.
	method    int
	size      int
	reach     int
	divides   bool // Divide the blocks at the edges of objects.
	detects   bool // Do not mix two scenes.
	limit     float64

	frames   [4]*avutil.Frame // The new frames are between the frames 1 and 2.
	time     int64            // The time of the next output frame.
	scene    sceneMeter
	newScene bool // A new scene starts with the frame 2.

	movement movementFinder
	mixer    *blockMixer
	window   []uint32 // The weights for the pixels of a block.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *frameInterpolator) ConfigureOutput(out *avfilter.Link) error {
	out.FrameRate, out.TimeBase = f.rate, f.rate.Inverse()
	if f.mode != interpolateMovement {
		return nil
	}
	in := f.Context.Inputs[0]
	f.movement.search = newMotionSearch(in.Width, in.Height, f.size, f.reach)
	f.size = f.movement.search.size
	columns, rows := in.Width/f.size, in.Height/f.size
	if columns < 2 || rows < 2 {
		return fmt.Errorf("the width and the height must not be smaller than %d", 2*f.size)
	}
	for i := range f.movement.tables {
		f.movement.tables[i] = [2]motionTable{newMotionTable(columns, rows), newMotionTable(columns, rows)}
	}
	f.movement.blocks = make([]movingBlock, columns*rows)
	f.mixer = newBlockMixer(in.PixelFormat, in.Width, in.Height, !f.symmetric)
	f.window = newBlockWindow(2 * f.size)
	return nil
}

// Close implements [avfilter.Closer].
func (f *frameInterpolator) Close() {
	for i, frame := range f.frames {
		if frame != nil {
			frame.Release()
		}
		f.frames[i] = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *frameInterpolator) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	in, out := f.Context.Inputs[0], f.Context.Outputs[0]
	if frame.PTS == avutil.NoTimestamp {
		return out.Push(frame)
	}
	last := f.frames[3]
	if last == nil || frame.PTS < last.PTS {
		f.time = avutil.RescaleTime(frame.PTS, in.TimeBase, out.TimeBase)
	}
	if last == nil {
		f.advance(frame.Share())
	}
	f.advance(frame)
	if f.frames[0] == nil {
		return nil
	}
	if f.detects {
		a, b := pixels.PlaneRows(f.frames[1])[0], pixels.PlaneRows(f.frames[2])[0]
		f.newScene = f.scene.score(a, b, 8) >= f.limit
	}
	for avutil.CompareTimes(f.time, out.TimeBase, f.frames[2].PTS, in.TimeBase) <= 0 {
		result, err := f.interpolate(f.position(in.TimeBase, out.TimeBase))
		if err != nil {
			return err
		}
		result.CopyProperties(f.frames[3])
		result.PTS, result.Duration = f.time, 1
		f.time++
		if err := out.Push(result); err != nil {
			return err
		}
	}
	return nil
}

// advance adds a frame and finds the movement between the frames.
//
// Parameters:
//   - frame: the frame.
func (f *frameInterpolator) advance(frame *avutil.Frame) {
	if f.frames[0] != nil {
		f.frames[0].Release()
	}
	copy(f.frames[:], f.frames[1:])
	f.frames[3] = frame
	if f.mode != interpolateMovement {
		return
	}
	f.movement.advance()
	if f.symmetric && f.frames[0] != nil {
		f.movement.findSymmetric(f.frames[1], f.frames[2], f.method, f.adapts, f.divides)
	} else if !f.symmetric && f.frames[1] != nil {
		f.movement.findBothWays(f.frames[2], [2]*avutil.Frame{f.frames[1], f.frames[3]}, f.method)
	}
}

// position returns the time of the next output frame between the two input frames. The unit is 1/wholeTime of their distance.
//
// Parameters:
//   - in, out: the time bases of the input and the output.
func (f *frameInterpolator) position(in, out avutil.Rational) int {
	first, second := f.frames[1].PTS, f.frames[2].PTS
	if second <= first {
		return 0
	}
	time := avutil.Rescale(f.time, wholeTime*int64(out.Num)*int64(in.Den), int64(out.Den)*int64(in.Num), avutil.RoundNearest)
	return int(min(max((time-first*wholeTime)/(second-first), 0), wholeTime))
}

// interpolate makes a frame between the frames 1 and 2.
//
// Parameters:
//   - time: the time of the frame, from 0 to wholeTime.
func (f *frameInterpolator) interpolate(time int) (*avutil.Frame, error) {
	first, second := f.frames[1], f.frames[2]
	if time == 0 || time == wholeTime || f.newScene || f.mode == interpolateNearest {
		if time > wholeTime/2 {
			return second.Share(), nil
		}
		return first.Share(), nil
	}
	out, err := f.Context.Outputs[0].NewVideoFrame()
	if err != nil {
		return nil, err
	}
	if f.mode == interpolateMixture {
		a, b := pixels.PlaneRows(first), pixels.PlaneRows(second)
		for plane, dst := range pixels.PlaneRows(out) {
			for y := range dst.Height {
				mixTimeRows.Best(dst.Row(y), a[plane].Row(y), b[plane].Row(y), wholeTime-time)
			}
		}
		return out, nil
	}
	f.mixer.start(first, second, time)
	if f.symmetric {
		f.addSymmetric()
	} else {
		f.addBothWays(time)
	}
	f.mixer.finish(out)
	return out, nil
}

// addBothWays adds the blocks of the two frames to the mixer. Each block is at its position at the time of the new frame.
//
// Parameters:
//   - time: the time of the new frame.
func (f *frameInterpolator) addBothWays(time int) {
	// The movement of frame 2 to frame 1, and the movement of frame 1 to frame 2.
	tables := [2]*motionTable{&f.movement.tables[0][0], &f.movement.tables[1][1]}
	for direction, table := range tables {
		distance, sign := wholeTime-time, 1
		if direction == 1 {
			distance, sign = time, -1
		}
		for i, move := range table.moves {
			corner := position{i%table.columns*f.size - f.size/2 + move.x*distance/wholeTime, i/table.columns*f.size - f.size/2 + move.y*distance/wholeTime}
			f.mixer.add(corner, 2*f.size, f.window, move.scale(sign))
		}
	}
}

// addSymmetric adds the blocks of the new frame to the mixer.
func (f *frameInterpolator) addSymmetric() {
	var adapted [32 * 32]uint32
	columns := f.movement.tables[0][0].columns
	for i := range f.movement.blocks {
		block := &f.movement.blocks[i]
		corner := position{i % columns, i / columns}.scale(f.size)
		if block.divided {
			f.addParts(block, corner, f.size/2)
		}
		window := f.window
		if f.adapts {
			window = adapted[:len(f.window)]
			block.adaptWindow(window, f.window, 2*f.size)
		}
		f.mixer.add(corner.subtract(position{f.size / 2, f.size / 2}), 2*f.size, window, block.move.scale(2))
	}
}

// addParts adds the parts of a divided block to the mixer.
//
// Parameters:
//   - block: the block.
//   - corner: the position of the block.
//   - size: the width of a part.
func (f *frameInterpolator) addParts(block *movingBlock, corner position, size int) {
	for i := range block.parts {
		part := &block.parts[i]
		start := corner.add(partOffsets[i].scale(size))
		if part.divided {
			f.addParts(part, start, size/2)
		} else {
			f.mixer.add(start, size, partWeights[:size*size], part.move.scale(2))
		}
	}
}

// partOffsets contains the positions of the parts in a block.
var partOffsets = [4]position{{0, 0}, {1, 0}, {0, 1}, {1, 1}}

// partWeights contains the weights for a part of a block.
var partWeights = func() (weights [8 * 8]uint32) {
	for i := range weights {
		weights[i] = 255
	}
	return weights
}()

// newBlockWindow returns the weights for the pixels of a block. The weights decrease from the center to the edges. The sum of the weights of
// adjacent blocks is always 256.
//
// Parameters:
//   - size: the width of the block.
func newBlockWindow(size int) []uint32 {
	window := make([]uint32, size*size)
	for i := range window {
		x, y := i%size, i/size
		x, y = min(x, size-1-x), min(y, size-1-y)
		window[i] = uint32(4 * (((2*x+1)*(2*y+1)*64 + size*size/2) / (size * size)))
	}
	return window
}
