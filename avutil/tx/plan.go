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

// Ported to Go from libavutil/tx.c and libavutil/tx_priv.h in FFmpeg 9.1.

package tx

import (
	"cmp"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/avsort"
)

// direction tells how to use a lookup table.
type direction int

const (
	anyDirection direction = iota
	gather                 // dst[i] = src[table[i]]
	scatter                // dst[table[i]] = src[i]
)

const (
	anyFactor = -1 // A codelet accepts each remaining factor of the length.
	unlimited = -1 // A codelet accepts each length.
)

// These are the priorities of the codelets.
const (
	basePriority = 0
	minPriority  = -131072
	maxPriority  = 32768
)

// codelet is a function that calculates one type of transform for a set of lengths.
type codelet[T Sample] struct {
	kind       Kind
	flags      Flags
	factors    []int // The factors of the length. The largest factor is the first.
	needed     int   // The number of factors that a length must have.
	minN, maxN int   // The limits of the length.
	priority   int

	// init prepares a context. It can be nil.
	init func(s *context[T], request *request) error
	// complex calculates a transform of complex numbers. Only one of complex and real exists, except in the codelet
	// for the length 1. Refer to [Transform.Complex].
	complex func(s *context[T], dst, src []Complex[T], stride int)
	// real calculates a transform of real numbers. Refer to [Transform.Real].
	real func(s *context[T], dst, src []T, stride int)
}

// request contains the parameters for the init function of a codelet.
type request struct {
	flags     Flags
	direction direction // The direction that the caller needs for the lookup table.
	n         int
	inverse   bool
	scale     float64
}

// context is a codelet with its tables. It can have other contexts for the parts of the transform.
type context[T Sample] struct {
	n         int
	inverse   bool
	codelet   *codelet[T]
	flags     Flags
	lookup    []int32
	direction direction
	exp       []Complex[T] // Factors, or temporary memory.
	tmp       []Complex[T] // Temporary memory.
	factors   []T          // The factors of the transforms of real numbers.
	subs      []*context[T]
	scale     float64
	small     func(dst, src []Complex[T], stride int, t *tables[T]) // The transform for the odd factor of the length.
	input     [15]Complex[T]                                        // The input of small.
	tables    *tables[T]
}

// transform calculates the transform. Refer to [Transform.Complex].
func (s *context[T]) transform(dst, src []Complex[T], stride int) {
	s.codelet.complex(s, dst, src, stride)
}

// transformReal calculates the transform. Refer to [Transform.Real].
func (s *context[T]) transformReal(dst, src []T, stride int) { s.codelet.real(s, dst, src, stride) }

// oneNumber is the codelet for the length 1, which copies the number.
func oneNumber[T Sample]() *codelet[T] {
	return &codelet[T]{
		kind: anyKind, flags: outOfPlace | InPlace, factors: []int{anyFactor}, minN: 1, maxN: 1, priority: maxPriority,
		init:    func(_ *context[T], r *request) error { return nil },
		complex: func(_ *context[T], dst, src []Complex[T], _ int) { dst[0] = src[0] },
		real:    func(_ *context[T], dst, src []T, _ int) { dst[0] = src[0] },
	}
}

// supports tells if a codelet can calculate a transform in one direction.
//
// Parameters:
//   - kind: the type of the transform.
//   - inverse: true for the inverse transform.
func (c *codelet[T]) supports(kind Kind, inverse bool) bool {
	if c.kind != anyKind && c.kind != kind {
		return false
	}
	if inverse {
		return c.flags&(forwardOnly|RealToReal|RealToImaginary) == 0
	}
	return c.flags&(inverseOnly|FullInverse) == 0
}

// order returns the priority of a codelet for a length. The planner tries the codelet with the highest value first.
//
// Parameters:
//   - n: the length.
func (c *codelet[T]) order(n int) int {
	priority := c.priority
	if n == c.minN && n == c.maxN {
		priority += 64 // A function for only one length is usually faster.
	}
	if c.flags&(forwardOnly|inverseOnly) != 0 {
		priority += 64
	}
	return priority + 16*max(0, slices.Max(c.factors))
}

// covers tells if the factors of a codelet are sufficient for a length.
//
// Parameters:
//   - n: the length.
func (c *codelet[T]) covers(n int) bool {
	matches, all := 0, false
	for _, factor := range c.factors {
		if factor == anyFactor {
			all = true
			matches++
			continue
		}
		if n <= 1 {
			break
		}
		if n%factor == 0 {
			for n%factor == 0 {
				n /= factor
			}
			matches++
		}
	}
	return c.needed <= matches && (all || n == 1)
}

// addSub finds the best codelet for a transform and adds its context to the parts of s.
//
// Parameters:
//   - kind: the type of the transform.
//   - flags: the options.
//   - want: the necessary direction of the lookup table, or anyDirection.
//   - n: the length.
//   - inverse: true for the inverse transform.
//   - scale: the factor for the output.
func (s *context[T]) addSub(kind Kind, flags Flags, want direction, n int, inverse bool, scale float64) error {
	// A codelet must have the same value as the request for these flags.
	const exact = FullInverse | RealToReal | RealToImaginary | preshuffle
	required := flags
	if required&(InPlace|outOfPlace) == InPlace|outOfPlace {
		required &^= InPlace | outOfPlace
	}
	var matches []*codelet[T]
	for _, c := range tablesOf[T]().codelets {
		if c.supports(kind, inverse) && required&c.flags == required && c.flags&exact == required&exact &&
			n >= c.minN && (c.maxN == unlimited || n <= c.maxN) && c.covers(n) {
			matches = append(matches, c)
		}
	}
	avsort.Quick(matches, func(a, b *codelet[T]) int { return cmp.Compare(b.order(n), a.order(n)) })
	err := error(avutil.ErrUnsupported)
	for _, c := range matches {
		sub := &context[T]{n: n, inverse: inverse, codelet: c, flags: c.flags | flags, scale: scale, tables: tablesOf[T]()}
		if c.kind == anyKind && (kind == MDCT || kind == RDFT) {
			err = avutil.ErrUnsupported // The input and the output have different lengths.
			continue
		}
		if c.init != nil {
			if err = c.init(sub, &request{flags, want, n, inverse, scale}); err != nil {
				continue
			}
		}
		if want != anyDirection && sub.direction == anyDirection {
			sub.lookup = identity(n)
		} else if want != anyDirection && want != sub.direction {
			sub.lookup = invert(sub.lookup)
		}
		s.subs = append(s.subs, sub)
		return nil
	}
	return err
}

// identity returns a lookup table that does not change the order.
//
// Parameters:
//   - n: the length of the table.
func identity(n int) []int32 {
	table := make([]int32, n)
	for i := range table {
		table[i] = int32(i)
	}
	return table
}

// invert returns the lookup table for the opposite direction.
//
// Parameters:
//   - table: the table.
func invert(table []int32) []int32 {
	result := make([]int32, len(table))
	for i, v := range table {
		result[v] = int32(i)
	}
	return result
}

// decompose divides a length into two factors that have no common divisor. It returns a list with one factor of each
// possible pair. The best pair is the first.
//
// Parameters:
//   - kind: the type of the transform.
//   - n: the length.
//   - inverse: true for the inverse transform.
func decompose[T Sample](kind Kind, n int, inverse bool) []int {
	type pair struct {
		product, rest, priority int
		codelet                 *codelet[T]
	}
	var pairs []pair
	for _, c := range tablesOf[T]().codelets {
		if !c.supports(kind, inverse) {
			continue
		}
		rest, product, found := n, 1, 0
		for _, factor := range c.factors {
			if rest == 1 {
				break
			}
			if factor == anyFactor {
				found++
				product *= rest
			} else if rest%factor == 0 {
				found++
				for rest%factor == 0 {
					rest /= factor
					product *= factor
				}
			}
		}
		if found < c.needed || product == n || gcd(product, rest) != 1 || product < c.minN ||
			(c.maxN != unlimited && product > c.maxN) {
			continue
		}
		priority := c.order(product) * product
		if i := slices.IndexFunc(pairs, func(p pair) bool { return p.product == product }); i >= 0 {
			pairs[i].priority = max(pairs[i].priority, priority)
		} else {
			pairs = append(pairs, pair{product, rest, priority, c})
		}
	}
	avsort.Quick(pairs, func(a, b pair) int { return cmp.Compare(b.priority, a.priority) })
	result := make([]int, len(pairs))
	for i, p := range pairs {
		result[i] = p.product
		if p.codelet.needed > 1 {
			result[i] = p.rest
		}
	}
	return result
}

// gcd returns the greatest common divisor.
//
// Parameters:
//   - a, b: the numbers.
func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// modularInverse returns the number x for which n*x is 1 modulo m.
//
// Parameters:
//   - n, m: two numbers without a common divisor.
func modularInverse(n, m int) int {
	n %= m
	for x := 1; x < m; x++ {
		if n*x%m == 1 {
			return x
		}
	}
	return 0
}

// setDefaultLookup makes a table that does not change the order. For an inverse transform, the table reverses the order
// of all numbers after the first, because this changes the direction of a forward transform.
func (s *context[T]) setDefaultLookup() {
	s.lookup = identity(s.n)
	if s.inverse {
		slices.Reverse(s.lookup[1:])
	}
	s.direction = gather
}

// setInputLookup makes the table for the input of a transform with two factors.
//
// Parameters:
//   - want: the direction of the table.
//   - a, b: the factors. Their product is the length of the transform.
func (s *context[T]) setInputLookup(want direction, a, b int) {
	n := a * b
	s.lookup = make([]int32, n)
	for j := range b {
		for i := range a {
			at, value := j*a+i, (j*a+i*b)%n
			if s.inverse || want == scatter {
				at, value = value, at
			}
			s.lookup[at] = int32(value)
		}
	}
	if s.inverse {
		slices.Reverse(s.lookup[1:])
	}
	s.setDirection(want)
}

// setDirection sets the direction of the lookup table.
//
// Parameters:
//   - want: the direction. The function changes anyDirection to gather.
func (s *context[T]) setDirection(want direction) {
	if s.direction = want; want == anyDirection {
		s.direction = gather
	}
}

// setCompoundLookup makes two tables for a transform with two factors: for the input, and then for the output.
//
// Parameters:
//   - want: the direction of the first table.
//   - inverse: true to reverse the order of the input of each transform with the length n.
//   - n, m: the factors.
func (s *context[T]) setCompoundLookup(want direction, inverse bool, n, m int) error {
	if gcd(n, m) != 1 {
		return avutil.ErrUnsupported
	}
	length := n * m
	s.lookup = make([]int32, 2*length)
	input, output := s.lookup[:length], s.lookup[length:]
	p, q := m*modularInverse(m, n), n*modularInverse(n, m)
	for j := range m {
		for i := range n {
			at, value := j*n+i, (i*m+j*n)%length
			if want == scatter {
				at, value = value, at
			}
			input[at] = int32(value)
			output[(i*p+j*q)%length] = int32(i*m + j)
		}
	}
	if inverse {
		for i := range m {
			slices.Reverse(input[i*n+1:][:n-1])
		}
	}
	s.setDirection(want)
	return nil
}

// splitRadix returns the position of a number in the input of a split-radix transform.
//
// Parameters:
//   - i: the index.
//   - n: the length, which is a power of two.
//   - inverse: true for the inverse transform.
func splitRadix(i, n int, inverse bool) int {
	n >>= 1
	if n <= 1 {
		return i & 1
	}
	if i&n == 0 {
		return splitRadix(i, n, inverse) * 2
	}
	n >>= 1
	if (i&n == 0) != inverse {
		return splitRadix(i, n, inverse)*4 - 1
	}
	return splitRadix(i, n, inverse)*4 + 1
}

// setSplitRadixLookup makes the table for a split-radix transform.
//
// Parameters:
//   - want: the direction of the table.
func (s *context[T]) setSplitRadixLookup(want direction) {
	s.lookup = make([]int32, s.n)
	for i := range s.lookup {
		s.lookup[i] = int32(-splitRadix(i, s.n, s.inverse) & (s.n - 1))
	}
	if want == scatter {
		s.lookup = invert(s.lookup)
	}
	s.setDirection(want)
}

// setCycles finds the cycles in the lookup table of the first part. The new table of s contains one index of each
// cycle, and then 0. With it, a function can change the order of numbers without more memory.
func (s *context[T]) setCycles() {
	table := s.subs[0].lookup
	seen := make([]bool, len(table))
	s.lookup = nil
	for first := 1; first < len(table); first++ {
		if seen[first] || int(table[first]) == first {
			continue
		}
		for i := first; !seen[i]; i = int(table[i]) {
			seen[i] = true
		}
		s.lookup = append(s.lookup, int32(first))
	}
	s.lookup = append(s.lookup, 0)
}
