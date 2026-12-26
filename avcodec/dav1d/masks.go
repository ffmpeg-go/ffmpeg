// dav1d, masks for a mix of two predictions
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/wedge.c and src/wedge.h in dav1d 1.6.0.

package dav1d

import "sync"

// The directions of the line between the two parts of a wedge.
const (
	wedgeHorizontal = iota
	wedgeVertical
	wedge27 // The angle in degrees.
	wedge63
	wedge117
	wedge153
	wedgeDirections
)

// wedgeShape is the line between the two parts of a block. The position is in units of 1/8 of the size.
type wedgeShape struct{ direction, x, y uint8 }

// wedgeShapes has the shapes for blocks with a height that is larger than the width, smaller than the width or equal.
var wedgeShapes = [3][16]wedgeShape{
	{
		{wedge27, 4, 4}, {wedge63, 4, 4}, {wedge117, 4, 4}, {wedge153, 4, 4},
		{wedgeHorizontal, 4, 2}, {wedgeHorizontal, 4, 4}, {wedgeHorizontal, 4, 6}, {wedgeVertical, 4, 4},
		{wedge27, 4, 2}, {wedge27, 4, 6}, {wedge153, 4, 2}, {wedge153, 4, 6},
		{wedge63, 2, 4}, {wedge63, 6, 4}, {wedge117, 2, 4}, {wedge117, 6, 4},
	},
	{
		{wedge27, 4, 4}, {wedge63, 4, 4}, {wedge117, 4, 4}, {wedge153, 4, 4},
		{wedgeVertical, 2, 4}, {wedgeVertical, 4, 4}, {wedgeVertical, 6, 4}, {wedgeHorizontal, 4, 4},
		{wedge27, 4, 2}, {wedge27, 4, 6}, {wedge153, 4, 2}, {wedge153, 4, 6},
		{wedge63, 2, 4}, {wedge63, 6, 4}, {wedge117, 2, 4}, {wedge117, 6, 4},
	},
	{
		{wedge27, 4, 4}, {wedge63, 4, 4}, {wedge117, 4, 4}, {wedge153, 4, 4},
		{wedgeHorizontal, 4, 2}, {wedgeHorizontal, 4, 6}, {wedgeVertical, 2, 4}, {wedgeVertical, 6, 4},
		{wedge27, 4, 2}, {wedge27, 4, 6}, {wedge153, 4, 2}, {wedge153, 4, 6},
		{wedge63, 2, 4}, {wedge63, 6, 4}, {wedge117, 2, 4}, {wedge117, 6, 4},
	},
}

// wedgeSigns tells for each shape of a block if the first part has the smaller weights.
var wedgeSigns = map[int]uint16{
	block32x32: 0x7bfb, block32x16: 0x7beb, block32x8: 0x6beb, block16x32: 0x7beb, block16x16: 0x7bfb, block16x8: 0x7beb,
	block8x32: 0x7aeb, block8x16: 0x7beb, block8x8: 0x7bfb,
}

// blockMasks has the masks for a size of a block. The first index of the lists is the sum of smallX and smallY. The rows of a mask are
// contiguous.
type blockMasks struct {
	wedges     [3][2][16][]uint8 // The other indexes are the direction of the rounding and the shape.
	interIntra [3][4][]uint8     // The second index is the mode.
}

// masks returns the masks for each size of a block.
var masks = sync.OnceValue(func() *[blockSizes]blockMasks {
	all := new([blockSizes]blockMasks)
	squares := wedgeSquares()
	for size, signs := range wedgeSigns {
		width, height := 4*int(blockExtents[size].width), 4*int(blockExtents[size].height)
		m := &all[size]
		shapes := &wedgeShapes[2]
		if width < height {
			shapes = &wedgeShapes[0]
		} else if width > height {
			shapes = &wedgeShapes[1]
		}
		for i, shape := range shapes {
			left, top := 32-width*int(shape.x)>>3, 32-height*int(shape.y)>>3
			luma := make([]uint8, 0, width*height)
			for y := range height {
				for _, v := range squares[shape.direction][(top+y)*64+left:][:width] {
					if signs>>uint(i)&1 != 0 {
						v = 64 - v
					}
					luma = append(luma, v)
				}
			}
			for sign := range 2 {
				m.wedges[0][sign][i] = luma
				m.wedges[1][sign][i] = smallMask(luma, width, height, sign, 0)
				m.wedges[2][sign][i] = smallMask(luma, width, height, sign, 1)
			}
		}
		for small := range 3 {
			m.interIntra[small] = interIntraMasks(width>>uint(number(small > 0)), height>>uint(number(small > 1)))
		}
	}
	return all
})

// wedgeSquares makes a mask of 64x64 samples for each direction. The line goes through the middle.
func wedgeSquares() (squares [wedgeDirections][64 * 64]uint8) {
	// The weights near the line are different for rows with an even number, for rows with an odd number and for a vertical line.
	weights := [3][8]uint8{{1, 4, 11, 27, 46, 58, 62, 63}, {1, 2, 6, 18, 37, 53, 60, 63}, {0, 2, 7, 21, 43, 57, 62, 64}}
	setRow := func(direction, y, middle int, list *[8]uint8) {
		row := squares[direction][y*64:][:64]
		for x := range row {
			switch i := x - middle + 4; {
			case i >= 8:
				row[x] = 64
			case i >= 0:
				row[x] = list[i]
			}
		}
	}
	for y := range 64 {
		setRow(wedgeVertical, y, 32, &weights[2])
		setRow(wedge63, y, 48-(y+1)>>1, &weights[y&1])
	}
	for y := range 64 {
		for x := range 64 {
			squares[wedge27][x*64+y] = squares[wedge63][y*64+x]
			squares[wedgeHorizontal][x*64+y] = squares[wedgeVertical][y*64+x]
			squares[wedge117][y*64+63-x] = squares[wedge63][y*64+x]
			squares[wedge153][x*64+63-y] = squares[wedge63][y*64+x]
		}
	}
	return squares
}

// smallMask returns a mask for chroma with half of the width.
//
// Parameters:
//   - luma: the mask for luma.
//   - width, height: the size of the mask for luma.
//   - sign: the direction of the rounding.
//   - smallY: 1 if the result also has half of the height.
func smallMask(luma []uint8, width, height, sign, smallY int) []uint8 {
	mask := make([]uint8, 0, width*height>>uint(1+smallY))
	for y := 0; y < height; y += 1 + smallY {
		row := luma[y*width:]
		for x := 0; x < width; x += 2 {
			sum := int(row[x]) + int(row[x+1]) + 1
			if smallY != 0 {
				sum += int(row[width+x]) + int(row[width+x+1]) + 1
			}
			mask = append(mask, uint8((sum-sign)>>uint(1+smallY)))
		}
	}
	return mask
}

// interIntraMasks returns the weights of the prediction from adjacent samples for each mode.
//
// Parameters:
//   - width, height: the size of the block.
func interIntraMasks(width, height int) (list [4][]uint8) {
	weights := [32]uint8{60, 52, 45, 39, 34, 30, 26, 22, 19, 17, 15, 13, 11, 10, 8, 7, 6, 6, 5, 4, 4, 3, 3, 2, 2, 2, 2, 1, 1, 1, 1, 1}
	step := 32 / max(width, height)
	for y := range height {
		for x := range width {
			list[mixMean] = append(list[mixMean], 32)
			list[mixVertical] = append(list[mixVertical], weights[y*step])
			list[mixHorizontal] = append(list[mixHorizontal], weights[x*step])
			list[mixSmooth] = append(list[mixSmooth], weights[min(x, y)*step])
		}
	}
	return list
}
