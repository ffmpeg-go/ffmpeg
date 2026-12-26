// Copyright (C) 2008-2012 Alexander E. Patrakov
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

// Ported to Go from libavcodec/dcaenc.c in FFmpeg 9.1.

package dca

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// field is a number in a stream.
type field struct {
	bits  int
	value int
}

// writeFields writes a list of numbers.
//
// Parameters:
//   - w: the writer.
//   - fields: the numbers.
func writeFields(w *bitio.Writer, fields ...field) {
	for _, f := range fields {
		w.Bits(f.bits, uint32(f.value))
	}
}

// writeCode writes one code of a codebook.
//
// Parameters:
//   - w: the writer.
//   - c: the code.
func writeCode(w *bitio.Writer, c bitio.Code) { w.Bits(c.Length, c.Bits) }

// flag converts a truth value to a field with one bit.
//
// Parameters:
//   - v: the value.
func flag(v bool) field {
	if v {
		return field{1, 1}
	}
	return field{1, 0}
}

// write writes a frame.
//
// Parameters:
//   - w: the writer.
func (e *encoder) write(w *bitio.Writer) {
	const noMoreSamples, version, endOfPart = 31, 7, 0xffff
	lowMode := 0
	if e.hasLow() {
		lowMode = 2 // One sample for 64 samples of the other channels.
	}
	writeFields(w,
		field{32, syncCore}, flag(true), field{5, noMoreSamples}, flag(false), // No check.
		field{7, encoderBlocks - 1}, field{14, e.size - 1},
		field{6, int(e.mode)}, field{4, e.rateCode}, field{5, e.bitRate},
		field{5, 0},                   // No mix, dynamic range, time stamp, auxiliary data or HDCD source.
		field{5, 0},                   // No extension and no sync word in each part.
		field{2, lowMode}, flag(true), // The predictors use the frame before.
		flag(false), // The usual window.
		field{4, version},
		field{2, 0}, field{3, 0}, // The source has 16 bits.
		field{2, 0}, // No sums and differences of channels.
		field{4, 0}, // No normalization of the dialog.
	)
	e.writeAudioHeader(w)
	e.writeSideData(w)
	for part := range subframeParts {
		for i := range e.channels {
			ch := &e.channels[i]
			for b := range ch.subbands {
				ch.writeSamples(w, &ch.subbands[b], part)
			}
		}
	}
	w.Bits(16, endOfPart)
}

// writeAudioHeader writes the parameters of all channels.
//
// Parameters:
//   - w: the writer.
func (e *encoder) writeAudioHeader(w *bitio.Writer) {
	const linearScale = 6 // The scale factors have 7 bits.
	channels := e.channels
	// each writes one field for each channel.
	each := func(value func(*encoderChannel) field) {
		for i := range channels {
			writeFields(w, value(&channels[i]))
		}
	}
	// same writes the same number for each channel.
	same := func(bits, value int) { each(func(*encoderChannel) field { return field{bits, value} }) }

	writeFields(w, field{4, 0}, field{3, len(channels) - 1}) // There is one subframe.
	same(5, coreSubbands-2)                                  // The number of active subbands.
	same(5, coreSubbands-1)                                  // The first subband with vectors.
	same(3, 0)                                               // No channel uses the samples of a different one.
	same(2, 0)                                               // The codebook for the transitions.
	same(3, linearScale)
	each(func(c *encoderChannel) field { return field{3, c.allocationBook} })
	for q, bits := range selectorBits {
		each(func(c *encoderChannel) field { return field{int(bits), c.selectors[q]} })
	}
	for q, count := range selectorBooks {
		each(func(c *encoderChannel) field {
			if c.selectors[q] < int(count) {
				return field{2, 0} // No adjustment of the scale factors.
			}
			return field{}
		})
	}
}

// writeSideData writes the parameters of the subbands and the low-frequency channel.
//
// Parameters:
//   - w: the writer.
func (e *encoder) writeSideData(w *bitio.Writer) {
	writeFields(w, field{2, subframeParts - 1}, field{3, 0})
	e.eachSubband(func(s *encoderSubband) { w.Flag(s.predictor >= 0) })
	e.eachSubband(func(s *encoderSubband) {
		if s.predictor >= 0 {
			w.Bits(predictorBits, uint32(s.predictor))
		}
	})
	for i := range e.channels {
		ch := &e.channels[i]
		books := &writeBooks().allocation
		for b := range ch.subbands {
			if q := ch.subbands[b].quantizer; ch.allocationBook < len(books) {
				writeCode(w, books[ch.allocationBook][q-1])
			} else {
				w.Bits(5, uint32(q))
			}
		}
	}
	e.eachSubband(func(s *encoderSubband) {
		if s.quantizer > 0 {
			w.Flag(false) // No transition in the subband.
		}
	})
	e.eachSubband(func(s *encoderSubband) {
		if s.quantizer > 0 {
			w.Bits(7, uint32(s.chosen().scale))
		}
	})
	if e.hasLow() {
		const quantizer = 11 // The samples have 8 bits.
		scale, inverse := findScale(encoderTable().peak(e.low.samples[:]), quantizer)
		for _, v := range e.low.samples {
			w.Bits(8, uint32(inverse.quantize(v)))
		}
		w.Bits(8, uint32(scale))
	}
}

// writeSamples writes 8 samples of a subband.
//
// Parameters:
//   - w: the writer.
//   - s: the subband.
//   - part: the part of the subframe.
func (c *encoderChannel) writeSamples(w *bitio.Writer, s *encoderSubband, part int) {
	q := s.quantizer
	if q == 0 {
		return
	}
	codes := s.chosen().codes[part*subbandBlock:][:subbandBlock]
	if q <= len(selectorBooks) {
		if books := writeBooks().samples[q-1]; c.selectors[q-1] < len(books) {
			book := books[c.selectors[q-1]]
			for _, v := range codes {
				writeCode(w, book[int(v)+len(book)/2])
			}
			return
		}
	}
	if q < len(blockCodeBits) {
		// Each block of 4 samples is one number.
		levels := quantizerLevels[q]
		for ; len(codes) > 0; codes = codes[4:] {
			sum := int32(0)
			for i := 3; i >= 0; i-- {
				sum = sum*levels + codes[i] + (levels-1)/2
			}
			w.Bits(int(blockCodeBits[q]), uint32(sum))
		}
		return
	}
	for _, v := range codes {
		w.Bits(plainBits(q), uint32(v))
	}
}
