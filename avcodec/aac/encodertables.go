// Tables of the AAC encoder
// Copyright (c) 2015 Rostislav Pehlivanov ( atomnuker gmail com )
// Copyright (C) 2008 Konstantin Shishkov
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

// Ported to Go from libavcodec/aacenctab.c, libavcodec/aacenctab.h and libavcodec/aacenc.c in FFmpeg 9.1.

package aac

import "github.com/avsuite-go/ffmpeg/avutil"

// channelPlan describes how the encoder divides the channels of a layout into elements.
type channelPlan struct {
	number   int              // The number of the channel configuration. It is 0 if a program describes the channels.
	elements []elementType    // The elements in the order of the stream.
	order    []uint8          // The position in the layout of each channel in the stream.
	program  [4][]programPart // The elements in the front, on the sides, in the back, and for low frequencies.
}

// programPart is an element in the description of a program.
type programPart struct {
	isPair bool
	id     uint8
	height uint8 // 0 for the usual height, 1 for the top or 2 for the bottom.
}

// These are the first and the last channel at the top.
const (
	topFrontLeft avutil.Channel = 12
	topBackRight avutil.Channel = 17
)

// hasHeights reports whether a layout has channels at the top, so that a program must describe the heights.
//
// Parameters:
//   - layout: the layout.
func hasHeights(layout avutil.ChannelLayout) bool {
	for _, c := range layout.List() {
		if c >= topFrontLeft && c <= topBackRight {
			return true
		}
	}
	return false
}

// usualPlans contains the layouts that have a number in the stream.
var usualPlans = map[string]channelPlan{
	"mono":        {number: 1, elements: []elementType{singleElement}, order: []uint8{0}},
	"stereo":      {number: 2, elements: []elementType{pairElement}, order: []uint8{0, 1}},
	"3.0":         {number: 3, elements: []elementType{singleElement, pairElement}, order: []uint8{2, 0, 1}},
	"4.0":         {number: 4, elements: []elementType{singleElement, pairElement, singleElement}, order: []uint8{2, 0, 1, 3}},
	"5.0":         {number: 5, elements: []elementType{singleElement, pairElement, pairElement}, order: []uint8{2, 0, 1, 3, 4}},
	"5.1":         {number: 6, elements: []elementType{singleElement, pairElement, pairElement, lowElement}, order: []uint8{2, 0, 1, 4, 5, 3}},
	"7.1(wide)":   {number: 7, elements: []elementType{singleElement, pairElement, pairElement, pairElement, lowElement}, order: []uint8{2, 6, 7, 0, 1, 4, 5, 3}},
	"6.1(back)":   {number: 11, elements: []elementType{singleElement, pairElement, pairElement, singleElement, lowElement}, order: []uint8{2, 0, 1, 4, 5, 6, 3}},
	"7.1":         {number: 12, elements: []elementType{singleElement, pairElement, pairElement, pairElement, lowElement}, order: []uint8{2, 0, 1, 6, 7, 4, 5, 3}},
	"5.1.2(back)": {number: 14, elements: []elementType{singleElement, pairElement, pairElement, lowElement, pairElement}, order: []uint8{2, 0, 1, 4, 5, 3, 6, 7}},
}

// programPlans contains the layouts that a program can describe. The keys are the names from [avutil.ChannelLayout.String].
var programPlans = map[string]channelPlan{
	"mono": {
		0, []elementType{singleElement},
		[]uint8{0},
		[4][]programPart{{{false, 0, 0}}},
	},
	"stereo": {
		0, []elementType{pairElement},
		[]uint8{0, 1},
		[4][]programPart{{{true, 0, 0}}},
	},
	"2.1": {
		0, []elementType{pairElement, lowElement},
		[]uint8{0, 1, 2},
		[4][]programPart{{{true, 0, 0}}, nil, nil, {{false, 0, 0}}},
	},
	"3.0(back)": {
		0, []elementType{pairElement, singleElement},
		[]uint8{0, 1, 2},
		[4][]programPart{{{true, 0, 0}}, nil, {{false, 0, 0}}},
	},
	"3.0": {
		0, []elementType{singleElement, pairElement},
		[]uint8{2, 0, 1},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}},
	},
	"3.1": {
		0, []elementType{singleElement, pairElement, lowElement},
		[]uint8{2, 0, 1, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, nil, {{false, 0, 0}}},
	},
	"4.0": {
		0, []elementType{singleElement, pairElement, singleElement},
		[]uint8{2, 0, 1, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{false, 1, 0}}},
	},
	"4.1": {
		0, []elementType{singleElement, pairElement, singleElement, lowElement},
		[]uint8{2, 0, 1, 4, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{false, 1, 0}}, {{false, 0, 0}}},
	},
	"quad(side)": {
		0, []elementType{pairElement, pairElement},
		[]uint8{0, 1, 2, 3},
		[4][]programPart{{{true, 0, 0}}, nil, {{true, 1, 0}}},
	},
	"quad": {
		0, []elementType{pairElement, pairElement},
		[]uint8{0, 1, 2, 3},
		[4][]programPart{{{true, 0, 0}}, nil, {{true, 1, 0}}},
	},
	"5.0(side)": {
		0, []elementType{singleElement, pairElement, pairElement},
		[]uint8{2, 0, 1, 3, 4},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}}},
	},
	"5.1(side)": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement},
		[]uint8{2, 0, 1, 4, 5, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}}, {{false, 0, 0}}},
	},
	"5.0": {
		0, []elementType{singleElement, pairElement, pairElement},
		[]uint8{2, 0, 1, 3, 4},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}}},
	},
	"5.1": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement},
		[]uint8{2, 0, 1, 4, 5, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}}, {{false, 0, 0}}},
	},
	"6.0": {
		0, []elementType{singleElement, pairElement, pairElement, singleElement},
		[]uint8{2, 0, 1, 4, 5, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}, {false, 1, 0}}},
	},
	"6.0(front)": {
		0, []elementType{pairElement, pairElement, pairElement},
		[]uint8{2, 3, 0, 1, 4, 5},
		[4][]programPart{{{true, 0, 0}, {true, 1, 0}}, nil, {{true, 2, 0}}},
	},
	"hexagonal": {
		0, []elementType{singleElement, pairElement, pairElement, singleElement},
		[]uint8{2, 0, 1, 3, 4, 5},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}, {false, 1, 0}}},
	},
	"6.1": {
		0, []elementType{singleElement, pairElement, pairElement, singleElement, lowElement},
		[]uint8{2, 0, 1, 5, 6, 4, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}, {false, 1, 0}}, {{false, 0, 0}}},
	},
	"6.1(back)": {
		0, []elementType{singleElement, pairElement, pairElement, singleElement, lowElement},
		[]uint8{2, 0, 1, 4, 5, 6, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}, {false, 1, 0}}, {{false, 0, 0}}},
	},
	"6.1(front)": {
		0, []elementType{pairElement, pairElement, pairElement, lowElement},
		[]uint8{3, 4, 0, 1, 5, 6, 2},
		[4][]programPart{{{true, 0, 0}, {true, 1, 0}}, nil, {{true, 2, 0}}, {{false, 0, 0}}},
	},
	"7.0": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement},
		[]uint8{2, 0, 1, 3, 4, 5, 6},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 2, 0}, {true, 1, 0}}},
	},
	"7.0(front)": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement},
		[]uint8{2, 3, 4, 0, 1, 5, 6},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 1, 0}}, nil, {{true, 2, 0}}},
	},
	"7.1": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, lowElement},
		[]uint8{2, 0, 1, 4, 5, 6, 7, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 2, 0}, {true, 1, 0}}, {{false, 0, 0}}},
	},
	"7.1(wide-side)": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, lowElement},
		[]uint8{2, 4, 5, 0, 1, 6, 7, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 1, 0}}, nil, {{true, 2, 0}}, {{false, 0, 0}}},
	},
	"7.1(wide)": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, lowElement},
		[]uint8{2, 6, 7, 0, 1, 4, 5, 3},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 1, 0}}, nil, {{true, 2, 0}}, {{false, 0, 0}}},
	},
	"octagonal": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, singleElement},
		[]uint8{2, 0, 1, 6, 7, 3, 4, 5},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}}, nil, {{true, 1, 0}, {true, 2, 0}, {false, 1, 0}}},
	},
	"5.1.2": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 3, 6, 7},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 2, 1}}, nil, {{true, 1, 0}}, {{false, 0, 0}}},
	},
	"5.1.2(back)": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 3, 6, 7},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 2, 1}}, nil, {{true, 1, 0}}, {{false, 0, 0}}},
	},
	"5.1.4": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement, pairElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 3, 6, 7, 8, 9},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 2, 1}}, nil, {{true, 1, 0}, {true, 3, 1}}, {{false, 0, 0}}},
	},
	"10 channels (FL+FR+FC+LFE+BL+BR+TFL+TFR+TBL+TBR)": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement, pairElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 3, 6, 7, 8, 9},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 2, 1}}, nil, {{true, 1, 0}, {true, 3, 1}}, {{false, 0, 0}}},
	},
	"11 channels (FL+FR+FC+LFE+SL+SR+TFL+TFR+TBL+TBR+BFC)": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement, pairElement, pairElement, singleElement},
		[]uint8{2, 0, 1, 4, 5, 3, 6, 7, 8, 9, 10},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 2, 1}, {false, 1, 2}}, nil, {{true, 1, 0}, {true, 3, 1}}, {{false, 0, 0}}},
	},
	"5.1.6": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement, singleElement, pairElement, singleElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 3, 8, 7, 9, 6, 10, 11},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {false, 1, 1}, {true, 2, 1}}, {{false, 2, 1}}, {{true, 1, 0}, {true, 3, 1}}, {{false, 0, 0}}},
	},
	"12 channels (FL+FR+FC+LFE+BL+BR+TC+TFL+TFC+TFR+TBL+TBR)": {
		0, []elementType{singleElement, pairElement, pairElement, lowElement, singleElement, pairElement, singleElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 3, 8, 7, 9, 6, 10, 11},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {false, 1, 1}, {true, 2, 1}}, {{false, 2, 1}}, {{true, 1, 0}, {true, 3, 1}}, {{false, 0, 0}}},
	},
	"7.1.2": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, lowElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 6, 7, 3, 8, 9},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 3, 1}}, nil, {{true, 2, 0}, {true, 1, 0}}, {{false, 0, 0}}},
	},
	"7.2.3": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, lowElement, lowElement, pairElement, singleElement},
		[]uint8{2, 0, 1, 4, 5, 6, 7, 3, 11, 8, 9, 10},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 3, 1}}, nil, {{true, 2, 0}, {true, 1, 0}, {false, 1, 1}}, {{false, 0, 0}, {false, 1, 0}}},
	},
	"7.1.4": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, lowElement, pairElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 6, 7, 3, 8, 9, 10, 11},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 3, 1}}, nil, {{true, 2, 0}, {true, 1, 0}, {true, 4, 1}}, {{false, 0, 0}}},
	},
	"7.1.6": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, lowElement, singleElement, pairElement, singleElement, pairElement},
		[]uint8{2, 0, 1, 4, 5, 6, 7, 3, 10, 9, 11, 8, 12, 13},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {false, 1, 1}, {true, 3, 1}}, {{false, 2, 1}}, {{true, 2, 0}, {true, 1, 0}, {true, 4, 1}}, {{false, 0, 0}}},
	},
	"9.1.4": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, pairElement, lowElement, pairElement, pairElement},
		[]uint8{2, 6, 7, 0, 1, 8, 9, 4, 5, 3, 10, 11, 12, 13},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 1, 0}, {true, 4, 1}}, nil, {{true, 2, 0}, {true, 3, 0}, {true, 5, 1}}, {{false, 0, 0}}},
	},
	"9.1.6": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, pairElement, lowElement, pairElement, pairElement, pairElement},
		[]uint8{2, 6, 7, 0, 1, 8, 9, 4, 5, 3, 10, 11, 14, 15, 12, 13},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 1, 0}, {true, 4, 1}}, {{true, 5, 1}}, {{true, 2, 0}, {true, 3, 0}, {true, 6, 1}}, {{false, 0, 0}}},
	},
	"ambisonic 1": {
		0, []elementType{pairElement, pairElement},
		[]uint8{0, 1, 2, 3},
		[4][]programPart{{{true, 0, 0}}, nil, {{true, 1, 0}}},
	},
	"ambisonic 2": {
		0, []elementType{singleElement, pairElement, pairElement, pairElement, pairElement},
		[]uint8{2, 5, 6, 0, 1, 7, 8, 3, 4},
		[4][]programPart{{{false, 0, 0}, {true, 0, 0}, {true, 1, 0}}, nil, {{true, 2, 0}, {true, 3, 0}}},
	},
	"ambisonic 3": {
		0, []elementType{pairElement, pairElement, pairElement, pairElement, pairElement, pairElement, pairElement, pairElement},
		[]uint8{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
		[4][]programPart{{{true, 0, 0}, {true, 1, 0}, {true, 2, 0}, {true, 3, 0}}, nil, {{true, 4, 0}, {true, 5, 0}, {true, 6, 0}, {true, 7, 0}}},
	},
}

// shapedFrom contains the first band that the temporal noise shaping changes, for each sample rate.
var (
	shapedFromLong  = [rateCount]uint8{12, 13, 15, 16, 17, 20, 25, 26, 24, 28, 30, 31, 31}
	shapedFromShort = [rateCount]uint8{2, 2, 2, 3, 3, 4, 6, 6, 8, 10, 10, 12, 12}
)
