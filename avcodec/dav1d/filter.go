// dav1d, filters for a frame
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/recon_tmpl.c and src/decode.c in dav1d 1.6.0.

package dav1d

// rowFilter applies the filters to the rows of a frame. There is one type for each size of a sample.
type rowFilter interface {
	// reset prepares the filter for a frame.
	reset(f *frame)
	// filterRow applies all filters to a row of superblocks. The rows must have the correct order.
	filterRow(row int)
}

// sampleFilter is the implementation of [rowFilter].
type sampleFilter[P sample] struct {
	*frame
	kernels         *kernels[P]
	most            int32
	planes, outputs *[3][]P

	strips   [3]strip
	hasStrip [3]bool // The strip contains the row above the next strip.
	block    directionalBlock[P]

	widenings [2]widening // For luma, and for chroma with half of the columns.
	borders   [3][]P      // 4 rows for each border between two stripes.
	stripe    []int16
	restorer  restorer
}

// reset implements [rowFilter].
func (s *sampleFilter[P]) reset(f *frame) {
	s.kernels = kernelsFor[P]()
	s.frame, s.most = f, 1<<uint(f.sequence.depth)-1
	s.planes, s.outputs = samplesOf[P](&f.picture.samples), samplesOf[P](&f.output.samples)
	s.hasStrip = [3]bool{}
	for i := range s.widenings {
		s.widenings[i] = newWidening((f.header.codedWidth+i)>>uint(i), (f.header.width+i)>>uint(i))
		s.widenings[i].width = (4*f.columns + i) >> uint(i)
	}
	for plane := range f.picture.planes {
		smallX, _ := f.small(plane)
		if f.header.usesDirections() {
			s.strips[plane].reset(4 * f.columns >> smallX)
		}
		if f.header.restoration.isOn() {
			s.borders[plane] = sized(s.borders[plane], (f.header.height/stripeRows+1)*4*f.output.strides[plane])
		}
	}
}

// usesDirections tells if the frame uses the directional filter.
func (h *frameHeader) usesDirections() bool {
	return h.directional.luma != [8]int{} || h.directional.chroma != [8]int{}
}

// isWide tells if the frame uses super resolution.
func (f *frame) isWide() bool { return f.picture != f.output }

// filterRow implements [rowFilter].
func (s *sampleFilter[P]) filterRow(row int) {
	y := row << uint(s.squareLog2)
	end := y + s.square
	s.deblock(y)
	h := s.header
	if h.restoration.isOn() {
		s.keepBorders(4*y, 4*end)
	}
	// The next row of superblocks changes the last rows of this row.
	from := max(y-2, 0)
	if end -= 2; row == s.squareRows-1 {
		end = s.rows
	}
	if h.usesDirections() {
		s.filterDirections(from, end)
	}
	if s.isWide() {
		s.widenRows(4*from, min(4*end, h.height))
	}
	if h.restoration.isOn() {
		s.restore(4*from, min(4*end, h.height), 4*y)
	}
}
