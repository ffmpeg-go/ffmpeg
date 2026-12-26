// Closed captions in ancillary data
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

// Ported to Go from libavcodec/smpte_436m.c, libavcodec/bsf/eia608_to_smpte436m.c and libavcodec/bsf/smpte436m_to_eia608.c in FFmpeg 9.1.

package smpte436

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the codecs of the streams with closed captions.
const (
	codecCaptions  avcodec.ID = "eia_608"
	codecAncillary avcodec.ID = "smpte_436m_anc"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "smpte436m_to_eia608", Codecs: []avcodec.ID{codecAncillary},
		New: func(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
			format.Parameters.Type, format.Parameters.ID = avcodec.Subtitle, codecCaptions
			return avcodec.PacketFilter(extractCaptions), nil
		},
	})
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "eia608_to_smpte436m", Codecs: []avcodec.ID{codecCaptions},
		Options: []string{"line_number", "wrapping_type", "sample_coding", "initial_cdp_sequence_cntr", "cdp_frame_rate"},
		New:     newCaptionWriter,
	})
}

// These are the values in a caption distribution packet (CDP, SMPTE 334-2).
const (
	captionType, captionSubtype = 0x61, 1 // The type of the ancillary packets that contain a CDP.

	cdpIdentifier   = 0x9669
	cdpHeaderSize   = 7
	sectionTime     = 0x71
	sectionCaptions = 0x72
	sectionFooter   = 0x74
	cdpFooterSize   = 4

	tripleSize    = 3    // The size of the captions for one field. The first byte tells the type.
	countMask     = 0x1F // The bits with the number of triples.
	reservedBits  = 0xFF &^ countMask
	flagsCaptions = 0x43 // The CDP has captions, the captions are active, and the reserved bit is 1.
)

// Captions returns the captions of an ancillary packet, with 3 bytes for each field. The result ok is false if the packet has no
// captions.
func (p Packet) Captions() (captions []byte, ok bool, err error) {
	if p.Type != captionType || p.Subtype != captionSubtype {
		return nil, false, nil
	}
	if len(p.Data) < 2 || binary.BigEndian.Uint16(p.Data) != cdpIdentifier {
		return nil, false, invalid("identifier of a caption packet")
	}
	rest := p.Data[min(cdpHeaderSize, len(p.Data)):]
	if len(rest) > 0 && rest[0] == sectionTime {
		rest = rest[min(5, len(rest)):]
	}
	if len(rest) == 0 || rest[0] != sectionCaptions {
		return nil, false, nil
	}
	if len(rest) < 2 || len(rest)-2 < int(rest[1]&countMask)*tripleSize {
		return nil, false, invalid("a caption packet with %d bytes", len(p.Data))
	}
	return rest[2:][:int(rest[1]&countMask)*tripleSize], true, nil
}

// extractCaptions replaces the data of a packet with the captions of its first entry that has captions.
//
// Parameters:
//   - p: the packet.
func extractCaptions(p *avcodec.Packet) error {
	for e, err := range Entries(p.Data) {
		if err != nil {
			return err
		}
		packet, err := e.Packet()
		if err != nil {
			return err
		}
		captions, ok, err := packet.Captions()
		if err != nil {
			return err
		}
		if ok {
			p.Data = captions
			return nil
		}
	}
	return avcodec.ErrDropped
}

// wrappings and codings give the names of the values for the options.
var (
	wrappings = map[string]int{
		"vanc_frame": int(VANCFrame), "vanc_field_1": int(VANCField1), "vanc_field_2": int(VANCField2),
		"vanc_progressive_frame": int(VANCProgressiveFrame),
	}
	codings = map[string]int{
		"8bit_luma": int(Luma8), "8bit_color_diff": int(Color8), "8bit_luma_and_color_diff": int(LumaAndColor8),
		"10bit_luma": int(Luma10), "10bit_color_diff": int(Color10), "10bit_luma_and_color_diff": int(LumaAndColor10),
		"8bit_luma_parity_error": int(Luma8ParityError), "8bit_color_diff_parity_error": int(Color8ParityError),
		"8bit_luma_and_color_diff_parity_error": int(LumaAndColor8ParityError),
	}
)

// frameRates gives the byte for each frame rate that a CDP can have. The low four bits are reserved.
var frameRates = map[avutil.Rational]byte{
	{Num: 24000, Den: 1001}: 0x1F, {Num: 24, Den: 1}: 0x2F, {Num: 25, Den: 1}: 0x3F, {Num: 30000, Den: 1001}: 0x4F,
	{Num: 30, Den: 1}: 0x5F, {Num: 50, Den: 1}: 0x6F, {Num: 60000, Den: 1001}: 0x7F, {Num: 60, Den: 1}: 0x8F,
}

// captionWriter puts the captions of each packet in an ancillary packet.
type captionWriter struct {
	line     uint16
	wrapping Wrapping
	coding   SampleCoding
	rate     byte
	sequence uint16
}

// newCaptionWriter makes the filter eia608_to_smpte436m.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newCaptionWriter(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	w := &captionWriter{
		line:     uint16(options.Int("line_number", 9, 0, 0xFFFF)),
		wrapping: Wrapping(options.NamedInt("wrapping_type", int(VANCFrame), 0, 0xFF, wrappings)),
		coding:   SampleCoding(options.NamedInt("sample_coding", int(Luma8), 0, 0xFF, codings)),
		sequence: uint16(options.Int("initial_cdp_sequence_cntr", 0, 0, 0xFFFF)),
	}
	rate := avutil.Option(options, "cdp_frame_rate", avutil.Rational{Num: 30000, Den: 1001}, avutil.ParseFrameRate)
	if err := options.Err(); err != nil {
		return nil, err
	}
	if err := w.coding.check(); err != nil {
		return nil, err
	}
	var ok bool
	if w.rate, ok = frameRates[rate]; !ok {
		return nil, fmt.Errorf("closed captions cannot have the frame rate %d/%d", rate.Num, rate.Den)
	}
	format.Parameters.Type, format.Parameters.ID = avcodec.Data, codecAncillary
	return avcodec.PacketFilter(w.filter), nil
}

// filter changes a packet.
//
// Parameters:
//   - p: the packet.
func (w *captionWriter) filter(p *avcodec.Packet) error {
	e, err := NewEntry(w.line, w.wrapping, w.coding, Packet{captionType, captionSubtype, w.packet(p.Data)})
	if err != nil {
		return err
	}
	data, err := Append(nil, e)
	if err != nil {
		return err
	}
	p.SetBuffer(nil, data)
	return nil
}

// packet makes a CDP. It drops the captions that are too long.
//
// Parameters:
//   - captions: the captions, with 3 bytes for each field.
func (w *captionWriter) packet(captions []byte) []byte {
	const largest = (maxData - cdpHeaderSize - 2 - cdpFooterSize) / tripleSize
	count := min(len(captions)/tripleSize, largest)
	data := make([]byte, 0, maxData)
	data = binary.BigEndian.AppendUint16(data, cdpIdentifier)
	data = append(data, byte(cdpHeaderSize+2+count*tripleSize+cdpFooterSize), w.rate, flagsCaptions)
	data = binary.BigEndian.AppendUint16(data, w.sequence)
	data = append(data, sectionCaptions, byte(count)|reservedBits)
	for i := range count {
		triple := captions[i*tripleSize:][:tripleSize]
		data = append(data, triple[0]|0xF8, triple[1], triple[2]) // The high five bits are reserved.
	}
	data = binary.BigEndian.AppendUint16(append(data, sectionFooter), w.sequence)
	w.sequence++
	// The sum of all bytes must be zero.
	var sum byte
	for _, b := range data {
		sum += b
	}
	return append(data, -sum)
}
