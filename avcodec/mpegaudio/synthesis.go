// Synthesis filter of MPEG Audio
//
// Copyright (c) 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegaudiodsp_template.c in FFmpeg 9.1.

package mpegaudio

// Synthesis is the filter that converts the samples of 32 frequency bands to the output samples. Musepack and QDesign Music
// also use it. Make it with [NewFixedSynthesis] or [NewFloatSynthesis].
type Synthesis[T number, O output] struct {
	*functions[T, O]
	channels [maxChannels]synthesisMemory[T]
	rounding rounding
}

// synthesisMemory is the memory of the synthesis filter for one channel.
type synthesisMemory[T number] struct {
	buffer [2 * 512]T
	offset int
}

// NewFixedSynthesis makes a filter for fixed-point numbers with 23 bits after the point.
func NewFixedSynthesis() *Synthesis[int32, int16] {
	return &Synthesis[int32, int16]{functions: &fixedFunctions}
}

// NewFloatSynthesis makes a filter for floating-point numbers.
func NewFloatSynthesis() *Synthesis[float32, float32] {
	return &Synthesis[float32, float32]{functions: &floatFunctions}
}

// Reset clears the memory of all channels.
func (s *Synthesis[T, O]) Reset() {
	s.channels = [maxChannels]synthesisMemory[T]{}
	s.ResetRounding()
}

// ResetRounding clears the error of the last sample. The filter for fixed-point numbers adds this error to the next sample.
func (s *Synthesis[T, O]) ResetRounding() { s.rounding.error = 0 }

// Synthesize converts the samples of the frequency bands of one channel.
//
// Parameters:
//   - channel: the index of the channel.
//   - dst: the output samples. There are 32 for each block.
//   - blocks: one sample of each band for each block.
func (s *Synthesis[T, O]) Synthesize(channel int, dst []O, blocks [][bands]T) {
	c := &s.channels[channel]
	for i := range blocks {
		buffer := (*[bands + 512]T)(c.buffer[c.offset:])
		s.transform(buffer, &blocks[i])
		copy(buffer[512:], buffer[:bands]) // Thus the window does not need the start of the buffer again.
		s.window((*[bands]O)(dst[bands*i:]), buffer, &s.rounding)
		c.offset = (c.offset - bands) & 511
	}
}
