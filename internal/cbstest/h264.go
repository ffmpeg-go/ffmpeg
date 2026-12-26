// Random streams for H.264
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
	"github.com/ffmpeg-go/ffmpeg/avcodec/h264"
	"github.com/ffmpeg-go/ffmpeg/avcodec/h2645"
)

// messageTypes contains the types of the messages in the random streams. The type 200 is not known.
var messageTypes = [...]byte{
	h2645.MessageBufferingPeriod, h2645.MessagePictureTiming, h2645.MessagePanScan, h2645.MessageUserDataRegistered,
	h2645.MessageUserDataUnregistered, h2645.MessageRecoveryPoint, h2645.MessageFilmGrain, h2645.MessageFramePacking,
	h2645.MessageDisplayOrientation, h2645.MessageActiveParameterSets, h2645.MessagePictureHash, h2645.MessageTimeCode,
	h2645.MessageMasteringDisplay, h2645.MessageLightLevel, h2645.MessageAlternativeTransfer, h2645.MessageAmbientViewing,
	h2645.MessageAlphaChannel, h2645.MessageFrameField, h2645.MessageThreeDimensionalReference, 200,
}

// Messages makes a unit with messages of random types.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - kind: the type of the unit.
//   - header: the header of the unit.
//   - prepare: refer to [Generator.Unit].
func (g *Generator) Messages(tb testing.TB, kind int, header []byte, prepare func(u *cbs.Unit) bool) cbs.Unit {
	tb.Helper()
	return g.AnyUnit(tb, kind, func() (start []byte, size int) {
		size = 1 + g.Random.IntN(200)
		message := messageTypes[g.Random.IntN(len(messageTypes))]
		if message == h2645.MessageFilmGrain {
			size *= 1 + g.Random.IntN(20) // This message can have many elements.
		}
		start = append(header, message)
		for left := size; ; left -= 255 {
			if start = append(start, byte(min(left, 255))); left < 255 {
				break
			}
		}
		// Random bits rarely give a correct first byte for these messages.
		most := 0
		switch message {
		case h2645.MessagePictureHash:
			most = 3
		case h2645.MessageActiveParameterSets:
			most = 16
		}
		if most > 0 {
			start = append(start, byte(g.Random.IntN(most)))
			size--
		}
		return start, size + 1 // There is one more byte for the end marker of the unit.
	}, func(u *cbs.Unit) bool {
		list := u.Content.(interface{ List() *h2645.MessageList }).List().Messages
		// Remove the extra bits from some messages.
		for i := range list {
			if g.Random.IntN(2) == 0 {
				list[i].Extension, list[i].ExtensionBits = nil, 0
			}
		}
		return len(list) > 0 && prepare(u)
	})
}

// hasSmallGrain tells if the film grain in a unit has a repetition period that FFmpeg reads correctly. FFmpeg keeps only 8
// bits.
//
// Parameters:
//   - u: the unit.
func hasSmallGrain(u *cbs.Unit) bool {
	const most = 255
	for h := range h2645.Messages[h2645.RawFilmGrain]([]cbs.Unit{*u}) {
		if h.RepetitionPeriod > most {
			return false
		}
	}
	return true
}

// H264 makes access units with random headers. The first unit has the parameter sets.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed: a number that selects the stream.
//   - count: the number of access units.
func H264(tb testing.TB, seed uint64, count int) (packets [][]cbs.Unit) {
	const (
		delimiter, messages, slice, keySlice, filler = 9, 6, 1, 5, 12

		mostLongTerms = 1 << 8 // FFmpeg keeps only 8 bits of the numbers of these pictures.
	)
	g := NewGenerator(tb, avcodec.H264, seed)
	hasNumbers := func(u *cbs.Unit) bool {
		s := u.Content.(*h264.RawSlice)
		for _, l := range s.Lists {
			for _, m := range l.Modifications {
				if m.LongTermPicNum >= mostLongTerms {
					return false
				}
			}
		}
		for _, m := range s.Markings {
			if m.LongTermPicNum >= mostLongTerms || m.LongTermFrameIdx >= mostLongTerms {
				return false
			}
		}
		return len(s.Data) > 0
	}
	for i := range count {
		units := []cbs.Unit{g.Unit(tb, delimiter, []byte{delimiter}, 1, nil)}
		if i == 0 {
			units = append(units, parameterSets(tb, g)...)
		}
		for range g.Random.IntN(3) {
			units = append(units, g.Messages(tb, messages, []byte{messages}, hasSmallGrain))
		}
		kind := byte(slice)
		if i == 0 {
			kind = keySlice
		}
		for range 1 + g.Random.IntN(3) {
			units = append(units, g.Unit(tb, int(kind), []byte{byte(g.Random.IntN(4))<<5 | kind}, 300, hasNumbers))
		}
		packets = append(packets, append(units, g.Unit(tb, filler, []byte{filler, 0xFF, 0xFF, 0xFF, 0x80}, 0, nil)))
	}
	return packets
}

// parameterSets makes a sequence parameter set and a picture parameter set for H.264. The decoder of FFmpeg accepts them.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - g: the generator of the stream.
func parameterSets(tb testing.TB, g *Generator) []cbs.Unit {
	tb.Helper()
	const (
		sps, pps     = 0x67, 0x68
		kind         = 0x1F
		mostMapUnits = 1 << 16 // FFmpeg keeps only 16 bits of the positions in the map of the slice groups.
	)
	profiles := [...]byte{66, 77, 88, 100, 110, 122, 244, 44, 83, 86, 118, 128, 138}
	for {
		g.Reset() // The generator must not use a set that the function rejects.
		start := []byte{sps, profiles[g.Random.IntN(len(profiles))], byte(g.Random.IntN(64)) << 2, 40}
		units := []cbs.Unit{g.Unit(tb, sps&kind, start, 200, func(u *cbs.Unit) bool {
			h := u.Content.(*h264.RawSPS)
			return (h.PicWidthInMBsMinus1+1)*(h.PicHeightInMapUnitsMinus1+1) < mostMapUnits
		}), g.Unit(tb, pps&kind, []byte{pps}, 200, func(u *cbs.Unit) bool {
			// Random bits rarely select a set with a large number.
			return u.Content.(*h264.RawPPS).PicParameterSetID < 2
		})}
		var sets h264.ParameterSets
		if sets.AddSPS(units[0].Data[1:], false) == nil && sets.AddPPS(units[1].Data[1:]) == nil {
			return units
		}
	}
}
