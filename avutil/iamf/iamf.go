// Immersive Audio Model and Formats
// Copyright (c) 2023 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavutil/iamf.c and libavutil/iamf.h in FFmpeg 9.1.

// Package iamf describes sound of the format IAMF (Immersive Audio Model and Formats). Such sound consists of audio elements,
// which are groups of streams. A mix presentation tells how to combine the elements.
package iamf

import (
	"bytes"
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// ParameterKind is the purpose of a [Parameter].
type ParameterKind uint32

// These are the purposes.
const (
	ParameterMixGain   ParameterKind = iota // The blocks contain [MixGain].
	ParameterDemixing                       // The blocks contain [Demixing].
	ParameterReconGain                      // The blocks contain [ReconGain].
)

// Parameter describes values that change with time. It is also the contents of the side data of packets.
type Parameter struct {
	Kind             ParameterKind
	ID               uint32 // The number of the parameter in the file.
	Rate             uint32 // The number of time units in one second.
	Duration         uint32 // The duration of all blocks, or zero if only the packets have this information.
	ConstantDuration uint32 // The duration of each block except the last one, or zero if the durations are different.
	Blocks           []Block
}

// Block contains the values of a [Parameter] for a part of its time.
type Block struct {
	Duration uint32
	Values   Values
}

// Values are the contents of a [Block]. These types implement it: [MixGain], [Demixing] and [ReconGain].
type Values interface {
	// cSize returns the number of bytes of the structure in FFmpeg.
	cSize() int
}

// Animation tells how a gain changes during a block.
type Animation uint32

// These are the types of [Animation].
const (
	AnimationStep   Animation = iota // The gain is constant.
	AnimationLinear                  // The gain changes on a straight line from the start to the end.
	AnimationBezier                  // The gain changes on a curve with one control point.
)

// MixGain is the gain of sound in a mix, in decibels.
type MixGain struct {
	Animation   Animation
	Start, End  avutil.Rational
	Control     avutil.Rational // The gain at the control point.
	ControlTime avutil.Rational // The relative time of the control point, from 0 to 1.
}

// Demixing selects the matrix with which a decoder calculates the channels that the file does not contain.
type Demixing struct{ Mode uint32 }

// ReconGain contains the gains that correct the errors of the coder. The indexes are the number of the layer and the number
// of the channel. The order of the channels is FL, C, FR, SL, SR, TFL, TFR, BL, BR, TBL, TBR, LFE.
type ReconGain [6][12]uint8

func (*MixGain) cSize() int   { return 48 }
func (*Demixing) cSize() int  { return 16 }
func (*ReconGain) cSize() int { return 88 }

// newValues returns empty values for a parameter.
//
// Parameters:
//   - kind: the purpose of the parameter.
//
// The result is nil if the purpose is not known.
func newValues(kind ParameterKind) Values {
	switch kind {
	case ParameterMixGain:
		return &MixGain{Start: zero, End: zero, Control: zero, ControlTime: zero}
	case ParameterDemixing:
		return &Demixing{}
	case ParameterReconGain:
		return &ReconGain{}
	}
	return nil
}

// zero is the usual value of the gains.
var zero = avutil.Rational{Num: 0, Den: 1}

// NewParameter returns a parameter with blocks that have the usual values.
//
// Parameters:
//   - kind: the purpose of the parameter.
//   - blocks: the number of the blocks.
func NewParameter(kind ParameterKind, blocks int) *Parameter {
	p := &Parameter{Kind: kind, Blocks: make([]Block, blocks)}
	for i := range p.Blocks {
		p.Blocks[i] = Block{Duration: 1, Values: newValues(kind)}
	}
	return p
}

// These are the sizes in the C structure of a parameter. The first field of each structure is a pointer, which is zero here.
const (
	parameterSize = 48
	pointerSize   = 8
)

// Pack returns the side data for a packet. The bytes are the same as in FFmpeg, except for the pointers.
func (p *Parameter) Pack() []byte {
	size := newValues(p.Kind).cSize()
	order := binary.LittleEndian
	b := make([]byte, pointerSize, parameterSize+size*len(p.Blocks))
	b = order.AppendUint64(b, parameterSize)
	b = order.AppendUint64(b, uint64(size))
	for _, v := range []uint32{uint32(len(p.Blocks)), uint32(p.Kind), p.ID, p.Rate, p.Duration, p.ConstantDuration} {
		b = order.AppendUint32(b, v)
	}
	for _, block := range p.Blocks {
		start := len(b)
		b = order.AppendUint32(append(b, make([]byte, pointerSize)...), block.Duration)
		switch v := block.Values.(type) {
		case *MixGain:
			b = order.AppendUint32(b, uint32(v.Animation))
			for _, r := range []avutil.Rational{v.Start, v.End, v.Control, v.ControlTime} {
				b = order.AppendUint32(order.AppendUint32(b, uint32(r.Num)), uint32(r.Den))
			}
		case *Demixing:
			b = order.AppendUint32(b, v.Mode)
		case *ReconGain:
			for _, layer := range v {
				b = append(b, layer[:]...)
			}
		}
		b = append(b, make([]byte, start+size-len(b))...)
	}
	return b
}

// Unpack reads the side data of a packet. The second result is false if the data is not correct.
//
// Parameters:
//   - data: the side data.
func Unpack(data []byte) (*Parameter, bool) {
	if len(data) < parameterSize {
		return nil, false
	}
	var header [6]uint32
	r := bytes.NewReader(data[parameterSize-4*len(header):])
	read := func(v any) { binary.Read(r, binary.LittleEndian, v) } // The function examines the size before the first read.
	read(&header)
	kind, blocks := ParameterKind(header[1]), int64(header[0])
	if values := newValues(kind); values == nil || int64(len(data)-parameterSize) < blocks*int64(values.cSize()) {
		return nil, false
	}
	p := NewParameter(kind, int(blocks))
	p.ID, p.Rate, p.Duration, p.ConstantDuration = header[2], header[3], header[4], header[5]
	for i := range p.Blocks {
		block := &p.Blocks[i]
		r.Reset(data[parameterSize+i*block.Values.cSize()+pointerSize:])
		read(&block.Duration)
		switch v := block.Values.(type) {
		case *MixGain:
			read(&v.Animation)
			for _, number := range []*avutil.Rational{&v.Start, &v.End, &v.Control, &v.ControlTime} {
				var fraction [2]int32
				read(&fraction)
				*number = avutil.Rational{Num: int(fraction[0]), Den: int(fraction[1])}
			}
		case *Demixing, *ReconGain:
			read(v)
		}
	}
	return p, true
}

// ElementKind is the type of an [AudioElement].
type ElementKind int

// These are the types.
const (
	ElementChannels ElementKind = iota // The element contains the sound for loudspeakers.
	ElementScene                       // The element contains a sound field (Ambisonics).
)

// AudioElement tells how a group of streams makes sound with many channels.
type AudioElement struct {
	Kind          ElementKind
	Layers        []*Layer // Each layer adds channels to the layers before it. A sound field has one layer.
	Demixing      *Parameter
	ReconGain     *Parameter
	DefaultWeight uint32 // The start value for the calculation of the channels that the file does not contain.
}

// GroupName returns the name of this type of group.
func (*AudioElement) GroupName() string { return "IAMF Audio Element" }

// AmbisonicsMode tells how the streams give the components of a sound field.
type AmbisonicsMode int

// These are the methods.
const (
	AmbisonicsMono       AmbisonicsMode = iota // Each stream is one component.
	AmbisonicsProjection                       // A decoder must multiply the streams by a matrix.
)

// GainChannels is a set of the channels to which the output gain of a [Layer] applies.
type GainChannels int

// These are the channels.
const (
	GainTFR GainChannels = 1 << iota
	GainTFL
	GainBR
	GainBL
	GainFR
	GainFL
)

// Layer describes the channels of an [AudioElement] or of its first layers.
type Layer struct {
	Layout         avutil.ChannelLayout
	ReconGain      bool // The parameter [ReconGain] has values for this layer.
	GainChannels   GainChannels
	OutputGain     avutil.Rational
	AmbisonicsMode AmbisonicsMode
	// Matrix gives the components of the sound field for [AmbisonicsProjection]. It has one column for each component.
	Matrix []avutil.Rational
}

// NewLayer returns a layer with the usual values.
func NewLayer() *Layer { return &Layer{OutputGain: zero} }

// MixPresentation tells how to combine audio elements.
type MixPresentation struct {
	Submixes    []*Submix
	Annotations avutil.Dict // The keys are languages, and the values are descriptions in these languages.
}

// GroupName returns the name of this type of group.
func (*MixPresentation) GroupName() string { return "IAMF Mix Presentation" }

// Submix is one sum of audio elements in a [MixPresentation].
type Submix struct {
	Elements    []*SubmixElement
	Layouts     []*SubmixLayout
	Output      *Parameter // The gain of the sum.
	DefaultGain avutil.Rational
}

// NewSubmix returns a submix with the usual values.
func NewSubmix() *Submix { return &Submix{DefaultGain: zero} }

// HeadphonesMode tells how to show an audio element with headphones.
type HeadphonesMode int

// These are the methods.
const (
	HeadphonesStereo   HeadphonesMode = iota // As stereo loudspeakers.
	HeadphonesBinaural                       // With a binaural renderer.
)

// SubmixElement is one audio element in a [Submix].
type SubmixElement struct {
	Element     uint32     // The number of the audio element in the file.
	Gain        *Parameter // The gain of the element.
	DefaultGain avutil.Rational
	Headphones  HeadphonesMode
	Annotations avutil.Dict // It has the same keys as the presentation.
}

// NewSubmixElement returns an element with the usual values.
//
// Parameters:
//   - element: the number of the audio element.
func NewSubmixElement(element uint32) *SubmixElement {
	return &SubmixElement{Element: element, DefaultGain: zero}
}

// LayoutKind is the type of a [SubmixLayout].
type LayoutKind int

// These are the types.
const (
	LayoutLoudspeakers LayoutKind = 2
	LayoutBinaural     LayoutKind = 3
)

// SubmixLayout gives the loudness of a [Submix] on a system of loudspeakers.
type SubmixLayout struct {
	Kind               LayoutKind
	System             avutil.ChannelLayout
	IntegratedLoudness avutil.Rational
	DigitalPeak        avutil.Rational
	TruePeak           avutil.Rational
	DialogueLoudness   avutil.Rational
	AlbumLoudness      avutil.Rational
}

// NewSubmixLayout returns a layout with the usual values.
func NewSubmixLayout() *SubmixLayout {
	return &SubmixLayout{
		Kind: LayoutLoudspeakers, IntegratedLoudness: zero, DigitalPeak: zero, TruePeak: zero, DialogueLoudness: zero, AlbumLoudness: zero,
	}
}
