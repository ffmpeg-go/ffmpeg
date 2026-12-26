// Configuration records for VVC
// Copyright (c) 2022, Thomas Siedel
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

// Ported to Go from libavformat/vvc.c in FFmpeg 9.1.

package isom

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of the units in a configuration record of VVC.
const (
	vvcOPI       = 12
	vvcVPS       = 14
	vvcSPS       = 15
	vvcPPS       = 16
	vvcPrefixSEI = 23
	vvcSuffixSEI = 24
)

// vvcArrays lists the types in the order of the arrays in the record.
var vvcArrays = [...]byte{vvcOPI, vvcVPS, vvcSPS, vvcPPS, vvcPrefixSEI, vvcSuffixSEI}

const (
	mostVVCLayers       = 7 // The largest number of temporal layers.
	vvcConstraintSize   = 9 // The largest number of bytes with constraints.
	vvcConstraintsShort = 1 // The number of bytes if there are no constraints.
	leastBlockBits      = 5 // The logarithm of the smallest size of a coding tree unit.
	wrongVVCLayers      = 7 // The value that is reserved for the number of temporal layers minus one.
)

// vvcProfile contains the profile, the tier and the level of a stream.
type vvcProfile struct {
	profile, tier, level  uint32
	frameOnly, multilayer uint32
	constraints           []byte
	hasLayerLevel         [mostVVCLayers - 1]bool // For each temporal layer but not for the highest one.
	layerLevel            [mostVVCLayers - 1]byte
	subProfiles           []uint32
}

// vvcRecord contains the common properties of the parameter sets of a stream.
type vvcRecord struct {
	vvcProfile
	hasProfile    bool
	layers        int // The number of temporal layers.
	chroma, depth uint32
	width, height uint16
	arrays        [len(vvcArrays)]unitArray
}

// AppendVVC adds the configuration record vvcC of a VVC stream to a slice.
//
// Parameters:
//   - dst: the function appends the record to this slice.
//   - extradata: a record, or parameter sets with start codes.
//   - complete: true if the stream has no parameter sets in its packets.
func AppendVVC(dst, extradata []byte, complete bool) ([]byte, error) {
	const reserved = 0xF8 // These bits are always set in the first byte of a record.
	switch {
	case len(extradata) < 6:
		return dst, configurationError("VVC")
	case extradata[0]&reserved == reserved:
		return append(dst, extradata...), nil
	case !nal.HasStartCode(extradata):
		return dst, configurationError("VVC")
	}
	v := &vvcRecord{vvcProfile: vvcProfile{frameOnly: 1, multilayer: 1}}
	for unit := range unitsWithHeader(extradata) {
		if err := v.add(unit, complete); err != nil {
			return dst, err
		}
	}
	return v.appendTo(dst)
}

// add adds a unit to the record. It ignores the types that a record cannot contain.
//
// Parameters:
//   - unit: the unit.
//   - complete: refer to [AppendVVC].
func (v *vvcRecord) add(unit []byte, complete bool) error {
	kind := unit[1] >> 3
	for i, candidate := range vvcArrays {
		if kind != candidate {
			continue
		}
		a := &v.arrays[i]
		if err := a.add(unit); err != nil {
			return err
		}
		a.kind, a.complete = kind, complete && kind >= vvcVPS && kind <= vvcPPS
		r := bitio.NewReader(nal.Payload(unit, unitHeader))
		r.Skip(8 * unitHeader)
		if kind == vvcVPS && !v.parseVPS(&r) || kind == vvcSPS && !v.parseSPS(&r) {
			return configurationError("VVC")
		}
		return nil
	}
	return nil
}

// parseProfile reads the profile, the tier and the level.
//
// Parameters:
//   - r: the parameter set.
//   - hasProfile: true if the data has a profile and not only a level.
//   - layers: the number of temporal layers minus one.
func (v *vvcRecord) parseProfile(r *bitio.Reader, hasProfile bool, layers int) {
	var p vvcProfile
	if hasProfile {
		p.profile, p.tier = r.Bits(7), r.Bit()
	}
	p.level, p.frameOnly, p.multilayer = r.Bits(8), r.Bit(), r.Bit()
	p.constraints = make([]byte, vvcConstraintsShort)
	if hasProfile {
		if r.Flag() {
			p.constraints = make([]byte, vvcConstraintSize)
			for i := range p.constraints[1:] {
				p.constraints[i] = byte(r.Bits(8))
			}
			p.constraints[vvcConstraintSize-1] = byte(r.Bits(7))
			r.Skip(int(r.Bits(8)))
		}
		r.Align()
	}
	for i := layers - 1; i >= 0; i-- {
		p.hasLayerLevel[i] = r.Flag()
	}
	r.Align()
	for i := layers - 1; i >= 0; i-- {
		if p.hasLayerLevel[i] {
			p.layerLevel[i] = byte(r.Bits(8))
		}
	}
	if hasProfile {
		p.subProfiles = make([]uint32, r.Bits(8))
		for i := range p.subProfiles {
			p.subProfiles[i] = r.Bits(32)
		}
	}
	v.merge(p)
}

// merge changes the record so that it is correct for one more profile.
//
// Parameters:
//   - p: the profile.
func (v *vvcRecord) merge(p vvcProfile) {
	if v.tier >= p.tier { // The level is for the highest tier.
		p.level = max(v.level, p.level)
	}
	p.tier, p.profile = max(v.tier, p.tier), max(v.profile, p.profile)
	p.frameOnly &= v.frameOnly
	p.multilayer &= v.multilayer
	if missing := len(v.subProfiles) - len(p.subProfiles); missing > 0 {
		p.subProfiles = append(p.subProfiles, make([]uint32, missing)...)
	}
	v.vvcProfile = p
}

// parseVPS reads a video parameter set. The result is false if it is not correct.
//
// Parameters:
//   - r: the parameter set.
func (v *vvcRecord) parseVPS(r *bitio.Reader) bool {
	r.Skip(4)
	videoLayers, layers := int(r.Bits(6)), int(r.Bits(3))
	if layers >= wrongVVCLayers {
		return false
	}
	v.layers = max(v.layers, layers+1)
	allLayersEqual := videoLayers == 0 || layers == 0 || r.Flag()
	independent := videoLayers == 0 || r.Flag()
	for i := range videoLayers + 1 {
		r.Skip(6)
		if i == 0 || independent || r.Flag() {
			continue
		}
		hasLimit := r.Flag()
		for range i {
			if r.Flag() && hasLimit {
				r.Skip(3)
			}
		}
	}
	profiles := 1
	if videoLayers > 0 {
		skipOutputSets(r, independent, videoLayers)
		profiles += int(r.Bits(8))
	}
	hasProfile, profileLayers := make([]bool, profiles), make([]int, profiles)
	for i := range profiles {
		hasProfile[i], profileLayers[i] = i == 0 || r.Flag(), layers
		if !allLayersEqual {
			if profileLayers[i] = int(r.Bits(3)); profileLayers[i] > layers {
				return false
			}
		}
	}
	r.Align()
	for i := range profiles {
		v.parseProfile(r, hasProfile[i], profileLayers[i])
	}
	v.hasProfile = true
	return true
}

// skipOutputSets skips the description of the layers that a decoder shows.
//
// Parameters:
//   - r: the parameter set.
//   - independent: true if no layer uses a different layer.
//   - videoLayers: the number of layers minus one.
func skipOutputSets(r *bitio.Reader, independent bool, videoLayers int) {
	const listed = 2
	mode := uint32(listed)
	if independent {
		if r.Flag() { // Each layer is one set.
			return
		}
	} else {
		mode = r.Bits(2)
	}
	if mode == listed {
		sets := int(r.Bits(8)) + 1
		r.Skip(sets * (videoLayers + 1))
	}
}

// parseSPS reads a sequence parameter set. The result is false if it is not correct.
//
// Parameters:
//   - r: the parameter set.
func (v *vvcRecord) parseSPS(r *bitio.Reader) bool {
	r.Skip(8)
	layers := int(r.Bits(3))
	if layers >= wrongVVCLayers {
		return false
	}
	v.layers = max(v.layers, layers+1)
	v.chroma = r.Bits(2)
	blockBits := int(r.Bits(2)) + leastBlockBits
	if r.Flag() {
		v.hasProfile = true
		v.parseProfile(r, true, layers)
	}
	r.Skip(1)
	if r.Flag() {
		r.Skip(1)
	}
	width, height := r.UE(), r.UE()
	v.width, v.height = uint16(max(uint32(v.width), width)), uint16(max(uint32(v.height), height))
	if r.Flag() {
		nal.SkipCodes(r, 4) // The visible part.
	}
	if r.Flag() {
		skipSubpictures(r, width, height, blockBits)
	}
	v.depth = r.UE()
	return true
}

// skipSubpictures skips the positions of the parts of a picture.
//
// Parameters:
//   - r: the parameter set.
//   - width, height: the size of the picture.
//   - blockBits: the logarithm of the size of a coding tree unit.
func skipSubpictures(r *bitio.Reader, width, height uint32, blockBits int) {
	// A position is the number of a block.
	positionBits := func(size uint32) int {
		block := uint32(1) << blockBits
		if size <= block {
			return 0
		}
		return bits.Len32((size+block-1)>>blockBits - 1)
	}
	corner := positionBits(width) + positionBits(height)
	last := r.UE()
	if last > 0 {
		independent, equal := r.Flag(), r.Flag()
		for i := uint32(0); i <= last && r.Left() > 0; i++ {
			if !equal || i == 0 {
				if i > 0 {
					r.Skip(corner) // The first corner.
				}
				if i < last {
					r.Skip(corner) // The size.
				}
			}
			if !independent {
				r.Skip(2)
			}
		}
	}
	size := int(r.UE()) + 1
	if r.Flag() && r.Flag() {
		r.Skip(min(size*(int(last)+1), max(r.Left(), 0)))
	}
}

// appendTo writes the record.
//
// Parameters:
//   - dst: the function appends the record to this slice.
func (v *vvcRecord) appendTo(dst []byte) ([]byte, error) {
	vps, sps, pps := len(v.arrays[1].units), len(v.arrays[2].units), len(v.arrays[3].units)
	if vps > mostVPS || sps == 0 || sps > mostSPS || pps == 0 || pps > mostPPS {
		return dst, configurationError("VVC")
	}
	const reserved, unitSize = 0xF8, 3 // The size of a unit has 4 bytes.
	if v.hasProfile {
		dst = append(dst, reserved|unitSize<<1|1)
		dst = v.appendProfile(dst)
	} else {
		dst = append(dst, reserved|unitSize<<1)
	}
	count := len(dst)
	dst = append(dst, 0)
	for i := range v.arrays {
		if a := &v.arrays[i]; len(a.units) > 0 {
			dst = a.appendTo(dst, a.kind != vvcOPI)
			dst[count]++
		}
	}
	return dst, nil
}

// appendProfile writes the properties of the stream.
//
// Parameters:
//   - dst: the function appends the properties to this slice.
func (v *vvcRecord) appendProfile(dst []byte) []byte {
	const constantRate = 1
	dst = binary.BigEndian.AppendUint16(dst, uint16(v.layers<<4|constantRate<<2|int(v.chroma)))
	dst = append(dst, byte(v.depth<<5|0x1F), byte(len(v.constraints)), byte(v.profile<<1|v.tier), byte(v.level))

	// Two flags are before the constraints. Thus all bits move, and the last byte loses its two highest bits.
	carry := byte(v.frameOnly<<1 | v.multilayer)
	last := len(v.constraints) - 1
	for _, b := range v.constraints[:last] {
		dst = append(dst, carry<<6|b>>2)
		carry = b
	}
	dst = append(dst, carry<<6|v.constraints[last]&0x3F)

	if v.layers > 1 {
		flags := byte(0)
		var levels []byte
		for i := v.layers - 2; i >= 0; i-- {
			flags <<= 1
			if v.hasLayerLevel[i] {
				flags |= 1
				levels = append(levels, v.layerLevel[i])
			}
		}
		dst = append(append(dst, flags), levels...)
	}
	dst = append(dst, byte(len(v.subProfiles)))
	for _, number := range v.subProfiles {
		dst = binary.BigEndian.AppendUint32(dst, number)
	}
	dst = binary.BigEndian.AppendUint16(dst, v.width)
	dst = binary.BigEndian.AppendUint16(dst, v.height)
	return append(dst, 0, 0) // The frame rate is not known.
}
