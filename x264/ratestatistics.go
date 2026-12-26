// The statistics for a second pass
// Copyright (C) 2003-2025 x264 project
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

// Ported to Go from encoder/ratecontrol.c in x264 core 165, commit b35605ac.

package x264

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// sliceNames has a letter for each type of slice.
var sliceNames = [3]byte{'P', 'B', 'I'}

// parseZones reads zones from a text such as "0,99,q=20/100,199,b=0.5,subme=9".
//
// Parameters:
//   - text: the text.
func (p *Parameters) parseZones(text string) (zones []Zone, err error) {
	for part := range strings.SplitSeq(text, "/") {
		z := Zone{BitrateFactor: 1}
		fields := strings.Split(part, ",")
		if len(fields) < 2 || !scan(fields[0], "%d", &z.Start) || !scan(fields[1], "%d", &z.End) {
			return nil, parameterError("invalid zone: \"" + part + "\"")
		}
		fields = fields[2:]
		if len(fields) > 0 {
			if scan(fields[0], "q=%d", &z.Quantizer) {
				z.ForceQuantizer = true
				fields = fields[1:]
			} else if scan(fields[0], "b=%g", &z.BitrateFactor) {
				fields = fields[1:]
			}
		}
		if len(fields) > 0 {
			z.Parameters = new(*p)
		}
		for _, field := range fields {
			name, value, _ := strings.Cut(field, "=")
			if err := z.Parameters.Parse(name, value); err != nil {
				return nil, fmt.Errorf("invalid zone param: %s = %s: %w", name, value, err)
			}
		}
		zones = append(zones, z)
	}
	return zones, nil
}

// openPasses reads the statistics of the first pass and creates the files for the statistics of this pass.
func (h *coder[P]) openPasses() (err error) {
	r, p := h.rate, &h.param.Rate
	r.tree.width, r.tree.height, r.treePosition = h.param.Width, h.param.Height, -1
	if p.ReadStatistics {
		if err := h.readStatistics(); err != nil {
			return err
		}
	}
	if p.WriteStatistics {
		if r.passes.text, err = createPassFile(p.StatisticsOut); err != nil {
			return h.fail("ratecontrol_init: can't open stats file")
		}
		fmt.Fprintf(r.passes.text, "#options: %s\n", h.param.text(true))
		if p.MacroblockTree && !p.ReadStatistics {
			if r.passes.tree, err = createPassFile(p.StatisticsOut + ".mbtree"); err != nil {
				return h.fail("ratecontrol_init: can't open mbtree stats file")
			}
		}
	}
	if p.MacroblockTree && p.ReadStatistics {
		r.tree.prepare(h.param)
	}
	return nil
}

// optionOf returns the value of an option in the first line of the statistics.
//
// Parameters:
//   - line: the line.
//   - name: the option.
func optionOf(line, name string) (value string, ok bool) {
	_, value, ok = strings.Cut(line, name+"=")
	value, _, _ = strings.Cut(value, " ")
	return value, ok
}

// checkOptions compares the settings of the first pass with the settings of this pass.
//
// Parameters:
//   - line: the first line of the statistics.
func (h *coder[P]) checkOptions(line string) error {
	p := h.param
	var num, den uint32
	if value, ok := optionOf(line, "timebase"); !ok || !scan(value, "%d/%d", &num, &den) {
		return h.fail("timebase specified in stats file not valid")
	}
	if num != p.TimeNum || den != p.TimeDen {
		return h.fail("timebase mismatch with 1st pass (%d/%d vs %d/%d)", p.TimeNum, p.TimeDen, num, den)
	}
	for _, o := range []struct {
		name  string
		value int
	}{
		{"bitdepth", depthOf[P]()}, {"weightp", max(0, int(p.Analysis.WeightedP))}, {"bframes", p.BFrames},
		{"b_pyramid", int(p.BPyramid)}, {"intra_refresh", toInt(p.IntraRefresh)}, {"open_gop", toInt(p.OpenGOP)},
		{"bluray_compat", toInt(p.Bluray)}, {"mbtree", toInt(p.Rate.MacroblockTree)},
	} {
		if value, ok := optionOf(line, o.name); ok {
			if v, err := strconv.Atoi(value); err == nil && v != o.value {
				return h.fail("different %s setting than first pass (%d vs %d)", o.name, o.value, v)
			}
		}
	}
	if value, ok := optionOf(line, "interlaced"); ok && value != p.interlacedName() {
		return h.fail("different interlaced setting than first pass (%s vs %s)", p.interlacedName(), value)
	}
	if value, ok := optionOf(line, "keyint"); ok && value != p.keyframeName() {
		return h.fail("different keyint setting than first pass (%s vs %s)", p.keyframeName(), value)
	}
	if strings.Contains(line, "qp=0") && p.Rate.Method == RateAverage {
		h.logf(LogWarning, "1st pass was lossless, bitrate prediction will be inaccurate\n")
	}
	if !strings.Contains(line, "direct=3") && p.Analysis.Direct == DirectAuto {
		h.logf(LogWarning, "direct=auto not used on the first pass\n")
		h.mb.directWrite = true
	}
	value, _ := optionOf(line, "b_adapt")
	if v, err := strconv.Atoi(value); err == nil && v >= int(AdaptNone) && v <= int(AdaptTrellis) {
		p.BAdapt = AdaptMode(v)
	} else if p.BFrames != 0 {
		return h.fail("b_adapt method specified in stats file not valid")
	}
	if value, _ := optionOf(line, "rc_lookahead"); p.Rate.MacroblockTree || p.Rate.BufferSize != 0 {
		if v, err := strconv.Atoi(value); err == nil {
			p.Rate.Lookahead = v
		}
	}
	return nil
}

// readStatistics reads the statistics of the first pass, and makes the plan for this pass.
func (h *coder[P]) readStatistics() error {
	r, p, offset := h.rate, h.param, quantizerOffset[P]()
	data, err := os.ReadFile(p.Rate.StatisticsIn)
	if err != nil {
		return h.fail("ratecontrol_init: can't open stats file")
	}
	if p.Rate.MacroblockTree {
		tree, err := os.ReadFile(p.Rate.StatisticsIn + ".mbtree")
		if err != nil {
			return h.fail("ratecontrol_init: can't open mbtree stats file")
		}
		r.tree.input = bufio.NewReader(bytes.NewReader(tree))
	}
	first, text, _ := strings.Cut(string(data), "\n")
	line, ok := strings.CutPrefix(first, "#options:")
	if !ok {
		return h.fail("options list in stats file not valid")
	}
	var width, height int
	if !scan(line, " %dx%d", &width, &height) {
		return h.fail("resolution specified in stats file not valid")
	}
	r.tree.width, r.tree.height = width, height
	if err := h.checkOptions(line); err != nil {
		return err
	}
	lines := strings.Split(text, ";")
	lines = lines[:len(lines)-1]
	count := len(lines)
	switch {
	case count == 0:
		return h.fail("empty stats file")
	case p.PictureTotal > count:
		return h.fail("2nd pass has more frames than 1st pass (%d vs %d)", p.PictureTotal, count)
	case p.PictureTotal < count && p.PictureTotal > 0:
		h.logf(LogWarning, "2nd pass has fewer frames than 1st pass (%d vs %d)\n", p.PictureTotal, count)
	}
	r.entries, r.ordered = make([]rateEntry, count), make([]*rateEntry, count)
	for i := range r.entries {
		e := &r.entries[i]
		e.slice, e.other = sliceP, h.mb.count+10
		e.scale = float64(toScale(float32(20+offset), offset))
		e.newScale = e.scale
		r.ordered[i] = e
	}
	factor := float32(p.Width) * float32(p.Height) / float32(width*height)
	total := 0.0
	for i, line := range lines {
		quantizer, err := h.parseEntry(line, factor)
		if err != nil {
			return h.fail("statistics are damaged at line %d: %v", i, err)
		}
		total += float64(quantizer)
	}
	if !p.Stitchable {
		h.pps.quantizer = min(int(total/float64(count)+0.5), maxQuantizerSpec[P]())
	}
	if p.Rate.Method == RateAverage {
		return h.planPasses()
	}
	return nil
}

// entryTypes has the letters for the types of the pictures in the statistics.
var entryTypes = map[byte]struct {
	slice sliceType
	kind  PictureType
}{
	'I': {sliceI, TypeIDR}, 'i': {sliceI, TypeI}, 'P': {sliceP, TypeP}, 'B': {sliceB, TypeReferenceB}, 'b': {sliceB, TypeB},
}

// parseEntry reads the statistics of a picture. It returns the mean quantizer.
//
// Parameters:
//   - line: the text.
//   - factor: the ratio between the size of the pictures now and in the first pass.
func (h *coder[P]) parseEntry(line string, factor float32) (quantizer float32, err error) {
	r := h.rate
	fields := strings.Fields(line)
	names := [...]string{"in", "out", "type", "dur", "cpbdur", "q", "aq", "tex", "mv", "misc", "imb", "pmb", "smb", "d", "ref"}
	if len(fields) < len(names) {
		return 0, parameterError("missing fields")
	}
	var values [len(names)]string
	var numbers [len(names)]int
	for i, name := range names {
		value, ok := strings.CutPrefix(fields[i], name+":")
		if !ok {
			return 0, parameterError("missing field " + name)
		}
		values[i] = value
		numbers[i], _ = strconv.Atoi(value)
	}
	in, out := numbers[0], numbers[1]
	if in < 0 || in >= len(r.entries) {
		return 0, fmt.Errorf("bad frame number (%d)", in)
	}
	if out < 0 || out >= len(r.entries) {
		return 0, fmt.Errorf("bad frame output number (%d)", out)
	}
	if values[2] == "" || values[13] == "" {
		return 0, parameterError("missing type")
	}
	kind, ok := entryTypes[values[2][0]]
	if !ok {
		return 0, parameterError("bad type " + values[2])
	}
	mean, err := strconv.ParseFloat(values[5], 32)
	if err != nil {
		return 0, err
	}
	meanAQ, err := strconv.ParseFloat(values[6], 32)
	if err != nil {
		return 0, err
	}
	// The number of bits does not increase linearly with the size of the picture.
	bitFactor := libm.Pow32(factor, 0.7)
	scale := func(at int, factor float32) int { return int(float32(numbers[at]) * factor) }
	e := &r.entries[in]
	r.ordered[out] = e
	*e = rateEntry{
		slice: kind.slice, kind: kind.kind, kept: values[2] != "b", direct: values[13][0],
		duration: int64(numbers[3]), bufferDuration: int64(numbers[4]),
		texture: scale(7, bitFactor), vectors: scale(8, bitFactor), other: scale(9, bitFactor),
		intra: scale(10, factor), inter: scale(11, factor), skipped: scale(12, factor),
		denominators: [2]int{-1, -1},
	}
	offset := quantizerOffset[P]()
	e.scale = float64(toScale(float32(mean), offset))
	e.newScale = float64(toScale(float32(20+offset), offset))
	fields[len(names)-1] = values[len(names)-1]
	for _, field := range fields[len(names)-1:] {
		if weights, ok := strings.CutPrefix(field, "w:"); ok {
			e.parseWeights(weights)
			break
		}
		if v, err := strconv.Atoi(field); err == nil && len(e.uses) < maxReferences {
			e.uses = append(e.uses, v)
		}
	}
	return float32(meanAQ), nil
}

// parseWeights reads the weights of the first reference picture.
//
// Parameters:
//   - text: the numbers.
func (e *rateEntry) parseWeights(text string) {
	var v []int
	for part := range strings.SplitSeq(text, ",") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return
		}
		v = append(v, n)
	}
	if len(v) >= 3 && (len(v) == 3 || len(v) == 8) {
		e.denominators[0], e.weights[0] = v[0], [2]int{v[1], v[2]}
	}
	if len(v) == 8 {
		e.denominators[1], e.weights[1], e.weights[2] = v[3], [2]int{v[4], v[5]}, [2]int{v[6], v[7]}
	}
}

// loadWeights gives the weights from the first pass to a picture.
//
// Parameters:
//   - f: the picture.
func (h *coder[P]) loadWeights(f *frame[P]) {
	if h.param.Analysis.WeightedP <= weightNone {
		return
	}
	e := &h.rate.entries[f.index]
	for plane := range 3 {
		if denominator := e.denominators[min(plane, 1)]; denominator >= 0 {
			f.weights[0][plane] = weight{true, int32(e.weights[plane][0]), int32(denominator), int32(e.weights[plane][1])}
		}
	}
}

// sortReferences puts the reference pictures with the most use in the first pass at the start of the list. It returns false if
// the first pass had a different number of pictures in the list.
func (h *coder[P]) sortReferences() bool {
	e, count := h.rate.entry, h.referenceCounts[0]
	if len(e.uses) != count {
		return false
	}
	list, weights := h.references[0], h.source.weights
	uses := append([]int(nil), e.uses...)
	clear(h.source.weights[1:])
	// The first picture stays, because the skipped macroblocks use it.
	for i := 1; i < count; i++ {
		most, best := -1, 1
		for j := 1; j < count; j++ {
			if uses[j] > most {
				most, best = uses[j], j
			}
		}
		uses[best] = -1
		h.references[0][i], h.source.weights[i] = list[best], weights[best]
	}
	return true
}

// writeEntry writes the statistics of the current picture.
func (h *coder[P]) writeEntry() error {
	r, f, s, w := h.rate, h.source, &h.stat, h.rate.passes.text
	letter := sliceNames[h.header.kind]
	if letter == 'I' && f.poc != 0 {
		letter = 'i'
	} else if letter == 'B' && !f.kept {
		letter = 'b'
	}
	direct := byte('-')
	if h.mb.directWrite {
		for _, scores := range [2][2]int{s.directScores, h.totals.directScores} {
			if scores[0] != scores[1] {
				direct = pick[byte](scores[1] > scores[0], 's', 't')
				break
			}
		}
	}
	fmt.Fprintf(
		w, "in:%d out:%d type:%c dur:%d cpbdur:%d q:%.2f aq:%.2f tex:%d mv:%d misc:%d imb:%d pmb:%d smb:%d d:%c ref:",
		f.index, h.frameIndex, letter, f.duration, f.bufferDuration, r.sum, h.output.quantizerAQ,
		s.textureBits, s.vectorBits, s.otherBits, s.intra, s.inter, s.skipped, direct,
	)
	if h.param.Rate.ReadStatistics && len(r.entry.uses) > 1 {
		// The order of the list is not the standard order in this pass.
		for _, n := range r.entry.uses {
			fmt.Fprintf(w, "%d ", n)
		}
	} else {
		for i := range h.referenceCounts[0] {
			n := s.references[0][i]
			if h.param.Interlaced {
				n = s.references[0][2*i] + s.references[0][2*i+1]
			}
			fmt.Fprintf(w, "%d ", n)
		}
	}
	if weights := &h.header.weights[0]; h.param.Analysis.WeightedP >= weightSimple && weights[0].active {
		fmt.Fprintf(w, "w:%d,%d,%d", weights[0].denom, weights[0].scale, weights[0].offset)
		if blue, red := &weights[1], &weights[2]; blue.active || red.active {
			fmt.Fprintf(w, ",%d,%d,%d,%d,%d", blue.denom, blue.scale, blue.offset, red.scale, red.offset)
		}
		w.WriteByte(' ')
	}
	_, err := w.WriteString(";\n")
	if r.passes.tree != nil && f.kept {
		packed := make([]byte, 1+2*h.mb.count)
		packed[0] = byte(h.header.kind)
		packOffsets(packed[1:], f.quantizerOffsets)
		_, err = r.passes.tree.Write(packed)
	}
	return err
}

// treeFile reads the changes of the quantizers that the macroblock tree of the first pass calculated.
type treeFile struct {
	input         *bufio.Reader
	width, height int       // The size of the pictures in the first pass.
	buffers       [2][]byte // The order of the pictures is not the same in the two passes. The buffers operate as a stack.
	unpacked      []float32
	columns, rows int
	scaled        bool
	filters       [2]scaleFilter
	middle        []float32
}

// scaleFilter changes the number of samples in a line.
type scaleFilter struct {
	size    int
	factors []float32
	starts  []int
}

// newScaleFilter calculates the factors of a filter.
//
// Parameters:
//   - from, to: the size of the source and of the destination. They can have a fraction.
//   - fromCount, toCount: the numbers of samples.
func newScaleFilter(from, to float32, fromCount, toCount int) scaleFilter {
	f := scaleFilter{size: 3, starts: make([]int, toCount)}
	if from > to {
		f.size = 1 + (2*fromCount+toCount-1)/toCount
	}
	f.factors = make([]float32, f.size*toCount)
	step, slope := from/to, float32(1)
	if step > 1 {
		slope = to / from
	}
	center := float32(0.5*step) - 0.5
	for i := range f.starts {
		start := int(center - float32((float32(f.size)-2)*0.5))
		f.starts[i] = start
		factors := f.factors[i*f.size:][:f.size]
		sum := float32(0)
		for j := range factors {
			factors[j] = max(1-float32(abs32(float32(start+j)-center)*slope), 0)
			sum += factors[j]
		}
		sum = 1 / sum
		for j := range factors {
			factors[j] *= sum
		}
		center += step
	}
	return f
}

// apply calculates a sample of the destination.
//
// Parameters:
//   - src: the source.
//   - stride: the distance between two samples in the source.
//   - count: the number of samples in the source.
//   - to: the index in the destination.
func (f *scaleFilter) apply(src []float32, stride, count, to int) (sum float32) {
	for i, factor := range f.factors[to*f.size:][:f.size] {
		sum += float32(src[clip(f.starts[to]+i, 0, count-1)*stride] * factor)
	}
	return sum
}

// prepare allocates the memory, and calculates the filters if the size of the pictures is different.
//
// Parameters:
//   - p: the settings.
func (t *treeFile) prepare(p *Parameters) {
	from := [2]float32{float32(t.width) / 16, float32(t.height) / 16}
	to := [2]float32{float32(p.Width) / 16, float32(p.Height) / 16}
	count := func(size [2]float32) (columns, rows int) {
		columns, rows = int(math.Ceil(float64(size[0]))), int(math.Ceil(float64(size[1])))
		if p.Interlaced || p.FakeInterlaced {
			rows = (rows + 1) &^ 1
		}
		return columns, rows
	}
	t.columns, t.rows = count(from)
	columns, rows := count(to)
	for i := range t.buffers {
		t.buffers[i] = make([]byte, 2*t.columns*t.rows)
	}
	t.unpacked = make([]float32, t.columns*t.rows)
	if t.scaled = t.columns != columns || t.rows != rows; t.scaled {
		t.filters[0] = newScaleFilter(from[0], to[0], t.columns, columns)
		t.filters[1] = newScaleFilter(from[1], to[1], t.rows, rows)
		t.middle = make([]float32, columns*t.rows)
	}
}

// scale changes the size of the table with the changes.
//
// Parameters:
//   - dst: the result.
func (t *treeFile) scale(dst []float32) {
	columns, rows := len(t.filters[0].starts), len(t.filters[1].starts)
	for y := range t.rows {
		for x := range columns {
			t.middle[y*columns+x] = t.filters[0].apply(t.unpacked[y*t.columns:], 1, t.columns, x)
		}
	}
	for y := range rows {
		for x := range columns {
			dst[y*columns+x] = t.filters[1].apply(t.middle[x:], columns, t.rows, y)
		}
	}
}

// readTree gives the changes of the quantizers from the first pass to a picture.
//
// Parameters:
//   - f: the picture.
//   - changes: refer to [coder.adaptQuantizers].
func (h *coder[P]) readTree(f *frame[P], changes []float32) error {
	r := h.rate
	t, e := &r.tree, &r.entries[f.index]
	if !e.kept {
		h.adaptQuantizers(f, changes)
		return nil
	}
	for r.treePosition < 0 {
		for {
			r.treePosition++
			kind, err := t.input.ReadByte()
			if err == nil {
				_, err = io.ReadFull(t.input, t.buffers[r.treePosition])
			}
			if err != nil {
				return h.fail("Incomplete MB-tree stats file.")
			}
			if kind == byte(e.slice) {
				break
			}
			if r.treePosition == 1 {
				return h.fail("MB-tree frametype %d doesn't match actual frametype %d.", kind, e.slice)
			}
		}
	}
	unpackOffsets(t.unpacked, t.buffers[r.treePosition])
	if t.scaled {
		t.scale(f.quantizerOffsets)
	} else {
		copy(f.quantizerOffsets, t.unpacked)
	}
	if h.frames.haveLow {
		for i, v := range f.quantizerOffsets {
			f.inverseScales[i] = uint16(scaleFor(v))
		}
	}
	r.treePosition--
	return nil
}
