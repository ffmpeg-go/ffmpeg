// Copyright (C) 2016 foo86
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

// Ported to Go from libavcodec/dca_exss.c and libavcodec/dca_exss.h in FFmpeg 9.1.

package dca

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// part is the position of a component in an extension substream, in bytes.
type part struct{ start, size int }

// of returns the data of the component.
//
// Parameters:
//   - substream: the extension substream.
func (p part) of(substream []byte) []byte { return substream[p.start : p.start+p.size] }

// asset describes the contents of an extension substream.
type asset struct {
	components components // The set of the components in the substream.

	// These are the components.
	core, resolution, channels, wideBand, express, lossless part

	hasSync    bool // The lossless component contains a synchronization word.
	delay      int  // The number of frames before the lossless decoder can start.
	syncOffset int  // The position of the synchronization word in the lossless component.

	sourceBits        int
	sampleRate        int
	channelCount      int
	hasDirectSpeakers bool // Each channel is for one speaker.
	hasStereoMix      bool // The first two channels contain a mix of all channels.
	hasSurroundMix    bool // The first six channels contain a mix of all channels.
	hasStereoTotal    bool // The representation is Lt/Rt.
	hasHeadphone      bool // The representation is for headphones.
	streamID          int
}

// substream reads the header of an extension substream. A header can use values from a header before it.
type substream struct {
	size         int   // The number of bytes of the substream.
	sizeBits     int   // The number of bits of a size.
	mixes        []int // The number of channels for each configuration of a mixer.
	hasMixes     bool
	hasConstants bool // The header contains the values that are constant for a stream.
	asset        asset
	bits         bitio.Reader
}

// parse reads the header.
//
// Parameters:
//   - data: the packet. It starts with the substream.
func (s *substream) parse(data []byte) error {
	s.bits = bitio.NewReader(data)
	r := &s.bits
	r.Skip(32 + 8) // The synchronization word and the bits for the user.
	index := int(r.Bits(2))
	headerBits := 8
	if s.sizeBits = 16; r.Flag() {
		headerBits, s.sizeBits = 12, 20
	}
	headerSize := int(r.Bits(headerBits)) + 1
	if s.size = int(r.Bits(s.sizeBits)) + 1; s.size > len(data) {
		return invalid("size of the DTS extension substream")
	}
	if s.hasConstants = r.Flag(); s.hasConstants {
		if err := s.parseConstants(index); err != nil {
			return err
		}
	}
	size := int(r.Bits(s.sizeBits)) + 1
	if headerSize+size > s.size {
		return invalid("size of the DTS extension asset")
	}
	if err := s.parseAsset(); err != nil {
		return err
	}
	if !s.asset.locate(headerSize, size) {
		return invalid("size of a DTS extension")
	}
	if !seek(r, headerSize*8) {
		return invalid("header of the DTS extension substream")
	}
	return nil
}

// parseConstants reads the values that are constant for a stream.
//
// Parameters:
//   - index: the number of the substream.
func (s *substream) parseConstants(index int) error {
	r := &s.bits
	r.Skip(2 + 3) // The clock and the duration of the frame.
	if r.Flag() {
		r.Skip(36) // The time.
	}
	if r.Bits(3) != 0 {
		return unsupported("more than one audio presentation")
	}
	if r.Bits(3) != 0 {
		return unsupported("more than one audio asset")
	}
	r.Skip(bits.OnesCount32(r.Bits(index+1)) * 8)
	if s.hasMixes = r.Flag(); s.hasMixes {
		r.Skip(2)
		width := int(r.Bits(2)+1) * 4
		s.mixes = make([]int, r.Bits(2)+1)
		for i := range s.mixes {
			s.mixes[i] = CountChannels(r.Bits(width))
		}
	}
	return nil
}

// parseAsset reads the description of the audio.
func (s *substream) parseAsset() error {
	r, a := &s.bits, &s.asset
	start := r.Position()
	size := int(r.Bits(9)) + 1
	r.Skip(3) // The number of the asset.
	if s.hasConstants {
		if err := s.parseFormat(); err != nil {
			return err
		}
	}

	hasRange := r.Flag()
	if hasRange {
		r.Skip(8)
	}
	if r.Flag() {
		r.Skip(5) // The level of the dialog.
	}
	if hasRange && a.hasStereoMix {
		r.Skip(8)
	}
	if s.hasMixes && r.Flag() {
		if err := s.skipMixes(); err != nil {
			return err
		}
	}
	s.parseComponents()
	if !seek(r, start+size*8) {
		return invalid("description of the DTS extension")
	}
	return nil
}

// parseFormat reads the format of the audio.
func (s *substream) parseFormat() error {
	r, a := &s.bits, &s.asset
	if r.Flag() {
		r.Skip(4) // The type.
	}
	if r.Flag() {
		r.Skip(24) // The language.
	}
	if r.Flag() {
		size := int(r.Bits(10)+1) * 8 // A text.
		if r.Left() < size {
			return invalid("text in the DTS extension")
		}
		r.Skip(size)
	}
	a.sourceBits = int(r.Bits(5)) + 1
	a.sampleRate = substreamRates[r.Bits(4)]
	a.channelCount = int(r.Bits(8)) + 1
	a.hasStereoMix, a.hasSurroundMix, a.hasStereoTotal, a.hasHeadphone = false, false, false, false
	if a.hasDirectSpeakers = r.Flag(); !a.hasDirectSpeakers {
		representation := r.Bits(3)
		a.hasStereoTotal, a.hasHeadphone = representation == 2, representation == 3
		return nil
	}

	a.hasStereoMix = a.channelCount > 2 && r.Flag()
	a.hasSurroundMix = a.channelCount > 6 && r.Flag()
	width := 0
	if r.Flag() {
		width = int(r.Bits(2)+1) * 4
		r.Skip(width) // The mask of the speakers.
	}
	sets := make([]int, r.Bits(3)) // These sets assign the channels to different speakers.
	if len(sets) > 0 && width == 0 {
		return invalid("list of the speakers")
	}
	for i := range sets {
		sets[i] = CountChannels(r.Bits(width))
	}
	for _, speakers := range sets {
		channels := int(r.Bits(5)) + 1
		for range speakers {
			r.Skip(bits.OnesCount32(r.Bits(channels)) * 5)
		}
	}
	return nil
}

// skipMixes ignores the values for a mix with a different stream.
func (s *substream) skipMixes() error {
	r, a := &s.bits, &s.asset
	r.Skip(1 + 6)
	if r.Bits(2) == 3 {
		r.Skip(8)
	} else {
		r.Skip(3)
	}
	hasAllScales := r.Flag()
	for _, channels := range s.mixes {
		if !hasAllScales {
			channels = 1
		}
		r.Skip(6 * channels)
	}
	count := a.channelCount
	if a.hasSurroundMix {
		count += 6
	}
	if a.hasStereoMix {
		count += 2
	}
	for _, channels := range s.mixes {
		if channels == 0 {
			return invalid("mask of the speakers for a mix")
		}
		for range count {
			r.Skip(bits.OnesCount32(r.Bits(channels)) * 6)
		}
	}
	return nil
}

// parseComponents reads the list of the components and their sizes.
func (s *substream) parseComponents() {
	r, a := &s.bits, &s.asset
	switch r.Bits(2) {
	case 0:
		a.components = components(r.Bits(12))
	case 1:
		a.components = hasLossless
		s.parseLossless()
		a.streamID = int(r.Bits(3))
		return
	case 2:
		a.components = hasExpress
		s.parseExpress()
		return
	case 3: // The data belongs to a different codec.
		a.components = 0
		r.Skip(14 + 8)
		if r.Flag() {
			r.Skip(3)
		}
		return
	}
	if a.components&hasCore != 0 {
		a.core.size = int(r.Bits(14)) + 1
		if r.Flag() {
			r.Skip(2)
		}
	}
	for _, c := range []struct {
		component components
		part      *part
		width     int
	}{{hasResolution, &a.resolution, 14}, {hasChannels, &a.channels, 14}, {hasWideBand, &a.wideBand, 12}} {
		if a.components&c.component != 0 {
			c.part.size = int(r.Bits(c.width)) + 1
		}
	}
	if a.components&hasExpress != 0 {
		s.parseExpress()
	}
	if a.components&hasLossless != 0 {
		s.parseLossless()
	}
	for _, c := range []components{hasReserved1, hasReserved2} {
		if a.components&c != 0 {
			r.Skip(16)
		}
	}
	if a.components&hasLossless != 0 {
		a.streamID = int(r.Bits(3))
	}
}

// parseExpress reads the size of the component with DTS Express.
func (s *substream) parseExpress() {
	s.asset.express.size = int(s.bits.Bits(14)) + 1
	if s.bits.Flag() {
		s.bits.Skip(2)
	}
}

// parseLossless reads the size of the lossless component and the position of its synchronization word.
func (s *substream) parseLossless() {
	r, a := &s.bits, &s.asset
	a.lossless.size = int(r.Bits(s.sizeBits)) + 1
	a.delay, a.syncOffset = 0, 0
	if a.hasSync = r.Flag(); a.hasSync {
		r.Skip(4) // The size of the buffer.
		a.delay = int(r.Bits(int(r.Bits(5)) + 1))
		a.syncOffset = int(r.Bits(s.sizeBits))
	}
}

// locate calculates the positions of the components. The result is false if the asset is too small.
//
// Parameters:
//   - start: the position of the first component.
//   - size: the number of bytes for all components.
func (a *asset) locate(start, size int) bool {
	end := start + size
	for _, c := range []struct {
		component components
		part      *part
	}{
		{hasCore, &a.core}, {hasResolution, &a.resolution}, {hasChannels, &a.channels}, {hasWideBand, &a.wideBand},
		{hasExpress, &a.express}, {hasLossless, &a.lossless},
	} {
		if a.components&c.component == 0 {
			continue
		}
		c.part.start = start
		if start += c.part.size; start > end {
			return false
		}
	}
	return true
}
