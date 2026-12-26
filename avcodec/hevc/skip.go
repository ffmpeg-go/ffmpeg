// Parts of HEVC parameter sets without an effect on the container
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

package hevc

import (
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// SkipLayerProfiles skips the profiles and the levels of the temporal layers.
//
// Parameters:
//   - r: the parameter set.
//   - layers: the number of temporal layers minus one.
func SkipLayerProfiles(r *bitio.Reader, layers int) {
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

// SkipOrdering skips the sizes of the buffers for the temporal layers.
//
// Parameters:
//   - r: the parameter set.
//   - layers: the number of temporal layers minus one.
func SkipOrdering(r *bitio.Reader, layers int) {
	const codes = 3
	if r.Flag() {
		nal.SkipCodes(r, codes*layers)
	}
	nal.SkipCodes(r, codes)
}

// SkipTiming skips the duration of a picture.
//
// Parameters:
//   - r: the parameter set.
func SkipTiming(r *bitio.Reader) {
	r.Skip(64)
	if r.Flag() {
		r.UE()
	}
}

// SkipReferenceDecoder skips the parameters of the hypothetical reference decoder.
//
// Parameters:
//   - r: the parameter set.
//   - common: true if the data has the common parameters.
//   - layers: the number of temporal layers minus one.
func SkipReferenceDecoder(r *bitio.Reader, common bool, layers int) {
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
			nal.SkipCodes(r, codes)
			r.Skip(1)
		}
	}
}

// SkipScalingLists skips the factors for the coefficients.
//
// Parameters:
//   - r: the parameter set.
func SkipScalingLists(r *bitio.Reader) {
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
			nal.SkipCodes(r, codes)
		}
	}
}

// SkipReferenceSets skips the sets of reference pictures. The result is false if they are not correct.
//
// Parameters:
//   - r: the parameter set.
//   - orderBits: the number of bits for the position of a picture.
func SkipReferenceSets(r *bitio.Reader, orderBits int) bool {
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
