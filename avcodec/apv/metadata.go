// Metadata of APV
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

// Ported to Go from libavcodec/cbs_apv.h and cbs_apv_syntax_template.c in FFmpeg 9.1.

package apv

import "github.com/avsuite-go/ffmpeg/avcodec/cbs"

// These are the types of metadata.
const (
	MetadataRegistered       = 4 // Data with a format from the recommendation ITU-T T.35.
	MetadataMasteringDisplay = 5
	MetadataLightLevel       = 6
	MetadataFiller           = 10
	MetadataUserDefined      = 170
)

// RawMetadata contains data that a decoder does not need.
type RawMetadata struct {
	RawUnitHeader
	Payloads []RawPayload
	RawFiller
}

// RawPayload is one part of the metadata.
type RawPayload struct {
	Type    int
	Content payload
}

// payload contains the elements of one type of metadata.
type payload interface {
	// code codes the elements.
	//
	// Parameters:
	//   - c: the coder.
	//   - size: the number of bytes, if the coder reads.
	code(c *cbs.Coder, size int)
}

// newPayload makes the elements for a type of metadata.
//
// Parameters:
//   - kind: the type.
func newPayload(kind int) payload {
	switch kind {
	case MetadataRegistered:
		return new(RawRegistered)
	case MetadataMasteringDisplay:
		return new(RawMasteringDisplay)
	case MetadataLightLevel:
		return new(RawLightLevel)
	case MetadataFiller:
		return new(RawFillerPayload)
	case MetadataUserDefined:
		return new(RawUserDefined)
	}
	return new(RawUndefined)
}

// code implements content.
func (h *RawMetadata) code(c *cbs.Coder) {
	c.Heading("Metadata")
	h.RawUnitHeader.code(c)
	if c.Writing() {
		h.writePayloads(c)
	} else {
		h.readPayloads(c)
	}
	h.RawFiller.code(c)
}

// readPayloads reads the metadata.
//
// Parameters:
//   - c: the coder.
func (h *RawMetadata) readPayloads(c *cbs.Coder) {
	total := 0
	c.U(32, "metadata_size", &total)
	left := uint32(total) // As in FFmpeg, an incorrect total can become a large number.
	for range mostPayloads {
		start := c.Position()
		var p RawPayload
		var size int
		codeNumber(c, "metadata_payload_type", &p.Type)
		codeNumber(c, "metadata_payload_size", &size)
		left -= uint32(c.Position()-start) / 8
		if uint32(size) > left {
			c.Fail("a part of the metadata has %d bytes, but there are only %d", size, left)
		}
		p.Content = newPayload(p.Type)
		p.Content.code(c, size)
		h.Payloads = append(h.Payloads, p)
		if left -= uint32(size); left == 0 {
			break
		}
	}
}

// writePayloads writes the metadata.
//
// Parameters:
//   - c: the coder.
func (h *RawMetadata) writePayloads(c *cbs.Coder) {
	all := cbs.NewWriter()
	for i := range h.Payloads {
		p := &h.Payloads[i]
		w := cbs.NewWriter()
		p.Content.code(w, 0)
		data := w.Take()
		size := len(data)
		codeNumber(all, "metadata_payload_type", &p.Type)
		codeNumber(all, "metadata_payload_size", &size)
		all.WriteBytes(data)
	}
	data := all.Take()
	size := len(data)
	c.U(32, "metadata_size", &size)
	c.WriteBytes(data)
}

// codeNumber codes a number that is the sum of bytes. All bytes before the last one are 255.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the last byte.
//   - v: the number.
func codeNumber(c *cbs.Coder, name string, v *int) {
	full := RawFiller{*v / fillerByte}
	last := *v % fillerByte
	full.code(c)
	c.Range(8, name, &last, 0, fillerByte-1)
	*v = full.FillerSize*fillerByte + last
}

// codeBytes codes the bytes at the end of metadata.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the bytes.
//   - data: the bytes.
//   - size: the number of bytes, if the coder reads.
func codeBytes(c *cbs.Coder, name string, data *[]byte, size int) {
	if c.Reading() {
		if size < 0 || size > c.Left()/8 {
			c.Fail("%s: the size of the metadata is not correct", name)
		}
		*data = make([]byte, size)
	}
	c.Bytes(name, *data, 0)
}

// RawRegistered contains data with a format from the recommendation ITU-T T.35.
type RawRegistered struct {
	CountryCode, CountryCodeExtension int
	Data                              []byte
}

func (h *RawRegistered) code(c *cbs.Coder, size int) {
	const hasExtension = 0xFF
	c.Heading("ITU-T T.35 Metadata")
	c.U(8, "itu_t_t35_country_code", &h.CountryCode)
	size--
	if h.CountryCode == hasExtension {
		if c.Reading() && size < 1 {
			c.Fail("the metadata have no country code")
		}
		c.U(8, "itu_t_t35_country_code_extension", &h.CountryCodeExtension)
		size--
	}
	codeBytes(c, "itu_t_t35_payload", &h.Data, size)
}

// RawMasteringDisplay describes the display on which a person made the colors of the video.
type RawMasteringDisplay struct {
	PrimaryX, PrimaryY         [3]int
	WhitePointX, WhitePointY   int
	MaxLuminance, MinLuminance int
}

func (h *RawMasteringDisplay) code(c *cbs.Coder, _ int) {
	c.Heading("MDCV Metadata")
	for i := range h.PrimaryX {
		c.U(16, "primary_chromaticity_x", &h.PrimaryX[i], i)
		c.U(16, "primary_chromaticity_y", &h.PrimaryY[i], i)
	}
	c.U(16, "white_point_chromaticity_x", &h.WhitePointX)
	c.U(16, "white_point_chromaticity_y", &h.WhitePointY)
	c.U(32, "max_mastering_luminance", &h.MaxLuminance)
	c.U(32, "min_mastering_luminance", &h.MinLuminance)
}

// RawLightLevel contains the largest brightness of the pixels and of the frames.
type RawLightLevel struct{ MaxCLL, MaxFALL int }

func (h *RawLightLevel) code(c *cbs.Coder, _ int) {
	c.Heading("CLL Metadata")
	c.U(16, "max_cll", &h.MaxCLL)
	c.U(16, "max_fall", &h.MaxFALL)
}

// RawFillerPayload contains bytes without a function.
type RawFillerPayload struct{ Size int }

func (h *RawFillerPayload) code(c *cbs.Coder, size int) {
	c.Heading("Filler Metadata")
	if c.Reading() {
		h.Size = size
	}
	for range h.Size {
		c.Fixed(8, "ff_byte", fillerByte)
	}
}

// RawUserDefined contains data with a format that the UUID identifies.
type RawUserDefined struct {
	UUID [16]byte
	Data []byte
}

func (h *RawUserDefined) code(c *cbs.Coder, size int) {
	c.Heading("User-Defined Metadata")
	if c.Reading() && size < len(h.UUID) {
		c.Fail("the metadata have no UUID")
	}
	c.Bytes("uuid", h.UUID[:], 0)
	codeBytes(c, "user_defined_data_payload", &h.Data, size-len(h.UUID))
}

// RawUndefined contains metadata with an unknown type.
type RawUndefined struct{ Data []byte }

func (h *RawUndefined) code(c *cbs.Coder, size int) {
	c.Heading("Undefined Metadata")
	codeBytes(c, "undefined_metadata_payload_byte", &h.Data, size)
}
