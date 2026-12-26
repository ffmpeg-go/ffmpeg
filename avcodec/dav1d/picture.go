// dav1d, pictures
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018-2021, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from src/picture.c and src/picture.h in dav1d 1.6.0.

package dav1d

import (
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/progress"
)

// sample is the type of one value in a picture: uint8 for a depth of 8 bits, and uint16 for the other depths.
type sample interface{ ~uint8 | ~uint16 }

// limit changes a number to the nearest value that is possible for a sample.
//
// Parameters:
//   - v: the number.
//   - most: the largest value of a sample.
func limit[P sample](v, most int32) P { return P(min(max(v, 0), most)) }

// samples has the values of three planes. Only one of the lists contains data.
type samples struct {
	bytes [3][]uint8
	words [3][]uint16 // For depths of more than 8 bits.
}

// samplesOf returns the planes with a specified type.
//
// Parameters:
//   - s: the samples. Their depth must agree with the type.
func samplesOf[P sample](s *samples) *[3][]P {
	if unsafe.Sizeof(P(0)) == 1 {
		return (*[3][]P)(unsafe.Pointer(&s.bytes))
	}
	return (*[3][]P)(unsafe.Pointer(&s.words))
}

// picture is a frame with the data that later frames need.
type picture struct {
	samples
	rows     progress.Rows // The complete rows of luma. A frame with an error has all rows.
	failed   atomic.Bool   // The value is correct after the first stage of the frame.
	owners   atomic.Int32
	buffer   *avutil.Buffer
	sequence *sequenceHeader
	header   *frameHeader
	planes   int
	width    int
	height   int
	strides  [3]int // In samples.

	motion    []storedVector  // For each unit of 8x8 samples.
	hasMotion bool            // Later frames can use the vectors.
	segments  []uint8         // For each unit of 4x4 samples. The list is empty if the frame has no segments. It does not change later.
	orders    [references]int // The positions of the references in the display order.
	model     *model          // The probabilities for later frames.
}

// pictures has pictures without an owner.
var pictures = sync.Pool{New: func() any { return new(picture) }}

// newPicture makes a picture with one owner.
//
// Parameters:
//   - s: the sequence header.
//   - h: the frame header.
//   - width: the width in samples.
func newPicture(s *sequenceHeader, h *frameHeader, width int) *picture {
	p := pictures.Get().(*picture)
	p.rows.Reset()
	p.failed.Store(false)
	p.owners.Store(1)
	p.sequence, p.header, p.width, p.height = s, h, width, h.height
	p.planes = 3
	if s.monochrome {
		p.planes = 1
	}
	p.samples = samples{}

	size := 1
	if s.depth > 8 {
		size = 2
	}
	// The decoder writes full blocks at the right and the bottom edges.
	const alignment = 128
	stride, rows := (width+alignment-1)&^(alignment-1), (p.height+alignment-1)&^(alignment-1)
	var lengths [3]int
	total := 0
	for plane := range p.planes {
		p.strides[plane] = stride
		lengths[plane] = stride * rows
		if plane > 0 {
			p.strides[plane] >>= uint(number(s.smallX))
			lengths[plane] >>= uint(number(s.smallX) + number(s.smallY))
		}
		total += (lengths[plane] + vectorPadding) * size
	}
	p.buffer = avutil.NewBuffer(total)
	all := p.buffer.Data
	for plane := range p.planes {
		length := (lengths[plane] + vectorPadding) * size
		data := all[:length:length]
		all = all[length:]
		if size == 1 {
			p.bytes[plane] = data
		} else {
			p.words[plane] = unsafe.Slice((*uint16)(unsafe.Pointer(&data[0])), length/2)
		}
	}
	return p
}

// vectorPadding is the number of samples after each plane. Vector functions can read them.
const vectorPadding = 64

// retain adds an owner and returns the picture. A nil picture stays nil.
func (p *picture) retain() *picture {
	if p != nil {
		p.owners.Add(1)
	}
	return p
}

// release removes an owner. The picture can have a different use after this. A nil picture is permitted.
func (p *picture) release() {
	if p == nil || p.owners.Add(-1) > 0 {
		return
	}
	p.buffer.Release()
	p.buffer, p.samples, p.segments, p.model = nil, samples{}, nil, nil
	pictures.Put(p)
}

// planeSize returns the size of a plane in samples.
//
// Parameters:
//   - plane: the plane.
func (p *picture) planeSize(plane int) (width, height int) {
	if plane == 0 {
		return p.width, p.height
	}
	x, y := number(p.sequence.smallX), number(p.sequence.smallY)
	return (p.width + x) >> uint(x), (p.height + y) >> uint(y)
}

// frameOf returns a frame for the user. The frame refers to the memory of the picture.
//
// Parameters:
//   - format: the format of the samples.
func (p *picture) frameOf(format avutil.PixelFormat) avutil.Frame {
	f := avutil.Frame{PixelFormat: format, Width: p.width, Height: p.height, Data: make([][]byte, p.planes)}
	for plane := range p.planes {
		f.Data[plane], f.Linesize[plane] = p.bytes[plane], p.strides[plane]
		if w := p.words[plane]; w != nil {
			f.Data[plane], f.Linesize[plane] = unsafe.Slice((*byte)(unsafe.Pointer(&w[0])), 2*len(w)), 2*p.strides[plane]
		}
	}
	return f
}
