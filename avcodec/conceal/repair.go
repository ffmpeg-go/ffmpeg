// Repair of damaged pictures
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/error_resilience.c in FFmpeg 9.1.

package conceal

// Vector is a motion vector.
type Vector struct{ X, Y int }

// add returns the sum of two vectors.
//
// Parameters:
//   - w: the other vector.
func (v Vector) add(w Vector) Vector { return Vector{v.X + w.X, v.Y + w.Y} }

// Codec gives access to the data of the current picture in the decoder. The number of a macroblock is its position from the
// top left, row after row.
type Codec interface {
	// IsIntra tells if a macroblock uses no other picture.
	IsIntra(mb int) bool
	// SetType changes the type of a damaged macroblock. A macroblock with motion uses one vector and the previous picture.
	SetType(mb int, intra bool)
	// Motion returns the vector and the reference of a quarter of a macroblock. The reference is negative if the quarter has
	// no vector.
	Motion(mb, quarter int) (Vector, int)
	// CopyMotion copies the vector and the reference of the first quarter of a macroblock from the previous picture. The
	// other quarters do not change, as in FFmpeg.
	CopyMotion(mb int)
	// SetMotion stores the vector and the reference of a macroblock.
	SetMotion(mb int, v Vector, reference int)
	// Predict makes the samples of a macroblock from a reference.
	// In a bidirectional picture, the codec can use better vectors.
	Predict(mb int, v Vector, reference int)
}

// PartCodec is a [Codec] in which a part of a macroblock can be damaged.
type PartCodec interface {
	Codec
	// PredictCorrect makes the samples of a macroblock from the previous picture with the vectors in the stream.
	PredictCorrect(mb int)
	// Mean returns the mean value of a block in the stream, with three more bits. The number of the block is its position in the
	// plane from the top left.
	Mean(plane, block int) int32
}

// TryCodec is a [Codec] in which the prediction of a macroblock also uses the stored vectors.
type TryCodec interface {
	Codec
	// TryMotion stores a vector for the first quarter of a macroblock before a test of the vector.
	TryMotion(mb int, v Vector)
}

// Sample is the type of the samples.
type Sample interface{ ~uint8 | ~uint16 }

// Plane is one plane of a picture.
type Plane[P Sample] struct {
	Pix    []P
	Stride int
	// Columns and Rows are the numbers of blocks with 8x8 samples in a macroblock, one or two.
	Columns, Rows int
}

// blockSize is the width and the height of a block in samples.
const blockSize = 8

// Picture is a picture with damaged macroblocks.
type Picture[P Sample] struct {
	Planes []Plane[P] // The first plane is luma. The other planes are chroma, if they exist.
	Most   int        // The largest value of a sample.
	Intra  bool       // The complete picture uses no other picture.
	// Bidirectional shows that the picture also uses subsequent pictures. The motion of the macroblocks is then not smooth.
	Bidirectional bool

	Previous    []P  // The luma of the previous picture with the same stride, or nil.
	HasNext     bool // The decoder has a subsequent picture.
	FavorMotion bool // Always use the previous picture if there is one.
}

// repairer has the data for the repair of a picture.
type repairer[P Sample] struct {
	*Status
	codec   Codec
	picture *Picture[P]
}

// Repair makes the damaged macroblocks of a picture.
//
// Parameters:
//   - status: the state of the macroblocks. The function changes it.
//   - codec: the decoder.
//   - picture: the picture.
func Repair[P Sample](status *Status, codec Codec, picture *Picture[P]) {
	r := &repairer[P]{status, codec, picture}
	status.spread()
	r.selectTypes()
	r.repeatMotion()
	if picture.Bidirectional {
		r.repeatPrevious()
	} else {
		r.guessVectors()
	}
	for i := range picture.Planes {
		r.guessMeans(i)
	}
	for i := range picture.Planes {
		r.smooth(&picture.Planes[i], false)
		r.smooth(&picture.Planes[i], true)
	}
	if status.Skipped != nil && !picture.Bidirectional {
		for mb := range status.states {
			status.Skipped[mb] = status.Skipped[mb] && !status.isDamaged(mb, Everything)
		}
	}
}

// selectTypes selects if the damaged macroblocks come from the macroblocks around them or from the previous picture.
func (r *repairer[P]) selectTypes() {
	intra := r.prefersIntra()
	noReference := r.picture.Previous == nil && !r.picture.HasNext
	for mb := range r.states {
		if r.isLost(mb) {
			r.codec.SetType(mb, intra)
		}
		if noReference && !r.codec.IsIntra(mb) {
			r.codec.SetType(mb, true)
		}
	}
}

// mostChecked is the number of macroblocks that show the type of the picture.
const mostChecked = 50

// prefersIntra tells if the macroblocks around a damaged one are a better source than the previous picture.
func (r *repairer[P]) prefersIntra() bool {
	if r.picture.Previous == nil {
		return true
	}
	if r.picture.FavorMotion {
		return false
	}
	correct := 0
	for mb := range r.states {
		if !r.isLost(mb) {
			correct++
		}
	}
	if correct < 5 {
		return false
	}
	step := max(correct/mostChecked, 1)
	score, seen := 0, 0
	for mb := range r.width * (r.height - 1) {
		if r.isLost(mb) {
			continue
		}
		if seen++; seen%step != 0 {
			continue
		}
		switch {
		case r.picture.Intra:
			score += r.compareWithPrevious(mb)
		case r.codec.IsIntra(mb):
			score++
		default:
			score--
		}
	}
	return score > 0
}

// compareWithPrevious returns a positive number if a macroblock of the previous picture is more similar to the macroblock
// below it than to the same macroblock of the current picture.
//
// Parameters:
//   - mb: the number of the macroblock.
func (r *repairer[P]) compareWithPrevious(mb int) int {
	luma := &r.picture.Planes[0]
	at := luma.start(mb%r.width*2, mb/r.width*2)
	previous := r.picture.Previous
	score := 0
	for range 16 {
		old := previous[at:][:16]
		current, below := luma.Pix[at:][:16], previous[at+16*luma.Stride:][:16]
		for x, v := range old {
			score += distance(v, current[x]) - distance(v, below[x])
		}
		at += luma.Stride
	}
	return score
}

// distance returns the difference between two samples without its sign.
//
// Parameters:
//   - a, b: the samples.
func distance[P Sample](a, b P) int { return absolute(int(a) - int(b)) }

// absolute returns a number without its sign.
//
// Parameters:
//   - v: the number.
func absolute(v int) int { return max(v, -v) }

// start returns the position of the first sample of a block.
//
// Parameters:
//   - x, y: the position in blocks.
func (p *Plane[P]) start(x, y int) int { return blockSize * (y*p.Stride + x) }
