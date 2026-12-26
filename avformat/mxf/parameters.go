// H.264 sequence parameter sets for the MXF muxers
// Copyright (c) 2006  Baptiste Coudurier <baptiste.coudurier@smartjog.com>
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

// Ported to Go from libavformat/avc.c in FFmpeg 9.1.

package mxf

import (
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// parameters contains the properties from an H.264 sequence parameter set that an MXF file needs.
type parameters struct {
	profile, constraints, level uint8
	framesOnly                  bool            // No picture is a field.
	pixel                       avutil.Rational // The aspect of a pixel.
}

// readParameters reads a sequence parameter set. As in FFmpeg, it accepts all values.
//
// Parameters:
//   - unit: the NAL unit without its header.
func readParameters(unit []byte) *parameters {
	r := bitio.NewReader(nal.Payload(unit, 0))
	s := &parameters{profile: uint8(r.Bits(8)), constraints: uint8(r.Bits(8)), level: uint8(r.Bits(8)), pixel: avutil.Rational{Num: 1, Den: 1}}
	r.UE() // The number of the set.
	switch s.profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134:
		skipFormat(&r)
	}
	r.UE() // The size of the frame numbers.
	switch r.UE() {
	case 0:
		r.UE()
	case 1:
		r.Skip(1)
		r.SE()
		r.SE()
		for count := r.UE(); count > 0 && r.Left() > 0; count-- {
			r.SE()
		}
	}
	r.UE() // The number of reference frames.
	r.Skip(1)
	r.UE() // The width.
	r.UE() // The height.
	if s.framesOnly = r.Flag(); !s.framesOnly {
		r.Skip(1)
	}
	r.Skip(1)
	if r.Flag() {
		nal.SkipCodes(&r, 4) // The lines and columns that a player does not show.
	}
	if hasUsability, hasAspect := r.Flag(), r.Flag(); hasUsability && hasAspect {
		const custom = 0xFF
		aspect := avutil.Rational{}
		if code := int(r.Bits(8)); code == custom {
			aspect.Num = int(r.Bits(16))
			aspect.Den = int(r.Bits(16))
		} else {
			aspect = nal.Aspect(code, 0, 0)
		}
		if aspect.Den != 0 {
			s.pixel = aspect
		}
	}
	return s
}

// skipFormat goes to the position after the format of the samples and the scaling lists.
//
// Parameters:
//   - r: the parameter set.
func skipFormat(r *bitio.Reader) {
	const fullChroma = 3
	format := r.UE()
	if format == fullChroma {
		r.Skip(1)
	}
	r.UE() // The bit depths.
	r.UE()
	r.Skip(1)
	if !r.Flag() {
		return
	}
	lists := 8
	if format == fullChroma {
		lists = 12
	}
	for i := range lists {
		if !r.Flag() {
			continue
		}
		size := 64
		if i < 6 {
			size = 16
		}
		last, next := uint8(8), uint8(8)
		for range size {
			if next != 0 {
				next = last + uint8(r.SE())
			}
			if next != 0 {
				last = next
			}
		}
	}
}
