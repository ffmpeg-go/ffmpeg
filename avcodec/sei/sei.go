// Messages that H.264 and H.265 have in common
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2013 Vittorio Giovara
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

// Ported to Go from libavcodec/h2645_sei.c, itut35.c and atsc_a53.c in FFmpeg 9.1.

// Package sei reads the supplemental enhancement information that is the same in H.264 and in later standards.
package sei

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of the messages.
const (
	typeRegistered     = 4 // Data of an organization that has a number.
	typeUnregistered   = 5
	typePacking        = 45
	typeOrientation    = 47
	typeMastering      = 137
	typeContentLight   = 144
	typeTransfer       = 147
	typeAmbientViewing = 148
)

// identifierSize is the number of bytes that identify the sender of an unregistered message.
const identifierSize = 16

// arrangement tells how a frame contains two views.
type arrangement uint8

const (
	arrangementCheckerboard arrangement = iota
	arrangementColumns
	arrangementRows
	arrangementSideBySide
	arrangementTopBottom
	arrangementTemporal
	arrangementNone
)

// packing is a message about the two views in a frame.
type packing struct {
	present        bool // The message is for the current picture.
	known, cancels bool // The stream had such a message, and the last one ends the arrangement.
	arrangement    arrangement
	quincunx       bool
	interpretation uint8 // 1 if the left view is the first one, and 2 if it is the second one.
	isFirst        bool  // The current picture is the first view.
}

// Messages contains the information from the messages for one picture. Some of it stays valid for later pictures.
type Messages struct {
	// H264 selects the values that only H.264 permits.
	H264 bool

	packing     packing
	transfer    avutil.ColorTransfer // A replacement for the function of the parameter set, or zero.
	orientation *avcodec.DisplayMatrix
	captions    []byte
	userData    []string
	format      *uint8
	enhancement []byte
	ambient     *avcodec.AmbientViewing
	mastering   *avcodec.MasteringDisplay
	light       *avcodec.ContentLight

	// These messages are newer than the start of the current sequence.
	newMastering, newLight bool
}

// Reset removes the information that is only for one picture.
func (m *Messages) Reset() {
	last := m.packing
	last.present = false
	*m = Messages{H264: m.H264, packing: last, transfer: m.transfer}
}

// StartSequence removes the information that is not valid after the start of a new sequence. HEVC decoders call it in place of
// [Messages.Reset].
func (m *Messages) StartSequence() {
	if !m.newMastering {
		m.mastering = nil
	}
	if !m.newLight {
		m.light = nil
	}
	m.newMastering, m.newLight = false, false
}

// Transfer returns the function from light to values that replaces the one of the parameter set. If there is none, the
// result is the function of the parameter set.
//
// Parameters:
//   - own: the function of the parameter set.
func (m *Messages) Transfer(own avutil.ColorTransfer) avutil.ColorTransfer {
	if m.transfer != avutil.TransferUnspecified {
		return m.transfer
	}
	return own
}

// Add reads one message. It ignores damaged messages and unknown types.
//
// Parameters:
//   - kind: the type.
//   - data: the contents.
func (m *Messages) Add(kind int, data []byte) {
	be := binary.BigEndian
	r := bitio.NewReader(data)
	switch kind {
	case typeRegistered:
		m.AddRegistered(data)
	case typeUnregistered:
		if len(data) >= identifierSize {
			m.userData = append(m.userData, string(data))
		}
	case typePacking:
		m.packing.read(&r)
	case typeOrientation:
		m.orientation = readOrientation(&r)
	case typeMastering:
		if len(data) >= 24 {
			m.mastering, m.newMastering = readMastering(data), true
		}
	case typeContentLight:
		if len(data) >= 4 {
			m.light = &avcodec.ContentLight{Max: uint32(be.Uint16(data)), MaxAverage: uint32(be.Uint16(data[2:]))}
			m.newLight = true
		}
	case typeTransfer:
		if len(data) >= 1 {
			m.transfer = avutil.KnownColor[avutil.ColorTransfer](int(data[0]))
		}
	case typeAmbientViewing:
		const most = 50000
		if len(data) < 8 {
			return
		}
		light, x, y := be.Uint32(data), be.Uint16(data[4:]), be.Uint16(data[6:])
		if light != 0 && x <= most && y <= most {
			m.ambient = &avcodec.AmbientViewing{
				Illuminance: avcodec.SideRational{Num: int32(light), Den: 10000},
				X:           avcodec.SideRational{Num: int32(x), Den: most}, Y: avcodec.SideRational{Num: int32(y), Den: most},
			}
		}
	}
}

// AddRegistered reads a message of an organization. ITU-T T.35 gives the numbers of the countries and of the organizations.
//
// Parameters:
//   - data: the contents.
func (m *Messages) AddRegistered(data []byte) {
	const (
		captions    = "\xB5\x00\x31GA94" // ATSC, with closed captions.
		format      = "\xB5\x00\x31DTG1" // ATSC, with the active format.
		enhancement = "\x00\x50"         // V-Nova, after two bytes for the country.
	)
	has := func(prefix string) bool { return len(data) > len(prefix) && string(data[:len(prefix)]) == prefix }
	switch {
	case has(captions):
		m.addCaptions(data[len(captions):])
	case has(format):
		if rest := data[len(format):]; len(rest) >= 2 && rest[0]&0x40 != 0 {
			value := rest[1] & 0xF
			m.format = &value
		}
	case len(data) > 4 && data[0] == 0xB4 && string(data[2:4]) == enhancement:
		m.enhancement = data[4:]
	}
}

// addCaptions adds closed captions. The two fields of a frame can have them in different messages.
//
// Parameters:
//   - data: the contents after the identifiers.
func (m *Messages) addCaptions(data []byte) {
	const isCaptions, hasCaptions = 3, 0x40
	if len(data) < 3 || data[0] != isCaptions || data[1]&hasCaptions == 0 {
		return
	}
	if size := 3 * int(data[1]&0x1F); size < len(data)-3 {
		m.captions = append(m.captions, data[3:][:size]...)
	}
}

// read reads the message about the two views in a frame.
//
// Parameters:
//   - r: the message.
func (p *packing) read(r *bitio.Reader) {
	r.UE() // The number of the arrangement.
	p.known, p.cancels = true, r.Flag()
	if p.present = !p.cancels; !p.present {
		return
	}
	p.arrangement, p.quincunx, p.interpretation = arrangement(r.Bits(7)), r.Flag(), uint8(r.Bits(6))
	r.Skip(3)
	p.isFirst = r.Flag()
}

// name returns the text for the metadata of a frame, or an empty text if the stream has no message about the views.
func (p *packing) name() string {
	if !p.known {
		return ""
	}
	names := map[arrangement][2]string{
		arrangementCheckerboard: {"checkerboard_lr", "checkerboard_rl"},
		arrangementColumns:      {"col_interleaved_lr", "col_interleaved_rl"},
		arrangementRows:         {"row_interleaved_lr", "row_interleaved_rl"},
		arrangementSideBySide:   {"left_right", "right_left"},
		arrangementTopBottom:    {"top_bottom", "bottom_top"},
		arrangementTemporal:     {"block_lr", "block_rl"},
	}
	order := 0
	if p.interpretation == 2 {
		order = 1
	}
	if name := names[p.arrangement][order]; name != "" && !p.cancels {
		return name
	}
	return "mono"
}

// stereo returns the information about the two views. The result is false if there is none.
//
// Parameters:
//   - h264: the stream is H.264.
func (p *packing) stereo(h264 bool) (s avcodec.Stereo3D, found bool) {
	first, last := arrangementSideBySide, arrangementTemporal
	if h264 {
		first, last = arrangementCheckerboard, arrangementNone
	}
	if !p.present || p.arrangement < first || p.arrangement > last || p.interpretation < 1 || p.interpretation > 2 {
		return s, false
	}
	kind := [...]avcodec.StereoType{
		avcodec.StereoCheckerboard, avcodec.StereoColumns, avcodec.StereoLines, avcodec.StereoSideBySide,
		avcodec.StereoTopBottom, avcodec.StereoFrameSequence, avcodec.Stereo2D,
	}[p.arrangement]
	if kind == avcodec.StereoSideBySide && p.quincunx {
		kind = avcodec.StereoSideBySideQuincunx
	}
	s = avcodec.NewStereo3D(kind)
	if p.interpretation == 2 {
		s.Flags = 1
	}
	if p.arrangement == arrangementTemporal {
		if s.View = avcodec.ViewRight; p.isFirst {
			s.View = avcodec.ViewLeft
		}
	}
	return s, true
}

// readOrientation reads the message about the rotation of the picture. The result is nil if a device must not change it.
//
// Parameters:
//   - r: the message.
func readOrientation(r *bitio.Reader) *avcodec.DisplayMatrix {
	if r.Flag() {
		return nil // The message ends the last rotation.
	}
	horizontal, vertical, turn := r.Flag(), r.Flag(), r.Bits(16)
	if turn == 0 && !horizontal && !vertical {
		return nil
	}
	angle := -float64(turn*360) / (1 << 16)
	// The standard inverts the picture before the rotation, but the matrix does this after it. Thus each inversion changes
	// the direction of the rotation.
	if horizontal != vertical {
		angle = -angle
	}
	matrix := avcodec.NewRotation(angle)
	matrix.Flip(horizontal, vertical)
	return &matrix
}

// readMastering reads the properties of the display on which the maker of the stream examined the colors.
//
// Parameters:
//   - data: the message.
func readMastering(data []byte) *avcodec.MasteringDisplay {
	const chromaUnit, lightUnit = 50000, 10000
	be := binary.BigEndian
	d := avcodec.NewMasteringDisplay()
	correct := true
	point := func(at int) (p [2]avcodec.SideRational) {
		for i, most := range [2]uint16{37000, 42000} {
			value := be.Uint16(data[at+2*i:])
			correct = correct && value >= 5 && value <= most
			p[i] = avcodec.SideRational{Num: int32(value), Den: chromaUnit}
		}
		return p
	}
	for i, from := range [3]int{2, 0, 1} { // The message has the order green, blue and red.
		d.Primaries[i] = point(4 * from)
	}
	d.WhitePoint = point(12)
	if correct {
		d.HasPrimaries = 1
	}
	most, least := be.Uint32(data[16:]), be.Uint32(data[20:])
	d.MaxLuminance = avcodec.SideRational{Num: int32(most), Den: lightUnit}
	d.MinLuminance = avcodec.SideRational{Num: int32(least), Den: lightUnit}
	if most >= 5*lightUnit && most <= 10000*lightUnit && least <= 5*lightUnit && least < most {
		d.HasLuminance = 1
	}
	return &d
}

// Attach adds the information to a frame.
//
// Parameters:
//   - f: the frame.
func (m *Messages) Attach(f *avutil.Frame) {
	add := func(data avutil.FrameData) { f.SideData = append(f.SideData, data) }
	if stereo, found := m.packing.stereo(m.H264); found {
		add(avcodec.FrameStereo3D{Stereo3D: stereo})
	}
	if m.orientation != nil {
		add(avcodec.FrameDisplayMatrix{DisplayMatrix: *m.orientation})
	}
	if len(m.captions) > 0 {
		add(avcodec.FrameCaptions{Data: string(m.captions)})
	}
	f.SideData = m.AttachGlobal(f.SideData)
	if m.format != nil {
		add(avcodec.FrameActiveFormat{Format: *m.format})
	}
	if m.enhancement != nil {
		add(avcodec.FrameEnhancement{Data: string(m.enhancement)})
	}
	// The subsequent field of the same frame must not add these messages again.
	m.captions, m.format, m.enhancement = nil, nil, nil
}

// AttachGlobal adds the information that can also be valid for all frames, if it comes from the extradata of the stream.
//
// Parameters:
//   - list: the information about a frame or about all frames. The result is the new list.
func (m *Messages) AttachGlobal(list avutil.FrameDataList) avutil.FrameDataList {
	for _, data := range m.userData {
		list = append(list, avcodec.FrameUserData{Data: data})
	}
	m.userData = nil
	if m.ambient != nil {
		list = avutil.SetFrameData(list, avcodec.FrameAmbientViewing{AmbientViewing: *m.ambient})
	}
	if m.mastering != nil {
		list = avutil.SetFrameData(list, avcodec.FrameMasteringDisplay{MasteringDisplay: *m.mastering})
	}
	if m.light != nil {
		list = avutil.SetFrameData(list, avcodec.FrameContentLight{ContentLight: *m.light})
	}
	return list
}

// StereoMode returns the value for the metadata "stereo_mode" of a frame, or an empty text.
func (m *Messages) StereoMode() string { return m.packing.name() }
