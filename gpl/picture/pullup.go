// a filter that finds the initial frames in telecined video
// Copyright (c) 2003 Rich Felker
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

// Ported to Go from libavfilter/vf_pullup.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "pullup", Description: "Pullup from field sequence to frames.", Options: []string{"jl", "jr", "jt", "jb", "sb", "mp"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &fieldMatcher{
				FormatFilter: pixels.NewFormatFilter(c, "yuvj444p yuvj440p yuvj422p yuvj420p yuv444p yuv440p yuv422p yuv420p yuv411p yuv410p yuvj411p gray"),
				left:         o.Int("jl", 1, 0, math.MaxInt32), right: o.Int("jr", 1, 0, math.MaxInt32),
				top: o.Int("jt", 4, 1, math.MaxInt32), bottom: o.Int("jb", 4, 1, math.MaxInt32),
				strict: o.NamedInt("sb", 0, -1, 1, map[string]int{"auto": -1, "false": 0, "true": 1}),
				plane:  o.NamedInt("mp", 0, 0, 2, map[string]int{"y": 0, "u": 1, "v": 2}),
			}, nil
		},
	})
}

// matchPicture is a copy of a frame. The locks count the users of the top field and of the bottom field.
type matchPicture struct {
	locks  [2]int
	planes []pixels.RowSet
}

// The values for the two fields together are after the numbers of the fields, which are 0 and 1.
const bothFields = 2

// lock changes the number of users.
//
// Parameters:
//   - field: the field, or bothFields.
//   - change: the number to add.
func (p *matchPicture) lock(field, change int) {
	if p == nil {
		return
	}
	for i := range p.locks {
		if field == i || field == bothFields {
			p.locks[i] += change
		}
	}
}

// matchField is a field in a ring of fields.
type matchField struct {
	parity                int // 0 for the top field and 1 for the bottom field.
	picture               *matchPicture
	hasBreaks             bool
	breakLeft, breakRight bool // The content changes before or after this field.
	hasAffinity           bool
	affinity              int     // The value is -1 if the field agrees with the previous field, and 1 if it agrees with the next field.
	differences           []int32 // The differences to the last field with the same parity, for each block.
	combs                 []int32 // The size of the comb pattern together with the last field, for each block.
	variations            []int32 // The vertical differences in the field, for each block.
	previous, next        *matchField
}

// matchFrame is an output frame.
type matchFrame struct {
	parity  int
	fields  []*matchPicture // The input fields in the frame.
	outputs [2]*matchPicture
	picture *matchPicture // The picture with the two outputs.
}

// fieldMatcher finds the fields of the initial frames in telecined video.
type fieldMatcher struct {
	pixels.FormatFilter
	left, right, top, bottom int // The size of the areas that the filter ignores, in units of 8 columns or 2 rows.
	strict                   int // The number 1 is for changes that always end a frame, and -1 to ignore a change after one field.
	plane                    int // The plane for the comparisons.

	columns, rows     int // The number of blocks.
	first, last, head *matchField
	pictures          [10]matchPicture
}

// newMatchField returns a field with memory for the comparisons.
func (m *fieldMatcher) newMatchField() *matchField {
	blocks := m.columns * m.rows
	return &matchField{differences: make([]int32, blocks), combs: make([]int32, blocks), variations: make([]int32, blocks)}
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (m *fieldMatcher) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	if m.plane >= d.Planes() {
		return errors.New("the pixel format does not have this plane")
	}
	m.columns = max((d.PlaneWidth(m.plane, in.Width)-(m.left+m.right)*8)>>3, 0)
	m.rows = max((d.PlaneHeight(m.plane, in.Height)-(m.top+m.bottom)*2)>>3, 0)
	const fields = 9
	m.head = m.newMatchField()
	last := m.head
	for range fields - 1 {
		last.next = m.newMatchField()
		last.next.previous = last
		last = last.next
	}
	last.next, m.head.previous = m.head, last
	m.first, m.last = nil, nil
	m.pictures = [len(m.pictures)]matchPicture{}
	return nil
}

// freePicture returns a picture that has no users, and locks its two fields. It returns nil if there is none.
func (m *fieldMatcher) freePicture() *matchPicture {
	for i := range m.pictures {
		if p := &m.pictures[i]; p.locks == [2]int{} {
			p.lock(bothFields, 1)
			return p
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *fieldMatcher) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	picture := m.freePicture()
	if picture == nil {
		m.Context.Log("there is no free picture")
		if m.first != nil {
			m.release(m.nextFrame())
		}
		frame.Release()
		return nil
	}
	source := pixels.PlaneRows(frame)
	if picture.planes == nil {
		picture.planes = make([]pixels.RowSet, len(source))
		for i, s := range source {
			picture.planes[i] = pixels.RowSet{Data: make([]byte, s.Width*s.Height), Stride: s.Width, Width: s.Width, Height: s.Height}
		}
	}
	for i, plane := range picture.planes {
		plane.CopyFrom(source[i])
	}
	parity := 0
	if frame.Interlaced && !frame.TopFieldFirst {
		parity = 1
	}
	m.submit(picture, parity)
	m.submit(picture, 1-parity)
	attempts := 2
	if frame.ExtraFields != 0 {
		m.submit(picture, parity)
		attempts++
	}
	picture.lock(bothFields, -1)

	// The filter does not send a frame that has only one field.
	var result *matchFrame
	for range attempts {
		if result = m.nextFrame(); result == nil || len(result.fields) > 1 {
			break
		}
		m.release(result)
		result = nil
	}
	if result == nil {
		frame.Release()
		return nil
	}
	defer m.release(result)
	if !m.join(result) {
		frame.Release()
		return errors.New("there is no free picture")
	}
	return pixels.Draw(m.Context, frame, func(out *avutil.Frame) {
		for i, plane := range pixels.PlaneRows(out) {
			plane.CopyFrom(result.picture.planes[i])
		}
	})
}

// submit puts a field in the ring and compares it with the fields before it.
//
// Parameters:
//   - picture: the picture with the field.
//   - parity: the number of the field.
func (m *fieldMatcher) submit(picture *matchPicture, parity int) {
	if m.head.next == m.first {
		f := m.newMatchField()
		f.previous, f.next = m.head, m.first
		m.head.next, m.first.previous = f, f
	}
	if m.last != nil && m.last.parity == parity {
		return
	}
	f := m.head
	picture.lock(parity, 1)
	f.parity, f.picture = parity, picture
	f.hasBreaks, f.breakLeft, f.breakRight, f.hasAffinity, f.affinity = false, false, false, false, 0
	before := f.previous.previous
	if before.picture == picture {
		clear(f.differences)
	} else {
		m.compare(f.differences, picture, parity, before.picture, parity, blockDifference)
	}
	if parity == 0 {
		m.compare(f.combs, picture, 0, f.previous.picture, 1, combSize)
	} else {
		m.compare(f.combs, f.previous.picture, 0, picture, 1, combSize)
	}
	m.compare(f.variations, picture, parity, picture, 0, verticalVariation)
	if m.first == nil {
		m.first = m.head
	}
	m.last = m.head
	m.head = m.head.next
}

// compare calculates a number for each block of two fields. If a field is not there, it does nothing.
//
// Parameters:
//   - dst: the results.
//   - a, b: the pictures with the fields.
//   - rowA, rowB: the numbers of the fields.
//   - measure: the function for a block. Its parameters are the fields, the position of the block, and the distance between
//     two rows of a field.
func (m *fieldMatcher) compare(dst []int32, a *matchPicture, rowA int, b *matchPicture, rowB int, measure func(a, b []uint8, at, stride int) int32) {
	if a == nil || b == nil || len(dst) == 0 {
		return
	}
	stride := a.planes[m.plane].Stride
	first, second := a.planes[m.plane].Data[rowA*stride:], b.planes[m.plane].Data[rowB*stride:]
	for y := range m.rows {
		at := (2*m.top+8*y)*stride + 8*m.left
		for x := range m.columns {
			dst[y*m.columns+x] = measure(first, second, at+8*x, 2*stride)
		}
	}
}

// distance returns the difference of two numbers without the sign.
//
// Parameters:
//   - a, b: the numbers.
func distance(a, b int32) int32 { return max(a-b, b-a) }

// blockDifference returns the sum of the differences between two blocks.
//
// Parameters: refer to [fieldMatcher.compare].
func blockDifference(a, b []uint8, at, stride int) (sum int32) {
	for range 4 {
		p, q := a[at:][:8], b[at:][:8]
		for i, v := range p {
			sum += distance(int32(v), int32(q[i]))
		}
		at += stride
	}
	return sum
}

// combSize returns the sum of the differences between each row and the rows above and below it, which are in the other
// field.
//
// Parameters: refer to [fieldMatcher.compare].
func combSize(a, b []uint8, at, stride int) (sum int32) {
	for range 4 {
		top, below := a[at:][:8], a[at+stride:][:8]
		above, bottom := b[at-stride:][:8], b[at:][:8]
		for i := range top {
			sum += distance(2*int32(top[i]), int32(above[i])+int32(bottom[i])) + distance(2*int32(bottom[i]), int32(top[i])+int32(below[i]))
		}
		at += stride
	}
	return sum
}

// verticalVariation returns the sum of the differences between the rows in a field. The size agrees with [combSize].
//
// Parameters: refer to [fieldMatcher.compare]. The second field has no effect.
func verticalVariation(a, _ []uint8, at, stride int) (sum int32) {
	for range 3 {
		p, q := a[at:][:8], a[at+stride:][:8]
		for i, v := range p {
			sum += distance(int32(v), int32(q[i]))
		}
		at += stride
	}
	return 4 * sum
}

// findBreaks finds a change of the content near a field.
//
// Parameters:
//   - f0: the first of four fields.
func (f0 *matchField) findBreaks() {
	f1 := f0.next
	f2 := f1.next
	f3 := f2.next
	if f0.hasBreaks {
		return
	}
	f0.hasBreaks = true
	// A field that occurs again has the same picture.
	if f0.picture == f2.picture && f1.picture != f3.picture {
		f2.breakRight = true
		return
	}
	if f0.picture != f2.picture && f1.picture == f3.picture {
		f1.breakLeft = true
		return
	}
	left, right := int32(0), int32(0)
	for i, v := range f2.differences {
		v -= f3.differences[i]
		left, right = max(left, v), max(right, -v)
	}
	if left+right < 128 { // These small differences can be a result of the compression.
		return
	}
	f1.breakLeft = f1.breakLeft || left > 4*right
	f2.breakRight = f2.breakRight || right > 4*left
}

// findAffinity finds the neighbor that is probably from the same frame.
func (f *matchField) findAffinity() {
	if f.hasAffinity {
		return
	}
	f.hasAffinity = true
	next := f.next
	if after := next.next; f.picture == after.picture {
		f.affinity, next.affinity, after.affinity = 1, 0, -1
		next.hasAffinity, after.hasAffinity = true, true
		return
	}
	left, right := int32(0), int32(0)
	for i, v := range f.variations {
		before := max(f.combs[i]-2*min(v, f.previous.variations[i]), 0)
		v = before - max(next.combs[i]-2*min(v, next.variations[i]), 0)
		left, right = max(left, v), max(right, -v)
	}
	switch {
	case left+right < 64:
	case right > 6*left:
		f.affinity = -1
	case left > 6*right:
		f.affinity = 1
	}
}

// frameLength returns the number of fields in the next frame. It returns 0 if more fields are necessary.
func (m *fieldMatcher) frameLength() int {
	count := 1
	for f := m.first; f != m.last; f = f.next {
		count++
	}
	if count < 4 {
		return 0
	}
	f := m.first
	for i := range count - 1 {
		if i < count-3 {
			f.findBreaks()
		}
		f.findAffinity()
		f = f.next
	}
	f0 := m.first
	f1 := f0.next
	f2 := f1.next
	// one returns a, and one more if the condition is true.
	one := func(a int, more bool) int {
		if more {
			a++
		}
		return a
	}
	if f0.affinity == -1 {
		return 1
	}
	change := 0
	for i, f := 1, f0; i <= 3; i, f = i+1, f.next {
		if f.breakRight || f.next.breakLeft {
			change = i
			break
		}
	}
	switch {
	case change == 1 && m.strict >= 0:
		return one(1, m.strict < 1 && f0.affinity == 1 && f1.affinity == -1)
	case change == 2:
		return one(1, f1.affinity != 1)
	case change == 3:
		return one(2, f2.affinity != 1)
	case f1.affinity == 1:
		return 1
	case f1.affinity == 0 && f2.affinity == -1:
		return 1 + 2*one(0, f0.affinity == 1)
	}
	return 2
}

// nextFrame removes the fields of a frame from the ring. It returns nil if more fields are necessary.
func (m *fieldMatcher) nextFrame() *matchFrame {
	count := m.frameLength()
	if count == 0 {
		return nil
	}
	affinity := m.first.next.affinity
	r := &matchFrame{parity: m.first.parity}
	for range count {
		r.fields = append(r.fields, m.first.picture)
		m.first.picture = nil
		m.first = m.first.next
	}
	switch count {
	case 1:
		r.outputs[r.parity] = r.fields[0]
	case 2:
		r.outputs[r.parity], r.outputs[1-r.parity] = r.fields[0], r.fields[1]
	case 3:
		if affinity == 0 {
			affinity = 1
			if r.fields[0] == r.fields[1] {
				affinity = -1
			}
		}
		r.outputs[r.parity], r.outputs[1-r.parity] = r.fields[1+affinity], r.fields[1]
	}
	for i, output := range r.outputs {
		output.lock(i, 1)
	}
	if r.outputs[0] == r.outputs[1] {
		r.picture = r.outputs[0]
		r.picture.lock(bothFields, 1)
	}
	return r
}

// release removes the locks of a frame.
//
// Parameters:
//   - r: the frame. It can be nil.
func (m *fieldMatcher) release(r *matchFrame) {
	if r == nil {
		return
	}
	for i, picture := range r.fields {
		picture.lock(r.parity^i&1, -1)
	}
	for i, picture := range r.outputs {
		picture.lock(i, -1)
	}
	r.picture.lock(bothFields, -1)
}

// join puts the two fields of a frame in one picture. It returns false if there is no free picture.
//
// Parameters:
//   - r: the frame.
func (m *fieldMatcher) join(r *matchFrame) bool {
	if r.picture != nil {
		return true
	}
	// put copies a field to the picture.
	put := func(field int) {
		for i, plane := range r.picture.planes {
			dst, src := plane.Field(field == 1), r.outputs[field].planes[i].Field(field == 1)
			dst.Height = plane.Height / 2
			dst.CopyFrom(src)
		}
	}
	for i, picture := range r.outputs {
		if picture.locks[1-i] == 0 { // Nothing uses the other field of this picture.
			r.picture = picture
			picture.lock(bothFields, 1)
			put(1 - i)
			return true
		}
	}
	if r.picture = m.freePicture(); r.picture == nil {
		return false
	}
	if r.picture.planes == nil {
		for _, plane := range r.outputs[0].planes {
			plane.Data = make([]byte, len(plane.Data))
			r.picture.planes = append(r.picture.planes, plane)
		}
	}
	put(0)
	put(1)
	return true
}
