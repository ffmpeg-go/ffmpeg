// dav1d, the steps of the inverse transforms for vectors
// Copyright © 2018-2019, VideoLAN and dav1d authors
// Copyright © 2018-2019, Two Orioles, LLC
// The file COPYING has the licence.

//go:build goexperiment.simd && (amd64 || arm64)

package dav1d

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// The vector code does each cosine or sine transform as a list of simple operations. Each operation uses two slots. A slot has one
// value for each column of the block. Thus one function does the transforms of all sizes, and does many columns at the same time.
//
// The operations are the same as in transform.go, but a rotation always removes 12 bits.

// rotation replaces the values x and y in two slots with (x*factors[0][0] + y*factors[0][1] + 2048) >> 12 and the same with
// factors[1].
type rotation struct {
	x, y    uint8 // The slots.
	factors [2]int32
}

// butterfly replaces the values x and y in two slots with their sum and their difference. It limits the results.
type butterfly struct{ x, y uint8 }

// stage is a part of a transform. The operations of a list are independent.
type stage struct {
	rotations   []rotation // These are first.
	butterflies []butterfly
}

// network is a transform.
type network struct {
	size    int
	inputs  [64]uint8 // The slot for each input.
	outputs [64]uint8 // The slot that contains each output.
	negated []uint8   // The slots that need a change of the sign at the end.
	stages  []stage
}

// networkLevels is the number of networks for a transform. Network i is for an input with values only in the first size>>i elements.
const networkLevels = 4

// networks has the networks for the logarithm of the size less 2, for cosine and sine transforms.
var networks = func() (networks [squareSizes][2][networkLevels]*network) {
	for level := range networks {
		size := 4 << level
		for i := range networkLevels {
			networks[level][cosine][i] = newCosineNetwork(size).without(size >> i)
			if size == 8 || size == 16 {
				networks[level][sine][i] = newSineNetwork(size).without(size >> i)
			}
		}
	}
	return networks
}()

// turn returns the cosine and the sine of a part of a right angle, multiplied by 4096.
//
// Parameters:
//   - part, parts: the angle is part/parts of 90 degrees.
func turn(part, parts int) (c, s int16) {
	sine, cosine := math.Sincos(float64(part) / float64(parts) * (math.Pi / 2))
	return int16(math.Round(4096 * cosine)), int16(math.Round(4096 * sine))
}

// newRotation makes an operation.
//
// Parameters:
//   - x, y: the slots.
//   - xx, xy: the factors of x and y for the new x.
//   - yx, yy: the factors of x and y for the new y.
func newRotation(x, y int, xx, xy, yx, yy int16) rotation {
	return rotation{uint8(x), uint8(y), [2]int32{pixels.JoinFactors(xx, xy), pixels.JoinFactors(yx, yy)}}
}

// newCosineNetwork makes the inverse cosine transform. A transform with n values contains the transform with n/2 values, which uses
// the inputs with even numbers. The slots from n/2 to n are for the other inputs.
//
// Parameters:
//   - size: the number of values.
func newCosineNetwork(size int) *network {
	n := &network{size: size}
	for i := range size {
		n.inputs[bits.Reverse8(uint8(i))>>(8-bits.Len(uint(size-1)))] = uint8(i)
		n.outputs[i] = uint8(i)
	}
	half, _ := turn(1, 2)
	n.stages = []stage{{rotations: []rotation{newRotation(0, 1, half, half, half, -half)}}}
	for all := 4; all <= size; all *= 2 {
		n.addOdd(all)
	}
	return n
}

// addOdd adds the operations that make a transform with two times the number of values.
//
// Parameters:
//   - size: the new number of values.
func (n *network) addOdd(size int) {
	middle := size / 2
	mirror := func(x int) int { return middle + size - 1 - x } // The position from the other end of the new slots.
	var next stage
	for x := middle; x < middle+size/4; x++ {
		input := int(bits.Reverse8(uint8(x)) >> (8 - bits.Len(uint(size-1))))
		c, s := turn(input, size)
		next.rotations = append(next.rotations, newRotation(x, mirror(x), s, -c, c, s))
	}
	for group := 2; group <= size/4; group *= 2 {
		for start := middle; start < size; start += 2 * group {
			for i := range group / 2 {
				next.butterflies = append(next.butterflies, butterfly{uint8(start + i), uint8(start + group - 1 - i)},
					butterfly{uint8(start + 2*group - 1 - i), uint8(start + group + i)})
			}
		}
		n.stages, next = append(n.stages, next), stage{}
		groups := size / 8 / group // The number of angles. If it is zero, the only angle is 45 degrees.
		for x := middle; x < middle+size/4; x++ {
			number, position := (x-middle)/(2*group), (x-middle)%(2*group)
			if position < group/2 || position >= group*3/2 {
				continue
			}
			c, s := turn(1, 2)
			if groups > 0 {
				c, s = turn(1+4*int(bits.Reverse8(uint8(number))>>(9-bits.Len(uint(groups)))), 4*groups)
			}
			if position < group {
				next.rotations = append(next.rotations, newRotation(x, mirror(x), -c, s, s, c))
			} else {
				next.rotations = append(next.rotations, newRotation(x, mirror(x), -s, -c, -c, s))
			}
		}
	}
	for i := range middle {
		next.butterflies = append(next.butterflies, butterfly{uint8(i), uint8(size - 1 - i)})
	}
	n.stages = append(n.stages, next)
}

// newSineNetwork makes the inverse asymmetric sine transform.
//
// Parameters:
//   - size: the number of values, 8 or 16.
func newSineNetwork(size int) *network {
	n := &network{size: size}
	var next stage
	for i := 0; i < size; i += 2 {
		n.inputs[size-1-i], n.inputs[i] = uint8(i), uint8(i+1)
		c, s := turn(2*i+1, 2*size)
		next.rotations = append(next.rotations, newRotation(i, i+1, c, s, s, -c))
	}
	for half := size / 2; half >= 2; half /= 2 {
		for start := 0; start < size; start += 2 * half {
			for i := range half {
				next.butterflies = append(next.butterflies, butterfly{uint8(start + i), uint8(start + half + i)})
			}
		}
		n.stages, next = append(n.stages, next), stage{}
		for start := half; start < size; start += 2 * half {
			for i := 0; i < half; i += 2 {
				c, s := turn(1+2*i%half, half)
				x := start + i
				if i < half/2 || half == 2 {
					next.rotations = append(next.rotations, newRotation(x, x+1, c, s, s, -c))
				} else {
					next.rotations = append(next.rotations, newRotation(x, x+1, -s, c, c, s))
				}
			}
		}
	}
	n.stages = append(n.stages, next)
	if size == 8 {
		copy(n.outputs[:], []uint8{0, 4, 6, 2, 3, 7, 5, 1})
		n.negated = []uint8{1, 2, 4, 7}
	} else {
		copy(n.outputs[:], []uint8{0, 8, 12, 4, 6, 14, 10, 2, 3, 11, 15, 7, 5, 13, 9, 1})
		n.negated = []uint8{1, 2, 4, 7, 8, 11, 13, 14}
	}
	return n
}

// without removes the operations that have no effect because some inputs are zero.
//
// Parameters:
//   - used: the number of inputs that can have values. The other ones are zero.
func (n *network) without(used int) *network {
	result, isUsed := *n, [64]bool{}
	for i := range used {
		isUsed[n.inputs[i]] = true
	}
	result.stages = make([]stage, len(n.stages))
	// keep tells if an operation has an effect. After the operation, its slots have values.
	keep := func(x, y uint8) bool {
		has := isUsed[x] || isUsed[y]
		isUsed[x], isUsed[y] = has, has
		return has
	}
	for i, s := range n.stages {
		for _, r := range s.rotations {
			if keep(r.x, r.y) {
				result.stages[i].rotations = append(result.stages[i].rotations, r)
			}
		}
		for _, b := range s.butterflies {
			if keep(b.x, b.y) {
				result.stages[i].butterflies = append(result.stages[i].butterflies, b)
			}
		}
	}
	return &result
}
