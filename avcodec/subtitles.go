// The part that all subtitle decoders have in common
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/decode.c in FFmpeg 9.1.

package avcodec

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/charset"
)

// SubtitleOptions lists the options that [OpenDecoder] reads for all subtitle decoders.
var SubtitleOptions = []string{"sub_charenc", "sub_charenc_mode"}

// recodingMode tells what to do with the character set of the subtitles.
type recodingMode int

// These are the values of recodingMode. The numbers are the same as in FFmpeg.
const (
	recodeNothing recodingMode = iota - 1
	recodeAutomatic
	recodeBefore // Convert the packets to UTF-8 before the decoder.
	recodeIgnore // Do not examine the characters.
)

// recoding contains the options for the character set of the subtitles.
type recoding struct {
	charset string // The name of the character set, or empty.
	mode    recodingMode
}

// readRecoding reads the options for the character set.
//
// Parameters:
//   - options: the options of the decoder.
func readRecoding(options *avutil.Options) recoding {
	return recoding{
		charset: options.String("sub_charenc", ""),
		mode: avutil.Flags(options, "sub_charenc_mode", recodeAutomatic, map[string]recodingMode{
			"do_nothing": recodeNothing, "auto": recodeAutomatic, "pre_decoder": recodeBefore, "ignore": recodeIgnore,
		}),
	}
}

// errSubtitleUTF8 is the error if a decoder gives text that is not UTF-8.
var errSubtitleUTF8 = errors.New("Invalid UTF-8 in decoded subtitles text; maybe missing -sub_charenc option")

// subtitleDecoder converts the character set of the packets and completes the times of the subtitles.
type subtitleDecoder struct {
	Decoder
	base avutil.Rational // The time base of the packets.
	recoding
}

// newSubtitleDecoder connects a decoder to the functions that all subtitle decoders need.
//
// Parameters:
//   - d: the decoder.
//   - id: the codec.
//   - base: the time base of the packets.
//   - r: the character set of the packets.
func newSubtitleDecoder(d Decoder, id ID, base avutil.Rational, r recoding) (Decoder, error) {
	if r.charset != "" && r.mode == recodeAutomatic {
		r.mode = recodeBefore
	}
	if r.charset == "" && r.mode == recodeBefore || id.Has(BitmapSubtitle) {
		r.mode = recodeNothing
	}
	if r.mode == recodeBefore && !charset.Known(r.charset) {
		return nil, fmt.Errorf("the character set %q of the subtitles: %w", r.charset, avutil.ErrUnsupported)
	}
	return &subtitleDecoder{Decoder: d, base: base, recoding: r}, nil
}

// Decode implements [Decoder].
func (d *subtitleDecoder) Decode(packet *Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return d.Decoder.Decode(nil, d.checker(emit, 0))
	}
	p := *packet
	p.TimeBase = d.base
	if d.mode == recodeBefore {
		text, err := charset.Decode(d.charset, p.Data)
		if err != nil {
			return fmt.Errorf("Unable to recode subtitle event %q to UTF-8: %w", p.Data, err)
		}
		p.Data = []byte(text)
	}
	return d.Decoder.Decode(&p, func(f *avutil.Frame) error {
		if f.PTS == avutil.NoTimestamp && p.PTS != avutil.NoTimestamp && d.base.Num != 0 {
			f.PTS = avutil.RescaleTime(p.PTS, d.base, avutil.Microseconds)
		}
		return d.checker(emit, p.Duration)(f)
	})
}

// checker returns a function that completes a subtitle and gives it to the receiver.
//
// Parameters:
//   - emit: the receiver.
//   - duration: the duration of the packet, or zero.
func (d *subtitleDecoder) checker(emit func(*avutil.Frame) error, duration int64) func(*avutil.Frame) error {
	return func(f *avutil.Frame) error {
		s := f.Subtitle
		if len(s.Regions) > 0 && s.End == 0 && duration != 0 && d.base.Num != 0 {
			s.End = uint32(avutil.RescaleTime(duration, d.base, avutil.Rational{Num: 1, Den: 1000}))
		}
		if d.mode != recodeIgnore {
			for _, r := range s.Regions {
				// The character U+FFFE shows that the bytes are in the incorrect order.
				if !utf8.ValidString(r.Event) || strings.ContainsRune(r.Event, 0xFFFE) {
					return errSubtitleUTF8
				}
			}
		}
		return emit(f)
	}
}

// Close implements [Closer].
func (d *subtitleDecoder) Close() { Close(d.Decoder) }

// Unwrap returns the decoder that this one uses. Refer to [DecoderAs].
func (d *subtitleDecoder) Unwrap() Decoder { return d.Decoder }
