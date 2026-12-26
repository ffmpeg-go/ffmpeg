// Prediction from other pictures: assembly code
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file avcodec/dav1d/COPYING has the licence.

//go:build ffasm && goexperiment.simd

package mocomp

import "unsafe"

// Block describes the input and the output of a filter.
type Block[P uint8 | int16] struct {
	Dst           []int16
	DstStride     int // The distance between two rows of the output.
	Src           []P // It starts at the first sample that a filter with 8 taps uses.
	SrcStride     int
	Step          int // The distance between the samples for two taps.
	Width, Height int
}

// filterBytes applies a filter to bytes. The sums have a maximum of 16 bits. All distances are in bytes. The function reads and writes
// 8 or 16 columns, or a multiple of 32 columns.
//
//go:noescape
func filterBytes(dst *int16, stride int, src *uint8, from, step, width, height int, f *Filter)

// filterWords applies a filter to values of 16 bits. All distances are in bytes. The function reads and writes 8 columns, or a multiple
// of 16 columns.
//
//go:noescape
func filterWords(dst *int16, stride int, src *int16, from, step, width, height int, f *Filter)

// Apply filters a block. The output can be the same memory as the input. It returns false if a list is too short. Then it does not
// write data.
//
// Parameters:
//   - b: the block. The function reads and writes complete vectors with 8 or 16 columns.
//   - f: the filter.
func Apply[P uint8 | int16](b *Block[P], f *Filter) bool {
	width := (b.Width + 7) &^ 7
	if width > 8 {
		width = (width + 15) &^ 15
	}
	last := (b.Height-1)*b.SrcStride + (f.First+2*f.Pairs-1)*b.Step + width
	if b.Height <= 0 || len(b.Dst) < (b.Height-1)*b.DstStride+width || len(b.Src) < last {
		return false
	}
	// The assembly code does a part with a multiple of 32 columns, and then the other columns.
	for x := 0; x < width; {
		part := width - x
		if part > 32 {
			part &^= 31
		}
		dst := &b.Dst[x]
		switch src := any(&b.Src[f.First*b.Step+x]).(type) {
		case *uint8:
			filterBytes(dst, 2*b.DstStride, src, b.SrcStride, b.Step, part, b.Height, f)
		case *int16:
			filterWords(dst, 2*b.DstStride, src, 2*b.SrcStride, 2*b.Step, part, b.Height, f)
		}
		x += part
	}
	return true
}

// storeBytes writes values as bytes. All distances are in bytes. The width is 2, 4, 8, 16, or a multiple of 32.
//
//go:noescape
func storeBytes(dst *uint8, stride int, src *int16, from, width, height int)

// StoreBytes limits a block of values to 8 bits and writes it. It returns false if it does not support the size, or if a list is too
// short. Then it does not write data.
//
// Parameters:
//   - dst: the output.
//   - stride: the distance between two rows of the output.
//   - src: the values.
//   - from: the distance between two rows of the values.
//   - width, height: the size of the block.
func StoreBytes(dst []uint8, stride int, src []int16, from, width, height int) bool {
	isSimple := width&31 == 0 || width > 1 && width&(width-1) == 0
	if !isSimple || height <= 0 || len(dst) < (height-1)*stride+width || len(src) < (height-1)*from+max(width, 16) {
		return false
	}
	storeBytes(&dst[0], stride, &src[0], 2*from, width, height)
	return true
}

// averageAsm is [Average] in assembly. All distances are in bytes. The width is 8, 16 or a multiple of 32. The parameter size is the
// number of bytes in a sample of the output.
//
//go:noescape
func averageAsm(dst unsafe.Pointer, stride int, first, second *int16, from, width, height, size int, round, factor, most int16)

// Pair describes two predictions and their average.
type Pair[P ~uint8 | ~uint16] struct {
	Dst           []P
	DstStride     int
	First, Second []int16
	Stride        int // The distance between two rows of the predictions.
	Width, Height int
	Round         int16
	Shift         uint // The result is (first + second + Round) >> Shift, from 0 to Most. The shift is a minimum of 2.
	Most          int32
}

// Average calculates the average of two predictions. It returns false if it does not support the width, or if a list is too short.
// Then it does not write data.
//
// Parameters:
//   - p: the predictions. The sums can have a maximum of 16 bits. A larger sum is the same as the largest value with 16 bits.
func Average[P ~uint8 | ~uint16](p *Pair[P]) bool {
	last := (p.Height-1)*p.Stride + p.Width
	if p.Width&7 != 0 || p.Height <= 0 || min(len(p.First), len(p.Second)) < last || len(p.Dst) < (p.Height-1)*p.DstStride+p.Width {
		return false
	}
	size, factor := int(unsafe.Sizeof(p.Dst[0])), int16(1)<<(16-p.Shift)
	// The assembly code does a part with a multiple of 32 columns, and then parts with 16 and 8 columns.
	for x := 0; x < p.Width; {
		part := p.Width - x
		for _, unit := range [3]int{32, 16, 8} {
			if part >= unit {
				part &^= unit - 1
				break
			}
		}
		averageAsm(unsafe.Pointer(&p.Dst[x]), p.DstStride*size, &p.First[x], &p.Second[x], 2*p.Stride, part, p.Height, size,
			p.Round, factor, int16(p.Most))
		x += part
	}
	return true
}
