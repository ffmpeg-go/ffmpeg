// Filters for the global header of video streams
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2016 Anton Khirnov <anton@khirnov.net>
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

// Ported to Go from libavcodec/bsf/extract_extradata.c and remove_extradata.c in FFmpeg 9.1.

package bsf

import (
	"bytes"
	"fmt"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/av1"
	"github.com/ffmpeg-go/ffmpeg/avcodec/nal"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

// splitter separates the global header from the other data of a packet. The header is empty if the packet has none.
type splitter func(data []byte) (header, rest []byte, err error)

// splitters contains the function for each codec.
var splitters = map[avcodec.ID]splitter{
	avcodec.AV1:        splitAV1,
	avcodec.H264:       unitSplitter(nal.H264, nal.H264SPS),
	avcodec.HEVC:       unitSplitter(nal.HEVC, nal.HEVCVPS, nal.HEVCSPS),
	avcodec.VVC:        unitSplitter(nal.VVC, nal.VVCSPS),
	"lcevc":            splitLCEVC,
	avcodec.MPEG1Video: prefixSplitter(prefixMPEG),
	avcodec.MPEG2Video: prefixSplitter(prefixMPEG),
	avcodec.MPEG4:      prefixSplitter(prefixMPEG4),
	"avs2":             prefixSplitter(prefixMPEG4),
	"avs3":             prefixSplitter(prefixMPEG4),
	"cavs":             prefixSplitter(prefixMPEG4),
	avcodec.VC1:        prefixSplitter(prefixVC1),
}

func init() {
	codecs := make([]avcodec.ID, 0, len(splitters))
	for id := range splitters {
		codecs = append(codecs, id)
	}
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "extract_extradata", Codecs: codecs, Options: []string{"remove"}, New: newExtractor,
	})
	register("remove_extra", []string{"freq"}, newHeaderRemover)
}

// newExtractor makes a filter that finds the global header in the packets. It adds the header as side data.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newExtractor(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	split, remove := splitters[format.ID], options.Int("remove", 0, 0, 1) != 0
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		header, rest, err := split(p.Data)
		if err != nil || len(header) == 0 {
			return err
		}
		p.SideData.Set(avcodec.SideNewExtradata, append([]byte(nil), header...))
		if remove {
			p.SetBuffer(nil, append([]byte(nil), rest...))
		}
		return nil
	}), nil
}

// unitSplitter returns the function for a codec with NAL units.
//
// Parameters:
//   - family: the codec.
//   - required: the types that a packet must contain. Without them, it has no header.
func unitSplitter(family nal.Family, required ...byte) splitter {
	return func(data []byte) (header, rest []byte, err error) {
		found := make([]bool, len(required))
		hasUnits := false
		for unit := range nal.RawUnits(data) {
			hasUnits = true
			kind, ok := family.Type(unit)
			if !ok || len(bytes.TrimRight(unit, "\x00")) == 0 {
				continue
			}
			if !family.IsParameterSet(kind) {
				rest = family.AppendUnit(rest, unit, len(rest) == 0)
				continue
			}
			header = nal.AppendLong(header, unit)
			for i, other := range required {
				found[i] = found[i] || kind == other
			}
		}
		if !hasUnits {
			return nil, nil, fmt.Errorf("the packet has no start codes: %w", avutil.ErrInvalidData)
		}
		for _, ok := range found {
			if !ok {
				return nil, nil, nil
			}
		}
		return header, rest, nil
	}
}

// prefixSplitter returns the function for a codec that has the header at the start of a packet.
//
// Parameters:
//   - prefix: returns the size of the header in a packet.
func prefixSplitter(prefix func([]byte) int) splitter {
	return func(data []byte) (header, rest []byte, err error) {
		size := prefix(data)
		return data[:size], data[size:], nil
	}
}

// prefixMPEG returns the size of the header in a packet of MPEG-1 or MPEG-2.
//
// Parameters:
//   - data: the packet.
func prefixMPEG(data []byte) int {
	const sequence, extension = 0xB3, 0xB5
	found := false
	for position, code := range nal.StartCodes(data) {
		if code == sequence {
			found = true
		} else if found && code != extension {
			return position
		}
	}
	return 0
}

// prefixMPEG4 returns the size of the header in a packet of MPEG-4 or of the Chinese standards AVS.
//
// Parameters:
//   - data: the packet.
func prefixMPEG4(data []byte) int {
	const group, picture = 0xB3, 0xB6
	for position, code := range nal.StartCodes(data) {
		if code == group || code == picture {
			return position
		}
	}
	return 0
}

// prefixVC1 returns the size of the header in a packet of VC-1.
//
// Parameters:
//   - data: the packet.
func prefixVC1(data []byte) int {
	const sequence, entryPoint = 0x0F, 0x0E
	found := false
	for position, code := range nal.StartCodes(data) {
		if code == sequence || code == entryPoint {
			found = true
		} else if found {
			return position
		}
	}
	return 0
}

// splitAV1 separates the sequence header and the metadata about the brightness from a packet of AV1.
//
// Parameters:
//   - data: the packet.
func splitAV1(data []byte) (header, rest []byte, err error) {
	const contentLight, masteringDisplay = 1, 2
	found := false
	for unit, err := range av1.Units(data) {
		if err != nil {
			return nil, nil, err
		}
		global := unit.Type == av1.SequenceHeader
		found = found || global
		if unit.Type == av1.Metadata {
			r := bitio.NewReader(unit.Payload)
			kind := r.LEB128()
			global = kind == contentLight || kind == masteringDisplay
		}
		if global {
			header = append(header, unit.Data...)
		} else {
			rest = append(rest, unit.Data...)
		}
	}
	if !found {
		return nil, nil, nil
	}
	return header, rest, nil
}

// splitLCEVC separates the configuration from a packet of LCEVC.
//
// Parameters:
//   - data: the packet.
func splitLCEVC(data []byte) (header, rest []byte, err error) {
	// add writes a unit. The start code of the first unit has 4 bytes.
	add := func(dst, unit []byte) []byte { return nal.LCEVC.AppendUnit(dst, unit, len(dst) == 0) }
	for unit := range nal.RawUnits(data) {
		kind, ok := nal.LCEVC.Type(unit)
		if !ok {
			continue
		}
		if kind != nal.LCEVCSlice && kind != nal.LCEVCKeySlice {
			rest = add(rest, unit)
			continue
		}
		global, other, err := splitLCEVCUnit(unit)
		if err != nil {
			return nil, nil, err
		}
		rest = add(rest, other)
		if len(global) > 0 {
			header = add(header, global)
		}
	}
	return header, rest, nil
}

// splitLCEVCUnit separates the blocks with the configuration from a unit of LCEVC. The result global is empty if the unit
// does not have such blocks.
//
// Parameters:
//   - unit: the unit.
func splitLCEVCUnit(unit []byte) (global, other []byte, err error) {
	const (
		headerSize     = 2
		sequenceConfig = 0
		globalConfig   = 1
		additional     = 5
		end            = 0x80 // The bits at the end of a unit.
	)
	invalid := fmt.Errorf("a block of an LCEVC unit is not correct: %w", avutil.ErrInvalidData)
	header, raw := unit[:headerSize], unit[headerSize:]
	rest := nal.Payload(unit, headerSize)[headerSize:]
	other = append(other, header...)
	hasConfig := false
	for len(rest) > 1 {
		r := bitio.NewReader(rest)
		size, kind := uint64(r.Bits(3)), r.Bits(5)
		if size == 6 {
			return nil, nil, invalid
		}
		if size == 7 { // The size is a number with 7 bits in each byte.
			size = 0
			for more := true; more && r.Left() > 0 && size < 1<<32; {
				more = r.Flag()
				size = size<<7 | uint64(r.Bits(7))
			}
		}
		// The size in the stream does not include the bytes that prevent an incorrect start code.
		size += uint64(r.Position() / 8)
		if size >= uint64(len(rest)) {
			return nil, nil, invalid
		}
		block := raw[:nal.RawLength(raw, int(size))]
		raw, rest = raw[len(block):], rest[size:]
		switch kind {
		case sequenceConfig, globalConfig, additional:
			if len(global) == 0 {
				global = append(global, header...)
			}
			global = append(global, block...)
			hasConfig = hasConfig || kind != additional
		default:
			other = append(other, block...)
		}
	}
	if len(global) > 0 {
		if !hasConfig {
			return nil, nil, invalid
		}
		global = append(global, end)
	}
	return global, append(other, end), nil
}

// newHeaderRemover makes a filter that removes the global header from the packets.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newHeaderRemover(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	const (
		keyFrames = iota
		all
		otherFrames
	)
	kind := avutil.Choice(options, "freq", keyFrames, map[string]int{
		"keyframe": keyFrames, "all": all, "e": all, "k": otherFrames, "0": keyFrames, "1": all, "2": otherFrames,
	})
	prefix := map[avcodec.ID]func([]byte) int{
		avcodec.AV1:        prefixAV1,
		avcodec.H264:       prefixH264,
		avcodec.HEVC:       prefixHEVC,
		avcodec.MPEG1Video: prefixMPEG,
		avcodec.MPEG2Video: prefixMPEG,
		avcodec.MPEG4:      prefixMPEG4,
		"avs2":             prefixMPEG4,
		"avs3":             prefixMPEG4,
		"cavs":             prefixMPEG4,
		avcodec.VC1:        prefixVC1,
	}[format.ID]
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		if prefix != nil && (kind == all || p.Key == (kind == keyFrames)) {
			p.Data = p.Data[prefix(p.Data):]
		}
		return nil
	}), nil
}

// prefixAV1 returns the number of bytes before the first frame in a packet of AV1.
//
// Parameters:
//   - data: the packet.
func prefixAV1(data []byte) int {
	size := 0
	for unit, err := range av1.Units(data) {
		if err != nil {
			break
		}
		if unit.Type == av1.FrameHeader || unit.Type == av1.Frame {
			return size
		}
		size += len(unit.Data)
	}
	return 0
}

// prefixH264 returns the size of the parameter sets at the start of a packet of H.264.
//
// Parameters:
//   - data: the packet.
func prefixH264(data []byte) int {
	hasSPS, hasPPS := false, false
	for position, code := range nal.StartCodes(data) {
		switch kind := code & 0x1F; {
		case kind == nal.H264SPS:
			hasSPS = true
		case kind == nal.H264PPS:
			hasPPS = true
		case kind == nal.H264Messages && !hasPPS, kind == nal.H264Delimiter, kind == nal.H264SPSExtension, kind == nal.H264SubsetSPS:
		case hasSPS:
			return skipZerosBack(data, position)
		}
	}
	return 0
}

// prefixHEVC returns the size of the parameter sets at the start of a packet of HEVC.
//
// Parameters:
//   - data: the packet.
func prefixHEVC(data []byte) int {
	hasVPS, hasSPS, hasPPS := false, false, false
	for position, code := range nal.StartCodes(data) {
		switch kind := code >> 1 & 0x3F; {
		case kind == nal.HEVCVPS:
			hasVPS = true
		case kind == nal.HEVCSPS:
			hasSPS = true
		case kind == nal.HEVCPPS:
			hasPPS = true
		case kind == nal.HEVCPrefixMessages && !hasPPS, kind == nal.HEVCDelimiter:
		case hasVPS && hasSPS:
			return skipZerosBack(data, position)
		}
	}
	return 0
}

// skipZerosBack returns the position of the first zero in a group of zeros.
//
// Parameters:
//   - data: the data.
//   - position: a position after or in the group.
func skipZerosBack(data []byte, position int) int {
	for position > 0 && data[position-1] == 0 {
		position--
	}
	return position
}
