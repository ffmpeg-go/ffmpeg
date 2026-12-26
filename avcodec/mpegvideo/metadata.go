// Bitstream filter mpeg2_metadata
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

// Ported to Go from libavcodec/bsf/mpeg2_metadata.c and libavcodec/mpeg12framerate.c in FFmpeg 9.1.

package mpegvideo

import (
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "mpeg2_metadata", New: newMetadata, Codecs: []avcodec.ID{avcodec.MPEG2Video},
		Options: []string{
			"display_aspect_ratio", "frame_rate", "video_format", "colour_primaries", "transfer_characteristics", "matrix_coefficients",
		},
	})
}

// metadata changes the headers of a sequence. A negative number or a ratio of zero keeps the value of the stream.
type metadata struct {
	aspect, rate                avutil.Rational
	format                      int
	primaries, transfer, matrix int
	warn                        func(text string) // It is nil after the first warning.
}

// newMetadata makes the filter mpeg2_metadata.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newMetadata(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	var err error
	color := func(name string) int {
		v := options.Int(name, -1, -1, 255)
		if v == 0 {
			err = fmt.Errorf("the option %s cannot be 0: %w", name, avutil.ErrInvalidData)
		}
		return v
	}
	m := &metadata{
		aspect:    avutil.Option(options, "display_aspect_ratio", avutil.Rational{}, avutil.ParseRational),
		rate:      avutil.Option(options, "frame_rate", avutil.Rational{}, avutil.ParseRational),
		format:    options.Int("video_format", -1, -1, 7),
		primaries: color("colour_primaries"),
		transfer:  color("transfer_characteristics"),
		matrix:    color("matrix_coefficients"),
		warn:      format.Warn,
	}
	if optionErr := options.Err(); optionErr != nil {
		return nil, optionErr
	}
	if err != nil {
		return nil, err
	}
	return cbs.NewFilter(format, m.update)
}

// update is a [cbs.Update].
func (m *metadata) update(units []cbs.Unit, _ *avcodec.Packet) ([]cbs.Unit, error) {
	var (
		sequence *RawSequenceHeader
		more     *RawSequenceExtension
		display  *RawSequenceDisplay
		position int // The unit with more.
	)
	for i, u := range units {
		switch h := u.Content.(type) {
		case *RawSequenceHeader:
			sequence = h
		case *RawExtension:
			switch e := h.Content.(type) {
			case *RawSequenceExtension:
				more, position = e, i
			case *RawSequenceDisplay:
				display = e
			}
		}
	}
	if sequence == nil || more == nil {
		if sequence != nil && m.warn != nil {
			m.warn("The stream has a sequence header but no sequence extension. Possibly it is MPEG-1 video.")
			m.warn = nil
		}
		return units, nil
	}

	if m.aspect.Num != 0 && m.aspect.Den != 0 {
		sequence.AspectRatioInformation = aspectCode(m.aspect)
	}
	if m.rate.Num != 0 && m.rate.Den != 0 {
		var factor avutil.Rational
		sequence.FrameRateCode, factor = findFrameRate(m.rate)
		more.FrameRateExtensionN, more.FrameRateExtensionD = factor.Num-1, factor.Den-1
	}
	if max(m.format, m.primaries, m.transfer, m.matrix) >= 0 {
		if display == nil {
			display = newDisplay(sequence, more)
			units = slices.Insert(units, position+1, cbs.Unit{
				Type: UnitExtension, Content: &RawExtension{Identifier: extensionDisplay, Content: display},
			})
		}
		m.updateDisplay(display)
	}
	return units, nil
}

// updateDisplay changes the colors.
//
// Parameters:
//   - h: the extension with the colors.
func (m *metadata) updateDisplay(h *RawSequenceDisplay) {
	h2645.Set(&h.VideoFormat, m.format)
	if max(m.primaries, m.transfer, m.matrix) >= 0 {
		h.ColourDescription = true
		h2645.Set(&h.ColourPrimaries, m.primaries)
		h2645.Set(&h.TransferCharacteristics, m.transfer)
		h2645.Set(&h.MatrixCoefficients, m.matrix)
	}
}

// newDisplay makes an extension that does not change how a player shows the pictures.
//
// Parameters:
//   - h, more: the headers of the sequence.
func newDisplay(h *RawSequenceHeader, more *RawSequenceExtension) *RawSequenceDisplay {
	const unknownFormat = 5
	return &RawSequenceDisplay{
		VideoFormat:     unknownFormat,
		ColourPrimaries: unknownColor, TransferCharacteristics: unknownColor, MatrixCoefficients: unknownColor,
		DisplayHorizontalSize: more.HorizontalSizeExtension<<12 | h.HorizontalSizeValue,
		DisplayVerticalSize:   more.VerticalSizeExtension<<12 | h.VerticalSizeValue,
	}
}

// aspectCode returns the code for the aspect ratio of the pictures. The result is 1, for square pixels, if the ratio has no code.
//
// Parameters:
//   - aspect: the aspect ratio.
func aspectCode(aspect avutil.Rational) int {
	const squarePixels = 1
	aspect, _ = avutil.Reduce(int64(aspect.Num), int64(aspect.Den), math.MaxUint16)
	return max(squarePixels, slices.Index(DisplayAspects[:], aspect))
}

// findFrameRate finds the elements of an MPEG-2 header that are nearest to a frame rate.
//
// Parameters:
//   - rate: the frame rate.
//
// The results are the code of a usual frame rate, and a factor for it.
func findFrameRate(rate avutil.Rational) (code int, factor avutil.Rational) {
	const (
		mostCode = 8 // The specification does not have the subsequent codes.
		mostNum  = 4
		mostDen  = 32
		usual    = 4 // The code for 30000/1001. It is the result if the frame rate is not possible.
	)
	one := avutil.Rational{Num: 1, Den: 1}
	for code := 1; code <= mostCode; code++ {
		if FrameRates[code].Compare(rate) == 0 {
			return code, one
		}
	}
	code, factor = usual, one
	least := avutil.Rational{Num: math.MaxInt32, Den: 1}
	for c := 1; c <= mostCode; c++ {
		for num := 1; num <= mostNum; num++ {
			for den := 1; den <= mostDen; den++ {
				f := avutil.Rational{Num: num, Den: den}
				test := FrameRates[c].Mul(f)
				// The error is the larger rate divided by the smaller rate.
				var error avutil.Rational
				switch order := test.Compare(rate); {
				case order == 0:
					return c, f
				case order < 0:
					error = rate.Mul(test.Inverse())
				default:
					error = test.Mul(rate.Inverse())
				}
				if order := error.Compare(least); order < 0 || order == 0 && f == one {
					code, factor, least = c, f, error
				}
			}
		}
	}
	return code, factor
}
