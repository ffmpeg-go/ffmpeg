// Configuration records for HEVC
// Copyright (c) 2014 Tim Walker <tdskywalker@gmail.com>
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

// Ported to Go from libavformat/hevc.c in FFmpeg 9.1.

package isom

import (
	"encoding/binary"

	"github.com/ffmpeg-go/ffmpeg/avcodec/nal"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

// These are the types of the units in a configuration record of HEVC.
const (
	hevcVPS       = 32
	hevcSPS       = 33
	hevcPPS       = 34
	hevcPrefixSEI = 39
	hevcSuffixSEI = 40
)

// hevcArrays lists the types in the order of the arrays in the record.
var hevcArrays = [...]byte{hevcVPS, hevcSPS, hevcPPS, hevcPrefixSEI, hevcSuffixSEI}

const (
	hevcRecordSize       = 23   // The size of a record without units.
	largestSegmentation  = 4096 // The largest correct value of hevcRecord.segmentation.
	mostShortReferences  = 64   // The largest number of short-term reference picture sets.
	hevcVersion          = 1
	mostVPS, mostSPS     = 16, 16
	mostPPS              = 64
	auxiliaryAlpha       = 1 // The value of the dimension "auxiliary" for a layer with transparency.
	dimensionOfAuxiliary = 3
)

// hevcRecord contains the common properties of the parameter sets of a stream.
type hevcRecord struct {
	profileSpace, tier, profile  uint32
	compatibility                uint32
	constraints                  uint64
	level                        uint32
	segmentation                 uint32 // The minimum number of parts that a decoder can decode in parallel.
	parallelism                  uint32 // The type of these parts.
	chroma, luma, chromaDepth    uint32 // The chroma format, and the numbers of bits minus 8.
	temporalLayers, temporalNest uint32
	alphaLayer                   uint32 // The number of the layer with transparency, or zero.
	arrays                       [len(hevcArrays)]unitArray

	// layered tells that the record is for the layers above the base layer.
	layered bool
	// vpsLayers gives the number of temporal layers minus one for each VPS.
	vpsLayers map[uint32]int
}

// AppendHEVC adds the configuration record hvcC of an HEVC stream to a slice.
//
// Parameters:
//   - dst: the function appends the record to this slice.
//   - extradata: a record, or parameter sets with start codes.
//   - complete: true if the stream has no parameter sets in its packets.
func AppendHEVC(dst, extradata []byte, complete bool) ([]byte, error) {
	return appendHEVC(dst, extradata, complete, false)
}

// AppendLayeredHEVC adds the configuration record lhvC, which is for the layers above the base layer.
//
// Parameters:
//   - dst, extradata, complete: refer to [AppendHEVC].
func AppendLayeredHEVC(dst, extradata []byte, complete bool) ([]byte, error) {
	return appendHEVC(dst, extradata, complete, true)
}

// appendHEVC is [AppendHEVC] and [AppendLayeredHEVC].
//
// Parameters:
//   - dst, extradata, complete: refer to [AppendHEVC].
//   - layered: true for the layers above the base layer.
func appendHEVC(dst, extradata []byte, complete, layered bool) ([]byte, error) {
	if len(extradata) < 6 {
		return dst, configurationError("HEVC")
	}
	// The bits stay in the record only if all parameter sets have them.
	h := &hevcRecord{
		compatibility: 0xFFFFFFFF, constraints: 0xFFFFFFFFFFFF, segmentation: largestSegmentation + 1, layered: layered,
		vpsLayers: map[uint32]int{},
	}
	switch {
	case extradata[0] == hevcVersion:
		if len(extradata) < hevcRecordSize {
			return dst, configurationError("HEVC")
		}
		if correct, err := h.readRecord(extradata, complete); !correct || err != nil {
			return dst, err
		}
	case nal.HasStartCode(extradata):
		for unit := range unitsWithHeader(extradata) {
			if err := h.add(unit, unit[0]>>1&0x3F, complete, true); err != nil {
				return dst, err
			}
		}
	default:
		return dst, configurationError("HEVC")
	}
	return h.appendTo(dst, complete)
}

// readRecord reads a record. The result is false if the record is not complete. Then FFmpeg writes nothing.
//
// Parameters:
//   - data: the record.
//   - complete: refer to [AppendHEVC].
func (h *hevcRecord) readRecord(data []byte, complete bool) (correct bool, err error) {
	h.profileSpace, h.tier, h.profile = uint32(data[1]>>6), uint32(data[1]>>5&1), uint32(data[1]&31)
	h.compatibility = binary.BigEndian.Uint32(data[2:])
	h.constraints = binary.BigEndian.Uint64(data[4:]) & 0xFFFFFFFFFFFF
	h.level = uint32(data[12])
	h.segmentation = uint32(binary.BigEndian.Uint16(data[13:]) & 0xFFF)
	h.parallelism, h.chroma = uint32(data[15]&3), uint32(data[16]&3)
	h.luma, h.chromaDepth = uint32(data[17]&7), uint32(data[18]&7)
	h.temporalLayers, h.temporalNest = uint32(data[21]>>3&7), uint32(data[21]>>2&1)

	rest := data[hevcRecordSize:]
	for range data[hevcRecordSize-1] {
		if len(rest) < 3 {
			break
		}
		kind, count := rest[0]&0x3F, binary.BigEndian.Uint16(rest[1:])
		rest = rest[3:]
		for range count {
			if len(rest) < 2 {
				break
			}
			size := int(binary.BigEndian.Uint16(rest))
			if rest = rest[2:]; size > len(rest) {
				return false, nil
			}
			if size >= unitHeader {
				if err := h.add(rest[:size], kind, complete, false); err != nil {
					return false, err
				}
			}
			rest = rest[size:]
		}
	}
	return true, nil
}

// add adds a unit to the record. It ignores the types that a record cannot contain.
//
// Parameters:
//   - unit: the unit.
//   - kind: the type of the unit in the record.
//   - complete: refer to [AppendHEVC].
//   - parse: true to update the common properties of the parameter sets.
func (h *hevcRecord) add(unit []byte, kind byte, complete, parse bool) error {
	for i, candidate := range hevcArrays {
		if kind != candidate {
			continue
		}
		r := bitio.NewReader(nal.Payload(unit, unitHeader))
		r.Skip(1)
		actualKind, layer := byte(r.Bits(6)), r.Bits(6)
		r.Skip(3) // The temporal layer.
		if !h.layered && layer > 0 && layer != h.alphaLayer {
			return nil
		}
		a := &h.arrays[i]
		if err := a.add(unit); err != nil {
			return err
		}
		if len(a.units) == 1 {
			a.kind = actualKind
			a.complete = complete && kind <= hevcPPS
		}
		if parse {
			return h.parse(&r, kind, layer)
		}
		return nil
	}
	return nil
}

// parse reads a parameter set.
//
// Parameters:
//   - r: the parameter set after the header of the unit.
//   - kind: the type of the unit.
//   - layer: the layer of the unit.
func (h *hevcRecord) parse(r *bitio.Reader, kind byte, layer uint32) error {
	switch kind {
	case hevcVPS:
		h.parseVPS(r)
	case hevcSPS:
		if !h.parseSPS(r, layer) {
			return configurationError("HEVC")
		}
	case hevcPPS:
		h.parsePPS(r)
	}
	return nil
}

// parseProfile reads the profile, the tier and the level.
//
// Parameters:
//   - r: the parameter set.
//   - hasProfile: true if the data has a profile and not only a level.
//   - layers: the number of temporal layers minus one.
func (h *hevcRecord) parseProfile(r *bitio.Reader, hasProfile bool, layers int) {
	if hasProfile {
		h.profileSpace = r.Bits(2)
		tier := r.Bit()
		h.profile = max(h.profile, r.Bits(5))
		h.compatibility &= r.Bits(32)
		h.constraints &= r.Bits64(48)
		if level := r.Bits(8); h.tier < tier {
			h.level = level // The level is for the highest tier.
		} else {
			h.level = max(h.level, level)
		}
		h.tier = max(h.tier, tier)
	} else {
		r.Skip(8)
	}
	skipLayerProfiles(r, layers)
}

// skipLayerProfiles skips the profiles and the levels of the temporal layers.
//
// Parameters:
//   - r: the parameter set.
//   - layers: the number of temporal layers minus one.
func skipLayerProfiles(r *bitio.Reader, layers int) {
	const profileSize, levelSize = 88, 8
	size := 0
	for range layers {
		size += int(r.Bit())*profileSize + int(r.Bit())*levelSize
	}
	if layers > 0 {
		r.Skip(2 * (8 - layers))
	}
	r.Skip(size)
}

// parseVPS reads a video parameter set.
//
// Parameters:
//   - r: the parameter set.
func (h *hevcRecord) parseVPS(r *bitio.Reader) {
	id := r.Bits(4)
	internalBase := r.Flag()
	r.Skip(1)
	videoLayers := int(r.Bits(6))
	layers := int(r.Bits(3))
	if _, found := h.vpsLayers[id]; !found {
		h.vpsLayers[id] = layers
	}
	h.temporalLayers = max(h.temporalLayers, uint32(layers)+1)
	r.Skip(17)
	h.parseProfile(r, true, layers)
	skipOrdering(r, layers)

	largestLayer, layerSets := int(r.Bits(6)), int(r.UE())
	r.Skip(min((largestLayer+1)*layerSets, r.Left()))
	if r.Flag() { // Information about the time.
		skipTiming(r)
		for i := range r.UE() {
			if r.Left() <= 0 {
				return
			}
			r.UE()
			skipReferenceDecoder(r, i == 0 || r.Flag(), layers)
		}
	}
	if r.Flag() {
		r.Align()
		h.parseVPSExtension(r, internalBase, videoLayers, layers)
	}
}

// parseVPSExtension finds the layer with transparency.
//
// Parameters:
//   - r: the extension.
//   - internalBase: true if the stream contains the base layer.
//   - videoLayers: the number of layers minus one.
//   - layers: the number of temporal layers minus one.
func (h *hevcRecord) parseVPSExtension(r *bitio.Reader, internalBase bool, videoLayers, layers int) {
	if videoLayers > 0 && internalBase {
		h.parseProfile(r, false, layers)
	}
	// If split is true, the bits of the layer number contain the dimensions.
	split := r.Flag()
	var dimensions, sizes []int
	for kind := range 16 {
		if r.Flag() {
			dimensions = append(dimensions, kind)
		}
	}
	coded := len(dimensions)
	if split {
		coded--
	}
	for range coded {
		sizes = append(sizes, int(r.Bits(3))+1)
	}
	hasNumbers := r.Flag()
	if split && len(dimensions) > 0 {
		used := 0
		for _, size := range sizes {
			used += size
		}
		if used >= 6 {
			return
		}
		sizes = append(sizes, 6-used)
	}
	for layer := uint32(1); layer <= uint32(min(videoLayers, 62)); layer++ {
		number := layer
		if hasNumbers {
			number = r.Bits(6)
		}
		rest := number
		for i, kind := range dimensions {
			value := rest & (1<<sizes[i] - 1)
			if rest >>= sizes[i]; !split {
				value = r.Bits(sizes[i])
			}
			if value == auxiliaryAlpha && kind == dimensionOfAuxiliary {
				h.alphaLayer = number
			}
		}
	}
}

// skipOrdering skips the sizes of the buffers for the temporal layers.
//
// Parameters:
//   - r: the parameter set.
//   - layers: the number of temporal layers minus one.
func skipOrdering(r *bitio.Reader, layers int) {
	const codes = 3
	if r.Flag() {
		skipCodes(r, codes*layers)
	}
	skipCodes(r, codes)
}

// skipTiming skips the duration of a picture.
//
// Parameters:
//   - r: the parameter set.
func skipTiming(r *bitio.Reader) {
	r.Skip(64)
	if r.Flag() {
		r.UE()
	}
}

// skipReferenceDecoder skips the parameters of the hypothetical reference decoder.
//
// Parameters:
//   - r: the parameter set.
//   - common: true if the data has the common parameters.
//   - layers: the number of temporal layers minus one.
func skipReferenceDecoder(r *bitio.Reader, common bool, layers int) {
	kinds, codes := 0, 2 // The number of lists for each layer, and the number of codes for each entry.
	if common {
		kinds = int(r.Bit()) + int(r.Bit())
		if kinds > 0 {
			if r.Flag() { // Parameters for parts of pictures.
				codes = 4
				r.Skip(19 + 8 + 4)
			} else {
				r.Skip(8)
			}
			r.Skip(15)
		}
	}
	for range layers + 1 {
		fixedRate := r.Flag() || r.Flag()
		lowDelay := false
		if fixedRate {
			r.UE()
		} else {
			lowDelay = r.Flag()
		}
		entries := uint32(0)
		if !lowDelay {
			if entries = r.UE(); entries > 31 {
				return
			}
		}
		for range kinds * int(entries+1) {
			skipCodes(r, codes)
			r.Skip(1)
		}
	}
}

// parseSPS reads a sequence parameter set. The result is false if it is not correct.
//
// Parameters:
//   - r: the parameter set.
//   - layer: the layer of the unit.
func (h *hevcRecord) parseSPS(r *bitio.Reader, layer uint32) bool {
	vps, layers := r.Bits(4), int(r.Bits(3))
	extension := layer > 0 && layers == 7 // Some properties come from the VPS.
	if extension {
		found := false
		if layers, found = h.vpsLayers[vps]; !found {
			return false
		}
	}
	h.temporalLayers = max(h.temporalLayers, uint32(layers)+1)
	if !extension {
		h.temporalNest = r.Bit()
		h.parseProfile(r, true, layers)
	}
	r.UE() // The number of the parameter set.
	if extension {
		if r.Flag() {
			r.Skip(8)
		}
	} else {
		if h.chroma = r.UE(); h.chroma == 3 {
			r.Skip(1)
		}
		skipCodes(r, 2) // The width and the height.
		if r.Flag() {
			skipCodes(r, 4) // The visible part.
		}
		h.luma, h.chromaDepth = r.UE(), r.UE()
	}
	orderBits := int(min(r.UE(), 12)) + 4
	if !extension {
		skipOrdering(r, layers)
	}
	skipCodes(r, 6) // The sizes of the blocks.
	if r.Flag() {
		if extension && r.Flag() {
			r.Skip(6)
		} else if r.Flag() {
			skipScalingLists(r)
		}
	}
	r.Skip(2)
	if r.Flag() { // Blocks without compression.
		r.Skip(8)
		skipCodes(r, 2)
		r.Skip(1)
	}
	if !skipReferenceSets(r, orderBits) {
		return false
	}
	r.Skip(2)
	if r.Flag() {
		h.parseUsability(r, layers)
	}
	return true
}

// skipScalingLists skips the factors for the coefficients.
//
// Parameters:
//   - r: the parameter set.
func skipScalingLists(r *bitio.Reader) {
	for size := range 4 {
		lists := 6
		if size == 3 {
			lists = 2
		}
		for range lists {
			codes := 1 // The position of an equal list.
			if r.Flag() {
				if codes = min(64, 16<<(2*size)); size > 1 {
					codes++
				}
			}
			skipCodes(r, codes)
		}
	}
}

// skipReferenceSets skips the sets of reference pictures. The result is false if they are not correct.
//
// Parameters:
//   - r: the parameter set.
//   - orderBits: the number of bits for the position of a picture.
func skipReferenceSets(r *bitio.Reader, orderBits int) bool {
	sets := r.UE()
	if sets > mostShortReferences {
		return false
	}
	pictures := uint64(0) // The number of pictures in the previous set.
	for i := range sets {
		if i > 0 && r.Flag() { // The set changes the previous set.
			r.Skip(1)
			r.UE()
			count := uint64(0)
			for j := uint64(0); j <= pictures && r.Left() > 0; j++ {
				if r.Flag() || r.Flag() {
					count++
				}
			}
			pictures = count
			continue
		}
		pictures = uint64(r.UE()) + uint64(r.UE())
		if pictures*2 > uint64(max(r.Left(), 0)) {
			return false
		}
		for range pictures {
			r.UE()
			r.Skip(1)
		}
	}
	if r.Flag() { // Long-term references.
		count := r.UE()
		if count > 31 {
			return false
		}
		r.Skip(int(count) * (orderBits + 1))
	}
	return true
}

// parseUsability reads the information about the display of the video.
//
// Parameters:
//   - r: the information.
//   - layers: the number of temporal layers minus one.
func (h *hevcRecord) parseUsability(r *bitio.Reader, layers int) {
	const customAspect = 255
	if r.Flag() && r.Bits(8) == customAspect {
		r.Skip(32)
	}
	if r.Flag() {
		r.Skip(1)
	}
	if r.Flag() { // The type of the signal and its colors.
		r.Skip(4)
		if r.Flag() {
			r.Skip(24)
		}
	}
	if r.Flag() {
		skipCodes(r, 2) // The position of the chroma samples.
	}
	r.Skip(3)
	if r.Flag() {
		skipCodes(r, 4) // The part of the picture for the display.
	}
	if r.Flag() {
		skipTiming(r)
		if r.Flag() {
			skipReferenceDecoder(r, true, layers)
		}
	}
	if r.Flag() {
		r.Skip(3)
		h.segmentation = min(h.segmentation, r.UE())
	}
}

// parsePPS reads a picture parameter set.
//
// Parameters:
//   - r: the parameter set.
func (h *hevcRecord) parsePPS(r *bitio.Reader) {
	skipCodes(r, 2)
	r.Skip(7)
	skipCodes(r, 3)
	r.Skip(2)
	if r.Flag() {
		r.UE()
	}
	skipCodes(r, 2)
	r.Skip(4)
	const mixed, slices, tiles, wavefronts = 0, 1, 2, 3
	hasTiles, hasWavefronts := r.Flag(), r.Flag()
	switch {
	case hasTiles && hasWavefronts:
		h.parallelism = mixed
	case hasWavefronts:
		h.parallelism = wavefronts
	case hasTiles:
		h.parallelism = tiles
	default:
		h.parallelism = slices
	}
}

// appendTo writes the record.
//
// Parameters:
//   - dst, complete: refer to [AppendHEVC].
func (h *hevcRecord) appendTo(dst []byte, complete bool) ([]byte, error) {
	if h.segmentation > largestSegmentation {
		h.segmentation = 0
	}
	if h.segmentation == 0 {
		h.parallelism = 0
	}
	if h.layered {
		// The base layer was necessary only for its properties.
		for i := range h.arrays {
			a := &h.arrays[i]
			var units [][]byte
			for _, unit := range a.units {
				if unit[0]&1 != 0 || unit[1]>>3 != 0 {
					units = append(units, unit)
				}
			}
			a.units = units
		}
	}
	vps, sps, pps := len(h.arrays[0].units), len(h.arrays[1].units), len(h.arrays[2].units)
	if complete && (!h.layered && (vps == 0 || vps > mostVPS) || sps == 0 || sps > mostSPS || pps == 0 || pps > mostPPS) {
		return dst, configurationError("HEVC")
	}

	const unitSize = 3 // The size of a unit has 4 bytes.
	layers := byte(h.temporalLayers<<3 | h.temporalNest<<2 | unitSize)
	dst = append(dst, hevcVersion)
	if h.layered {
		dst = binary.BigEndian.AppendUint16(dst, uint16(h.segmentation)|0xF000)
		dst = append(dst, byte(h.parallelism)|0xFC, layers|0xC0)
	} else {
		dst = append(dst, byte(h.profileSpace<<6|h.tier<<5|h.profile))
		dst = binary.BigEndian.AppendUint32(dst, h.compatibility)
		dst = binary.BigEndian.AppendUint32(dst, uint32(h.constraints>>16))
		dst = binary.BigEndian.AppendUint16(dst, uint16(h.constraints))
		dst = append(dst, byte(h.level))
		dst = binary.BigEndian.AppendUint16(dst, uint16(h.segmentation)|0xF000)
		dst = append(dst, byte(h.parallelism)|0xFC, byte(h.chroma)|0xFC, byte(h.luma)|0xF8, byte(h.chromaDepth)|0xF8)
		dst = append(dst, 0, 0, layers) // The frame rate is not known.
	}
	count := len(dst)
	dst = append(dst, 0)
	for i := range h.arrays {
		if a := &h.arrays[i]; len(a.units) > 0 {
			dst = a.appendTo(dst, true)
			dst[count]++
		}
	}
	return dst, nil
}
