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

// Ported to Go from libavutil/qsort.h in FFmpeg 9.1.

// Package avsort contains the sort function of FFmpeg.
//
// The function does not keep the order of equal elements, and that order can change the output of FFmpeg. Use the
// function only where equal elements are possible and their order is important. Use the package slices elsewhere.
package avsort

// Quick sorts elements. It gives equal elements the same order as the macro AV_QSORT.
//
// Parameters:
//   - s: the elements.
//   - compare: a function that returns a positive number if the first element must be after the second.
func Quick[E any](s []E, compare func(a, b E) int) {
	swap := func(i, j int) { s[i], s[j] = s[j], s[i] }
	greater := func(i, j int) bool { return compare(s[i], s[j]) > 0 }
	start, end := 0, len(s)-1
	for start < end {
		if start == end-1 {
			if greater(start, end) {
				swap(start, end)
			}
			return
		}
		// Put the median of three elements in the middle.
		middle, sorted := start+(end-start)/2, false
		switch {
		case greater(start, end) && greater(end, middle):
			swap(start, middle)
		case greater(start, end):
			swap(start, end)
		case greater(start, middle):
			swap(start, middle)
		default:
			sorted = true
		}
		if greater(middle, end) {
			swap(middle, end)
			sorted = false
		}
		if start == end-2 {
			return
		}
		pivot := end - 1
		swap(pivot, middle)
		left, right := start+1, end-2
		for left <= right {
			for left <= right && compare(s[left], s[pivot]) < 0 {
				left++
			}
			for left <= right && greater(right, pivot) {
				right--
			}
			if left <= right {
				swap(left, right)
				left++
				right--
			}
		}
		swap(pivot, left)
		if sorted && (middle == left-1 || middle == left) && ordered(s[start:end+1], compare) {
			return
		}
		// Sort the smaller part first. The loop sorts the other part.
		if end-left < left-start {
			Quick(s[left+1:end+1], compare)
			end = right
		} else {
			Quick(s[start:right+1], compare)
			start = left + 1
		}
	}
}

// ordered tells if the elements are already in the correct order.
//
// Parameters: refer to [Quick].
func ordered[E any](s []E, compare func(a, b E) int) bool {
	for i := 1; i < len(s); i++ {
		if compare(s[i-1], s[i]) > 0 {
			return false
		}
	}
	return true
}
