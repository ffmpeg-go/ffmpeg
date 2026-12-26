// The pictures of the x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from common/frame.c in x264 core 165, commit b35605ac.

package x264

import (
	"encoding/binary"
	"sync"
)

// PictureType is the type of a picture.
type PictureType int

// These are the values of [PictureType].
const (
	TypeAutomatic PictureType = iota // The encoder selects the type.
	TypeIDR
	TypeI
	TypeP
	TypeReferenceB // A B picture that other pictures can use.
	TypeB
	TypeKeyframe // An IDR picture, or an I picture if the encoder uses open groups of pictures.
)

// intra tells if the type is for a picture without references.
func (t PictureType) intra() bool { return t == TypeI || t == TypeIDR || t == TypeKeyframe }

// bidirectional tells if the type is a B picture.
func (t PictureType) bidirectional() bool { return t == TypeB || t == TypeReferenceB }

// These are the values of [Picture.Structure].
const (
	StructureAutomatic       = 0
	StructureProgressive     = 1
	StructureTopBottom       = 4 // The top field is first.
	StructureBottomTop       = 5 // The bottom field is first.
	StructureTopBottomTop    = 6 // The top field occurs again.
	StructureBottomTopBottom = 7 // The bottom field occurs again.
	StructureDouble          = 8 // The picture occurs two times.
	StructureTriple          = 9 // The picture occurs three times.
)

// Timing has the times of a picture in the hypothetical reference decoder, in seconds.
type Timing struct {
	InitialArrival, FinalArrival, Removal, Output float64
}

// Message is a message with supplemental data for the stream.
type Message struct {
	Type int
	Data []byte
}

// MacroblockConstant is a flag for [Picture.Info]. It tells that a macroblock is equal to the previous picture.
const MacroblockConstant uint8 = 1

// Picture is an input picture or a decoded picture.
type Picture struct {
	Type          PictureType // The type to use for the picture.
	QuantizerPlus int         // The quantizer plus one, or zero if the encoder selects it.
	Structure     int         // The structure of the fields.
	Keyframe      bool        // The decoder can start at this picture. Only the encoder changes this.
	PTS, DTS      int64
	Parameters    *Parameters // New settings from this picture, or nil.
	Format        Colorspace
	Planes        [3][]byte // The samples. Samples with 10 bits have two bytes, and the low byte is first.
	Strides       [3]int    // The distance between two rows in bytes.
	Messages      []Message // Supplemental data for the stream.
	Opaque        any       // Data of the program. The encoder returns it with the encoded picture.

	QuantizerOffsets []float32 // Changes of the quantizer for each macroblock, or nil.
	Info             []uint8   // Flags for each macroblock, or nil.
	Quality          Quality   // The quality of the decoded picture.
	Timing           Timing
}

// Quality has the results of the comparison between the source and the decoded picture.
type Quality struct {
	SSIM     float64
	MeanPSNR float64
	PSNR     [3]float64
	CRF      float64 // The effective quality of the rate control.
}

// frameProgress permits that a thread waits for the rows of a picture that another thread encodes.
type frameProgress struct {
	mutex   sync.Mutex
	changed sync.Cond
	rows    int // The number of rows of pixels that are complete.
	slices  int // The number of slices.
}

// broadcast tells the waiting threads that more rows are complete.
//
// Parameters:
//   - rows: the number of complete rows.
func (p *frameProgress) broadcast(rows int) {
	p.mutex.Lock()
	p.rows = rows
	p.changed.Broadcast()
	p.mutex.Unlock()
}

// wait stops the thread until some rows are complete. It returns the number of complete rows.
//
// Parameters:
//   - rows: the number of rows. If it is negative, the function does not wait.
func (p *frameProgress) wait(rows int) int {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	for p.rows < rows && rows >= 0 {
		p.changed.Wait()
	}
	return p.rows
}

// frame is a source picture or a decoded picture with the data that the encoder keeps for it.
type frame[P sample] struct {
	poc            int
	deltaPOC       [2]int
	kind           PictureType
	forcedKind     PictureType
	quantizerPlus  int
	pts, dts       int64
	reorderedPTS   int64
	duration       int64 // The duration in units of the time scale.
	seconds        float32
	bufferDuration int64
	removalDelay   int64
	outputDelay    int64
	parameters     *Parameters
	index          int // The number of the picture in the order of the display.
	coded          int // The number of the picture in the order of the stream.
	fields         int64
	number         int // The number of the reference picture in the stream.
	kept           bool
	structure      int
	keyframe       bool
	decoded        bool // This is a decoded picture and not a source picture.
	lastB          bool // This is the last B picture of a group.
	bFrames        int  // The number of B pictures after this picture in the stream.
	quantizerRate  float32
	quantizerAQ    float32
	quality        float32
	firstPOC       int // The POC of the first reference picture.

	// The samples. The chroma of the formats 4:2:0 and 4:2:2 has pairs in plane 1. All planes have the same stride.
	planeCount    int
	stride        int
	width         int // The size of the luma in complete macroblocks.
	lines         [3]int
	at            [3]int // The position of the first sample in each plane.
	planes        [3][]P
	filtered      [3]planes[P]
	fieldPlanes   [3][]P // The planes with a border for each field.
	fieldFiltered [3]planes[P]
	low           planes[P] // The source with half the size.
	lowStride     int
	lowWidth      int
	lowLines      int
	lowAt         int
	integral      []uint16 // Sums of blocks for the exhaustive search. The positions are the positions of the luma.
	integralSmall int      // The position of the sums of the 4x4 blocks.
	weights       [maxReferences][3]weight
	weightsReady  bool // The buffer has the prediction of the two chroma planes.
	weighted      [maxReferences][]P
	duplicate     bool
	origin        *frame[P]

	// The data of the macroblocks.
	types               []macroblockType
	partitions          []partition
	vectors             [2][]vector
	vectors16           []vector // The vectors of 16x16 blocks. The first entry is for the macroblock before the first one.
	references          [2][]int8
	interlaced          []bool
	effectiveQuantizers []uint8
	referenceCounts     [2]int
	referencePOC        [2][maxReferences]int
	inversePOC          [2]int16

	// The results of the lookahead. The indexes are the distances to the two reference pictures.
	lowVectors        [2][maxBFrames + 1][]vector
	lowVectorCosts    [2][maxBFrames + 1][]int32
	lowCosts          [maxBFrames + 2][maxBFrames + 2][]uint16
	costs, costsAQ    [maxBFrames + 2][maxBFrames + 2]int
	satd              int
	intraMacroblocks  [maxBFrames + 2]int
	rowCosts          [maxBFrames + 2][maxBFrames + 2][]int
	rowCost           []int
	rowBits           []int
	rowQuantizers     []float32
	rowScales         []float32
	quantizerOffsets  []float32
	offsetsAQ         []float32
	intraCalculated   bool
	intraCosts        []uint16
	propagated        []uint16
	inverseScales     []uint16
	sceneCut          bool // The picture can be the start of a scene.
	weightedCostDelta [maxBFrames + 2]float32
	sampleSums        [3]uint32
	sampleSquares     [3]uint64

	timing                Timing
	plannedTypes          [maxLookahead + 1]PictureType
	plannedCosts          [maxLookahead + 1]int
	plannedDurations      [maxLookahead + 1]float64
	codedFieldsLookahead  int64
	removalDelayLookahead int64

	progress       *frameProgress
	weightedRows   int
	referenceCount int // The number of threads that use the picture.

	refreshPosition float32
	refreshStart    int
	refreshEnd      int
	sinceRefresh    int
	corrupt         bool
	messages        []Message
	opaque          any
	info            []uint8
}

// frameList is a list of pictures.
type frameList[P sample] []*frame[P]

// push adds a picture at the end.
//
// Parameters:
//   - f: the picture.
func (l *frameList[P]) push(f *frame[P]) { *l = append(*l, f) }

// pop removes the last picture and returns it.
func (l *frameList[P]) pop() *frame[P] {
	last := len(*l) - 1
	f := (*l)[last]
	(*l)[last] = nil
	*l = (*l)[:last]
	return f
}

// unshift adds a picture at the start.
//
// Parameters:
//   - f: the picture.
func (l *frameList[P]) unshift(f *frame[P]) {
	*l = append(*l, nil)
	copy((*l)[1:], *l)
	(*l)[0] = f
}

// shift removes the first picture and returns it.
func (l *frameList[P]) shift() *frame[P] {
	f := (*l)[0]
	last := copy(*l, (*l)[1:])
	(*l)[last] = nil
	*l = (*l)[:last]
	return f
}

// alignStride returns the distance between two rows of a plane with borders.
//
// Parameters:
//   - width: the number of samples in a row without borders.
func alignStride(width int) int { return (width + 3*padColumns + 31) &^ 31 }

// newFrame allocates a picture.
//
// Parameters:
//   - decoded: refer to [frame].
func (h *coder[P]) newFrame(decoded bool) *frame[P] {
	p, mb := h.param, &h.mb
	f := &frame[P]{
		poc: -1, pts: -1, index: -1, number: -1, decoded: decoded, fields: -1,
		codedFieldsLookahead: -1, removalDelayLookahead: -1,
		progress: &frameProgress{rows: -1}, width: 16 * mb.width,
	}
	f.progress.changed.L = &f.progress.mutex
	f.origin = f
	f.stride = alignStride(f.width)
	lines := 16 * mb.height
	pad := padRows << toInt(p.Interlaced)
	chroma := p.Format.chroma()
	f.planeCount = [...]int{chroma400: 1, chroma420: 2, chroma422: 2, chroma444: 3}[chroma]
	allocate := func(plane, pad int) []P { return make([]P, f.stride*(f.lines[plane]+2*pad)) }
	for i := range f.planeCount {
		f.lines[i] = lines
		planePad := pad
		if i > 0 && chroma == chroma420 {
			f.lines[i] >>= 1
			planePad >>= 1
		}
		f.at[i] = f.stride*planePad + padColumns
		count := 1
		if decoded && p.Analysis.Subpixel != 0 && (i == 0 || chroma == chroma444) {
			count = 4
		}
		for j := range count {
			f.filtered[i][j] = allocate(i, planePad)
			if p.Interlaced {
				f.fieldFiltered[i][j] = allocate(i, planePad)
			}
		}
		f.planes[i], f.fieldPlanes[i] = f.filtered[i][0], f.fieldFiltered[i][0]
	}
	f.lowWidth, f.lowLines = f.width/2, lines/2
	f.lowStride = alignStride(f.lowWidth)
	f.lowAt = f.lowStride*padRows + padColumns
	for i := range p.BFrames + 2 {
		for j := range p.BFrames + 2 {
			f.rowCosts[i][j] = make([]int, mb.height)
		}
	}
	if decoded {
		f.allocateDecoded(p, mb.count, mb.height)
		if p.Analysis.Motion >= MotionExhaustive {
			size := len(f.planes[0])
			f.integral = make([]uint16, size<<toInt(h.frames.haveSmallExhaustive))
			f.integralSmall = f.at[0] + size
		}
	} else {
		f.allocateSource(p, mb.count, h.frames.haveLow)
	}
	return f
}

// allocateDecoded allocates the data of a decoded picture.
//
// Parameters:
//   - p: the settings.
//   - count, rows: the number of macroblocks and the number of rows of macroblocks.
func (f *frame[P]) allocateDecoded(p *Parameters, count, rows int) {
	f.types = make([]macroblockType, count)
	f.partitions = make([]partition, count)
	f.vectors16 = make([]vector, count+1)
	for list := range 1 + toInt(p.BFrames > 0) {
		f.vectors[list] = make([]vector, 16*count)
		f.references[list] = make([]int8, 4*count)
	}
	f.rowBits = make([]int, rows)
	f.rowQuantizers = make([]float32, rows)
	f.rowScales = make([]float32, rows)
	if p.Interlaced {
		f.interlaced = make([]bool, count)
	}
	if p.Analysis.Hints {
		f.effectiveQuantizers = make([]uint8, count)
	}
}

// allocateSource allocates the data of a source picture.
//
// Parameters:
//   - p: the settings.
//   - count: the number of macroblocks.
//   - low: the lookahead uses the pictures with half the size.
func (f *frame[P]) allocateSource(p *Parameters, count int, low bool) {
	if low {
		for i := range f.low {
			f.low[i] = make([]P, f.lowStride*(f.lowLines+2*padRows))
		}
		for list := range 1 + toInt(p.BFrames > 0) {
			for i := range p.BFrames + 1 {
				f.lowVectors[list][i] = make([]vector, count)
				f.lowVectorCosts[list][i] = make([]int32, count)
			}
		}
		f.propagated = make([]uint16, count)
		for i := range p.BFrames + 2 {
			for j := range p.BFrames + 2 {
				f.lowCosts[i][j] = make([]uint16, count)
			}
		}
		f.intraCosts = f.lowCosts[0][0]
		for i := range f.intraCosts {
			f.intraCosts[i] = 0xffff
		}
	}
	if p.Rate.AQ != AQNone {
		f.quantizerOffsets = make([]float32, count)
		f.offsetsAQ = make([]float32, count)
		if low {
			f.inverseScales = make([]uint16, count)
		}
	}
}

// loadSamples converts bytes to samples.
//
// Parameters:
//   - dst: gets the samples.
//   - src: the bytes.
func loadSamples[P sample](dst []P, src []byte) {
	switch d := any(dst).(type) {
	case []uint8:
		copy(d, src[:len(d)])
	case []uint16:
		src = src[:2*len(d)]
		for i := range d {
			d[i] = binary.LittleEndian.Uint16(src[2*i:])
		}
	}
}

// storeSamples converts samples to bytes.
//
// Parameters:
//   - dst: gets the bytes.
//   - src: the samples.
func storeSamples[P sample](dst []byte, src []P) {
	switch s := any(src).(type) {
	case []uint8:
		copy(dst, s)
	case []uint16:
		for i, v := range s {
			binary.LittleEndian.PutUint16(dst[2*i:], v)
		}
	}
}

// copyPicture copies an input picture.
//
// Parameters:
//   - f: gets the picture.
//   - src: the picture.
func (h *coder[P]) copyPicture(f *frame[P], src *Picture) error {
	p := h.param
	if src.Format < Gray || src.Format >= colorspaceEnd || src.Format.chroma() != h.sps.chroma {
		return parameterError("invalid input colorspace")
	}
	if src.Format == V210 && depthOf[P]() != 10 {
		return parameterError("v210 input is only compatible with bit-depth of 10 bits")
	}
	f.forcedKind = src.Type
	if src.Type < TypeAutomatic || src.Type > TypeKeyframe {
		h.logf(LogWarning, "forced frame type (%d) at %d is unknown", src.Type, h.frames.input)
		f.forcedKind = TypeAutomatic
	}
	f.kind = f.forcedKind
	f.quantizerPlus = src.QuantizerPlus
	f.pts, f.reorderedPTS = src.PTS, src.PTS
	f.parameters, f.structure, f.messages, f.opaque = src.Parameters, src.Structure, src.Messages, src.Opaque
	f.info = nil
	if p.Analysis.Hints {
		f.info = src.Info
	}
	return h.copySamples(f, src)
}

// copySamples copies the samples of an input picture.
//
// Parameters: refer to [coder.copyPicture].
func (h *coder[P]) copySamples(f *frame[P], src *Picture) error {
	width, height := h.param.Width, h.param.Height
	bytes := 1 + toInt(depthOf[P]() > 8)
	short := false
	// row returns a row of a plane of the input picture.
	row := func(plane, y, count int) []byte {
		at := y * src.Strides[plane]
		if at < 0 || at+count*bytes > len(src.Planes[plane]) || count*bytes > abs(src.Strides[plane]) {
			short = true
			return make([]byte, count*bytes)
		}
		return src.Planes[plane][at : at+count*bytes]
	}
	line := make([]P, 4*width+8)
	for y := range height {
		output := func(plane int) []P { return f.planes[plane][f.at[plane]+y*f.stride:][:width+1] }
		switch src.Format {
		case YUYV, UYVY:
			loadSamples(line[:2*width], row(0, y, 2*width))
			luma := toInt(src.Format == UYVY)
			a, b := output(0), output(1)
			for x := range width {
				a[x], b[x] = line[2*x+luma], line[2*x+1-luma]
			}
		case V210:
			count := (width + 5) / 6 * 16
			if count > src.Strides[0] || (y+1)*src.Strides[0] > len(src.Planes[0])+src.Strides[0]-count {
				return parameterError("the input picture is too small")
			}
			unpackV210(output(0)[:width], output(1)[:width], src.Planes[0][y*src.Strides[0]:])
		case BGR, BGRA, RGB:
			size := pick(src.Format == BGRA, 4, 3)
			loadSamples(line[:size*width], row(0, y, size*width))
			blue, green, red := output(1), output(0), output(2)
			if src.Format == RGB {
				blue, red = red, blue
			}
			for x := range width {
				blue[x], green[x], red[x] = line[size*x], line[size*x+1], line[size*x+2]
			}
		default:
			loadSamples(output(0)[:width], row(0, y, width))
		}
	}
	if src.Format < YUYV || src.Format == YUV444 || src.Format == YVU444 {
		h.copyChroma(f, src, row, line)
	}
	if short {
		return parameterError("the input picture is too small")
	}
	return nil
}

// copyChroma copies the chroma of a picture with separate planes.
//
// Parameters:
//   - f, src: refer to [coder.copyPicture].
//   - row: returns a row of the input picture.
//   - line: memory for a row of each plane.
func (h *coder[P]) copyChroma(f *frame[P], src *Picture, row func(plane, y, count int) []byte, line []P) {
	width, height := h.param.Width, h.param.Height
	first, second := 1, 2
	if src.Format == YVU420 || src.Format == YVU422 || src.Format == YVU444 {
		first, second = 2, 1
	}
	if h.sps.chroma == chroma444 {
		for y := range height {
			loadSamples(f.planes[1][f.at[1]+y*f.stride:][:width], row(first, y, width))
			loadSamples(f.planes[2][f.at[2]+y*f.stride:][:width], row(second, y, width))
		}
		return
	}
	if h.sps.chroma == chroma400 {
		return
	}
	for y := range height >> h.chromaShiftY {
		output := f.planes[1][f.at[1]+y*f.stride:][:width]
		switch src.Format {
		case NV12, NV16:
			loadSamples(output, row(1, y, width))
		case NV21:
			loadSamples(line[:width], row(1, y, width))
			for x := range width / 2 {
				output[2*x], output[2*x+1] = line[2*x+1], line[2*x]
			}
		default:
			half := width / 2
			loadSamples(line[:half], row(first, y, half))
			loadSamples(line[half:][:half], row(second, y, half))
			interleave(output, 0, line, 0, line[half:], 0, half, 1)
		}
	}
}

// unpackV210 converts a row of the format v210. This format has three samples in each word of 32 bits.
//
// Parameters:
//   - luma, chroma: gets the samples.
//   - src: the row.
func unpackV210[P sample](luma, chroma []P, src []byte) {
	index := 0
	for i := 0; index < 2*len(luma); i += 4 {
		word := binary.LittleEndian.Uint32(src[i:])
		for range 3 {
			if index < 2*len(luma) {
				if index&1 != 0 {
					luma[index/2] = P(word & 0x3ff)
				} else {
					chroma[index/2] = P(word & 0x3ff)
				}
			}
			word >>= 10
			index++
		}
	}
}

// expandRow repeats a sample or a pair of samples.
//
// Parameters:
//   - dst: gets the samples.
//   - src: the samples to repeat.
func expandRow[P sample](dst, src []P) {
	if len(src) == 1 {
		v := src[0]
		for i := range dst {
			dst[i] = v
		}
		return
	}
	a, b := src[0], src[1]
	for i := 0; i+1 < len(dst); i += 2 {
		dst[i], dst[i+1] = a, b
	}
}

// expandPlane writes the border of a plane. The border has the samples at the edge of the picture.
//
// Parameters:
//   - pix, at: the plane and the position of the first sample.
//   - stride: the distance between two rows.
//   - width, height: the size of the part of the picture.
//   - padX, padY: the size of the border.
//   - top, bottom: also write the border above and below the part.
//   - pairs: the plane has pairs of samples.
func expandPlane[P sample](pix []P, at, stride, width, height, padX, padY int, top, bottom, pairs bool) {
	size := 1 + toInt(pairs)
	for y := range height {
		row := pix[at+y*stride-padX:][:width+2*padX]
		expandRow(row[:padX], row[padX:padX+size])
		expandRow(row[padX+width:], row[padX+width-size:padX+width])
	}
	row := func(y int) []P { return pix[at+y*stride-padX:][:width+2*padX] }
	for y := 1; top && y <= padY; y++ {
		copy(row(-y), row(0))
	}
	for y := 0; bottom && y < padY; y++ {
		copy(row(height+y), row(height-1))
	}
}

// expandBorder writes the borders of a row of macroblocks.
//
// Parameters:
//   - f: the picture.
//   - row: the row.
func (h *coder[P]) expandBorder(f *frame[P], row int) {
	mbaff := toInt(h.header.mbaff)
	if row&mbaff != 0 {
		return
	}
	top, bottom := row == 0, row == h.mb.height-1<<mbaff
	start, end := row == h.sliceStart, row == h.sliceEnd-1<<mbaff
	for i := range f.planeCount {
		pairs, shift := h.planeShape(i)
		// The deblocking filter changes rows of the macroblocks above.
		height := func(rows, fields int) int {
			if bottom {
				rows = 16 * (h.mb.height - row) >> fields
			}
			rows >>= shift
			if end && !start {
				rows += 4 >> (shift + fields)
			}
			return rows
		}
		at := f.at[i] + (16*row-4*toInt(!start))*f.stride>>shift
		pad := padRows >> shift
		if mbaff != 0 {
			for field := range 2 {
				expandPlane(
					f.fieldPlanes[i], at+field*f.stride, 2*f.stride, f.width, height(16, 1), padColumns, pad, top, bottom, pairs,
				)
			}
			expandPlane(f.planes[i], at, f.stride, f.width, height(32, 0), padColumns, pad, top, bottom, pairs)
		} else {
			expandPlane(f.planes[i], at, f.stride, f.width, height(16, 0), padColumns, pad, top, bottom, pairs)
		}
	}
}

// planeShape tells how a plane is different from the luma.
//
// Parameters:
//   - plane: the plane.
//
// The first result tells if the plane has pairs of samples. The second result is the shift for the number of rows.
func (h *coder[P]) planeShape(plane int) (pairs bool, shift int) {
	if plane == 0 {
		return false, 0
	}
	return h.sps.chroma == chroma420 || h.sps.chroma == chroma422, h.chromaShiftY
}

// expandFiltered writes the borders of the pictures with the half pixels.
//
// Parameters:
//   - f: the picture.
//   - row: the row of macroblocks.
//   - end: this is the last row.
func (h *coder[P]) expandFiltered(f *frame[P], row int, end bool) {
	// The filter also calculated 8 samples outside the picture, but some of them are not correct.
	mbaff := toInt(h.header.mbaff)
	width, height := f.width+8, 16
	if end {
		height = 16*(h.mb.height-row)>>mbaff + 16
	}
	padX, padY := padColumns-4, padRows-8
	for p := range pick(h.sps.chroma == chroma444, 3, 1) {
		for i := 1; i < 4; i++ {
			if h.header.mbaff {
				at := f.at[p] + (16*row-16)*f.stride - 4
				for field := range 2 {
					expandPlane(
						f.fieldFiltered[p][i], at+field*f.stride, 2*f.stride, width, height, padX, padY, row == 0, end, false,
					)
				}
			}
			at := f.at[p] + (16*row-8)*f.stride - 4
			expandPlane(f.filtered[p][i], at, f.stride, width, height<<mbaff, padX, padY, row == 0, end, false)
		}
	}
}

// expandLow writes the borders of the pictures with half the size.
func (f *frame[P]) expandLow() {
	for _, pix := range f.low {
		expandPlane(pix, f.lowAt, f.lowStride, f.lowWidth, f.lowLines, padColumns, padRows, true, true, false)
	}
}

// expandChroma writes the border of a chroma plane.
//
// Parameters:
//   - f: the picture.
//   - plane: the plane.
func (h *coder[P]) expandChroma(f *frame[P], plane int) {
	pairs, shift := h.planeShape(plane)
	expandPlane(
		f.planes[plane], f.at[plane], f.stride, f.width, f.lines[plane], padColumns, padRows>>shift, true, true, pairs,
	)
}

// expandMacroblocks completes the last macroblocks of each row and column if the size of the picture is not a multiple of 16.
//
// Parameters:
//   - f: the picture.
func (h *coder[P]) expandMacroblocks(f *frame[P]) {
	for i := range f.planeCount {
		pairs, shift := h.planeShape(i)
		width, height := h.param.Width, h.param.Height>>shift
		size := 1 + toInt(pairs)
		row := func(y int) []P { return f.planes[i][f.at[i]+y*f.stride:][:f.width] }
		if f.width != width {
			for y := range height {
				expandRow(row(y)[width:], row(y)[width-size:width])
			}
		}
		for y := height; y < f.lines[i]; y++ {
			copy(row(y), row(height-^y&toInt(h.param.Interlaced)-1))
		}
	}
}

// expandPair completes a pair of macroblocks at the lower edge of the source picture.
//
// Parameters:
//   - x: the column of the macroblocks.
func (h *coder[P]) expandPair(x int) {
	f := h.source
	for i := range f.planeCount {
		_, shift := h.planeShape(i)
		height := h.param.Height >> shift
		at := f.at[i] + 16*x
		for y := height; y < f.lines[i]; y++ {
			copy(f.planes[i][at+y*f.stride:][:16], f.planes[i][at+(height-1)*f.stride:])
		}
	}
}

// newSlice counts the slices of a picture. It returns false if the picture has too many slices.
//
// Parameters:
//   - f: the picture.
func (h *coder[P]) newSlice(f *frame[P]) bool {
	if h.param.SlicesMax == 0 {
		return true
	}
	f.progress.mutex.Lock()
	defer f.progress.mutex.Unlock()
	f.progress.slices++
	return f.progress.slices <= h.param.SlicesMax
}

// retain tells that one more thread uses a picture.
//
// Parameters:
//   - f: the picture.
func (h *coder[P]) retain(f *frame[P]) {
	h.shared.mutex.Lock()
	f.referenceCount++
	h.shared.mutex.Unlock()
}

// release tells that a thread does not use a picture any more. The encoder uses the memory again.
//
// Parameters:
//   - f: the picture.
func (h *coder[P]) release(f *frame[P]) {
	h.shared.mutex.Lock()
	defer h.shared.mutex.Unlock()
	f.referenceCount--
	if f.referenceCount != 0 {
		return
	}
	if f.duplicate {
		h.shared.blankUnused.push(f)
	} else {
		h.shared.unused[toInt(f.decoded)].push(f)
	}
}

// takeFrame returns a picture that no thread uses.
//
// Parameters:
//   - decoded: refer to [frame].
func (h *coder[P]) takeFrame(decoded bool) *frame[P] {
	h.shared.mutex.Lock()
	defer h.shared.mutex.Unlock()
	var f *frame[P]
	if list := &h.shared.unused[toInt(decoded)]; len(*list) > 0 {
		f = list.pop()
	} else {
		f = h.newFrame(decoded)
	}
	f.lastB, f.intraCalculated, f.keyframe, f.corrupt, f.sceneCut = false, false, false, false, true
	f.referenceCount = 1
	f.progress.slices = pick(h.param.SlicedThreads, h.param.Threads, 1)
	f.weights = [maxReferences][3]weight{}
	f.weightedCostDelta = [maxBFrames + 2]float32{}
	return f
}

// takeBlank returns a picture without samples for a copy of a reference picture.
func (h *coder[P]) takeBlank() *frame[P] {
	h.shared.mutex.Lock()
	defer h.shared.mutex.Unlock()
	var f *frame[P]
	if list := &h.shared.blankUnused; len(*list) > 0 {
		f = list.pop()
	} else {
		f = &frame[P]{}
	}
	f.duplicate, f.referenceCount = true, 1
	return f
}

// syncList is a list of pictures that two threads use.
type syncList[P sample] struct {
	list    frameList[P]
	limit   int
	mutex   sync.Mutex
	filled  sync.Cond
	emptied sync.Cond
}

// newSyncList returns an empty list.
//
// Parameters:
//   - limit: the largest number of pictures.
func newSyncList[P sample](limit int) *syncList[P] {
	l := &syncList[P]{limit: limit}
	l.filled.L, l.emptied.L = &l.mutex, &l.mutex
	return l
}

// push adds a picture. It waits if the list is full.
//
// Parameters:
//   - f: the picture.
func (l *syncList[P]) push(f *frame[P]) {
	l.mutex.Lock()
	for len(l.list) == l.limit {
		l.emptied.Wait()
	}
	l.list.push(f)
	l.mutex.Unlock()
	l.filled.Broadcast()
}
