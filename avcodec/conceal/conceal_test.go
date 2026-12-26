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

package conceal

import "testing"

const (
	columns, rows = 8, 6 // The size of the test picture in macroblocks.
	stride        = 16 * columns
)

// macroblock is the motion of a macroblock in the test codec.
type macroblock struct {
	intra     bool
	vector    Vector
	reference int
}

// codec is a codec that has only complete samples in its vectors.
type codec struct {
	current, previous []macroblock
	pix, reference    []uint16
}

// IsIntra implements [Codec].
func (c *codec) IsIntra(mb int) bool { return c.current[mb].intra }

// SetType implements [Codec].
func (c *codec) SetType(mb int, intra bool) { c.current[mb].intra = intra }

// Motion implements [Codec].
func (c *codec) Motion(mb, _ int) (Vector, int) {
	if m := &c.current[mb]; !m.intra {
		return m.vector, m.reference
	}
	return Vector{}, -1
}

// CopyMotion implements [Codec].
func (c *codec) CopyMotion(mb int) {
	c.current[mb].vector, c.current[mb].reference = c.previous[mb].vector, c.previous[mb].reference
}

// SetMotion implements [Codec].
func (c *codec) SetMotion(mb int, v Vector, reference int) {
	c.current[mb].vector, c.current[mb].reference = v, reference
}

// Predict implements [Codec].
func (c *codec) Predict(mb int, v Vector, _ int) {
	left, top := mb%columns*16, mb/columns*16
	for i := range 256 {
		x, y := left+i%16, top+i/16
		fromX, fromY := min(max(x+v.X/4, 0), stride-1), min(max(y+v.Y/4, 0), 16*rows-1)
		c.pix[y*stride+x] = c.reference[fromY*stride+fromX]
	}
}

// texture returns a value for each position, without repetitions near it.
//
// Parameters:
//   - x, y: the position.
func texture(x, y int) uint16 { return uint16((x*x*7 + y*y*13 + x*y*3) & 0x3FF) }

// newCodec makes a picture that is the previous one with a movement. One slice contains a hole.
//
// Parameters:
//   - v: the movement.
//   - first, last: the macroblocks without data.
func newCodec(v Vector, first, last int) (*codec, *Status) {
	c := &codec{
		current: make([]macroblock, columns*rows), previous: make([]macroblock, columns*rows),
		pix: make([]uint16, stride*16*rows), reference: make([]uint16, stride*16*rows),
	}
	for i := range c.reference {
		c.reference[i] = texture(i%stride, i/stride)
	}
	for mb := range c.current {
		c.current[mb].vector, c.previous[mb].vector = v, v
		c.Predict(mb, v, 0)
	}
	for mb := first; mb <= last; mb++ {
		c.current[mb] = macroblock{intra: true}
		c.Predict(mb, Vector{160, 160}, 0)
	}
	s := &Status{}
	s.Start(columns, rows)
	s.AddSlice(0, first-1, false)
	s.AddSlice(last+1, columns*rows-1, false)
	return c, s
}

// planes returns the picture of the codec.
func (c *codec) planes() []Plane[uint16] {
	return []Plane[uint16]{{Pix: c.pix, Stride: stride, Columns: 2, Rows: 2}}
}

// TestStatus examines the search for damaged macroblocks.
func TestStatus(t *testing.T) {
	type part struct {
		first, last int
		failed      bool
	}
	for _, c := range []struct {
		name  string
		parts []part
		want  bool
	}{
		{"one slice", []part{{0, 47, false}}, false},
		{"two slices", []part{{0, 20, false}, {21, 47, false}}, false},
		{"different order", []part{{21, 47, false}, {0, 20, false}}, true}, // FFmpeg also examines these pictures.
		{"no data", nil, true},
		{"hole", []part{{0, 20, false}, {23, 47, false}}, true},
		{"error", []part{{0, 20, true}, {21, 47, false}}, true},
	} {
		var s Status
		s.Start(columns, rows)
		for _, p := range c.parts {
			s.AddSlice(p.first, p.last, p.failed)
		}
		if got := s.Damaged(); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// TestMotion repairs a picture with a constant movement. The macroblocks around the hole have the correct vector.
func TestMotion(t *testing.T) {
	for _, bidirectional := range []bool{false, true} {
		const first, last = 18, 21
		v := Vector{8, 0} // Refer to [repairer.smooth] for the reason why the picture does not move down.
		if bidirectional {
			v = Vector{} // The function copies the previous picture and does not search for vectors.
		}
		c, s := newCodec(v, first, last)
		want := newWhole(v)
		Repair(s, c, &Picture[uint16]{Planes: c.planes(), Most: 0x3FF, Previous: c.reference, Bidirectional: bidirectional})
		for i, got := range c.pix {
			if got != want[i] {
				t.Fatalf("bidirectional %v: the sample %d,%d is %d, want %d", bidirectional, i%stride, i/stride, got, want[i])
			}
		}
	}
}

// newWhole returns the samples of a picture without a hole.
//
// Parameters:
//   - v: the movement.
func newWhole(v Vector) []uint16 {
	c, _ := newCodec(v, 1, 0)
	return c.pix
}

// TestMeans repairs a picture that has no previous picture. The samples change slowly, thus the result must be similar.
func TestMeans(t *testing.T) {
	c, s := newCodec(Vector{}, 18, 21)
	want := func(i int) int { return 100 + 2*(i%stride) + i/stride }
	for i := range c.pix {
		if c.pix[i] = uint16(want(i)); i/stride/16*columns+i%stride/16 >= 18 && i/stride/16*columns+i%stride/16 <= 21 {
			c.pix[i] = 0
		}
	}
	Repair(s, c, &Picture[uint16]{Planes: c.planes(), Most: 0x3FF, Intra: true})
	for i, got := range c.pix {
		if difference := absolute(int(got) - want(i)); difference > 24 {
			t.Fatalf("the sample %d,%d is %d, want %d", i%stride, i/stride, got, want(i))
		}
	}
}
