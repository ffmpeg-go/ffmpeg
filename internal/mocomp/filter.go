// Prediction from other pictures
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file avcodec/dav1d/COPYING has the licence.

// Package mocomp has the assembly code for the prediction from other pictures that is the same for several video codecs. It filters
// blocks of samples and calculates the average of two predictions. Programs without assembly code do not use it.
package mocomp

// Filter is an interpolation filter without the outer taps that are zero. The assembly code uses the positions of the fields.
type Filter struct {
	Taps  [8]int16 // The first 2*Pairs elements have the taps.
	Pairs int      // The number of pairs of taps: 2, 3 or 4.
	// The result of the filter is (sum + Round) >> Shift, with limits for 16 bits.
	Round int32
	Shift uint
	First int // The number of zero taps before the filter.
}

// NewFilter makes a filter. The result of the filter is (sum + round) >> shift.
//
// Parameters:
//   - taps: the taps.
//   - round, shift: the numbers for the result.
func NewFilter(taps *[8]int8, round int32, shift uint) Filter {
	f := Filter{Pairs: 4, Round: round, Shift: shift}
	switch {
	case taps[0]|taps[7]|taps[1]|taps[6] == 0:
		f.First, f.Pairs = 2, 2
	case taps[0]|taps[7] == 0:
		f.First, f.Pairs = 1, 3
	}
	for i, v := range taps[f.First : f.First+2*f.Pairs] {
		f.Taps[i] = int16(v)
	}
	return f
}
