// Decoders for text subtitles
// Copyright (c) 2010 Aurelien Jacobs <aurel@gnuage.org>
// Copyright (c) 2012 Clément Bœsch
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

// Ported to Go from libavcodec/srtdec.c and libavcodec/textdec.c in FFmpeg 9.1.

// Package textsub contains the decoders and the encoders for text subtitles. The decoders make events with ASS markup, and the
// encoders convert such events to the markup of their codec.
package textsub

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, name := range []string{"srt", "subrip"} {
		registerDecoder(name, "SubRip subtitle", avcodec.SubRip, convertSubRip)
	}
	registerDecoder("webvtt", "WebVTT subtitle", avcodec.WebVTT, convertWebVTT)
	registerPlainDecoder("text", "Raw text subtitle", "")
	registerPlainDecoder("vplayer", "VPlayer subtitle", "|")
	registerPlainDecoder("stl", "Spruce subtitle format", "|")
	registerPlainDecoder("pjs", "PJS subtitle", "|")
	registerPlainDecoder("subviewer1", "SubViewer1 subtitle", "|")
}

// describe returns the description of a decoder.
//
// Parameters:
//   - name, longName: the names of the decoder.
//   - id: the codec.
//   - options: the names of the options, in addition to those of all text decoders.
func describe(name, longName string, id avcodec.ID, options ...string) avcodec.Descriptor {
	return avcodec.Descriptor{Name: name, LongName: longName, ID: id, Type: avcodec.Subtitle, Options: append(options, ass.BitExact)}
}

// registerDecoder adds a decoder.
//
// Parameters:
//   - name, longName, id: refer to [describe].
//   - convert: the function that reads a packet.
func registerDecoder(name, longName string, id avcodec.ID, convert ass.Converter) {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: describe(name, longName, id),
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			return ass.NewDecoder(stream, options, convert), nil
		},
	})
}

// keepMarkup is the name of the option that keeps the ASS markup in plain text.
const keepMarkup = "keep_ass_markup"

// registerPlainDecoder adds a decoder for text without markup.
//
// Parameters:
//   - name, longName: the names of the decoder. The codec has the same name.
//   - lineBreaks: the characters that start a new line.
func registerPlainDecoder(name, longName, lineBreaks string) {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: describe(name, longName, avcodec.ID(name), keepMarkup),
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			keep := options.Bool(keepMarkup, false)
			return ass.NewDecoder(stream, options, func(p *avcodec.Packet) (string, bool, error) {
				if len(p.Data) == 0 || p.Data[0] == 0 {
					return "", false, nil
				}
				return ass.Escape(string(p.Data), lineBreaks, keep), true, nil
			}), nil
		},
	})
}

// The positions in SubRip files refer to the size of the image on a DVD.
const videoWidth, videoHeight = 720, 480

// convertSubRip is the [ass.Converter] for SubRip.
//
// Parameters:
//   - p: the packet.
func convertSubRip(p *avcodec.Packet) (text string, ok bool, err error) {
	if len(p.Data) == 0 {
		return "", false, nil
	}
	prefix := ""
	if position := p.SideData.Get(avcodec.SideSubtitlePosition); len(position) == 16 {
		var corners [4]int32 // The left, the top, the right and the bottom.
		for i := range corners {
			corners[i] = int32(binary.LittleEndian.Uint32(position[4*i:]))
		}
		prefix = positionMarkup(corners[0], corners[1], corners[2], corners[3])
	}
	return fromHTML(ass.BeforeZero(string(p.Data)), prefix), true, nil
}

// positionMarkup returns the ASS markup for the position of a subtitle.
//
// Parameters:
//   - left, top, right, bottom: the rectangle. If it is not correct, the text starts at its first corner.
func positionMarkup(left, top, right, bottom int32) string {
	if left < 0 || top < 0 {
		return ""
	}
	alignment, x, y := 1, left, top
	if right >= left && bottom >= top && (right != left || bottom != top) {
		alignment, x, y = 5, left+(right-left)/2, top+(bottom-top)/2
	}
	return fmt.Sprintf(`{\an%d}{\pos(%d,%d)}`, alignment, int64(x)*ass.DefaultWidth/videoWidth, int64(y)*ass.DefaultHeight/videoHeight)
}

// beforeZero returns the text of a packet, which ends at the first zero byte.
//
// Parameters:
//   - data: the packet.
func beforeZero(data []byte) string { return ass.BeforeZero(string(data)) }
