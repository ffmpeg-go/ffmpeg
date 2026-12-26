// Parameter sets of EVC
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

// Ported to Go from libavcodec/evc_ps.c and libavcodec/evc_ps.h in FFmpeg 9.1.

// Package evc reads the headers of EVC (MPEG-5 Essential Video Coding) and finds the pictures in a stream.
package evc

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of units.
const (
	UnitSlice    = 0
	UnitKeySlice = 1
	UnitSPS      = 24
	UnitPPS      = 25
	UnitAPS      = 26
	UnitMessages = 28
)

const (
	// HeaderSize is the number of bytes in the header of a unit.
	HeaderSize = 2
	// SizeBytes is the number of bytes in the size before each unit of a stream.
	SizeBytes = 4
)

// These are the limits of the elements in a header.
const (
	mostSPS         = 16
	mostPPS         = 64
	mostLists       = 63
	mostPictures    = 16
	mostRows        = 22
	mostColumns     = 20
	mostTiles       = mostRows * mostColumns
	mostTablePoints = 58
	mostBuffers     = 32
	mostTileIDBits  = 16
)

// UnitType returns the type of a unit. The result ok is false if the header of the unit is not correct.
//
// Parameters:
//   - unit: the unit.
func UnitType(unit []byte) (kind int, ok bool) {
	if len(unit) < HeaderSize {
		return 0, false
	}
	kind = int(unit[0]>>1&0x3F) - 1
	return kind, unit[0]&0x80 == 0 && kind >= 0
}

// sets contains the parameter sets of a stream.
type sets struct {
	sps [mostSPS]*sps
	pps [mostPPS]*pps
}

// Format is the first part of a sequence parameter set. It describes the pictures.
type Format struct {
	ID                    int
	Profile, Level        int
	Tools                 uint64 // The tools that the stream uses.
	Chroma                int    // The number of the chroma format, as in H.264.
	Width, Height         int
	LumaDepth, ColorDepth int // The number of bits in a sample.
}

// ReadFormat reads the first part of a sequence parameter set. The result ok is false if it is not correct.
//
// Parameters:
//   - r: the unit after its header.
func ReadFormat(r *bitio.Reader) (f Format, ok bool) {
	f.ID = int(r.UE())
	f.Profile, f.Level = int(r.Bits(8)), int(r.Bits(8))
	f.Tools = r.Bits64(64)
	f.Chroma = int(r.UE())
	f.Width, f.Height = int(r.UE()), int(r.UE())
	f.LumaDepth, f.ColorDepth = int(r.UE())+8, int(r.UE())+8
	return f, f.ID < mostSPS && f.Chroma <= 3
}

// sps contains the elements of a sequence parameter set that the program uses.
type sps struct {
	Format
	hasMergeOffsets bool
	hasLoopFilter   bool // The stream uses the adaptive loop filter.
	hasOrder        bool // The slices contain the position of the picture in the output order.
	orderBits       int
	groupBits       int // The logarithm of the number of pictures in a group, if the slices have no position.

	left, right, top, bottom int             // The parts of the picture that the decoder removes.
	rate                     avutil.Rational // Zero if it is not known.
	hasTiming                bool
}

// skipUE skips several numbers with an Exp-Golomb code.
//
// Parameters:
//   - r: the reader.
//   - count: the number of elements.
func skipUE(r *bitio.Reader, count int) {
	for range count {
		r.UE()
	}
}

// skipIf skips bits if a flag is set. The result is the flag.
//
// Parameters:
//   - r: the reader.
//   - bits: the number of bits.
func skipIf(r *bitio.Reader, bits int) bool {
	present := r.Flag()
	if present {
		r.Skip(bits)
	}
	return present
}

// invalid returns the error for a header that is not correct.
//
// Parameters:
//   - name: the name of the header.
func invalid(name string) error {
	return fmt.Errorf("the %s of EVC is not correct: %w", name, avutil.ErrInvalidData)
}

// addSPS reads a sequence parameter set.
//
// Parameters:
//   - r: the unit after its header.
func (s *sets) addSPS(r *bitio.Reader) error {
	f, ok := ReadFormat(r)
	h := &sps{Format: f}
	const name = "sequence parameter set"
	if !ok || !h.readOrder(r, h.readTools(r)) {
		return invalid(name)
	}
	if r.Flag() {
		h.left, h.right, h.top, h.bottom = int(r.UE()), int(r.UE()), int(r.UE()), int(r.UE())
	}
	if h.Chroma != 0 && r.Flag() && !readTables(r) {
		return invalid(name)
	}
	if r.Flag() && !h.readUsability(r) {
		return invalid(name)
	}
	s.sps[h.ID] = h
	return nil
}

// readTools reads the flags for the tools. The result tells if the set contains lists of reference pictures.
//
// Parameters:
//   - r: the reader.
func (h *sps) readTools(r *bitio.Reader) (hasLists bool) {
	const splitSizes, orderSizes = 5, 2 // The number of sizes for blocks.
	if r.Flag() {                       // The splits into two and three blocks.
		skipUE(r, splitSizes)
	}
	if r.Flag() { // The changes of the coding order.
		skipUE(r, orderSizes)
	}
	if r.Flag() { // The advanced prediction of motion vectors.
		r.Skip(3)
		h.hasMergeOffsets = r.Flag()
		r.Skip(1)
	}
	if r.Flag() && r.Flag() { // The extended intra prediction, and the copies in a picture.
		r.UE()
	}
	skipIf(r, 1) // The contexts of the entropy coder.
	skipIf(r, 1) // The transforms.
	r.Skip(1)    // The advanced deblocking filter.
	h.hasLoopFilter = r.Flag()
	r.Skip(1) // The filter with the Hadamard transform.
	hasLists = r.Flag()
	h.hasOrder = r.Flag()
	r.Skip(2) // The changes of the quantizer and of the range.
	return hasLists
}

// readOrder reads the information about the positions of the pictures and about the reference pictures. The result is false if an
// element is not correct.
//
// Parameters:
//   - r: the reader.
//   - hasLists: refer to [sps.readTools].
func (h *sps) readOrder(r *bitio.Reader, hasLists bool) bool {
	const mostOrderBits, mostGroupBits = 16, 5
	if h.hasOrder {
		if h.orderBits = int(r.UE()) + 4; h.orderBits > mostOrderBits {
			return false
		}
	}
	if !h.hasOrder || !hasLists {
		if h.groupBits = int(r.UE()); h.groupBits > mostGroupBits {
			return false
		}
		if h.groupBits == 0 {
			r.UE() // The distance between the reference pictures.
		}
	}
	if !hasLists {
		r.UE() // The number of reference pictures.
		return true
	}

	pictures := int(r.UE())
	if pictures >= mostPictures {
		return false
	}
	r.Skip(1) // The use of long-term pictures.
	kinds := 2
	if r.Flag() {
		kinds = 1 // The two directions have the same lists.
	}
	for range kinds {
		count := int(r.UE())
		if count > mostLists {
			return false
		}
		for range count {
			if !skipList(r, pictures) {
				return false
			}
		}
	}
	return true
}

// skipList reads a list of reference pictures. The result is false if it is not correct.
//
// Parameters:
//   - r: the reader.
//   - most: the largest number of pictures.
func skipList(r *bitio.Reader, most int) bool {
	count := int(r.UE())
	if count > most {
		return false
	}
	for range count {
		if r.UE() != 0 { // The distance to the picture before this one.
			r.Skip(1) // Its sign.
		}
	}
	return true
}

// readTables reads the tables that give the quantizer of the colors. The result is false if a table is too large.
//
// Parameters:
//   - r: the reader.
func readTables(r *bitio.Reader) bool {
	tables := 2
	if r.Flag() {
		tables = 1 // The two components use the same table.
	}
	r.Skip(1)
	for range tables {
		points := int(r.UE()) + 1
		if points > mostTablePoints {
			return false
		}
		for range points {
			r.Skip(6)
			r.SE()
		}
	}
	return true
}

// readUsability reads the first part of the usability information. The result is false if it is not correct.
//
// Parameters:
//   - r: the reader.
func (h *sps) readUsability(r *bitio.Reader) bool {
	const customAspect = 255
	if r.Flag() && r.Bits(8) == customAspect {
		r.Skip(32)
	}
	skipIf(r, 1)  // The overscan.
	if r.Flag() { // The type of the signal.
		r.Skip(4)
		skipIf(r, 24)
	}
	if r.Flag() { // The positions of the color samples.
		skipUE(r, 2)
	}
	r.Skip(2)
	if h.hasTiming = r.Flag(); h.hasTiming {
		units, scale := int64(r.Bits(32)), int64(r.Bits(32))
		if units != 0 && scale != 0 {
			h.rate, _ = avutil.Reduce(scale, units, 1<<30)
		}
		r.Skip(1)
	}
	for range 2 { // The models of the buffer for all units and for the pictures.
		if r.Flag() && !skipBufferModel(r) {
			return false
		}
	}
	return true
}

// skipBufferModel reads the model of the buffer of a decoder. The result is false if it is not correct.
//
// Parameters:
//   - r: the reader.
func skipBufferModel(r *bitio.Reader) bool {
	buffers := int(r.UE()) + 1
	if buffers > mostBuffers {
		return false
	}
	r.Skip(8)
	for range buffers {
		skipUE(r, 2)
		r.Skip(1)
	}
	r.Skip(20)
	return true
}

// pps contains the elements of a picture parameter set that the program uses.
type pps struct {
	sps                int  // The number of the sequence parameter set.
	hasTiles           bool // The picture has several tiles.
	tileIDBits         int
	hasArbitrarySlices bool // The slices can contain any tiles.
}

// addPPS reads a picture parameter set.
//
// Parameters:
//   - r: the unit after its header.
func (s *sets) addPPS(r *bitio.Reader) error {
	h := &pps{}
	id := int(r.UE())
	h.sps = int(r.UE())
	if id >= mostPPS || h.sps >= mostSPS {
		return invalid("picture parameter set")
	}
	skipUE(r, 3) // The usual numbers of reference pictures, and the bits for long-term pictures.
	r.Skip(1)
	columns, rows := 1, 1
	if h.hasTiles = !r.Flag(); h.hasTiles {
		columns, rows = int(r.UE())+1, int(r.UE())+1
		if columns > mostColumns || rows > mostRows {
			return invalid("picture parameter set")
		}
		if !r.Flag() { // The tiles do not have the same size.
			skipUE(r, columns-1+rows-1)
		}
		r.Skip(1)
		r.UE()
	}
	if h.tileIDBits = int(r.UE()) + 1; h.tileIDBits > mostTileIDBits {
		return invalid("picture parameter set")
	}
	skipIf(r, columns*rows*h.tileIDBits)
	skipIf(r, 5) // The adaptation of the range.
	h.hasArbitrarySlices = r.Flag()
	s.pps[id] = h
	return nil
}
