// Random access units of APV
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

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/apv"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// APV makes access units with random headers.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - seed: a number that selects the stream.
//   - count: the number of access units.
func APV(tb testing.TB, seed uint64, count int) (packets [][]cbs.Unit) {
	const mostUnits = 5 // The number of units after the primary frame.
	g := NewGenerator(tb, avcodec.APV, seed)
	kinds := []int{
		apv.UnitNonPrimaryFrame, apv.UnitPreviewFrame, apv.UnitAlphaFrame, apv.UnitInformation, apv.UnitMetadata, apv.UnitFiller,
	}
	for range count {
		units := []cbs.Unit{g.Write(tb, apv.UnitPrimaryFrame, g.apvFrame(apv.UnitPrimaryFrame))}
		for range g.Random.IntN(mostUnits + 1) {
			kind := kinds[g.Random.IntN(len(kinds))]
			var content any
			switch kind {
			case apv.UnitInformation:
				content = g.apvInformation()
			case apv.UnitMetadata:
				content = g.apvMetadata()
			case apv.UnitFiller:
				content = &apv.RawFillerUnit{RawUnitHeader: apv.RawUnitHeader{Type: kind}, RawFiller: apv.RawFiller{FillerSize: g.number(4, 9)}}
			default:
				content = g.apvFrame(kind)
			}
			units = append(units, g.Write(tb, kind, content))
		}
		packets = append(packets, units)
	}
	return packets
}

// apvFormat makes the random format of a frame.
func (g *Generator) apvFormat() apv.RawFrameInfo {
	const mostSize = 300
	chroma := []int{0, 2, 3, 4}[g.Random.IntN(4)]
	return apv.RawFrameInfo{
		ProfileIDC: g.number(0, 255), LevelIDC: g.number(0, 255), BandIDC: g.number(0, 7),
		FrameWidth: g.number(1, mostSize), FrameHeight: g.number(1, mostSize),
		ChromaFormatIDC: chroma, BitDepthMinus8: 2 * g.number(1, 2), CaptureTimeDistance: g.number(0, 255),
	}
}

// apvFrame makes a random frame.
//
// Parameters:
//   - kind: the type of the unit.
func (g *Generator) apvFrame(kind int) *apv.RawFrame {
	const mostData, mostFiller = 30, 5
	f := &apv.RawFrame{RawUnitHeader: apv.RawUnitHeader{Type: kind, GroupID: g.number(0, 65535)}}
	f.RawFrameInfo = g.apvFormat()
	f.ColorPrimaries, f.TransferCharacteristics, f.MatrixCoefficients = 2, 2, 2
	if f.ColorDescriptionPresentFlag = g.flag(); f.ColorDescriptionPresentFlag {
		f.ColorPrimaries, f.TransferCharacteristics, f.MatrixCoefficients = g.number(0, 255), g.number(0, 255), g.number(0, 255)
		f.FullRangeFlag = g.flag()
	}
	components := map[int]int{0: 1, 2: 3, 3: 3, 4: 4}[f.ChromaFormatIDC]
	if f.UseQMatrix = g.flag(); f.UseQMatrix {
		for i := range components {
			for y := range f.QMatrix[i] {
				for x := range f.QMatrix[i][y] {
					f.QMatrix[i][y][x] = g.number(1, 255)
				}
			}
		}
	}
	f.TileWidthInMbs, f.TileHeightInMbs, f.TileSizePresentInFHFlag = g.number(4, 40), g.number(4, 40), g.flag()
	tileWidth, tileHeight := 16*f.TileWidthInMbs, 16*f.TileHeightInMbs
	count := ((f.FrameWidth + tileWidth - 1) / tileWidth) * ((f.FrameHeight + tileHeight - 1) / tileHeight)
	for range count {
		var t apv.RawTile
		for i := range components {
			t.QP[i], t.Data[i] = g.number(0, 63), g.bytes(mostData)
		}
		if g.flag() {
			t.Dummy = g.bytes(mostData)
		}
		f.Tiles = append(f.Tiles, t)
	}
	f.FillerSize = g.number(0, mostFiller)
	return f
}

// apvInformation makes a random description of an access unit.
func (g *Generator) apvInformation() *apv.RawInformation {
	h := &apv.RawInformation{RawUnitHeader: apv.RawUnitHeader{Type: apv.UnitInformation}}
	for range g.number(1, 8) {
		h.Frames = append(h.Frames, apv.RawListedFrame{Type: g.number(0, 255), GroupID: g.number(0, 255), RawFrameInfo: g.apvFormat()})
	}
	return h
}

// apvMetadata makes random metadata.
func (g *Generator) apvMetadata() *apv.RawMetadata {
	const mostData = 600 // The size of some metadata must have more than one byte.
	h := &apv.RawMetadata{RawUnitHeader: apv.RawUnitHeader{Type: apv.UnitMetadata}}
	for range g.number(1, 8) {
		var p apv.RawPayload
		switch g.Random.IntN(6) {
		case 0:
			content := &apv.RawRegistered{CountryCode: 0xB5, Data: g.bytes(mostData)}
			if g.flag() {
				content.CountryCode, content.CountryCodeExtension = 0xFF, g.number(0, 255)
			}
			p = apv.RawPayload{Type: apv.MetadataRegistered, Content: content}
		case 1:
			content := &apv.RawMasteringDisplay{MaxLuminance: g.number(0, 1<<32-1), MinLuminance: g.number(0, 1<<32-1)}
			for i := range content.PrimaryX {
				content.PrimaryX[i], content.PrimaryY[i] = g.number(0, 65535), g.number(0, 65535)
			}
			p = apv.RawPayload{Type: apv.MetadataMasteringDisplay, Content: content}
		case 2:
			p = apv.RawPayload{Type: apv.MetadataLightLevel, Content: &apv.RawLightLevel{MaxCLL: g.number(0, 65535), MaxFALL: 7}}
		case 3:
			p = apv.RawPayload{Type: apv.MetadataFiller, Content: &apv.RawFillerPayload{Size: g.number(0, mostData)}}
		case 4:
			p = apv.RawPayload{Type: apv.MetadataUserDefined, Content: &apv.RawUserDefined{UUID: [16]byte{1, 2}, Data: g.bytes(mostData)}}
		default:
			p = apv.RawPayload{Type: g.number(171, 1000), Content: &apv.RawUndefined{Data: g.bytes(mostData)}}
		}
		h.Payloads = append(h.Payloads, p)
	}
	return h
}
