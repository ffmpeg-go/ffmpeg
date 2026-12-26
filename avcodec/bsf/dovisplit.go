// Bitstream filter dovi_split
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

// Ported to Go from libavcodec/bsf/dovi_split.c in FFmpeg 9.1.

package bsf

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() { register("dovi_split", []string{"mode"}, newLayerSplit, avcodec.HEVC) }

// shortestHVCC is the number of bytes in an HEVC configuration record that has no parameter sets.
const shortestHVCC = 23

// layers tells which parts of a Dolby Vision stream a filter keeps.
type layers struct{ enhancement, rpu bool }

// layerSplit keeps one layer of a Dolby Vision stream.
type layerSplit struct {
	layers
	inSize, outSize int // The number of bytes in the size before each unit. It is 0 if the stream has start codes.
}

// newLayerSplit makes the filter dovi_split. It makes a stream from the base layer or from the enhancement layer.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newLayerSplit(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	modes := []layers{{}, {rpu: true}, {enhancement: true}, {enhancement: true, rpu: true}}
	mode := options.NamedInt("mode", 0, 0, len(modes)-1, map[string]int{"bl": 0, "bl_rpu": 1, "el": 2, "el_rpu": 3})
	if err := options.Err(); err != nil {
		return nil, err
	}
	f := &layerSplit{layers: modes[mode], inSize: unitSizeBytes(format.Extradata)}

	profile := uint8(7) // The usual profile with an enhancement layer.
	if config, ok := avcodec.UnpackSideData[avcodec.DolbyVision](format.SideData.Get(avcodec.SideDolbyVision)); ok {
		profile = config.Profile
		if f.enhancement {
			config.HasBase = 0
		} else {
			config.HasEnhancement = 0
		}
		if !f.rpu {
			config.HasRPU = 0
		}
		format.SideData.Set(avcodec.SideDolbyVision, avcodec.PackSideData(config))
	}
	if f.enhancement {
		if record := format.SideData.Get(avcodec.SideHEVCConfiguration); len(record) >= shortestHVCC {
			format.Extradata = record
		}
		divisor := enhancementDivisor(format, profile)
		format.Width /= divisor
		format.Height /= divisor
	}
	format.SideData.Delete(avcodec.SideHEVCConfiguration)
	f.outSize = unitSizeBytes(format.Extradata)
	return avcodec.PacketFilter(f.filter), nil
}

// enhancementDivisor returns the number by which the sides of the picture are smaller in the enhancement layer.
//
// Parameters:
//   - format: the format of the stream.
//   - profile: the profile of Dolby Vision.
func enhancementDivisor(format *avcodec.BitstreamFormat, profile uint8) int {
	const fullHD = 1920
	switch profile {
	case 2, 4, 6:
		return 2
	case 3:
	case 7:
		if format.Width > fullHD {
			return 2
		}
	default:
		format.Warn(fmt.Sprintf("Unexpected DV Profile %d.", profile))
	}
	return 1
}

// unitSizeBytes returns the number of bytes in the size before each unit, or 0 if the stream has start codes.
//
// Parameters:
//   - extradata: the global header of the stream.
func unitSizeBytes(extradata []byte) int {
	if len(extradata) < shortestHVCC || extradata[0] != 1 {
		return 0
	}
	return int(extradata[21]&3) + 1
}

// kept returns the part of a unit that the output has, or nil.
//
// Parameters:
//   - unit: the unit.
func (f *layerSplit) kept(unit []byte) []byte {
	const header = 2
	kind, isCorrect := nal.HEVC.Type(bytes.TrimRight(unit, "\x00"))
	if !isCorrect {
		return nil
	}
	isKept := !f.enhancement
	switch kind {
	case unitEnhancementLayer:
		isKept = f.enhancement && len(unit) > header
		unit = unit[header:] // The unit contains a full unit of the enhancement layer.
	case unitRPU:
		isKept = f.rpu
	}
	if !isKept {
		return nil
	}
	return unit
}

// filter is a [avcodec.PacketFilter].
func (f *layerSplit) filter(p *avcodec.Packet) error {
	units, err := h2645.SplitRaw(p.Data, f.inSize)
	if err != nil {
		return err
	}
	data := make([]byte, 0, len(p.Data))
	for _, unit := range units {
		if unit = f.kept(unit); unit == nil {
			continue
		}
		if f.outSize == 0 {
			data = append(append(data, 0, 0, 0, 1), unit...)
			continue
		}
		if len(unit)>>(8*f.outSize) > 0 {
			return fmt.Errorf("a unit has %d bytes, which is too large for the stream: %w", len(unit), avutil.ErrInvalidData)
		}
		size := binary.BigEndian.AppendUint32(nil, uint32(len(unit)))
		data = append(append(data, size[len(size)-f.outSize:]...), unit...)
	}
	if len(data) == 0 {
		return avcodec.ErrDropped
	}
	p.SetBuffer(nil, data)
	return nil
}
