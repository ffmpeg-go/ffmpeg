// The filter fieldmatch.
// Copyright (c) 2012 Fredrik Mellbin
// Copyright (c) 2013 Clément Bœsch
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

// Ported to Go from libavfilter/vf_fieldmatch.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "fieldmatch", Description: "Field matching for inverse telecine.",
		Options: []string{"order", "mode", "ppsrc", "field", "mchroma", "y0", "y1", "scthresh", "combmatch", "combdbg", "cthresh", "chroma", "blockx", "blocky", "combpel"},
		Outputs: avfilter.VideoPads,
		New:     newFieldMatcher,
	})
}

// fieldMatch tells which fields make a frame. One field is always from the current frame.
type fieldMatch int

// The letters are from the documentation of the option mode.
const (
	matchP fieldMatch = iota // The matched field is from the previous frame.
	matchC                   // The two fields are from the current frame.
	matchN                   // The matched field is from the next frame.
	matchB                   // The opposite field is from the previous frame.
	matchU                   // The opposite field is from the next frame.
	matchCount
)

// The values of the option combmatch.
const (
	combNever = iota
	combAtScene
	combAlways
)

// fieldMatcher finds the fields that were one film frame before the telecine process, and puts them together again.
type fieldMatcher struct {
	context  *avfilter.Context
	order    int             // The first field of a frame: 1 for the top field, 0 for the bottom field, or -1 to use the marks of the frames.
	field    int             // The field to match, with the same numbers, or -1 for the value of order.
	compared [][2]fieldMatch // More matches to compare. The first one of each pair is a match for the field order.
	chroma   bool            // The comparison uses the chroma planes.
	bandTop  int             // The comparison ignores the rows from bandTop to bandBottom.
	bandEnd  int             //
	scene    float64         // The threshold for a new scene in percent.
	combMode int             // Tells when to look for combs.
	debug    int             // The number of matches with messages about their combs.
	comb     combDetector    //
	limit    int             // A frame with this number of combed pixels in one block is combed.
	windows  []fieldWindow   // One for each input. If there is a second input, its fields go to the output.
	mode     int             // The value of the option mode.
	frames   int             // The number of output frames.
	last     int64           // The difference between the current frame and the frame before it.
	changes  [3][]uint8      // For each plane, a map of the pixels that are different in two fields.
}

// fieldWindow has three adjacent frames of an input.
type fieldWindow struct {
	previous, current, next *avutil.Frame
	ready                   bool // The filter did not use this position of the window yet.
	ended                   bool // The last frame is in the center.
}

// The values of the option mode.
const (
	matchModePC = iota
	matchModePCN
	matchModePCU
	matchModePCNUB
	matchModeFull
	matchModeFullUB
)

// newFieldMatcher makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newFieldMatcher(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	f := &fieldMatcher{
		context: c,
		order:   o.NamedInt("order", -1, -1, 1, map[string]int{"auto": -1, "bff": 0, "tff": 1}),
		field:   o.NamedInt("field", -1, -1, 1, map[string]int{"auto": -1, "bottom": 0, "top": 1}),
		mode: o.NamedInt("mode", matchModePCN, 0, matchModeFullUB, map[string]int{
			"pc": matchModePC, "pc_n": matchModePCN, "pc_u": matchModePCU, "pc_n_ub": matchModePCNUB, "pcn": matchModeFull, "pcn_ub": matchModeFullUB,
		}),
		chroma: o.Bool("mchroma", true), bandTop: o.Int("y0", 0, 0, math.MaxInt32), bandEnd: o.Int("y1", 0, 0, math.MaxInt32),
		scene:    o.Float("scthresh", 12, 0, 100),
		combMode: o.NamedInt("combmatch", combAtScene, 0, combAlways, map[string]int{"none": combNever, "sc": combAtScene, "full": combAlways}),
		debug:    [3]int{0, 3, 5}[o.NamedInt("combdbg", 0, 0, 2, map[string]int{"none": 0, "pcn": 1, "pcnub": 2})],
		comb: combDetector{
			threshold: o.Int("cthresh", 9, -1, 255), chroma: o.Bool("chroma", false),
			width: o.Int("blockx", 16, 4, 512), height: o.Int("blocky", 16, 4, 512),
		},
		limit: o.Int("combpel", 80, 0, math.MaxInt32),
	}
	pads := []avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}}
	if o.Bool("ppsrc", false) {
		pads = append(pads, avfilter.Pad{Name: "clean_src", Type: avutil.MediaVideo})
	}
	c.SetInputs(pads)
	f.windows = make([]fieldWindow, len(pads))
	if f.comb.width&(f.comb.width-1) != 0 || f.comb.height&(f.comb.height-1) != 0 {
		return nil, errors.New("the options blockx and blocky must be powers of two")
	}
	if f.limit > f.comb.width*f.comb.height {
		return nil, errors.New("the option combpel must not be larger than the number of pixels in a block")
	}
	return f, nil
}

// Negotiate implements [avfilter.Negotiator].
func (f *fieldMatcher) Negotiate() error {
	list := func(names string) avfilter.Formats {
		return avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(names)...)}
	}
	main, c := list("yuv444p yuv422p yuv420p yuv411p yuv410p"), f.context
	if len(c.Inputs) == 1 {
		c.SetCommon(main)
		return nil
	}
	clean := list("yuv410p yuv411p yuv420p yuv422p yuv440p yuv444p yuvj420p yuvj422p yuvj440p yuvj444p yuvj411p " + pixels.YUVFormats16)
	c.Inputs[0].To, c.Inputs[1].To, c.Outputs[0].From = main, clean, clean
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *fieldMatcher) ConfigureOutput(out *avfilter.Link) error {
	in, last := f.context.Inputs[0], f.context.Inputs[len(f.context.Inputs)-1]
	d := in.PixelFormat.Descriptor()
	if in.Height <= f.comb.height/2 || d.PlaneHeight(1, in.Height) < 4 {
		return errors.New("the height of the picture is too small")
	}
	for plane := range f.changes {
		f.changes[plane] = make([]uint8, d.PlaneWidth(plane, in.Width)*(d.PlaneHeight(plane, in.Height)/2+2))
	}
	f.comb.allocate(in)
	out.TimeBase, out.FrameRate, out.SampleAspect = last.TimeBase, last.FrameRate, last.SampleAspect
	out.Width, out.Height = last.Width, last.Height
	return nil
}

// Close implements [avfilter.Closer].
func (f *fieldMatcher) Close() {
	for i := range f.windows {
		w := &f.windows[i]
		for _, frame := range []*avutil.Frame{w.previous, w.current, w.next} {
			if frame != nil {
				frame.Release()
			}
		}
		*w = fieldWindow{}
	}
}

// move goes to the next frame.
//
// Parameters:
//   - frame: the new frame, or nil at the end. The last frame then stays also at the position of the next frame.
func (w *fieldWindow) move(frame *avutil.Frame) {
	if w.previous != nil {
		w.previous.Release()
	}
	w.previous, w.current, w.next = w.current, w.next, frame
	if frame == nil {
		w.ended, w.next = true, w.current.Share()
	}
	if w.previous == nil && w.current != nil {
		w.previous = w.current.Share()
	}
	w.ready = w.current != nil
}

// Activate implements [avfilter.Activator].
func (f *fieldMatcher) Activate() error {
	c := f.context
	if c.StopIfClosed() {
		return nil
	}
	complete, moved := true, false
	for i, in := range c.Inputs {
		w := &f.windows[i]
		if !w.ready {
			if frame := in.Next(); frame != nil {
				w.move(frame)
				moved = true
			} else if status, _ := in.Status(); status != nil && !w.ended && w.next != nil {
				w.move(nil)
				moved = true
			}
		}
		complete = complete && w.ready
	}
	if complete {
		c.SetReady()
		for i := range f.windows {
			f.windows[i].ready = false
		}
		return f.match()
	}
	if moved {
		c.SetReady()
		return nil
	}
	for i, in := range c.Inputs {
		if status, pts := in.Status(); status != nil && !f.windows[i].ready {
			c.Outputs[0].Finish(status, pts)
			return nil
		}
	}
	if !c.Outputs[0].Wanted() {
		return avfilter.ErrNotReady
	}
	for i, in := range c.Inputs {
		if !f.windows[i].ready {
			in.Request()
		}
	}
	return nil
}

// candidates makes the frames of the possible matches and counts their combed pixels. It does this only if it is necessary.
type candidates struct {
	*fieldMatcher
	field  int
	frames [matchCount]*avutil.Frame
	combs  [matchCount]int // The largest number of combed pixels in a block, or -1.
}

// frame returns the frame of a match.
//
// Parameters:
//   - match: the match.
func (c *candidates) frame(match fieldMatch) (*avutil.Frame, error) {
	if c.frames[match] != nil {
		return c.frames[match], nil
	}
	var err error
	c.frames[match], err = c.windows[0].weave(c.context.Inputs[0], match, c.field)
	return c.frames[match], err
}

// count returns the number of combed pixels of a match.
//
// Parameters:
//   - match: the match.
func (c *candidates) count(match fieldMatch) (int, error) {
	if c.combs[match] < 0 {
		frame, err := c.frame(match)
		if err != nil {
			return 0, err
		}
		c.combs[match] = c.comb.detect(frame)
	}
	return c.combs[match], nil
}

// better returns the match that has much fewer combs. If the numbers are similar, the result is the first match.
//
// Parameters:
//   - first, second: the matches.
func (c *candidates) better(first, second fieldMatch) (fieldMatch, error) {
	a, err := c.count(first)
	if err != nil {
		return first, err
	}
	b, err := c.count(second)
	if (b*3 < a || b*2 < a && a > c.limit) && a-b >= 30 && b < c.limit {
		return second, err
	}
	return first, err
}

// release releases all frames.
func (c *candidates) release() {
	for _, frame := range c.frames {
		if frame != nil {
			frame.Release()
		}
	}
}

// weave returns the frame of a match.
//
// Parameters:
//   - link: supplies the memory for a frame of this input.
//   - match: the match.
//   - field: the field to match. Refer to [fieldMatcher].
func (w *fieldWindow) weave(link *avfilter.Link, match fieldMatch, field int) (*avutil.Frame, error) {
	if match == matchC {
		return w.current.Share(), nil
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return nil, err
	}
	out.CopyProperties(w.current)
	other := w.frame(match)
	if match == matchB || match == matchU {
		field = 1 - field
	}
	current, others := pixels.PlaneRows(w.current), pixels.PlaneRows(other)
	for plane, dst := range pixels.PlaneRows(out) {
		dst.Field(field == 0).CopyFrom(current[plane].Field(field == 0))
		dst.Field(field == 1).CopyFrom(others[plane].Field(field == 1))
	}
	return out, nil
}

// frame returns the frame that supplies the second field of a match.
//
// Parameters:
//   - match: the match.
func (w *fieldWindow) frame(match fieldMatch) *avutil.Frame {
	switch match {
	case matchP, matchB:
		return w.previous
	case matchN, matchU:
		return w.next
	}
	return w.current
}

// match makes the output frame for the current frame.
func (f *fieldMatcher) match() error {
	w := &f.windows[0]
	order, field := f.order, f.field
	if order < 0 {
		order = 1
		if w.current.Interlaced && !w.current.TopFieldFirst {
			order = 0
		}
	}
	if field < 0 {
		field = order
	}
	// If the field to match is not the first field, the previous frame and the next frame exchange their functions.
	previous, next, before, after := matchP, matchN, matchB, matchU
	if field != order {
		previous, next, before, after = matchN, matchP, matchU, matchB
	}
	c := candidates{fieldMatcher: f, field: field, combs: [matchCount]int{-1, -1, -1, -1, -1}}
	defer c.release()
	if f.debug > 0 {
		for match := range fieldMatch(f.debug) {
			if _, err := c.count(match); err != nil {
				return err
			}
		}
		f.context.Log("%s", avutil.Format("COMBS: %3d %3d %3d %3d %3d", c.combs[0], c.combs[1], c.combs[2], c.combs[3], c.combs[4]))
	}

	match := f.compare(matchC, previous, field)
	if f.mode >= matchModeFull {
		match = f.compare(match, next, field)
	}
	if f.combMode == combAlways || f.combMode == combAtScene && f.newScene() {
		var others []fieldMatch
		switch f.mode {
		case matchModePC, matchModeFull:
			if others = []fieldMatch{previous}; match == previous {
				others = []fieldMatch{matchC}
			}
		case matchModePCN:
			others = []fieldMatch{next}
		case matchModePCU:
			others = []fieldMatch{after}
		case matchModePCNUB:
			others = []fieldMatch{next, after, before}
		case matchModeFullUB:
			others = []fieldMatch{after, before}
		}
		for _, other := range others {
			var err error
			if match, err = c.better(match, other); err != nil {
				return err
			}
		}
	}

	combed := c.combs[match] >= f.limit
	if combed && f.combMode == combAlways {
		match = matchC
	}
	var out *avutil.Frame
	var err error
	if len(f.windows) > 1 {
		out, err = f.windows[1].weave(f.context.Outputs[0], match, field)
	} else if out, err = c.frame(match); err == nil {
		out = out.Share()
	}
	if err != nil {
		return err
	}
	out.Interlaced = combed
	if combed {
		f.context.Log("Frame #%d at %s is still interlaced", f.frames, avfilter.TimeText(w.current.PTS, f.context.Inputs[0].TimeBase))
		out.TopFieldFirst = field == 1
	}
	f.frames++
	return f.context.Outputs[0].Push(out)
}

// newScene tells if the luma of the current frame is very different from the frame before it or after it.
func (f *fieldMatcher) newScene() bool {
	w := &f.windows[0]
	limit := int64(float64(w.current.Width*w.current.Height) * 255 * f.scene / 100)
	before := f.last
	difference := int64(0)
	a, b := pixels.PlaneRows(w.current)[0], pixels.PlaneRows(w.next)[0]
	for y := range a.Height {
		difference += int64(pixels.SumDifferences(a.Row(y), b.Row(y), 8))
	}
	f.last = difference
	return before > limit || difference > limit
}

// The marks in a map of changes.
const (
	changeSmall  = 1 << iota // The pixel and a pixel near it are different.
	changeLarge              // The pixel is very different, and it is a part of an edge that goes through more rows.
	changeSingle             // The pixel is very different, but the area has only one or two rows.
)

// compare returns the match that makes the better frame.
//
// Parameters:
//   - first, second: the matches.
//   - field: the field to match.
func (f *fieldMatcher) compare(first, second fieldMatch, field int) fieldMatch {
	w := &f.windows[0]
	d := w.current.PixelFormat.Descriptor()
	current, a, b := pixels.PlaneRows(w.current), pixels.PlaneRows(w.frame(first)), pixels.PlaneRows(w.frame(second))
	planes := 1
	if f.chroma {
		planes = 3
	}
	var sumA, sumB fieldErrors
	for plane := range planes {
		// The rows of the matched field are at base, base+2 and so on. The rows of the current frame are between them.
		base, src := 2-field, current[plane]
		width, changes := src.Width, f.changes[plane]
		clear(changes)
		if field == 1 {
			findChanges(changes[width:], a[plane].Field(true), b[plane].Field(true), src.Height)
		} else {
			findChanges(changes, a[plane].Field(false), b[plane].Field(false), src.Height)
		}
		top, bottom, margin := f.bandTop, f.bandEnd, 8
		if plane > 0 {
			top, bottom, margin = top>>d.ChromaShiftY, bottom>>d.ChromaShiftY, margin>>d.ChromaShiftX
		}
		for y := 2; y < src.Height-1-base; y += 2 {
			if top != bottom && y >= top && y <= bottom {
				continue
			}
			at := base + y - 2
			r := matchRows{
				above: src.Row(at - 1), row: src.Row(at + 1), below: src.Row(at + 3),
				changesAbove: changes[(y/2-1)*width:][:width], changesBelow: changes[y/2*width:][:width],
			}
			r.add(&sumA, &sumB, [2][]byte{a[plane].Row(at), a[plane].Row(at + 2)}, [2][]byte{b[plane].Row(at), b[plane].Row(at + 2)}, margin)
		}
	}
	if chooseSecond(sumA, sumB) {
		return second
	}
	return first
}

// matchRows has a row of the current frame, the rows near it in the same field, and the changes in the matched field.
type matchRows struct {
	above, row, below          []byte
	changesAbove, changesBelow []uint8
}

// fieldErrors are the sums of the differences between the matched field and the current field.
type fieldErrors struct {
	small, large, single uint64 // The sums for the pixels with the marks of the same names.
}

// add adds the errors of a row.
//
// Parameters:
//   - sumA, sumB: the sums for the two matches.
//   - a, b: for each match, the rows of the matched field above and below the row.
//   - margin: the number of pixels at each side that the function ignores.
func (r *matchRows) add(sumA, sumB *fieldErrors, a, b [2][]byte, margin int) {
	for x := margin; x < len(r.row)-margin; x++ {
		marks := r.changesAbove[x] | r.changesBelow[x]
		if marks == 0 {
			continue
		}
		own := int(r.above[x]) + 4*int(r.row[x]) + int(r.below[x])
		sumA.add(3*(int(a[0][x])+int(a[1][x]))-own, marks)
		sumB.add(3*(int(b[0][x])+int(b[1][x]))-own, marks)
	}
}

// add adds the error of a pixel.
//
// Parameters:
//   - difference: the difference between the two fields.
//   - marks: the marks of the pixel.
func (e *fieldErrors) add(difference int, marks uint8) {
	size := uint64(max(difference, -difference))
	if size > 23 && marks&changeSmall != 0 {
		e.small += size
	}
	if size > 42 {
		if marks&changeLarge != 0 {
			e.large += size
		}
		if marks&changeSingle != 0 {
			e.single += size
		}
	}
}

// chooseSecond tells if the second match is better.
//
// Parameters:
//   - a, b: the errors of the two matches.
func chooseSecond(a, b fieldErrors) bool {
	if a.large < 500 && b.large < 500 && max(a.single, b.single) >= 500 && max(a.single, b.single) > 3*min(a.single, b.single) {
		a.large, b.large = a.single, b.single
	}
	scale := func(sum uint64) int { return int(float32(sum)/6 + 0.5) }
	smallA, smallB, largeA, largeB := scale(a.small), scale(b.small), scale(a.large), scale(b.large)
	most, least := max(largeA, largeB), min(largeA, largeB)
	smallRatio := float32(max(smallA, smallB)) / float32(max(min(smallA, smallB), 1))
	largeRatio := float32(most) / float32(max(least, 1))
	share := float32(most) / float32(max(smallA, smallB, 1))
	if most >= 500 && least*2 < most || most >= 1000 && least*3 < most*2 || most >= 2000 && least*5 < most*4 || most >= 4000 && largeRatio > smallRatio ||
		share > 0.005 && most > 150 && least*2 < most {
		return largeA > largeB
	}
	return smallA > smallB
}

// findChanges makes the map of the pixels that are different in two fields.
//
// Parameters:
//   - dst: receives the marks. A row of it has the marks for the next row of the fields.
//   - a, b: the fields.
//   - height: the number of rows in the frame.
func findChanges(dst []uint8, a, b pixels.RowSet, height int) {
	width := a.Width
	differences := make([]uint8, (height/2+4)*width)
	for y := range min(height/2, a.Height) {
		absoluteDifferences.Best(differences[y*width:][:width], a.Row(y), b.Row(y))
	}
	row := func(y int) []uint8 { return differences[y*width:][:width] }
	none := make([]uint8, width)
	for y := 1; 2*y < height-2; y++ {
		rows := [5][]uint8{none, row(y - 1), row(y), row(y + 1), none}
		if y > 1 {
			rows[0] = row(y - 2)
		}
		if 2*y != height-4 {
			rows[4] = row(y + 2)
		}
		markChanges(dst[(y-1)*width:][:width], &rows)
	}
}

// markChanges makes the marks of a row.
//
// Parameters:
//   - dst: receives the marks.
//   - rows: the differences between the fields in the row, and in the two rows on each side of it.
func markChanges(dst []uint8, rows *[5][]uint8) {
	const small, large = 3, 19
	width := len(dst)
	above, row, below := rows[1][:width], rows[2][:width], rows[3][:width]
	for x := 1; x < width-1; x++ {
		if row[x] <= small {
			continue
		}
		// The numbers of near pixels with a difference in the row above, in the same row, and in the row below.
		count := func(values []uint8, limit uint8) (n int) {
			for _, v := range values[x-1 : x+2] {
				if v > limit {
					n++
				}
			}
			return n
		}
		if count(above, small)+count(row, small)+count(below, small) < 2 {
			continue
		}
		dst[x] = changeSmall
		if row[x] <= large {
			continue
		}
		upper, lower := count(above, large), count(below, large)
		total := upper + count(row, large) + lower
		if total < 4 {
			continue
		}
		if upper > 0 && lower > 0 {
			dst[x] |= changeLarge
			continue
		}
		// Look for the edge in a larger area.
		first, last := max(x-4, 0), min(x+5, width)
		found := func(values []uint8) bool {
			for _, v := range values[first:last] {
				if v > large {
					return true
				}
			}
			return false
		}
		isUpper, isLower := upper > 0 || found(above), lower > 0 || found(below)
		if isUpper && (isLower || found(rows[0])) || isLower && found(rows[4]) {
			dst[x] |= changeLarge
		} else if total > 5 {
			dst[x] |= changeSingle
		}
	}
}

// absoluteDifferences is the function [absoluteDifferencesPlain]. It has a version with vectors.
var absoluteDifferences = kernel.New(absoluteDifferencesPlain)

// absoluteDifferencesPlain calculates the differences between two rows.
//
// Parameters:
//   - dst: receives the differences without their signs.
//   - a, b: the rows.
func absoluteDifferencesPlain(dst, a, b []uint8) {
	a, b = a[:len(dst)], b[:len(dst)]
	for x := range dst {
		dst[x] = max(a[x], b[x]) - min(a[x], b[x])
	}
}

// combDetector looks for the combs that appear if the two fields of a frame are from different times.
type combDetector struct {
	threshold     int              // The smallest difference between two rows of a comb. If it is negative, all pixels are combed.
	chroma        bool             // The detector also uses the chroma planes.
	width, height int              // The size of a block.
	masks         [3]pixels.RowSet // For each plane, 255 for a combed pixel.
	counts        []int            // The number of combed pixels for each quarter of a block.
}

// allocate prepares the masks.
//
// Parameters:
//   - in: the input.
func (c *combDetector) allocate(in *avfilter.Link) {
	d := in.PixelFormat.Descriptor()
	for plane := range c.masks {
		width, height := d.PlaneWidth(plane, in.Width), d.PlaneHeight(plane, in.Height)
		c.masks[plane] = pixels.RowSet{Data: make([]uint8, width*height), Stride: width, Width: width, Height: height}
	}
}

// detect returns the largest number of combed pixels in a block. The distance between two blocks is a half of their size.
//
// Parameters:
//   - frame: the frame.
func (c *combDetector) detect(frame *avutil.Frame) int {
	planes := pixels.PlaneRows(frame)
	if !c.chroma {
		planes = planes[:1]
	}
	for plane, src := range planes {
		mask := c.masks[plane]
		for y := range src.Height {
			if c.threshold < 0 {
				for x := range mask.Row(y) {
					mask.Row(y)[x] = 255
				}
				continue
			}
			var rows [5][]uint8
			for i := range rows {
				at := y + i - 2
				if at < 0 || at >= src.Height { // The row at the other side replaces a row outside the picture.
					at = y - i + 2
				}
				rows[i] = src.Row(at)
			}
			findCombs.Best(mask.Row(y), &rows, c.threshold)
		}
	}
	if c.chroma {
		d := frame.PixelFormat.Descriptor()
		c.addChroma(d.ChromaShiftX, d.ChromaShiftY)
	}
	return c.largestBlock()
}

// findCombs is the function [findCombsPlain]. It has a version with vectors.
var findCombs = kernel.New(findCombsPlain)

// findCombsPlain finds the combed pixels of a row.
//
// Parameters:
//   - mask: receives 255 for a combed pixel and 0 for the others.
//   - rows: the row, and the two rows on each side of it.
//   - threshold: the smallest difference.
func findCombsPlain(mask []uint8, rows *[5][]uint8, threshold int) {
	for x := range mask {
		v, above, below := int(rows[2][x]), int(rows[1][x]), int(rows[3][x])
		sum := 4*v - 3*(above+below) + int(rows[0][x]) + int(rows[4][x])
		mask[x] = 0
		if max(v-above, above-v) > threshold && max(v-below, below-v) > threshold && max(sum, -sum) > 6*threshold {
			mask[x] = 255
		}
	}
}

// addChroma adds the combs in the chroma to the mask of the luma. It ignores single pixels.
//
// Parameters:
//   - shiftX, shiftY: the subsampling of the chroma.
func (c *combDetector) addChroma(shiftX, shiftY int) {
	luma := c.masks[0]
	columns, lines := 1<<shiftX, 1<<shiftY
	if shiftY > 0 {
		lines++
	}
	for y := 1; y < c.masks[1].Height-1; y++ {
		top := y << shiftY
		if shiftY > 0 {
			top -= y & 1
		}
		for _, mask := range c.masks[1:] {
			above, row, below := mask.Row(y-1), mask.Row(y), mask.Row(y+1)
			for x := 1; x < len(row)-1; x++ {
				if row[x] == 0 || above[x-1]|above[x]|above[x+1]|row[x-1]|row[x+1]|below[x-1]|below[x]|below[x+1] == 0 {
					continue
				}
				for line := range lines {
					dst := luma.Row(top + line)[x*columns:][:columns]
					for i := range dst {
						dst[i] = 255
					}
				}
			}
		}
	}
}

// largestBlock counts the pixels that are combed together with the pixel above and the pixel below. Refer to detect.
func (c *combDetector) largestBlock() int {
	mask, width, height := c.masks[0], c.width/2, c.height/2
	columns, lines := (mask.Width+width-1)/width, (mask.Height+height-1)/height
	if len(c.counts) == 0 {
		c.counts = make([]int, columns*lines)
	}
	clear(c.counts)
	for y := 1; y < mask.Height-1; y++ {
		above, row, below, counts := mask.Row(y-1), mask.Row(y), mask.Row(y+1), c.counts[y/height*columns:][:columns]
		for x, v := range row {
			if v&above[x]&below[x] != 0 {
				counts[x/width]++
			}
		}
	}
	largest := 0
	for y := range lines {
		row, below := c.counts[y*columns:][:columns], c.counts[min(y+1, lines-1)*columns:][:columns]
		for x := range columns {
			sum := row[x]
			if x+1 < columns {
				sum += row[x+1]
			}
			if y+1 < lines {
				sum += below[x]
				if x+1 < columns {
					sum += below[x+1]
				}
			}
			largest = max(largest, sum)
		}
	}
	return largest
}
