// Decoder for digital captions (CEA-708)
// Copyright (c) 2017 Videolabs, VideoLAN and VLC authors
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

// Ported to Go from modules/codec/cea708.c and modules/codec/cc.c in VLC 4.0 (development version).

// Package captions contains decoders for the captions and the teletext subtitles of television. These decoders come from VLC.
//
// The packets of the codec eia_608 contain the analog captions (CEA-608) and the digital captions (CEA-708) of a program in
// North America. The digital captions have up to 63 services, for example one for each language. A service has 8 windows with
// text. The codec dvb_teletext contains pages of text, and some of the pages are subtitles.
//
// The decoders compare each new screen with the screen before it. They make a subtitle from a screen when they know the time at
// which it ends.
package captions

import (
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the options of the decoder.
const (
	optionService  = "service"   // The number of the service. The usual service is 1, which has the main language.
	optionRealTime = "real_time" // Make a subtitle for each new word.
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "cea708", LongName: "Digital closed captions (CEA-708)", ID: "eia_608", Type: avcodec.Subtitle,
			Options: []string{optionService, optionRealTime, ass.BitExact},
		},
		New: newDigitalDecoder,
	})
}

const (
	fontSize  = 16 // The size at which 15 rows use 90 percent of the screen.
	fontName  = "Monospace"
	opaqueBox = 3 // The border style for a rectangle behind the text.
)

// digitalDecoder makes subtitles from the captions of one service.
type digitalDecoder struct {
	ass.Format
	timeline
	*assembler
	service *service
}

// newDigitalDecoder makes a decoder for digital captions.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDigitalDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	header := ass.NewHeader()
	header.Font, header.FontSize, header.BorderStyle = fontName, fontSize, opaqueBox
	header.Primary = color(defaultPen.foreground.color)
	d := &digitalDecoder{
		Format:   ass.Format{Stream: *stream},
		timeline: timeline{joinWords: !options.Bool(optionRealTime, false)},
	}
	d.Stream.SubtitleHeader = header.Text(options.Bool(ass.BitExact, false))
	d.service = newService(func() { d.replace(d.service.render(), d.service.now) })
	if stream.Height > 0 && stream.Width*3 < stream.Height*5 {
		d.service.gridColumns = gridColumns43
	}
	selected := options.Int(optionService, 1, 1, 63)
	d.assembler = newAssembler(func(service int, start time.Duration, data []byte) {
		if service == selected {
			d.service.push(start, data)
		}
	})
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *digitalDecoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if p == nil {
		d.service.finishDelay()
		d.service.flush()
		d.finish()
		return d.deliver(emit)
	}
	now := d.timeOf(p)
	for data := p.Data; len(data) >= captionSize; data = data[captionSize:] {
		d.push(now, data)
		now += captionInterval
	}
	d.lastEnd = now
	return d.deliver(emit)
}
