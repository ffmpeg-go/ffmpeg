// filters that find the median of values
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavfilter/vf_median.c and libavfilter/vf_xmedian.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "median", Description: "Apply Median filter.", Options: []string{"radius", "planes", "radiusV", "percentile"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &median{
				planeFilter: newPlaneFilter(c, o), across: o.Int("radius", 1, 1, 127), down: o.Int("radiusV", 0, 0, 127),
				percentile: float32(o.Float("percentile", 0.5, 0, 1)),
			}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "xmedian", Description: "Pick median pixels from several video inputs.",
		Commands: avfilter.Only("percentile", "planes"),
		Options:  append([]string{"inputs", "planes", "percentile"}, avfilter.SyncOptionNames...),
		Outputs:  avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			count := o.Int("inputs", 3, 3, 255)
			c.SetInputs(avfilter.NumberedPads("input", avutil.MediaVideo, count))
			return &medianInputs{frameMedian: newFrameMedian(c, o, count), options: avfilter.ParseSyncOptions(o)}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "tmedian", Description: "Pick median pixels from successive frames.", Options: []string{"radius", "planes", "percentile"},
		Commands: avfilter.Except("radius"),
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			count := 2*o.Int("radius", 1, 1, 127) + 1
			return &medianFrames{frameMedian: newFrameMedian(c, o, count), frameWindow: frameWindow{size: count}}, nil
		},
	})
}

// median replaces each value with the median of the values in a rectangle around it.
type median struct {
	planeFilter
	across, down int     // The number of values on each side, and the number of rows above and below.
	square       bool    // The user gave only one radius.
	percentile   float32 // The position of the result in the sorted values. The median has the position 0.5.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (m *median) ConfigureInput(in *avfilter.Link) error {
	if m.down == 0 {
		m.square, m.down = true, m.across
	}
	d := in.PixelFormat.Descriptor()
	for plane := range d.Planes() {
		if m.selected>>plane&1 == 0 {
			continue
		}
		width, height := in.Width, d.PlaneHeight(plane, in.Height)
		if plane == 1 || plane == 2 {
			width = (width + 1<<d.ChromaShiftX - 1) >> d.ChromaShiftX
		}
		if size := 2*m.across + 1; width < size {
			m.Context.Log("The %d plane width %d must be not less than %d, clipping radius.", plane, width, size)
			m.across = (width - 1) / 2
		}
		if size := 2*m.down + 1; height < size {
			m.Context.Log("The %d plane height %d must be not less than %d, clipping radiusV.", plane, height, size)
			m.down = (height - 1) / 2
		}
	}
	return nil
}

// medianRowFunction calculates a row of the filter median.
//
// Parameters:
//   - dst: receives the values.
//   - rows: the rows near the values. Refer to [neighborhood].
type medianRowFunction = func(dst []uint16, rows [][]uint16)

// Succeed implements [avfilter.Successor].
func (m *median) Succeed(previous avfilter.Filter) {
	if m.square {
		m.down = previous.(*median).down // FFmpeg calculates the vertical radius only at the start.
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *median) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(m.Context, frame, func(out *avutil.Frame) {
		m.each(frame, func(plane int) {
			width, _ := pixels.PlaneSize(frame, plane)
			down, calculate := m.algorithm(frame.PixelFormat.Descriptor().Component[0].Depth, width)
			neighborhood{across: m.across, down: down, repeat: true, columns: true}.each(out, frame, plane, calculate)
		})
	})
}

// algorithm selects the fastest function for the size of the rectangle. BenchmarkMedian compares them.
//
// Parameters:
//   - depth: the number of bits in a value.
//   - width: the number of values in a row.
//
// Results:
//   - down: the number of rows above and below that the function needs.
//   - f: the function.
func (m *median) algorithm(depth, width int) (down int, f medianRowFunction) {
	across, height := 2*m.across+1, 2*m.down+1
	rank := int(float32(2*m.across*m.down+m.across+m.down) * 2 * m.percentile)
	switch {
	case across*height <= 25:
		return m.down, networkMedian(across, height, width, rank)
	case depth > 12 || height <= 5: // With more bits, the histograms for each column are too large for the cache.
		return m.down, newSlidingHistogram(depth, across, rank).filter
	}
	return m.down + 1, newColumnHistograms(depth, width, m.across, rank).filter
}

// networkMedian returns a function that sorts the values with a [rankSelection].
//
// Parameters:
//   - across, height: the size of the rectangle.
//   - width: the number of values in a row.
//   - rank: the rank of the result. The smallest value has the rank 0.
func networkMedian(across, height, width, rank int) medianRowFunction {
	selection := newRankSelection(sortWords.Best, across*height, width, rank)
	values := make([][]uint16, across*height)
	return func(dst []uint16, rows [][]uint16) {
		for i := range values {
			values[i] = rows[i/across][i%across:][:width]
		}
		copy(dst, selection.find(values)[rank])
	}
}

// slidingHistogram counts the values in a rectangle while the rectangle moves along a row. A second histogram with the most
// significant bits of the values makes the search faster.
type slidingHistogram struct {
	fine, coarse []int32
	shift        int // The number of bits that the histogram coarse does not use.
	across       int // The width of the rectangle.
	rank         int32
	group        int32 // The group of values in coarse that has the result.
	below        int32 // The number of values in the groups below group.
}

// newSlidingHistogram makes an empty histogram.
//
// Parameters:
//   - depth: the number of bits in a value.
//   - across: the width of the rectangle.
//   - rank: refer to [networkMedian].
func newSlidingHistogram(depth, across, rank int) *slidingHistogram {
	shift := depth / 2
	return &slidingHistogram{
		fine: make([]int32, 1<<depth), coarse: make([]int32, 1<<(depth-shift)), shift: shift, across: across, rank: int32(rank),
	}
}

// change adds a column of values to the rectangle, or removes it.
//
// Parameters:
//   - rows: the rows of the rectangle.
//   - x: the position of the column.
//   - step: 1 to add the column, or -1 to remove it.
func (h *slidingHistogram) change(rows [][]uint16, x int, step int32) {
	fine, coarse := h.fine, h.coarse
	for _, row := range rows {
		v := row[x]
		group := int32(v >> h.shift)
		fine[v] += step
		coarse[group] += step
		h.below += (group - h.group) >> 31 & step
	}
}

// result returns the value with the rank.
func (h *slidingHistogram) result() uint16 {
	for h.below > h.rank {
		h.group--
		h.below -= h.coarse[h.group]
	}
	for h.below+h.coarse[h.group] <= h.rank {
		h.below += h.coarse[h.group]
		h.group++
	}
	v, count := int(h.group)<<h.shift, h.below
	for i, n := range h.fine[v:][:1<<h.shift] {
		if count += n; count > h.rank {
			return uint16(v + i)
		}
	}
	return 0
}

// filter is a [medianRowFunction]. The histogram is empty before and after the calculation.
func (h *slidingHistogram) filter(dst []uint16, rows [][]uint16) {
	for x := range h.across - 1 {
		h.change(rows, x, 1)
	}
	for x := range dst {
		h.change(rows, x+h.across-1, 1)
		dst[x] = h.result()
		h.change(rows, x, -1)
	}
	for x := range h.across - 1 {
		h.change(rows, len(dst)+x, -1)
	}
}

// columnHistograms has a histogram for each column of the rectangle. Their sum is the histogram of the rectangle. When the rectangle
// moves, one column replaces another one. Thus the time does not depend on the size of the rectangle.
type columnHistograms struct {
	shift, size  int // The number of bits in the two parts of a value, and the number of values that a part can have.
	across, rank int
	started      bool

	// The histograms of the columns. A fine histogram counts the least significant bits of the values in one group. The histograms for
	// the same group are together, because the calculation needs only few groups.
	coarse, fine []uint16
	stride       int // The distance between two groups in fine.

	// The histograms of the rectangle. The program updates a group only when it is necessary. Then positions has the column where the
	// rectangle was at that time.
	coarseSum, fineSum []uint16
	positions          []int
}

// newColumnHistograms makes empty histograms.
//
// Parameters:
//   - depth: the number of bits in a value.
//   - width: the number of values in a row.
//   - across: the number of values on each side of the result.
//   - rank: refer to [networkMedian].
func newColumnHistograms(depth, width, across, rank int) *columnHistograms {
	shift := (depth + 1) / 2
	size, columns := 1<<shift, width+2*across
	return &columnHistograms{
		shift: shift, size: size, across: 2*across + 1, rank: rank, coarse: make([]uint16, columns*size),
		fine: make([]uint16, columns*size*size), stride: columns * size, coarseSum: make([]uint16, size), fineSum: make([]uint16, size*size),
		positions: make([]int, size),
	}
}

// change adds a row of values to the columns, or removes it.
//
// Parameters:
//   - row: the row.
//   - step: 1 to add the row. The largest number, which is equivalent to -1, removes it.
func (h *columnHistograms) change(row []uint16, step uint16) {
	for x, v := range row {
		group := int(v) >> h.shift
		h.coarse[x*h.size+group] += step
		h.fine[group*h.stride+x*h.size+int(v)&(h.size-1)] += step
	}
}

// The functions that change a histogram of the rectangle have versions with vectors. The sizes are multiples of 16.
var (
	addCounts  = kernel.New(addCountsPlain)
	moveCounts = kernel.New(moveCountsPlain)
)

// addCountsPlain adds a histogram.
//
// Parameters:
//   - sum: the histogram to change.
//   - column: the other histogram.
func addCountsPlain(sum, column []uint16) {
	for i, n := range column[:len(sum)] {
		sum[i] += n
	}
}

// moveCountsPlain adds a histogram and subtracts another one.
//
// Parameters:
//   - sum: the histogram to change.
//   - added, removed: the other histograms.
func moveCountsPlain(sum, added, removed []uint16) {
	added, removed = added[:len(sum)], removed[:len(sum)]
	for i := range sum {
		sum[i] += added[i] - removed[i]
	}
}

// findRank returns the position in a histogram where the number of values becomes larger than the rank.
//
// Parameters:
//   - counts: the histogram.
//   - below: the number of values that are smaller than all values in the histogram.
//   - rank: the rank.
//
// Results:
//   - index: the position.
//   - before: the number of smaller values.
func findRank(counts []uint16, below, rank int) (index, before int) {
	for i, n := range counts {
		if below+int(n) > rank {
			return i, below
		}
		below += int(n)
	}
	return 0, below
}

// filter is a [medianRowFunction]. It also needs the row above the rectangle and the row below it.
func (h *columnHistograms) filter(dst []uint16, rows [][]uint16) {
	last := len(rows) - 2
	if !h.started {
		h.started = true
		for _, row := range rows[:last] {
			h.change(row, 1)
		}
	}
	h.change(rows[0], math.MaxUint16)
	h.change(rows[last], 1)

	clear(h.coarseSum)
	for x := range h.across {
		addCounts.Best(h.coarseSum, h.coarse[x*h.size:])
	}
	for i := range h.positions {
		h.positions[i] = -h.across // There are no values in the histogram of the group.
	}
	for x := range dst {
		if x > 0 {
			moveCounts.Best(h.coarseSum, h.coarse[(x+h.across-1)*h.size:], h.coarse[(x-1)*h.size:])
		}
		group, below := findRank(h.coarseSum, 0, h.rank)
		v, _ := findRank(h.update(group, x), below, h.rank)
		dst[x] = uint16(group<<h.shift + v)
	}
}

// update returns the histogram of the rectangle for one group.
//
// Parameters:
//   - group: the group.
//   - x: the first column of the rectangle.
func (h *columnHistograms) update(group, x int) []uint16 {
	sum, columns := h.fineSum[group*h.size:][:h.size], h.fine[group*h.stride:][:h.stride]
	position := h.positions[group]
	h.positions[group] = x
	if x-position >= h.across {
		clear(sum)
		for i := x; i < x+h.across; i++ {
			addCounts.Best(sum, columns[i*h.size:])
		}
		return sum
	}
	for i := position; i < x; i++ {
		moveCounts.Best(sum, columns[(i+h.across)*h.size:], columns[i*h.size:])
	}
	return sum
}

// frameMedian finds the median of the values at the same position in several frames.
type frameMedian struct {
	planeFilter
	count      int // The number of frames.
	percentile float32
	ranks      []int // The ranks of the values for the result. If there are two, the result is their mean value.
	combine    rowCombiner
}

// newFrameMedian reads the options that the two filters have in common.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - count: the number of frames.
func newFrameMedian(c *avfilter.Context, o *avutil.Options, count int) frameMedian {
	m := frameMedian{planeFilter: newPlaneFilter(c, o), count: count}
	rank := int(float32(count/2) * 2 * float32(o.Float("percentile", 0.5, 0, 1)))
	if m.ranks = []int{rank}; count%2 == 0 {
		rank = min(max(rank, 1), count-1)
		m.ranks = []int{rank - 1, rank}
	}
	return m
}

// configure prepares the calculation.
//
// Parameters:
//   - in: an input.
func (m *frameMedian) configure(in *avfilter.Link) {
	m.combine = forDepth(in.PixelFormat.Descriptor().Component[0].Depth,
		medianRow(newRankSelection(sortBytes.Best, m.count, in.Width, m.ranks...), m.ranks),
		medianRow(newRankSelection(sortWords.Best, m.count, in.Width, m.ranks...), m.ranks), nil)
}

// medianRow returns a function that finds the median values of rows. Refer to [forDepth].
//
// Parameters:
//   - s: finds the values.
//   - ranks: refer to [frameMedian].
func medianRow[T uint8 | uint16](s *rankSelection[T], ranks []int) func(dst []T, inputs [][]T, _ int) {
	return func(dst []T, inputs [][]T, _ int) {
		sorted := s.find(inputs)
		a, b := sorted[ranks[0]], sorted[ranks[len(ranks)-1]]
		if len(ranks) == 1 {
			copy(dst, a)
			return
		}
		for x, v := range a {
			dst[x] = T((int(v) + int(b[x])) >> 1)
		}
	}
}

// draw calculates a frame.
//
// Parameters:
//   - out: receives the pixels.
//   - frames: the frames.
func (m *frameMedian) draw(out *avutil.Frame, frames []*avutil.Frame) {
	planes := make([][]pixels.RowSet, len(frames))
	for i, frame := range frames {
		planes[i] = pixels.PlaneRows(frame)
	}
	rows := make([][]byte, len(frames))
	for plane, dst := range pixels.PlaneRows(out) {
		if m.selected>>plane&1 == 0 {
			dst.CopyFrom(planes[m.count/2][plane])
			continue
		}
		for y := range dst.Height {
			for i := range rows {
				rows[i] = planes[i][plane].Row(y)
			}
			m.combine(dst.Row(y), rows)
		}
	}
}

// medianInputs finds the median of several inputs.
type medianInputs struct {
	frameMedian
	avfilter.Synchronizer
	options avfilter.SyncOptions
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *medianInputs) ConfigureOutput(out *avfilter.Link) error {
	if err := checkSizes(m.Context); err != nil {
		return err
	}
	m.configure(m.Context.Inputs[0])
	inputs := make([]avfilter.SyncInput, m.count)
	for i := range inputs {
		inputs[i] = avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity}
	}
	err := m.Start(m.Context, m.options, m.makeFrame, inputs...)
	out.TimeBase = m.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (m *medianInputs) makeFrame() error {
	link := m.Context.Outputs[0]
	pts := avutil.RescaleTime(m.PTS, m.TimeBase, link.TimeBase)
	if m.Context.Disabled {
		out := m.Take(0)
		out.PTS = pts
		return link.Push(out)
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	frames := make([]*avutil.Frame, m.count)
	for i := range frames {
		frames[i] = m.Current(i)
	}
	out.PTS = pts
	m.draw(out, frames)
	return link.Push(out)
}

// medianFrames finds the median of successive frames.
type medianFrames struct {
	frameMedian
	frameWindow
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (m *medianFrames) ConfigureInput(in *avfilter.Link) error {
	m.configure(in)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *medianFrames) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	link := m.Context.Outputs[0]
	if !m.add(frame) {
		return nil
	}
	if m.Context.Disabled {
		return link.Push(m.frames[0].Share())
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.PTS = m.frames[0].PTS
	m.draw(out, m.frames)
	return link.Push(out)
}

// frameWindow keeps the last frames of a video.
type frameWindow struct {
	size   int
	frames []*avutil.Frame // From the oldest one to the newest one.
}

// window returns the frames of a filter that embeds the type.
func (w *frameWindow) window() *frameWindow { return w }

// Succeed implements [avfilter.Successor].
func (w *frameWindow) Succeed(previous avfilter.Filter) {
	w.frames = previous.(interface{ window() *frameWindow }).window().frames
}

// Close implements [avfilter.Closer].
func (w *frameWindow) Close() {
	for _, frame := range w.frames {
		frame.Release()
	}
	w.frames = nil
}

// add adds a frame and removes the oldest one if the window is full. The result tells if the window is full.
//
// Parameters:
//   - frame: the frame.
func (w *frameWindow) add(frame *avutil.Frame) bool {
	if len(w.frames) == w.size {
		w.frames[0].Release()
		copy(w.frames, w.frames[1:])
		w.frames = w.frames[:w.size-1]
	}
	w.frames = append(w.frames, frame)
	return len(w.frames) == w.size
}
