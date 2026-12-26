// Colors on a lattice, and the selection of the colors for a palette
// Copyright (c) 2026 Michael Niedermayer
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

// Ported to Go from libavfilter/vf_latticepal.c in FFmpeg 9.1.

package picture

import "math"

// latticeSteps has the indexes of the components on a color lattice. The indexes of one color have an even sum. Thus the
// colors are the points of a lattice with dense packing.
type latticeSteps [4]uint8

// latticeRounding is the nearest index for a value of a component.
type latticeRounding struct {
	distance float32 // The distance to the index.
	index    uint8
	other    uint8 // The next index on the other side of the value.
}

// lattice converts colors to the points of a lattice.
type lattice struct {
	components int // The value 3 is for red, green and blue. The value 4 also includes alpha.
	size       int // The number of indexes for each component.
	gap        int // The smallest difference between the values of two indexes.
	values     [256]uint8
	roundings  [257]latticeRounding // The last element is for the values that are larger than 255.
}

// newLattice makes a lattice.
//
// Parameters:
//   - density: the number of steps between the smallest and the largest value of a component.
//   - components: the number of components.
func newLattice(density, components int) lattice {
	l := lattice{components: components, size: density + 1, gap: 255}
	scale := float32(density) / 255
	for i := range l.size {
		l.values[i] = uint8(math.RoundToEven(float64(float32(i) * 255 / float32(density))))
		if i > 0 {
			l.gap = min(l.gap, int(l.values[i]-l.values[i-1]))
		}
	}
	for v := range l.roundings {
		position := min(float32(v)*scale, float32(density))
		index := math.RoundToEven(float64(position))
		other := index + 1
		if position < float32(index) && index > 0 || int(index) == density {
			other = index - 1
		}
		distance := float32(math.Abs(float64(position - float32(index))))
		l.roundings[v] = latticeRounding{distance, uint8(index), uint8(other)}
	}
	return l
}

// quantize returns the nearest point of the lattice. It finds the nearest index for each component. If the sum of the
// indexes is odd, it changes the index with the largest distance.
//
// Parameters:
//   - color: the color. The components can be out of the range from 0 to 255.
func (l *lattice) quantize(color *[4]int32) (point latticeSteps) {
	worst, r := 0, l.rounding(color[0])
	point[0] = r.index
	sum, most, other := r.index, r.distance, r.other
	for i := 1; i < l.components; i++ {
		r := l.rounding(color[i])
		point[i] = r.index
		sum += r.index
		if r.distance > most {
			worst, most, other = i, r.distance, r.other
		}
	}
	if sum&1 != 0 {
		point[worst&3] = other
	}
	return point
}

// rounding returns the nearest index for a component.
//
// Parameters:
//   - v: the value. It can be out of the range from 0 to 255.
func (l *lattice) rounding(v int32) *latticeRounding { return &l.roundings[min(max(v, 0), 256)] }

// cell returns the number of a point.
//
// Parameters:
//   - point: the point.
func (l *lattice) cell(point latticeSteps) int {
	cell := (int(point[0])*l.size+int(point[1]))*l.size + int(point[2])
	if l.components == 4 {
		cell = cell*l.size + int(point[3])
	}
	return cell
}

// color returns the red, green, blue and alpha of a point.
//
// Parameters:
//   - point: the point.
func (l *lattice) color(point latticeSteps) [4]uint8 {
	color := [4]uint8{l.values[point[0]], l.values[point[1]], l.values[point[2]], 255}
	if l.components == 4 {
		color[3] = l.values[point[3]]
	}
	return color
}

// latticeColor is a color of the current picture.
type latticeColor struct {
	color    [4]uint8
	point    latticeSteps
	cell     int
	live     bool  // The palette still has the color.
	place    int   // The position in the list of live colors.
	count    int64 // The number of pixels. It includes the pixels of the removed colors that this color replaces.
	nearest  int   // The live color with the smallest distance.
	distance int   // The square of the distance to it.
	slot     uint8 // The index in the palette.
}

// colorPoints are the colors of a picture. A table finds the color for each point of the lattice.
type colorPoints struct {
	lattice
	cells   []int32 // The index of the color for each point plus one, or zero. It is negative for a replacement color.
	colors  []latticeColor
	live    []int // The indexes of the live colors during the reduction.
	touched []int // The cells of points that are not colors of the picture.
}

// newColorPoints makes an empty set of colors.
//
// Parameters:
//   - density: the number of steps between the smallest and the largest value of a component.
//   - components: the number of components.
func newColorPoints(density, components int) colorPoints {
	c := colorPoints{lattice: newLattice(density, components)}
	cells := 1
	for range components {
		cells *= c.size
	}
	c.cells = make([]int32, cells)
	return c
}

// clear removes all colors.
func (c *colorPoints) clear() {
	for i := range c.colors {
		c.cells[c.colors[i].cell] = 0
	}
	for _, cell := range c.touched {
		c.cells[cell] = 0
	}
	c.colors, c.touched = c.colors[:0], c.touched[:0]
}

// add counts one pixel, and it returns the index of its color.
//
// Parameters:
//   - point: the color of the pixel.
func (c *colorPoints) add(point latticeSteps) int {
	cell := c.cell(point)
	if c.cells[cell] == 0 {
		c.colors = append(c.colors, latticeColor{color: c.color(point), point: point, cell: cell, live: true})
		c.cells[cell] = int32(len(c.colors))
	}
	i := int(c.cells[cell]) - 1
	c.colors[i].count++
	return i
}

// resolve returns the index of the live color that is the nearest to a point. The table keeps the result.
//
// Parameters:
//   - point: the point.
func (c *colorPoints) resolve(point latticeSteps) int {
	cell := c.cell(point)
	known := int(c.cells[cell])
	if known < 0 {
		known = -known
	}
	if known > 0 && c.colors[known-1].live {
		return known - 1
	}
	if known == 0 {
		c.touched = append(c.touched, cell)
	}
	nearest, _ := c.findNearest(point, -1)
	c.cells[cell] = int32(-nearest - 1)
	return nearest
}

// squaredDistance returns the square of the distance between two colors.
//
// Parameters:
//   - a, b: the colors.
func squaredDistance(a, b [4]uint8) int {
	d0, d1, d2, d3 := int(a[0])-int(b[0]), int(a[1])-int(b[1]), int(a[2])-int(b[2]), int(a[3])-int(b[3])
	return d0*d0 + d1*d1 + d2*d2 + d3*d3
}

// findNearest returns the index of the nearest live color, and the square of its distance.
//
// Parameters:
//   - point: the point.
//   - self: the index of a color that the function ignores, or -1.
func (c *colorPoints) findNearest(point latticeSteps, self int) (nearest, distance int) {
	color := c.color(point)
	if len(c.live) > 1024 {
		s := latticeSearch{colorPoints: c, center: point, color: color, self: self, best: -1, distance: math.MaxInt}
		return s.run()
	}
	nearest, distance = -1, math.MaxInt
	for _, i := range c.live {
		if d := squaredDistance(c.colors[i].color, color); d < distance && i != self {
			nearest, distance = i, d
		}
	}
	return nearest, distance
}

// latticeSearch finds the nearest live color around a point. It looks at the points on the surface of a cube, which gets
// larger. This is fast if there are many colors.
type latticeSearch struct {
	*colorPoints
	center         latticeSteps
	color          [4]uint8
	self           int
	radius         int
	best, distance int
}

// run does the search, and returns the index of the color and the square of its distance.
func (s *latticeSearch) run() (nearest, distance int) {
	for s.radius = 1; s.radius < s.size; s.radius++ {
		// The colors that are farther away cannot be nearer than this.
		if least := s.radius * s.gap; s.best >= 0 && least*least > s.distance {
			break
		}
		s.visit(0, 0, 0, false)
	}
	return s.best, s.distance
}

// visit looks at the points of the surface for one component, and for the components after it.
//
// Parameters:
//   - axis: the index of the component.
//   - cell: the number of the point for the components before this one.
//   - sum: the sum of the indexes before this one.
//   - surface: a component before this one has the maximum distance. Then all the points are on the surface.
func (s *latticeSearch) visit(axis, cell, sum int, surface bool) {
	center := int(s.center[axis])
	first, last := center-s.radius, center+s.radius
	cell *= s.size
	if axis < s.components-1 {
		for i := max(first, 0); i <= min(last, s.size-1); i++ {
			s.visit(axis+1, cell+i, sum+i, surface || i == first || i == last)
		}
		return
	}
	// Only the points with an even sum are on the lattice.
	step := 2 * s.radius
	if surface {
		step = 2
		first += (first + sum) & 1
	} else if (first+sum)&1 != 0 {
		return
	}
	for ; first < 0; first += step {
	}
	for i := first; i <= min(last, s.size-1); i += step {
		found := int(s.cells[cell+i]) - 1
		if found < 0 || found == s.self {
			continue
		}
		if color := &s.colors[found]; color.live {
			if d := squaredDistance(color.color, s.color); d < s.distance {
				s.best, s.distance = found, d
			}
		}
	}
}

// reduce removes colors until the number of live colors is correct. It always removes the color with the smallest cost.
// The cost is the number of pixels multiplied by the square of the distance to the nearest color, which gets the pixels.
//
// The cost of a color can only become larger. Thus the function calculates it again only for the first color of the
// queue.
//
// Parameters:
//   - target: the number of colors.
func (c *colorPoints) reduce(target int) {
	c.live = c.live[:0]
	for i := range c.colors {
		if color := &c.colors[i]; color.live {
			color.place = len(c.live)
			c.live = append(c.live, i)
		}
	}
	var queue colorQueue
	for _, i := range c.live {
		color := &c.colors[i]
		color.nearest, color.distance = c.findNearest(color.point, i)
		queue.push(colorCost{color.cost(), i})
	}
	for len(c.live) > target {
		first := queue.pop()
		color := &c.colors[first.color]
		if !c.colors[color.nearest].live {
			color.nearest, color.distance = c.findNearest(color.point, first.color)
		}
		if cost := color.cost(); cost != first.cost {
			queue.push(colorCost{cost, first.color})
			continue
		}
		color.live = false
		c.colors[color.nearest].count += color.count
		// The last live color replaces the removed one in the list.
		last := c.live[len(c.live)-1]
		c.live[color.place], c.colors[last].place = last, color.place
		c.live = c.live[:len(c.live)-1]
	}
}

// cost returns the error that the removal of the color causes.
func (c *latticeColor) cost() int64 { return c.count * int64(c.distance) }

// colorCost is a color in the queue for the removal.
type colorCost struct {
	cost  int64
	color int
}

// colorQueue is a binary heap. The first element has the smallest cost. The package container/heap gives a different
// order for equal costs.
type colorQueue []colorCost

// push adds a color.
//
// Parameters:
//   - c: the color and its cost.
func (q *colorQueue) push(c colorCost) {
	*q = append(*q, c)
	heap, i := *q, len(*q)-1
	for ; i > 0 && heap[(i-1)/2].cost > c.cost; i = (i - 1) / 2 {
		heap[i] = heap[(i-1)/2]
	}
	heap[i] = c
}

// pop removes the color with the smallest cost and returns it.
func (q *colorQueue) pop() colorCost {
	heap := *q
	first, last := heap[0], heap[len(heap)-1]
	heap = heap[:len(heap)-1]
	*q = heap
	if len(heap) == 0 {
		return first
	}
	i := 0
	for {
		child := 2*i + 1
		if child+1 < len(heap) && heap[child+1].cost < heap[child].cost {
			child++
		}
		if child >= len(heap) || heap[child].cost >= last.cost {
			break
		}
		heap[i] = heap[child]
		i = child
	}
	heap[i] = last
	return first
}
