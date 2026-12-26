// The filter xpsnr.
// Copyright (c) 2024 Christian R. Helmrich
// Copyright (c) 2024 Christian Lehmann
// Copyright (c) 2024 Christian Stoffers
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

// Ported to Go from libavfilter/vf_xpsnr.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	registerComparison("xpsnr", "Calculate the extended perceptually weighted peak signal-to-noise ratio (XPSNR) between two video streams.",
		[]string{"stats_file"}, map[string]string{"f": "stats_file"},
		func(c comparison, o *avutil.Options) (avfilter.Filter, error) {
			c.Formats = withoutFormats(blurFormats, "yuv440p10", "yuv440p12", "yuva422p12", "yuva444p12")
			p := &perceptualRatio{comparison: c}
			var err error
			p.file, err = avfilter.OpenReport(o.String("stats_file", ""))
			return p, err
		})
}

// perceptualRatio calculates a signal-to-noise ratio with a weight for each block. A block with much activity, in the picture or from
// frame to frame, has a small weight, because a person does not see its noise easily.
type perceptualRatio struct {
	comparison
	depth   int
	limit   float64 // The square of the largest possible value.
	history history
	block   int        // The width of a block.
	columns int        // The number of blocks in a row.
	weights []float64  // The weight of each block.
	totals  [3]float64 // For each plane, the sum of the ratios of all frames.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *perceptualRatio) ConfigureOutput(out *avfilter.Link) error {
	in := p.Context.Inputs[0]
	p.depth = in.PixelFormat.Descriptor().Component[0].Depth
	p.limit = float64(int(1)<<p.depth-1) * float64(int(1)<<p.depth-1)
	p.history.factors = [2]int16{-1, 0}
	for _, link := range []*avfilter.Link{p.Context.Inputs[1], in} {
		if rate := link.FrameRate; rate.Den != 0 {
			if rate.Num/rate.Den >= 32 {
				p.history.factors = [2]int16{-2, 1} // The activity is the change of the change.
			}
			break
		}
	}
	p.block = max(1, 4*int(float64(32*math.Sqrt(p.pictureRatio(in.Width, in.Height)))+0.5))
	p.columns = (in.Width + p.block - 1) / p.block
	count := p.columns * ((in.Height + p.block - 1) / p.block)
	p.weights = make([]float64, count)
	// The filter for the activity of large pictures can read one value after the last column, and one row after the last row.
	size := in.Width*(in.Height+1) + 1
	p.history.now, p.history.last, p.history.secondLast = make([]int16, size), make([]int16, size), make([]int16, size)
	return p.start(out, [2]string{"yuva", "rgba"}, p.compare)
}

// pictureRatio returns the size of a picture divided by the size of an Ultra HD picture.
//
// Parameters:
//   - width, height: the size.
func (p *perceptualRatio) pictureRatio(width, height int) float64 {
	return float64(width*height) / (3840 * 2160)
}

// compare compares two frames.
//
// Parameters:
//   - main, second: the frames.
func (p *perceptualRatio) compare(main, second *avutil.Frame) error {
	planes, others := pixels.PlaneRows(main), pixels.PlaneRows(second)
	count := min(len(planes), len(p.totals))
	ratios := make([]float64, count)
	p.loadLuma(main)
	for i := range count {
		distance := math.Sqrt(float64(p.weightedError(planes, others, i)))
		ratios[i] = p.ratio(distance, math.Inf(1), i, 1)
		p.sums[i] += distance
		p.totals[i] += ratios[i]
	}
	p.frames++
	for i, plane := range p.planes[:count] {
		note(main, "xpsnr.xpsnr."+p.letters[i:i+1], ratios[plane])
	}
	if p.file == nil {
		return nil
	}
	var line strings.Builder
	line.WriteString(avutil.Format("n: %4d", p.frames))
	for i, ratio := range ratios {
		line.WriteString(avutil.Format("  XPSNR %c: %3.4f", p.letters[i], ratio))
	}
	_, err := io.WriteString(p.file, line.String()+"\n")
	return err
}

// loadLuma keeps a copy of the first plane.
//
// Parameters:
//   - frame: the frame.
func (p *perceptualRatio) loadLuma(frame *avutil.Frame) {
	for y := range frame.Height {
		row := p.history.now[y*frame.Width:][:frame.Width]
		if p.depth > 8 {
			copy(row, avutil.View[int16](pixels.PlaneRow[uint8](frame, 0, y, 2*frame.Width)))
			continue
		}
		for x, v := range pixels.PlaneRow[uint8](frame, 0, y, frame.Width) {
			row[x] = int16(v)
		}
	}
}

// ratio returns the mean ratio of some frames in decibels.
//
// Parameters:
//   - distances: the sum of the distances. A distance is the square root of the weighted error of a frame.
//   - ratios: the sum of the ratios of the frames. It is the result if the distances are too small.
//   - plane: the index of the plane.
//   - frames: the number of frames.
func (p *perceptualRatio) ratio(distances, ratios float64, plane, frames int) float64 {
	if distances < float64(frames) {
		return ratios / float64(frames)
	}
	mean := distances / float64(frames)
	return 10 * libm.Log10(p.planeSize(plane)*p.limit/(mean*mean))
}

// planeSize returns the number of values in a plane.
//
// Parameters:
//   - plane: the index of the plane.
func (p *perceptualRatio) planeSize(plane int) float64 {
	in := p.Context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	return float64(d.PlaneWidth(plane, in.Width) * d.PlaneHeight(plane, in.Height))
}

// weightedError returns the sum of the squared errors of a plane, with the weights of the blocks. The function must get the first plane
// before the other planes, because the other planes use its weights.
//
// Parameters:
//   - planes, others: the planes of the two frames.
//   - index: the index of the plane.
func (p *perceptualRatio) weightedError(planes, others []pixels.RowSet, index int) uint64 {
	bytes := (p.depth + 7) / 8
	in, plane := p.Context.Inputs[0], planes[index]
	columns, rows := plane.Width/bytes, plane.Height
	if p.block < 4 {
		return p.squaredError(plane, others[index], 0, 0, columns, rows)
	}
	if index == 0 {
		p.weighBlocks(in.Width, in.Height)
	}
	width, height := p.block*columns/in.Width, p.block*rows/in.Height
	sum, block := 0.0, 0
	for y := 0; y < rows; y += height {
		for x := 0; x < columns; x += width {
			squares := p.squaredError(plane, others[index], x, y, min(width, columns-x), min(height, rows-y))
			sum += float64(float64(squares) * p.weights[block])
			block++
		}
	}
	activity := math.Sqrt(16 * float64(int(1)<<(2*p.depth-9)) / math.Sqrt(max(0.00001, p.pictureRatio(in.Width, in.Height))))
	return uint64(float64(sum*activity) + 0.5)
}

// squaredError returns the sum of the squared errors of a block.
//
// Parameters:
//   - a, b: the planes.
//   - left, top, width, height: the position and the size of the block, in values.
func (p *perceptualRatio) squaredError(a, b pixels.RowSet, left, top, width, height int) (sum uint64) {
	bytes := (p.depth + 7) / 8
	for y := top; y < top+height; y++ {
		sum += pixels.SumSquares(a.Row(y)[left*bytes:][:width*bytes], b.Row(y)[left*bytes:][:width*bytes], p.depth)
	}
	return sum
}

// weighBlocks calculates the weights of all blocks.
//
// Parameters:
//   - width, height: the size of the picture.
func (p *perceptualRatio) weighBlocks(width, height int) {
	i := 0
	for y := 0; y < height; y += p.block {
		for x := 0; x < width; x += p.block {
			p.weights[i] = 1 / math.Sqrt(p.activity(x, y, width, height))
			if width*height <= 640*480 {
				p.limitWeights(i, x == 0, x+p.block >= width && y+p.block >= height)
			}
			i++
		}
	}
}

// limitWeights prevents a weight that is larger than the weights of the adjacent blocks.
//
// Parameters:
//   - i: the index of the newest block. The function changes the weight of the block before it.
//   - first: the newest block is the first block of a row.
//   - last: the newest block is the last block of the picture.
func (p *perceptualRatio) limitWeights(i int, first, last bool) {
	if i == 0 {
		return
	}
	limit := 0.0
	if !first {
		limit = p.weights[i]
	}
	if i > 1 && (first || i%p.columns > 1) {
		limit = max(limit, p.weights[i-2])
	}
	if i > p.columns {
		limit = max(limit, p.weights[i-1-p.columns])
	}
	p.weights[i-1] = min(p.weights[i-1], limit)
	if last && i > p.columns {
		p.weights[i] = min(p.weights[i], max(p.weights[i-1], p.weights[i-p.columns]))
	}
}

// activity returns the square of the mean activity in a block of the first plane. It also changes the memory for the frames before.
//
// Parameters:
//   - left, top: the position of the block.
//   - width, height: the size of the picture.
func (p *perceptualRatio) activity(left, top, width, height int) float64 {
	large := width*height > 2048*1152
	border := 1
	if large {
		border = 2
	}
	right, bottom := min(left+p.block, width), min(top+p.block, height)
	x0, x1 := max(left, border), min(right, width-border)
	y0, y1 := max(top, border), min(bottom, height-border)
	if x1 <= x0 || y1 <= y0 {
		return 1
	}
	details, changes := sumDetails, sumHistory
	inner, block := activityBlock{y0*width + x0, width, x1 - x0, y1 - y0}, activityBlock{top*width + left, width, right - left, bottom - top}
	if large {
		// If the width of the picture is an odd number, the last group of a row also has the first value of the row below, as in FFmpeg.
		details, changes = sumWideDetails, sumWideHistory
		for _, size := range []*int{&inner.width, &inner.height, &block.width, &block.height} {
			*size = (*size + 1) &^ 1
		}
	}
	spatial := 0
	if !large || x1-left > 12 {
		spatial = details.Best(p.history.now, inner)
	}
	temporal := changes.Best(&p.history, block)
	p.history.save(block)
	mean := float64(spatial)/float64((x1-x0)*(y1-y0)) + float64(2*temporal)/float64((right-left)*(bottom-top))
	mean = max(mean, float64(int(1)<<(p.depth-6)))
	return mean * mean
}

// Close implements [avfilter.Closer].
func (p *perceptualRatio) Close() {
	if p.frames > 0 {
		var text strings.Builder
		low := math.Inf(1)
		count := min(len(p.planes), len(p.totals))
		for i := range count {
			mean := p.ratio(p.sums[i], p.totals[i], i, p.frames)
			low = min(low, mean)
			text.WriteString(avutil.Format("  %c: %3.4f", p.letters[i], mean))
		}
		if count > 1 {
			text.WriteString(avutil.Format("  (minimum: %3.4f)", low))
		}
		p.Context.Log("XPSNR%s", text.String())
		if p.file != nil {
			if _, err := io.WriteString(p.file, avutil.Format("\nXPSNR average, %d frames", p.frames)+text.String()+"\n"); err != nil {
				p.Context.Log("the results are not complete: %v", err)
			}
		}
		p.frames = 0
	}
	p.closeFile()
	p.Synchronizer.Close()
}

// These functions are the part of the filter that needs the most time. Each one operates on a block of the first plane.
var (
	sumDetails     = kernel.New(sumDetailsPlain)
	sumWideDetails = kernel.New(sumWideDetailsPlain)
	sumHistory     = kernel.New(sumHistoryPlain)
	sumWideHistory = kernel.New(sumWideHistoryPlain)
)

// activityBlock is the position of a block.
type activityBlock struct {
	start         int // The index of the first value.
	stride        int // The distance between two rows.
	width, height int
}

// row returns a part of a row.
//
// Parameters:
//   - plane: the plane.
//   - y: the index of the row in the block. It can be outside the block.
//   - border: the number of additional values at the left side and at the right side of the block.
func (b activityBlock) row(plane []int16, y, border int) []int16 {
	return plane[b.start+y*b.stride-border:][:b.width+2*border]
}

// history contains the first plane of a frame and of the two frames before it.
type history struct {
	now, last, secondLast []int16
	factors               [2]int16 // The factors for the last two frames, for the calculation of the change.
}

// save moves a block to the memory for the last frame.
//
// Parameters:
//   - b: the block.
func (h *history) save(b activityBlock) {
	for y := range b.height {
		last := b.row(h.last, y, 0)
		copy(b.row(h.secondLast, y, 0), last)
		copy(last, b.row(h.now, y, 0))
	}
}

// sumDetailsPlain returns the sum of the differences between the values of a block and the eight values around each of them.
//
// Parameters:
//   - plane: the plane.
//   - block: the block.
func sumDetailsPlain(plane []int16, block activityBlock) (sum int) {
	for y := range block.height {
		above, row, below := block.row(plane, y-1, 1), block.row(plane, y, 1), block.row(plane, y+1, 1)
		sum += rowDetails(above, row, below)
	}
	return sum
}

// rowDetails is [sumDetailsPlain] for one row.
//
// Parameters:
//   - above, row, below: the row above, the row, and the row below, with one more value at each end.
func rowDetails(above, row, below []int16) (sum int) {
	for x := range len(row) - 2 {
		a, b, c := above[x:][:3], row[x:][:3], below[x:][:3]
		v := 12*int32(b[1]) - 2*(int32(b[0])+int32(b[2])+int32(a[1])+int32(c[1])) - (int32(a[0]) + int32(a[2]) + int32(c[0]) + int32(c[2]))
		sum += int(max(v, -v))
	}
	return sum
}

// wideFactors contains the factors for the six rows and the six columns that [sumWideDetails] uses for a group of four values.
var wideFactors = [6][6]int16{
	{0, -1, -1, -1, -1, 0}, {-1, -2, -3, -3, -2, -1}, {-1, -3, 12, 12, -3, -1},
	{-1, -3, 12, 12, -3, -1}, {-1, -2, -3, -3, -2, -1}, {0, -1, -1, -1, -1, 0},
}

// wideRows contains the two rows of a line of groups, two rows above them, and two rows below them. They have two more values at each end.
type wideRows [6][]int16

// load gets the rows for a line of groups.
//
// Parameters:
//   - plane: the plane.
//   - block: the block. Its width must be an even number.
//   - y: the first row of the groups.
func (r *wideRows) load(plane []int16, block activityBlock, y int) {
	for i := range r {
		r[i] = block.row(plane, y+i-2, 2)
	}
}

// details returns the sum of the differences between groups of four values and the values around them.
//
// Parameters:
//   - x: the position of the first group.
func (r *wideRows) details(x int) (sum int) {
	for ; x+6 <= len(r[0]); x += 2 {
		difference := int32(0)
		for i := range wideFactors {
			factors := &wideFactors[i]
			for j, v := range r[i][x:][:6] {
				difference += int32(v) * int32(factors[j])
			}
		}
		sum += int(max(difference, -difference))
	}
	return sum
}

// sumWideDetailsPlain is [sumDetailsPlain] for large pictures. It operates on groups of four values.
//
// Parameters: refer to sumDetailsPlain. The width of the block must be an even number.
func sumWideDetailsPlain(plane []int16, block activityBlock) (sum int) {
	var rows wideRows
	for y := 0; y < block.height; y += 2 {
		rows.load(plane, block, y)
		sum += rows.details(0)
	}
	return sum
}

// sumHistoryPlain returns the sum of the changes from the frames before to this frame.
//
// Parameters:
//   - h: the frames.
//   - block: the block.
func sumHistoryPlain(h *history, block activityBlock) (sum int) {
	for y := range block.height {
		sum += h.rowChanges(block.row(h.now, y, 0), block.row(h.last, y, 0), block.row(h.secondLast, y, 0))
	}
	return sum
}

// rowChanges is [sumHistoryPlain] for one row.
//
// Parameters:
//   - now, last, secondLast: the row in the three frames.
func (h *history) rowChanges(now, last, secondLast []int16) (sum int) {
	last, secondLast = last[:len(now)], secondLast[:len(now)]
	for x, v := range now {
		change := int32(v) + int32(last[x])*int32(h.factors[0]) + int32(secondLast[x])*int32(h.factors[1])
		sum += int(max(change, -change))
	}
	return sum
}

// sumWideHistoryPlain is [sumHistoryPlain] for large pictures. It operates on groups of four values.
//
// Parameters: refer to sumHistoryPlain. The size of the block must be an even number in the two directions.
func sumWideHistoryPlain(h *history, block activityBlock) (sum int) {
	for y := 0; y < block.height; y += 2 {
		sum += h.groupChanges(block, y, 0)
	}
	return sum
}

// groupChanges returns the sum of the changes of a line of groups.
//
// Parameters:
//   - block: the block.
//   - y: the first row of the groups.
//   - start: the position of the first group.
func (h *history) groupChanges(block activityBlock, y, start int) (sum int) {
	for x := start; x+2 <= block.width; x += 2 {
		change := int32(0)
		for i, plane := range [3][]int16{h.now, h.last, h.secondLast} {
			above, below := block.row(plane, y, 0)[x:][:2], block.row(plane, y+1, 0)[x:][:2]
			change += (int32(above[0]) + int32(above[1]) + int32(below[0]) + int32(below[1])) * int32([3]int16{1, h.factors[0], h.factors[1]}[i])
		}
		sum += int(max(change, -change))
	}
	return sum
}
