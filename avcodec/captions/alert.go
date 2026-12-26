// Emergency alerts of cable television in North America (SCTE 18)
// Copyright (c) 2016 VideoLAN Authors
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

// Ported to Go from modules/codec/scte18.c and modules/codec/atsc_a65.c in VLC 4.0 (development version).

package captions

import (
	"encoding/binary"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	const id = "scte_18"
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: id, LongName: "SCTE 18 emergency alerts", ID: id, Type: avcodec.Subtitle, Options: []string{ass.BitExact},
		},
		New: newAlertDecoder,
	})
}

// alertDecoder makes a subtitle from each emergency alert.
type alertDecoder struct {
	ass.Format
	order int // The position of the next event.
}

// newAlertDecoder makes a decoder for emergency alerts. The text is red on a black rectangle at the top of the screen.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newAlertDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	header := ass.NewHeader()
	header.Primary, header.Bold, header.BorderStyle, header.Alignment = 0x0000FF, true, opaqueBox, 8
	d := &alertDecoder{Format: ass.Format{Stream: *stream}}
	d.Stream.SubtitleHeader = header.Text(options.Bool(ass.BitExact, false))
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *alertDecoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if p == nil {
		return nil
	}
	alert, ok := ReadAlert(p.Data)
	if !ok {
		return fmt.Errorf("an emergency alert: %w", avutil.ErrInvalidData)
	}
	if len(alert.Text) == 0 {
		return nil
	}
	f := ass.NewFrame(ass.Dialog(d.order, 0, "", "", ass.Escape(strings.Join(alert.Text, "\n"), "", false)))
	d.order++
	f.Subtitle.End = uint32(alert.Duration.Milliseconds())
	return emit(f)
}

// These are the priorities of alerts from which a program must show the alert.
const (
	PriorityHigh    = 11
	PriorityMaximum = 15
)

// Alert is an emergency alert.
type Alert struct {
	Priority int
	Duration time.Duration
	Text     []string // The text in each language.
}

// ReadAlert reads an alert. The result ok is false if the data are damaged.
//
// Parameters:
//   - data: the section of the table without its header and its checksum.
func ReadAlert(data []byte) (alert Alert, ok bool) {
	// next removes the first bytes. After an error, the result has zeros.
	ok = true
	next := func(size int) []byte {
		if size > len(data) {
			ok, data = false, nil
			return make([]byte, size)
		}
		head := data[:size]
		data = data[size:]
		return head
	}
	if version := next(1); version[0] != 0 {
		return alert, false
	}
	next(2 + 3)             // The number of the event, and the organization.
	next(int(next(1)[0]))   // The code of the event.
	next(int(next(1)[0]))   // The type of the alert.
	remaining := next(1)[0] // In seconds.
	next(4)                 // The start of the event.
	if minutes := binary.BigEndian.Uint16(next(2)); minutes != 0 && (minutes < 15 || minutes > 6000) {
		return alert, false
	}
	alert.Priority = int(next(2)[1] & 15)
	next(2 + 2 + 2 + 2) // The numbers of the channels with more information.
	text := next(int(binary.BigEndian.Uint16(next(2))))
	if !ok {
		return alert, false
	}
	alert.Duration = time.Duration(remaining) * time.Second
	if remaining == 0 { // The alert stays until the program removes it.
		alert.Duration = lastDuration
	}
	alert.Text, ok = readStrings(text)
	return alert, ok
}

// readStrings reads a text in one or more languages. Refer to the standard ATSC A/65.
//
// Parameters:
//   - data: the text.
func readStrings(data []byte) (texts []string, ok bool) {
	const (
		headerSize   = 4 // The language and the number of segments.
		uncompressed = 0
		lastPage     = 0x33
		utf16Mode    = 0x3F
	)
	if len(data) == 0 {
		return nil, true
	}
	count := data[0]
	data = data[1:]
	for range count {
		if len(data) < headerSize {
			return nil, false
		}
		segments := data[headerSize-1]
		data = data[headerSize:]
		var units []uint16
		for range segments {
			if len(data) < 3 || len(data)-3 < int(data[2]) {
				return nil, false
			}
			compression, mode, contents := data[0], data[1], data[3:][:data[2]]
			data = data[3+len(contents):]
			switch {
			case compression != uncompressed: // The tables for the Huffman codes are not in the port.
			case mode <= lastPage:
				for _, c := range contents { // The mode is the high byte of all characters.
					units = append(units, uint16(mode)<<8|uint16(c))
				}
			case mode == utf16Mode:
				for ; len(contents) >= 2; contents = contents[2:] {
					units = append(units, binary.BigEndian.Uint16(contents))
				}
			}
		}
		if text := string(utf16.Decode(units)); text != "" {
			texts = append(texts, text)
		}
	}
	return texts, true
}
