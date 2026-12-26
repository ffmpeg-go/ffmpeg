// Trellis search for ADPCM encoders
// Copyright (c) Loren Merritt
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

// Ported to Go from libavcodec/adpcmenc.c and libavcodec/g722enc.c in FFmpeg 9.1.

package adpcm

// freezeInterval is the number of samples after which the search selects its best path.
const freezeInterval = 128

// MaxTrellis is the highest value of the option "trellis".
const MaxTrellis = 16

// A Trellis finds the codes for the samples of one channel. It keeps a number of candidates and not only the best one,
// because the best code for one sample can be bad for the samples after it. The type S is the state of a decoder.
type Trellis[S any] struct {
	// Limit is the error of the best candidate at which the search subtracts it from all candidates, to prevent an overflow.
	Limit uint32
	// ReplaceEqual permits a new candidate to replace one that has the same error.
	ReplaceEqual bool
	// Late moves the last codes, which are not part of a full interval, one position to the end. The G.722 encoder of FFmpeg
	// does this, thus the port also does it.
	Late bool

	// Number increases by one for each sample. It does not start again for a new frame.
	Number uint32

	size      int          // The largest number of candidates.
	paths     []path       // The codes that led to the candidates.
	count     int          // The number of paths.
	memory    [2][]Node[S] // The candidates for the present sample and for the one before it.
	nodes     []*Node[S]   // The candidates before the present sample. It is a heap, with the smallest error first.
	next      []*Node[S]   // The candidates after the present sample.
	attempts  int          // The number of candidates that the search accepted for the present sample.
	available []Node[S]    // The part of the memory that the present sample does not use yet.
}

// path is a code, and the position of the code for the sample before it.
type path struct {
	code     uint8
	previous int32
}

// Node is a candidate.
type Node[S any] struct {
	State S
	total uint32 // The sum of the squares of all errors.
	path  int32
}

// A Quantizer adds the candidates for one sample.
type Quantizer[S any] interface {
	// Expand calls [Trellis.Add] for the codes that are possible after a candidate.
	//
	// Parameters:
	//   - t: the search.
	//   - n: the candidate for the sample before.
	//   - sample: the sample.
	//   - wide: true if the candidate is good, and thus also the codes near the best one are useful.
	Expand(t *Trellis[S], n *Node[S], sample int, wide bool)
}

// NewTrellis makes a search.
//
// Parameters:
//   - level: the value of the option "trellis". The number of candidates is two to the power of this value.
func NewTrellis[S any](level int) *Trellis[S] {
	t := &Trellis[S]{size: 1 << level}
	t.paths = make([]path, t.size*freezeInterval)
	t.nodes, t.next = make([]*Node[S], t.size), make([]*Node[S], t.size)
	for i := range t.memory {
		t.memory[i] = make([]Node[S], t.size)
	}
	return t
}

// Run finds the codes for the samples of a frame. It returns the state after the last sample.
//
// Parameters:
//   - q: gives the possible codes.
//   - state: the state before the first sample.
//   - samples: the samples.
//   - codes: the memory for the codes.
func (t *Trellis[S]) Run(q Quantizer[S], state S, samples []int16, codes []uint8) S {
	clear(t.nodes)
	t.nodes[0], t.count = &t.memory[1][0], 0
	*t.nodes[0] = Node[S]{State: state}
	done := 0 // The number of codes that are final.
	for i, sample := range samples {
		t.available, t.attempts = t.memory[i&1], 0
		t.Number++
		clear(t.next)
		for j, n := range t.nodes {
			if n == nil {
				break
			}
			// The candidates at the end have a larger error, thus they probably do not give a good result.
			q.Expand(t, n, int(sample), j < t.size/2)
		}
		t.nodes, t.next = t.next, t.nodes
		t.reduce()
		if i+1 == done+freezeInterval {
			t.trace(codes[done:i+1], t.nodes[0].path)
			// The other candidates can have a different path. To examine this is too slow, thus remove all of them.
			done, t.count = i+1, 0
			clear(t.nodes[1:])
		}
	}
	rest := codes[done:len(samples)]
	if t.Late {
		// The first code comes from a path that is not valid any more.
		t.trace(rest, t.paths[t.nodes[0].path].previous)
	} else {
		t.trace(rest, t.nodes[0].path)
	}
	return t.nodes[0].State
}

// trace gets the codes of a path.
//
// Parameters:
//   - codes: the memory for the codes.
//   - at: the position of the last code in the paths.
func (t *Trellis[S]) trace(codes []uint8, at int32) {
	for i := len(codes) - 1; i >= 0; i-- {
		codes[i], at = t.paths[at].code, t.paths[at].previous
	}
}

// reduce subtracts the smallest error from all errors when they are large.
func (t *Trellis[S]) reduce() {
	least := t.nodes[0].total
	if least <= t.Limit {
		return
	}
	for _, n := range t.nodes {
		if n == nil {
			break
		}
		n.total -= least
	}
}

// Add adds a candidate for the present sample. The result is nil if the candidate is worse than the others. Otherwise, the
// caller must set the state of the result.
//
// Parameters:
//   - previous: the candidate for the sample before.
//   - difference: the difference between the sample and the decoded sample.
//   - code: the code.
func (t *Trellis[S]) Add(previous *Node[S], difference int, code uint8) *Node[S] {
	total := previous.total + uint32(difference*difference)
	if total < previous.total {
		return nil // This is an overflow.
	}
	at := t.attempts
	if at >= t.size {
		// Replace one of the last candidates, but not always the same one.
		at = t.size/2 + at&(t.size/2-1)
		if other := t.next[at].total; total > other || total == other && !t.ReplaceEqual {
			return nil
		}
	}
	t.attempts++
	n := t.next[at]
	if n == nil {
		n, t.available = &t.available[0], t.available[1:]
		t.next[at], n.path = n, int32(t.count)
		t.count++
	}
	n.total = total
	t.paths[n.path] = path{code, previous.path}
	for at > 0 { // Restore the order of the heap.
		parent := (at - 1) / 2
		if t.next[parent].total <= total {
			break
		}
		t.next[parent], t.next[at] = t.next[at], t.next[parent]
		at = parent
	}
	return n
}
