// Tests for the codebooks.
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

package elbg

import (
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

// makePoints returns random points near some centers. The distance of each value to its center is less than 8.
//
// Parameters:
//   - centers: the centers with three values each, one after the other.
//   - count: the number of points.
func makePoints(centers []int32, count int) []int32 {
	random, points := rand.New(rand.NewPCG(1, 2)), make([]int32, 0, 3*count)
	for range count {
		center := centers[3*random.IntN(len(centers)/3):][:3]
		for _, value := range center {
			points = append(points, value+random.Int32N(15)-7)
		}
	}
	return points
}

// TestFind makes sure that each group of points gets its own entry, and that each point gets the nearest entry.
func TestFind(t *testing.T) {
	centers := []int32{20, 20, 20, 200, 30, 40, 60, 220, 90, 128, 128, 240}
	random := lfg.New(5)
	for _, count := range []int{1, 3, 50, 4000} {
		points := makePoints(centers, count)
		book := New(len(centers)/3, 3, &random)
		book.Find(points, 10)
		distance := func(point, entry int) (sum int32) {
			for i, value := range points[3*point:][:3] {
				difference := value - book.Entries[3*entry+i]
				sum += difference * difference
			}
			return sum
		}
		for point, entry := range book.Nearest {
			own := distance(point, int(entry))
			if count > 100 && own > 3*16*16 {
				t.Errorf("%d points: point %d is not near its entry: %d", count, point, own)
			}
			for other := range len(centers) / 3 {
				if distance(point, other) < own {
					t.Errorf("%d points: entry %d is nearer to point %d than entry %d", count, other, point, entry)
				}
			}
		}
	}
}

// BenchmarkFind measures the time for 100000 points and 256 entries.
func BenchmarkFind(b *testing.B) {
	centers := make([]int32, 3*300)
	for i := range centers {
		centers[i] = int32(i * 7919 % 256)
	}
	points, random := makePoints(centers, 100000), lfg.New(5)
	for b.Loop() {
		New(256, 3, &random).Find(points, 1)
	}
}
