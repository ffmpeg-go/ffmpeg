// Random headers of HEVC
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
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/cbs"
	"github.com/ffmpeg-go/ffmpeg/avcodec/h2645"
	"github.com/ffmpeg-go/ffmpeg/avcodec/hevc"
)

// These are the types of units of HEVC in the random streams.
const (
	hevcKeySlice, hevcVPS, hevcSPS, hevcPPS           = 19, 32, 33, 34
	hevcDelimiter, hevcFiller, hevcPrefix, hevcSuffix = 35, 38, 39, 40
)

// hevcHeader returns the header of a unit.
//
// Parameters:
//   - kind: the type of the unit.
func hevcHeader(kind int) []byte { return []byte{byte(kind << 1), 1} }

// hevcStart makes the first bits of a unit. The generator cannot make them, because random bits are rarely correct. The bits
// after them are random up to the end of a byte.
//
// Parameters:
//   - g: the generator of the stream.
//   - kind: the type of the unit.
//   - write: writes the bits after the header.
func hevcStart(g *Generator, kind int, write func(w *cbs.Coder)) []byte {
	w := cbs.NewWriter()
	w.WriteBytes(hevcHeader(kind))
	write(w)
	for !w.Aligned() {
		w.WriteBits(1, uint32(g.Random.IntN(2)))
	}
	return w.Take()
}

// writeProfile writes a random profile. Some bits must be zero, and the profile selects them.
//
// Parameters:
//   - g: the generator of the stream.
//   - w: gets the bits.
func writeProfile(g *Generator, w *cbs.Coder) {
	profile, others := 1+g.Random.IntN(11), g.Random.Uint32()&g.Random.Uint32()&g.Random.Uint32()
	has := func(profiles ...int) uint32 {
		for _, p := range profiles {
			if p == profile || others>>uint(31-p)&1 != 0 {
				return 1
			}
		}
		return 0
	}
	w.WriteBits(2, 0)
	w.WriteBits(6, g.Random.Uint32()&1<<5|uint32(profile))
	w.WriteBits(32, others)
	w.WriteBits(4, g.Random.Uint32()&15)
	flags := uint32(0)
	switch {
	case has(5, 9, 10, 11) != 0:
		flags = g.Random.Uint32() & 0x3FF
	case has(4, 6, 7, 8) != 0:
		flags = g.Random.Uint32() & 0x3FE
	case has(2) != 0:
		flags = g.Random.Uint32() & 4
	}
	w.WriteBits(10, flags)
	w.WriteBits(32, 0)
	w.WriteBits(2, has(1, 2, 3, 4, 5, 9, 11)&g.Random.Uint32())
}

// writeLevels writes random profiles and levels for the stream and its temporal layers.
//
// Parameters:
//   - g: the generator of the stream.
//   - w: gets the bits.
//   - last: the number of the last temporal layer.
func writeLevels(g *Generator, w *cbs.Coder, last int) {
	writeProfile(g, w)
	w.WriteBits(8, g.Random.Uint32()&0xFF)
	if last == 0 {
		return
	}
	present := g.Random.Uint32() >> uint(16+2*(8-last)) << uint(2*(8-last))
	w.WriteBits(16, present)
	for i := range last {
		if present>>uint(15-2*i)&1 != 0 {
			writeProfile(g, w)
		}
		if present>>uint(14-2*i)&1 != 0 {
			w.WriteBits(8, g.Random.Uint32()&0xFF)
		}
	}
}

// HEVC makes access units with random headers. The first unit has the parameter sets.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed: a number that selects the stream.
//   - count: the number of access units.
func HEVC(tb testing.TB, seed uint64, count int) (packets [][]cbs.Unit) {
	g := NewGenerator(tb, avcodec.HEVC, seed)
	sliceTypes := [...]int{0, 1, 3, 8, 9, 16, 20, 21}
	for i := range count {
		units := []cbs.Unit{g.Unit(tb, hevcDelimiter, hevcHeader(hevcDelimiter), 1, nil)}
		if i == 0 {
			units = append(units, hevcSets(tb, g)...)
		} else if i == 1 {
			units = append(units, moreHEVCSets(tb, g)...)
		}
		for range g.Random.IntN(3) {
			units = append(units, g.Messages(tb, hevcPrefix, hevcHeader(hevcPrefix), limitMessages))
		}
		kind := hevcKeySlice
		if i > 0 {
			kind = sliceTypes[g.Random.IntN(len(sliceTypes))]
		}
		for j := range 1 + g.Random.IntN(3) {
			units = append(units, g.Unit(tb, kind, hevcHeader(kind), 300, func(u *cbs.Unit) bool {
				s := u.Content.(*hevc.RawSlice)
				return len(s.Data) > 0 && s.FirstSliceSegmentInPicFlag == (j == 0) && hasSmallNumbers(s)
			}))
		}
		if g.Random.IntN(2) == 0 {
			units = append(units, g.Messages(tb, hevcSuffix, hevcHeader(hevcSuffix), limitMessages))
		}
		filler := append(hevcHeader(hevcFiller), 0xFF, 0xFF, 0xFF, 0x80)
		packets = append(packets, append(units, g.Unit(tb, hevcFiller, filler, 0, nil)))
	}
	return packets
}

// hasSmallNumbers tells if FFmpeg can keep all elements of a slice. It has only 8 or 16 bits for some of them.
//
// Parameters:
//   - s: the slice.
func hasSmallNumbers(s *hevc.RawSlice) bool {
	const mostPosition, mostOffset, mostAddress = 1<<8 - 1, 1<<15 - 1, 1<<16 - 1
	if s.SliceSegmentAddress > mostAddress {
		return false
	}
	for _, picture := range s.LongTerm {
		if picture.POCLsb > mostPosition {
			return false
		}
	}
	for _, list := range s.Lists {
		for _, w := range list.Weights {
			for _, offset := range w.Offset {
				if offset > mostOffset || offset < -mostOffset-1 {
					return false
				}
			}
		}
	}
	return true
}

// limitMessages removes the bits of messages that FFmpeg cannot keep. It has only 8 bits for some elements.
//
// Parameters:
//   - u: the unit with the messages.
func limitMessages(u *cbs.Unit) bool {
	for h := range h2645.Messages[hevc.RawReferenceDisplays]([]cbs.Unit{*u}) {
		for i := range h.Displays {
			h.Displays[i].Width.Mantissa &= 0xFF
			h.Displays[i].Distance.Mantissa &= 0xFF
		}
	}
	return true
}

// limitColours removes the bits of a table for colors that FFmpeg cannot keep. It has only 8 bits for each coefficient.
//
// Parameters:
//   - h: the table.
func limitColours(h *hevc.RawColourMapping) {
	for y := range h.Vertices {
		for i := range h.Vertices[y] {
			for j := range h.Vertices[y][i] {
				for k := range h.Vertices[y][i][j] {
					for l := range h.Vertices[y][i][j][k].Coefficients {
						h.Vertices[y][i][j][k].Coefficients[l].ResCoeffR &= 0xFF
					}
				}
			}
		}
	}
}

// hevcSets makes the parameter sets for HEVC. The decoder of FFmpeg accepts them.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - g: the generator of the stream.
func hevcSets(tb testing.TB, g *Generator) []cbs.Unit {
	tb.Helper()
	for {
		g.Reset() // The generator must not use a set that the function rejects.
		last := g.Random.IntN(4)
		vps := g.AnyUnit(tb, hevcVPS, func() ([]byte, int) {
			return hevcStart(g, hevcVPS, func(w *cbs.Coder) {
				w.WriteBits(16, 0x0C11|g.Random.Uint32()&7<<4|uint32(last)<<1)
				w.WriteBits(16, 0xFFFF)
				writeLevels(g, w, last)
			}), 300
		}, func(u *cbs.Unit) bool { return u.Content.(*hevc.RawVPS).NumLayerSetsMinus1 < 4 })
		sps := g.AnyUnit(tb, hevcSPS, func() ([]byte, int) {
			return hevcStart(g, hevcSPS, func(w *cbs.Coder) {
				w.WriteBits(8, uint32(last)<<1|1)
				writeLevels(g, w, last)
				id, format := 0, g.Random.IntN(4)
				w.UE("sps_seq_parameter_set_id", &id, 0, 0)
				w.UE("chroma_format_idc", &format, 0, 3)
				if format == 3 {
					w.WriteBits(1, uint32(g.Random.IntN(2)))
				}
				for range 2 {
					size := 64 + 64*g.Random.IntN(8)
					w.UE("size", &size, 0, size)
				}
			}), 1500
		}, nil)
		pps := g.Unit(tb, hevcPPS, hevcHeader(hevcPPS), 1500, func(u *cbs.Unit) bool {
			h := u.Content.(*hevc.RawPPS)
			return h.PicParameterSetID == 0 && !h.TilesEnabledFlag && !h.ExtensionPresentFlag
		})
		var sets hevc.ParameterSets
		if sets.AddVPS(vps.Data[2:]) == nil && sets.AddSPS(sps.Data[2:]) == nil && sets.AddPPS(pps.Data[2:]) == nil {
			return []cbs.Unit{vps, sps, pps}
		}
	}
}

// moreHEVCSets makes parameter sets with elements that the decoder of FFmpeg does not permit. FFmpeg opens the stream before
// it gets them.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - g: the generator of the stream.
func moreHEVCSets(tb testing.TB, g *Generator) (units []cbs.Unit) {
	const size, allLayers = 1500, 7
	units = append(units, g.AnyUnit(tb, hevcSPS, func() ([]byte, int) {
		start := hevcStart(g, hevcSPS, func(w *cbs.Coder) { w.WriteBits(7, allLayers) })
		start[1] |= 1 << 3 // The set is for the layer 1.
		return start, size
	}, func(u *cbs.Unit) bool { return u.Content.(*hevc.RawSPS).SeqParameterSetID > 0 }))
	for _, needs := range []func(h *hevc.RawPPS) bool{
		func(h *hevc.RawPPS) bool {
			return h.MultilayerExtensionFlag && h.MultilayerExtension.NumRefLocOffsets > 0
		},
		func(h *hevc.RawPPS) bool {
			return h.MultilayerExtensionFlag && h.MultilayerExtension.ColourMappingEnabledFlag
		},
		func(h *hevc.RawPPS) bool { return h.TilesEnabledFlag },
		func(h *hevc.RawPPS) bool { return h.SCCExtensionFlag },
	} {
		units = append(units, g.Unit(tb, hevcPPS, hevcHeader(hevcPPS), size, func(u *cbs.Unit) bool {
			h := u.Content.(*hevc.RawPPS)
			if h.MultilayerExtension.ColourMapping != nil {
				limitColours(h.MultilayerExtension.ColourMapping)
			}
			return h.PicParameterSetID > 0 && needs(h)
		}))
	}
	return units
}
