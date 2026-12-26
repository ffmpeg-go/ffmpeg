// Random headers of VVC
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

package cbstest

import (
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/vvc"
)

// These are the types of units of VVC in the random streams.
const (
	vvcKeySlice, vvcOperatingPoint, vvcDecoding = 7, 12, 13
	vvcVPS, vvcSPS, vvcPPS                      = 14, 15, 16
	vvcPrefixAPS, vvcSuffixAPS                  = 17, 18
	vvcPicture, vvcDelimiter                    = 19, 20
	vvcPrefix, vvcSuffix, vvcFiller             = 23, 24, 25
)

// vvcHeader returns the header of a unit.
//
// Parameters:
//   - kind: the type of the unit.
func vvcHeader(kind int) []byte { return []byte{0, byte(kind<<3 | 1)} }

// writeVVCProfile writes a random profile and a random level.
//
// Parameters:
//   - g: the generator of the stream.
//   - w: gets the bits.
//   - last: the number of the last temporal layer.
func writeVVCProfile(g *Generator, w *cbs.Coder, last int) {
	// random writes some random bits.
	random := func(count int) {
		for range count {
			w.WriteBits(1, uint32(g.Random.IntN(2)))
		}
	}
	align := func() {
		for !w.Aligned() {
			w.WriteBits(1, 0)
		}
	}
	random(18)
	hasConstraints := g.Random.IntN(2) == 0
	w.Flag("gci_present_flag", &hasConstraints)
	if hasConstraints {
		const flags = len(vvc.RawConstraints{}.Limits) - 3 // Three of the elements have more than one bit.
		random(3)
		w.WriteBits(4, uint32(g.Random.IntN(9)))
		w.WriteBits(2, uint32(g.Random.IntN(4)))
		random(flags - 3 + 2)
		more := g.Random.IntN(12)
		w.WriteBits(8, uint32(more))
		random(more)
	}
	align()

	present := g.Random.Uint32() & (1<<uint(last) - 1)
	if last > 0 {
		w.WriteBits(8, present<<uint(8-last))
	}
	for i := range last {
		if present>>uint(i)&1 != 0 {
			random(8)
		}
	}
	more := g.Random.IntN(3)
	w.WriteBits(8, uint32(more))
	random(32 * more)
}

// VVC makes access units with random headers. The first unit has the parameter sets.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed: a number that selects the stream.
//   - count: the number of access units.
func VVC(tb testing.TB, seed uint64, count int) (packets [][]cbs.Unit) {
	g := NewGenerator(tb, avcodec.VVC, seed)
	sliceTypes := [...]int{0, 1, 2, 3, 7, 8, 9, 10}
	sets := vvcSets(tb, g)
	for i := range count {
		units := []cbs.Unit{g.Unit(tb, vvcDelimiter, vvcHeader(vvcDelimiter), 1, nil)}
		if i == 0 {
			for _, kind := range []int{vvcOperatingPoint, vvcDecoding} {
				units = append(units, vvcLayers(tb, g, kind))
			}
			units = append(units, sets...)
		}
		for range g.Random.IntN(3) {
			units = append(units, vvcTables(tb, g, vvcPrefixAPS))
		}
		for range g.Random.IntN(3) {
			units = append(units, g.Messages(tb, vvcPrefix, vvcHeader(vvcPrefix), func(*cbs.Unit) bool { return true }))
		}

		kind := vvcKeySlice
		if i > 0 {
			kind = sliceTypes[g.Random.IntN(len(sliceTypes))]
		}
		sliceCount := g.Random.IntN(4) // For zero, the header of the picture is in the only slice.
		if sliceCount > 0 {
			units = append(units, g.Unit(tb, vvcPicture, vvcHeader(vvcPicture), 300, func(u *cbs.Unit) bool {
				return hasSmallPositions(&u.Content.(*vvc.RawPH).RefPicLists)
			}))
		}
		for range max(sliceCount, 1) {
			units = append(units, g.Unit(tb, kind, vvcHeader(kind), 600, func(u *cbs.Unit) bool {
				const mostTiles = 256
				s := u.Content.(*vvc.RawSlice)
				return len(s.Data) > 0 && s.PictureHeaderInSliceHeaderFlag == (sliceCount == 0) &&
					s.NumTilesInSliceMinus1 < mostTiles && hasSmallPositions(&s.RefPicLists) && hasSmallPositions(&s.PictureHeader.RefPicLists)
			}))
		}
		if g.Random.IntN(2) == 0 {
			units = append(units, vvcTables(tb, g, vvcSuffixAPS))
		}
		if g.Random.IntN(2) == 0 {
			units = append(units, g.Messages(tb, vvcSuffix, vvcHeader(vvcSuffix), func(*cbs.Unit) bool { return true }))
		}
		packets = append(packets, units)
	}
	return packets
}

// vvcTables makes an adaptation parameter set.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - g: the generator of the stream.
//   - kind: the type of the unit.
func vvcTables(tb testing.TB, g *Generator, kind int) cbs.Unit {
	tb.Helper()
	table := g.Random.IntN(3)
	return g.AnyUnit(tb, kind, func() ([]byte, int) {
		return g.start(vvcHeader(kind), func(w *cbs.Coder) {
			w.WriteBits(3, uint32(table))
			w.WriteBits(5, uint32(g.Random.IntN(4)))
		}), 2000
	}, nil)
}

// vvcLayers makes a unit that describes the layers for the decoder.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - g: the generator of the stream.
//   - kind: the type of the unit.
func vvcLayers(tb testing.TB, g *Generator, kind int) cbs.Unit {
	tb.Helper()
	if kind == vvcOperatingPoint {
		return g.Unit(tb, kind, vvcHeader(kind), 20, nil)
	}
	return g.AnyUnit(tb, kind, func() ([]byte, int) {
		return g.start(vvcHeader(kind), func(w *cbs.Coder) {
			last := g.Random.IntN(2)
			w.WriteBits(4, g.Random.Uint32()&15)
			w.WriteBits(4, uint32(last))
			for range last + 1 {
				writeVVCProfile(g, w, 0)
			}
		}), 20
	}, nil)
}

// hasSmallPositions tells if FFmpeg can keep the positions of the reference pictures. It has only 8 or 16 bits for them.
//
// Parameters:
//   - h: the lists of the reference pictures.
func hasSmallPositions(h *vvc.RawRefPicLists) bool {
	const most = 1<<16 - 1
	for i := range h {
		if !hasSmallList(&h[i].List) || slices.ContainsFunc(h[i].LongTerm, func(p vvc.RawLongTermPic) bool {
			return p.DeltaPOCMsbCycle > most
		}) {
			return false
		}
	}
	return true
}

// hasSmallList is the same as [hasSmallPositions] for one list.
//
// Parameters:
//   - h: the list.
func hasSmallList(h *vvc.RawRefPicList) bool {
	const most = 1<<8 - 1
	return !slices.ContainsFunc(h.Entries, func(p vvc.RawRefPic) bool { return p.AbsDeltaPOC > most || p.POCLsb > most })
}

// hasSmallBuffers tells if FFmpeg can keep the limits for the buffer of the decoded pictures. It has only 8 bits for one of
// them.
//
// Parameters:
//   - layers: the limits.
func hasSmallBuffers(layers []vvc.RawDPB) bool {
	const most = 1<<8 - 1
	return !slices.ContainsFunc(layers, func(l vvc.RawDPB) bool { return l.MaxLatencyIncreasePlus1 > most })
}

// hasOneModel tells if the model of the buffers is only for all units or only for the slices. FFmpeg can keep only one.
//
// Parameters:
//   - t: the parts that are the same for all layers.
func hasOneModel(t *vvc.RawTiming) bool {
	return !t.NALHRDParamsPresentFlag || !t.VCLHRDParamsPresentFlag
}

// vvcLayerSet makes a video parameter set for a random number of layers.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - g: the generator of the stream.
//   - id: the number of the set.
//   - write: writes the bits after the number of the set.
func vvcLayerSet(tb testing.TB, g *Generator, id int, write func(w *cbs.Coder)) cbs.Unit {
	tb.Helper()
	return g.AnyUnit(tb, vvcVPS, func() ([]byte, int) {
		return g.start(vvcHeader(vvcVPS), func(w *cbs.Coder) {
			w.WriteBits(4, uint32(id))
			write(w)
		}), 1500
	}, func(u *cbs.Unit) bool {
		h := u.Content.(*vvc.RawVPS)
		for i := range h.DPBParams {
			if !hasSmallBuffers(h.DPBParams[i].Params[:]) {
				return false
			}
		}
		return len(h.OLSTiming) < 2 && hasOneModel(&h.Timing)
	})
}

// writeTwoLayers writes the first part of a video parameter set for two layers. The second layer uses the first one.
//
// Parameters:
//   - g: the generator of the stream.
//   - w: gets the bits.
func writeTwoLayers(g *Generator, w *cbs.Coder) {
	last := g.Random.IntN(4) // The last temporal layer.
	w.WriteBits(6, 1)
	w.WriteBits(3, uint32(last))
	if last > 0 {
		w.WriteBits(1, 1) // All profiles are for this number of temporal layers.
	}
	w.WriteBits(1, 0)    // The layers are not independent.
	w.WriteBits(6, 0)    // The number of the first layer.
	w.WriteBits(7, 1<<1) // The number of the second layer. It is not independent.
	w.WriteBits(2, 1)
	mode := g.Random.IntN(3)
	w.WriteBits(2, uint32(mode))
	if mode == 2 {
		w.WriteBits(10, uint32(1+g.Random.IntN(2)*2)) // One more set of layers, with the second layer.
	}
	w.WriteBits(8, 0) // There is one profile.
	for !w.Aligned() {
		w.WriteBits(1, 0)
	}
	writeVVCProfile(g, w, last)
}

// vvcSequence makes a sequence parameter set and two picture parameter sets.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - g: the generator of the stream.
//   - id, layerSet, layer: the numbers of the set, of the video parameter set and of the layer.
//   - changes: true if the pictures can have different sizes.
func vvcSequence(tb testing.TB, g *Generator, id, layerSet, layer int, changes bool) (units []cbs.Unit) {
	tb.Helper()
	// A panorama must have a minimum width.
	width, height := 384+64*g.Random.IntN(6), 64+64*g.Random.IntN(8)
	header := func(kind int) []byte {
		h := vvcHeader(kind)
		h[0] = byte(layer)
		return h
	}
	units = append(units, g.AnyUnit(tb, vvcSPS, func() ([]byte, int) {
		return g.start(header(vvcSPS), func(w *cbs.Coder) {
			last := g.Random.IntN(4)
			w.WriteBits(8, uint32(id<<4|layerSet))
			w.WriteBits(3, uint32(last))
			w.WriteBits(4, g.Random.Uint32()&15)
			w.WriteBits(1, 1)
			writeVVCProfile(g, w, last)
			w.WriteBits(1, g.Random.Uint32()&1)
			if changes {
				w.WriteBits(2, 3)
			} else {
				w.WriteBits(1, 0)
			}
			w.UE("width", &width, 0, width)
			w.UE("height", &height, 0, height)
		}), 1500
	}, func(u *cbs.Unit) bool {
		h := u.Content.(*vvc.RawSPS)
		for i := range h.RefPicLists {
			if slices.ContainsFunc(h.RefPicLists[i], func(l vvc.RawRefPicList) bool { return !hasSmallList(&l) }) {
				return false
			}
		}
		// The random number of a subpicture in a slice is rarely correct if it has many bits.
		return h.SubpicIDLenMinus1 < 4 && hasSmallBuffers(h.DPBParams[:]) && hasOneModel(&h.Timing)
	}))
	for i := range 2 {
		units = append(units, g.AnyUnit(tb, vvcPPS, func() ([]byte, int) {
			return g.start(header(vvcPPS), func(w *cbs.Coder) {
				w.WriteBits(6, uint32(2*id+i))
				w.WriteBits(4, uint32(id))
				w.WriteBits(1, g.Random.Uint32()&1)
				if changes && i > 0 {
					height = 64
				}
				w.UE("width", &width, 0, width)
				w.UE("height", &height, 0, height)
			}), 1500
		}, func(u *cbs.Unit) bool {
			h := u.Content.(*vvc.RawPPS)
			// FFmpeg shows a message if a slice has the position of the previous one.
			return !h.TileIdxDeltaPresentFlag || !slices.ContainsFunc(h.Slices[:max(len(h.Slices)-1, 0)],
				func(s vvc.RawRectSlice) bool { return s.TileIdxDelta == 0 })
		}))
	}
	return units
}

// vvcSets makes the parameter sets for VVC.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - g: the generator of the stream.
func vvcSets(tb testing.TB, g *Generator) []cbs.Unit {
	tb.Helper()
	random := func(w *cbs.Coder) {
		w.WriteBits(6, uint32(g.Random.IntN(4)))
		w.WriteBits(3, uint32(g.Random.IntN(4)))
	}
	return slices.Concat(
		[]cbs.Unit{vvcLayerSet(tb, g, 1, random), vvcLayerSet(tb, g, 2, func(w *cbs.Coder) { writeTwoLayers(g, w) })},
		vvcSequence(tb, g, 0, 0, 0, false), vvcSequence(tb, g, 1, 0, 0, false), vvcSequence(tb, g, 2, 2, 1, true),
	)
}
