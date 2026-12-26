// Channel layouts in MP4 and QuickTime files
// Copyright (c) 2011 Justin Ruggles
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

// Ported to Go from libavformat/mov_chan.c in FFmpeg 9.1.

package isom

import (
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// numberedLayout connects the number of a layout with its channels.
type numberedLayout struct {
	number   uint32
	channels []avutil.Channel
}

// parseLayouts reads a table of layouts. Each line has a number and the names of the channels.
//
// Parameters:
//   - table: the text. The function panics if the text is not correct, because only this file contains such tables.
func parseLayouts(table string) (layouts []numberedLayout) {
	for line := range strings.Lines(strings.TrimSpace(table)) {
		number, channels, _ := strings.Cut(strings.TrimSpace(line), " ")
		n, err := strconv.ParseUint(number, 10, 16)
		if err != nil {
			panic(err)
		}
		layouts = append(layouts, numberedLayout{uint32(n), parseList(channels)})
	}
	return layouts
}

// parseList returns the channels for a list of names.
//
// Parameters:
//   - names: the names with a plus sign between them.
func parseList(names string) (channels []avutil.Channel) {
	for name := range strings.SplitSeq(names, "+") {
		layout, err := avutil.ParseLayout(name)
		if err != nil {
			panic(err)
		}
		channels = append(channels, layout.List()...)
	}
	return channels
}

// appleLayouts lists the layouts of Core Audio.
var appleLayouts = parseLayouts(`
100 FC
101 FL+FR
102 FL+FR
106 FL+FR
104 FL+FR
105 FL+FR
103 DL+DR
149 FC+LFE
113 FL+FR+FC
114 FC+FL+FR
150 FL+FC+FR
131 FL+FR+BC
133 FL+FR+LFE
107 AMBI0+AMBI3+AMBI1+AMBI2
108 FL+FR+BL+BR
115 FL+FR+FC+BC
116 FC+FL+FR+BC
151 FL+FC+FR+BC
132 FL+FR+SL+SR
134 FL+FR+LFE+BC
153 FL+FR+BC+LFE
136 FL+FR+FC+LFE
152 FL+FC+FR+LFE
168 FC+FL+FR+LFE
109 FL+FR+BL+BR+FC
117 FL+FR+FC+SL+SR
118 FL+FR+SL+SR+FC
119 FL+FC+FR+SL+SR
120 FC+FL+FR+SL+SR
135 FL+FR+LFE+SL+SR
138 FL+FR+SL+SR+LFE
137 FL+FR+FC+LFE+BC
154 FL+FC+FR+BC+LFE
169 FC+FL+FR+BC+LFE
110 FL+FR+BL+BR+FC+BC
172 FC+BC+FL+FR+BL+BR
121 FL+FR+FC+LFE+SL+SR
122 FL+FR+SL+SR+FC+LFE
123 FL+FC+FR+SL+SR+LFE
124 FC+FL+FR+SL+SR+LFE
139 FL+FR+SL+SR+FC+BC
141 FC+FL+FR+SL+SR+BC
155 FL+FC+FR+SL+SR+BC
170 FLC+FRC+FL+FR+SL+SR
171 FC+FL+FR+BL+BR+TC
125 FL+FR+FC+LFE+SL+SR+BC
142 FC+FL+FR+SL+SR+BC+LFE
157 FL+FC+FR+SL+SR+LFE+BC
182 FC+FL+FR+SL+SR+LFE+BC
140 FL+FR+SL+SR+FC+BL+BR
143 FC+FL+FR+SL+SR+BL+BR
156 FL+FC+FR+SL+SR+BL+BR
148 FL+FR+SL+SR+FC+FLC+FRC
176 FLC+FC+FRC+FL+FR+SL+SR
158 FL+FC+FR+SL+SR+LFE+TC
159 FL+FC+FR+SL+SR+LFE+TFC
173 FLC+FRC+FL+FR+SL+SR+LFE
174 FC+FL+FR+BL+BR+TC+LFE
175 FC+BC+FL+FR+BL+BR+LFE
111 FL+FR+BL+BR+FC+BC+SL+SR
144 FC+FL+FR+SL+SR+BL+BR+BC
112 FL+FR+BL+BR+TFL+TFR+TBL+TBR
126 FL+FR+FC+LFE+SL+SR+FLC+FRC
127 FC+FLC+FRC+FL+FR+SL+SR+LFE
129 FL+FR+SL+SR+FC+LFE+FLC+FRC
161 FL+FC+FR+SL+SR+LFE+FLC+FRC
177 FLC+FC+FRC+FL+FR+SL+SR+LFE
128 FL+FR+FC+LFE+SL+SR+BL+BR
160 FL+FC+FR+SL+SR+LFE+BL+BR
130 FL+FR+FC+LFE+SL+SR+DL+DR
162 FL+FC+FR+SL+SR+LFE+SDL+SDR
163 FL+FC+FR+SL+SR+LFE+WL+WR
164 FL+FC+FR+SL+SR+LFE+TFL+TFR
165 FL+FC+FR+SL+SR+LFE+BC+TC
166 FL+FC+FR+SL+SR+LFE+BC+TFC
167 FL+FC+FR+SL+SR+LFE+TC+TFC
178 FLC+FRC+FL+FR+SL+SR+BL+BR
179 FLC+FC+FRC+FL+FR+SL+BC+SR
180 FLC+FRC+FL+FR+SL+SR+BL+BR+LFE
181 FLC+FC+FRC+FL+FR+SL+BC+SR+LFE
145 FL+FR+FC+TFC+SDL+SDR+SL+SR+TFL+TFR+WL+WR+UNK+BC+LFE+LFE2
146 FL+FR+FC+TFC+SDL+SDR+SL+SR+TFL+TFR+WL+WR+UNK+BC+LFE+LFE2+FLC+FRC+UNK+UNK+UNK
`)

// standardLayouts lists the layouts of ISO/IEC 23001-8.
var standardLayouts = parseLayouts(`
1 FC
2 FL+FR
3 FC+FL+FR
4 FC+FL+FR+BC
5 FC+FL+FR+SL+SR
6 FC+FL+FR+SL+SR+LFE
7 FC+FLC+FRC+FL+FR+SL+SR+LFE
9 FL+FR+BC
10 FL+FR+SL+SR
11 FC+FL+FR+SL+SR+BC+LFE
12 FC+FL+FR+SL+SR+BL+BR+LFE
13 FC+FLC+FRC+FL+FR+SSL+SSR+BL+BR+BC+LFE+LFE2+TFC+TFL+TFR+TSL+TSR+TC+TBL+TBR+TBC+BFC+BFL+BFR
14 FC+FL+FR+SL+SR+LFE+TFL+TFR
`)

// speakers lists the positions of the loudspeakers in ISO/IEC 23001-8.
var speakers = parseList("FL+FR+FC+LFE+SL+SR+FLC+FRC+BL+BR+BC+SDL+SDR+SSL+SSR+WL+WR+TFL+TFR+TFC+TBL+TBR+TBC+TSL+TSR+TC+LFE2+" +
	"BFL+BFR+BFC+TTL+TTR")

// These are the numbers of the layouts that a file can use for a codec. The first number that agrees has priority.
var (
	aacLayouts  = []uint32{100, 101, 149, 114, 131, 133, 108, 116, 132, 153, 168, 120, 138, 169, 124, 141, 170, 142, 143, 173, 144, 127, 178}
	ac3Layouts  = []uint32{100, 101, 149, 150, 131, 133, 151, 132, 153, 152, 119, 138, 154, 123}
	alacLayouts = []uint32{100, 101, 114, 116, 120, 124, 142, 127}
	pcmLayouts  = []uint32{100, 101, 103, 113, 108, 117, 121, 125, 126, 128, 130}
)

// These are the numbers of the layouts that need more data. The last one tells that the layout is not known.
const (
	layoutDescribed = 0
	layoutBitmap    = 1 << 16
	layoutUnknown   = 0xFFFF0000
)

// label returns the number of a channel in Core Audio. It is zero if there is no number.
//
// Parameters:
//   - c: the channel.
func label(c avutil.Channel) uint32 {
	if c <= 17 {
		return uint32(c) + 1
	}
	for i, other := range otherLabels {
		if other == c {
			return uint32(firstOther + i)
		}
	}
	return 0
}

// otherLabels lists the channels with the numbers from firstOther.
var otherLabels = parseList("WL+WR+LFE2+DL+DR")

const firstOther = 35

// channelFor returns the channel with a number in Core Audio.
//
// Parameters:
//   - label: the number.
func channelFor(label uint32) avutil.Channel {
	switch {
	case label == 0:
		return avutil.ChannelUnused
	case label <= 18:
		return avutil.Channel(label - 1)
	case label >= firstOther && label < firstOther+uint32(len(otherLabels)):
		return otherLabels[label-firstOther]
	}
	return avutil.ChannelUnknown
}

// ReadChannels reads the contents of a chan box, but not the version and the flags. CAF files have the same structure.
//
// Parameters:
//   - r: the reader.
//   - size: the number of bytes.
//   - layout: the layout from the sample description. The result is this layout if the box gives no better one.
//   - strict: the function returns an error for a layout with too many channels.
//   - warn: the function gets messages about problems.
func ReadChannels(r *avformat.Reader, size int64, layout avutil.ChannelLayout, strict bool, warn func(string)) (avutil.ChannelLayout, error) {
	if size < 12 {
		return layout, fmt.Errorf("isom: the channel layout is too short")
	}
	number, mask, count := r.Big32(), r.Big32(), int64(r.Big32())
	if size < 12+20*count {
		return layout, nil
	}
	switch {
	case number == layoutDescribed:
		if count == 0 || count < int64(layout.Channels) {
			return layout, fmt.Errorf("isom: got %d channel descriptions when at least %d were needed", count, layout.Channels)
		}
		if count > int64(layout.Channels) {
			message := fmt.Sprintf("got %d channel descriptions when number of channels is %d", count, layout.Channels)
			if strict {
				return layout, fmt.Errorf("isom: %s", message)
			}
			warn(message)
		}
		channels := make([]avutil.Channel, 0, layout.Channels)
		for range layout.Channels {
			if r.EOF() {
				return layout, fmt.Errorf("isom: reached EOF while reading channel layout")
			}
			channels = append(channels, channelFor(r.Big32()))
			r.Skip(16) // The flags and the coordinates.
		}
		if len(channels) != 0 {
			layout = avutil.OrderedLayout(channels)
		}
	case number == layoutBitmap:
		if known := bits.OnesCount32(mask); layout.Channels != 0 && layout.Channels != known {
			warn(fmt.Sprintf("ignoring channel layout bitmap with %d channels because number of channels is %d", known, layout.Channels))
		} else if mask < 1<<18 {
			layout = avutil.LayoutFromMask(uint64(mask))
		}
	case number&0xFFFF != 0:
		known := int(number & 0xFFFF)
		if layout.Channels == 0 {
			layout.Channels = known
		}
		if layout.Channels != known {
			warn(fmt.Sprintf("ignoring layout tag with %d channels because number of channels is %d", known, layout.Channels))
		} else if channels := findLayout(appleLayouts, number>>16, known); channels != nil {
			layout = avutil.OrderedLayout(channels)
		}
	}
	return layout, nil
}

// findLayout returns the channels of a layout, or nil.
//
// Parameters:
//   - layouts: the table.
//   - number: the number of the layout.
//   - count: the number of channels.
func findLayout(layouts []numberedLayout, number uint32, count int) []avutil.Channel {
	for _, l := range layouts {
		if l.number == number && len(l.channels) == count {
			return l.channels
		}
	}
	return nil
}

// ReadChannelLayout reads the contents of a chnl box, but not the version and the flags.
//
// Parameters:
//   - r: the reader.
//   - version: the version of the box, 0 or 1.
//   - layout: the layout from the sample description. The result is this layout if the box gives no better one.
//   - warn: the function gets messages about problems.
func ReadChannelLayout(r *avformat.Reader, version byte, layout avutil.ChannelLayout, warn func(string)) (avutil.ChannelLayout, error) {
	structure, total := r.Byte(), 0
	if version == 1 {
		structure >>= 4
		total = int(r.Byte())
	}
	if structure&1 == 0 { // The stream contains only sound objects.
		return layout, nil
	}

	number := r.Byte()
	if number == 0 { // The box has the position of each loudspeaker.
		count := layout.Channels
		if version == 1 {
			if count = int(r.Byte()); count > total {
				return layout, fmt.Errorf("isom: the channel layout has too many channels")
			}
		}
		if count <= 0 {
			return layout, fmt.Errorf("isom: the channel layout has no channels")
		}
		var channels []avutil.Channel
		for range count {
			if r.EOF() {
				return layout, fmt.Errorf("isom: reached EOF while reading channel layout")
			}
			position, c := r.Byte(), avutil.ChannelUnknown
			switch {
			case int(position) < len(speakers):
				c = speakers[position]
			case position == 126: // The angles follow.
				r.Skip(3)
				fallthrough
			default:
				warn(fmt.Sprintf("speaker position %d is not implemented", position))
			}
			channels = append(channels, c)
		}
		return avutil.OrderedLayout(channels), nil
	}

	hasOmitted, order := true, byte(0)
	if version == 1 {
		b := r.Byte()
		hasOmitted, order = b&1 != 0, b>>1&7
	}
	var omitted uint64
	if hasOmitted {
		omitted = r.Big64()
	}
	if order != 0 {
		return layout, nil
	}
	if layout.Channels <= 0 {
		return layout, fmt.Errorf("isom: the channel layout has no channels")
	}
	all := findLayout(standardLayouts, uint32(number), layout.Channels+bits.OnesCount64(omitted))
	if all == nil {
		return layout, nil
	}
	if omitted>>len(all) != 0 {
		return layout, fmt.Errorf("isom: the channel layout omits channels that do not exist")
	}
	var channels []avutil.Channel
	for i, c := range all {
		if omitted>>i&1 == 0 {
			channels = append(channels, c)
		}
	}
	return avutil.OrderedLayout(channels), nil
}

// layoutsFor returns the numbers of the layouts that a file can use for a codec.
//
// Parameters:
//   - id: the codec.
func layoutsFor(id avcodec.ID) []uint32 {
	switch id {
	case avcodec.AAC:
		return aacLayouts
	case avcodec.AC3:
		return ac3Layouts
	case avcodec.ALAC:
		return alacLayouts
	case "adpcm_ima_qt", "mace3", "mace6", avcodec.Speex, "pcm_alaw", "pcm_mulaw", "pcm_f32be", "pcm_f32le", "pcm_f64be",
		"pcm_f64le", "pcm_s16be", "pcm_s16le", "pcm_s24be", "pcm_s24le", "pcm_s32be", "pcm_s32le", "pcm_s8", "pcm_u8":
		return pcmLayouts
	}
	return nil
}

// AppendChannels adds the contents of a chan box, but not the version and the flags, to a slice. The second result is
// false if the box cannot represent the layout.
//
// Parameters:
//   - dst: the function appends the contents to this slice.
//   - stream: the format of the stream.
func AppendChannels(dst []byte, stream *avcodec.Parameters) ([]byte, bool) {
	var number, mask uint32
	var labels []uint32
	usable, channels := layoutsFor(stream.ID), stream.Layout.List()
	i := slices.IndexFunc(usable, func(n uint32) bool {
		known := findLayout(appleLayouts, n, len(channels))
		return known != nil && slices.Equal(known, channels)
	})
	switch {
	case i >= 0:
		number = usable[i]<<16 | uint32(len(channels))
	case !stream.Layout.Known():
		return dst, false
	case stream.Layout.Mask != 0 && (len(usable) == 0 || &usable[0] != &pcmLayouts[0]):
		// The codec gives the order of the channels. A different order here can confuse a player.
		number = layoutUnknown
	case stream.Layout.Mask != 0 && stream.Layout.Mask < 1<<18:
		number, mask = layoutBitmap, uint32(stream.Layout.Mask)
	default:
		for _, c := range channels {
			l := label(c)
			if l == 0 {
				return dst, false
			}
			labels = append(labels, l)
		}
	}
	dst = appendBig32(dst, number, mask, uint32(len(labels)))
	for _, l := range labels {
		dst = appendBig32(dst, l, 0, 0, 0, 0)
	}
	return dst, true
}

// maskLayouts lists the layouts of Core Audio for [AppendLayoutMask]. The order of the channels in the file is not
// important here.
var maskLayouts = parseLayouts(`
100 mono
101 stereo
131 3.0(back)
132 quad
132 quad(side)
113 3.0
115 4.0
117 5.0
117 5.0(side)
121 5.1
121 5.1(side)
128 7.1
126 7.1(wide)
130 5.1+downmix
133 2.1
134 3.0(back)+LFE
135 quad+LFE
135 quad(side)+LFE
136 3.1
137 4.1
`)

// AppendLayoutMask adds the contents of a chan chunk to a slice. It has only the information that a mask can have. CAF and
// AIFF files use this form.
//
// Parameters:
//   - dst: the function appends the contents to this slice.
//   - mask: the mask of the layout.
func AppendLayoutMask(dst []byte, mask uint64) []byte {
	for _, l := range maskLayouts {
		known := uint64(0)
		for _, c := range l.channels {
			known |= 1 << c
		}
		if known == mask {
			count := uint32(len(l.channels))
			if l.number == 135 {
				count = 4 // FFmpeg writes this number, but the layout has 5 channels.
			}
			return appendBig32(dst, l.number<<16|count, 0, 0)
		}
	}
	return appendBig32(dst, layoutBitmap, uint32(mask), 0)
}

// appendBig32 adds big-endian numbers to a slice.
//
// Parameters:
//   - dst: the slice.
//   - values: the numbers.
func appendBig32(dst []byte, values ...uint32) []byte {
	for _, v := range values {
		dst = append(dst, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
	}
	return dst
}

// AppendChannelLayout adds the contents of a chnl box, but not the version and the flags, to a slice. The second result
// is false if the box cannot represent the layout.
//
// Parameters:
//   - dst: the function appends the contents to this slice.
//   - layout: the layout.
func AppendChannelLayout(dst []byte, layout avutil.ChannelLayout) ([]byte, bool) {
	channels := layout.List()
	for _, l := range standardLayouts {
		if slices.Equal(l.channels, channels) {
			return append(dst, 1, byte(l.number), 0, 0, 0, 0, 0, 0, 0, 0), true
		}
	}
	dst = append(dst, 1, 0)
	for _, c := range channels {
		position := slices.Index(speakers, c)
		if position < 0 {
			return dst, false
		}
		dst = append(dst, byte(position))
	}
	return dst, true
}
