// Copyright (c) 2006 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavutil/channel_layout.c in FFmpeg 9.1.

package avutil

import (
	"fmt"
	"math/bits"
	"strconv"
	"strings"
)

// ChannelLayout tells which loudspeaker each audio channel is for.
//
// The channels are in the order of the bits in Mask, if Order is empty.
type ChannelLayout struct {
	Channels int
	Mask     uint64 // One bit for each loudspeaker, or zero if a mask cannot represent the layout.

	// Order contains one character for each channel, if a mask cannot represent the layout. The code of the character is the
	// [Channel]. Use [OrderedLayout] to make such a layout.
	Order string
}

// Channel is the loudspeaker or the other meaning of an audio channel. The values below 64 are the bits in a mask.
type Channel int32

// These are the channels that are not loudspeakers.
const (
	ChannelUnused    Channel = 0x200
	ChannelUnknown   Channel = 0x300
	ChannelAmbisonic Channel = 0x400 // The first component of a sound field. The other components follow in the order ACN.
	lastAmbisonic    Channel = 0x7FF
)

// isAmbisonic tells if the channel is a component of a sound field.
func (c Channel) isAmbisonic() bool { return c >= ChannelAmbisonic && c <= lastAmbisonic }

// String returns the FFmpeg name of the channel.
func (c Channel) String() string {
	switch {
	case c.isAmbisonic():
		return fmt.Sprintf("AMBI%d", c-ChannelAmbisonic)
	case c == ChannelUnknown:
		return "UNK"
	case c == ChannelUnused:
		return "UNSD"
	case c >= 0 && int(c) < len(channelNames) && channelNames[c] != "":
		return channelNames[c]
	}
	return fmt.Sprintf("USR%d", c)
}

// ParseChannel returns the channel with a name.
//
// Parameters:
//   - name: the name, as in [Channel.String].
func ParseChannel(name string) (Channel, error) {
	for c, known := range channelNames {
		if known == name && name != "" {
			return Channel(c), nil
		}
	}
	switch name {
	case "UNK":
		return ChannelUnknown, nil
	case "UNSD":
		return ChannelUnused, nil
	}
	for prefix, limits := range map[string][2]Channel{"AMBI": {ChannelAmbisonic, lastAmbisonic}, "USR": {0, lastAmbisonic}} {
		if number, found := strings.CutPrefix(name, prefix); found {
			if n, err := strconv.Atoi(number); err == nil && n >= 0 && n <= int(limits[1]-limits[0]) {
				return limits[0] + Channel(n), nil
			}
		}
	}
	return 0, fmt.Errorf("unknown channel %q", name)
}

// OrderedLayout returns the layout with a list of channels. It uses a mask if possible.
//
// Parameters:
//   - channels: the meaning of each channel.
func OrderedLayout(channels []Channel) ChannelLayout {
	if mask, ok := maskOf(channels); ok && mask != 0 {
		return LayoutFromMask(mask)
	}
	l := ChannelLayout{Channels: len(channels)}
	for _, c := range channels {
		if c != ChannelUnknown {
			l.Order = string(channels)
			break
		}
	}
	return l
}

// maskOf returns the mask for a list of channels. The second result is false if a mask cannot represent the list.
//
// Parameters:
//   - channels: the channels.
func maskOf(channels []Channel) (mask uint64, ok bool) {
	for _, c := range channels {
		if c < 0 || c >= 63 || mask>>c != 0 {
			return 0, false
		}
		mask |= 1 << c
	}
	return mask, true
}

// Known tells if the meaning of the channels is known, not only their number.
func (l ChannelLayout) Known() bool { return l.Mask != 0 || l.Order != "" }

// List returns the meaning of each channel. It is [ChannelUnknown] if only the number of channels is known.
func (l ChannelLayout) List() []Channel {
	if l.Order != "" {
		return []Channel(l.Order)
	}
	list := make([]Channel, 0, l.Channels)
	for mask := l.Mask; mask != 0; mask &= mask - 1 {
		list = append(list, Channel(bits.TrailingZeros64(mask)))
	}
	for l.Mask == 0 && len(list) < l.Channels {
		list = append(list, ChannelUnknown)
	}
	return list
}

// These are the masks of single loudspeakers and of small layouts.
const (
	maskMono   = 0x4
	maskStereo = 0x3
)

var (
	Mono   = LayoutFromMask(maskMono)
	Stereo = LayoutFromMask(maskStereo)
)

// channelNames gives the name of each bit in a mask.
var channelNames = [64]string{
	0: "FL", 1: "FR", 2: "FC", 3: "LFE", 4: "BL", 5: "BR", 6: "FLC", 7: "FRC", 8: "BC", 9: "SL", 10: "SR",
	11: "TC", 12: "TFL", 13: "TFC", 14: "TFR", 15: "TBL", 16: "TBC", 17: "TBR",
	29: "DL", 30: "DR", 31: "WL", 32: "WR", 33: "SDL", 34: "SDR", 35: "LFE2", 36: "TSL", 37: "TSR",
	38: "BFC", 39: "BFL", 40: "BFR", 41: "SSL", 42: "SSR", 43: "TTL", 44: "TTR", 61: "BIL", 62: "BIR",
}

// layoutNames lists the layouts that have a name. The first layout with a number of channels is the default
// for that number.
var layoutNames = [...]struct{ name, channels string }{
	{"mono", "FC"},
	{"stereo", "FL+FR"},
	{"2.1", "FL+FR+LFE"},
	{"3.0", "FL+FR+FC"},
	{"3.0(back)", "FL+FR+BC"},
	{"4.0", "FL+FR+FC+BC"},
	{"quad", "FL+FR+BL+BR"},
	{"quad(side)", "FL+FR+SL+SR"},
	{"3.1", "FL+FR+FC+LFE"},
	{"5.0", "FL+FR+FC+BL+BR"},
	{"5.0(side)", "FL+FR+FC+SL+SR"},
	{"4.1", "FL+FR+FC+LFE+BC"},
	{"5.1", "FL+FR+FC+LFE+BL+BR"},
	{"5.1(side)", "FL+FR+FC+LFE+SL+SR"},
	{"6.0", "FL+FR+FC+BC+SL+SR"},
	{"6.0(front)", "FL+FR+FLC+FRC+SL+SR"},
	{"3.1.2", "FL+FR+FC+LFE+TFL+TFR"},
	{"hexagonal", "FL+FR+FC+BL+BR+BC"},
	{"6.1", "FL+FR+FC+LFE+BC+SL+SR"},
	{"6.1(back)", "FL+FR+FC+LFE+BL+BR+BC"},
	{"6.1(front)", "FL+FR+LFE+FLC+FRC+SL+SR"},
	{"7.0", "FL+FR+FC+BL+BR+SL+SR"},
	{"7.0(front)", "FL+FR+FC+FLC+FRC+SL+SR"},
	{"7.1", "FL+FR+FC+LFE+BL+BR+SL+SR"},
	{"7.1(wide)", "FL+FR+FC+LFE+BL+BR+FLC+FRC"},
	{"7.1(wide-side)", "FL+FR+FC+LFE+FLC+FRC+SL+SR"},
	{"5.1.2", "FL+FR+FC+LFE+SL+SR+TFL+TFR"},
	{"5.1.2(back)", "FL+FR+FC+LFE+BL+BR+TFL+TFR"},
	{"octagonal", "FL+FR+FC+BL+BR+BC+SL+SR"},
	{"cube", "FL+FR+BL+BR+TFL+TFR+TBL+TBR"},
	{"5.1.4", "FL+FR+FC+LFE+SL+SR+TFL+TFR+TBL+TBR"},
	{"5.1.6", "FL+FR+FC+LFE+SL+SR+TC+TFL+TFC+TFR+TBL+TBR"},
	{"7.1.2", "FL+FR+FC+LFE+BL+BR+SL+SR+TFL+TFR"},
	{"7.1.4", "FL+FR+FC+LFE+BL+BR+SL+SR+TFL+TFR+TBL+TBR"},
	{"7.1.6", "FL+FR+FC+LFE+BL+BR+SL+SR+TC+TFL+TFC+TFR+TBL+TBR"},
	{"7.2.3", "FL+FR+FC+LFE+BL+BR+SL+SR+TFL+TFR+TBC+LFE2"},
	{"9.1.4", "FL+FR+FC+LFE+BL+BR+FLC+FRC+SL+SR+TFL+TFR+TBL+TBR"},
	{"9.1.6", "FL+FR+FC+LFE+BL+BR+FLC+FRC+SL+SR+TFL+TFR+TBL+TBR+TSL+TSR"},
	{"hexadecagonal", "FL+FR+FC+BL+BR+BC+SL+SR+TFL+TFC+TFR+TBL+TBC+TBR+WL+WR"},
	{"binaural", "BIL+BIR"},
	{"downmix", "DL+DR"},
	{"22.2", "FL+FR+FC+LFE+BL+BR+FLC+FRC+BC+SL+SR+TC+TFL+TFC+TFR+TBL+TBC+TBR+LFE2+TSL+TSR+BFC+BFL+BFR"},
}

// parseChannels converts a list such as "FL+FR" to a layout.
//
// Parameters:
//   - list: the names of the channels.
func parseChannels(list string) (ChannelLayout, error) {
	var channels []Channel
	for name := range strings.SplitSeq(list, "+") {
		c, err := ParseChannel(name)
		if err != nil {
			return ChannelLayout{}, err
		}
		channels = append(channels, c)
	}
	return OrderedLayout(channels), nil
}

// LayoutFromMask returns the layout with a mask.
//
// Parameters:
//   - mask: one bit for each channel.
func LayoutFromMask(mask uint64) ChannelLayout {
	return ChannelLayout{Channels: bits.OnesCount64(mask), Mask: mask}
}

// DefaultLayout returns the usual layout for a number of channels. If there is none, the mask is zero.
//
// Parameters:
//   - channels: the number of channels.
func DefaultLayout(channels int) ChannelLayout {
	for _, l := range layoutNames {
		if strings.Count(l.channels, "+")+1 == channels {
			layout, _ := parseChannels(l.channels)
			return layout
		}
	}
	return ChannelLayout{Channels: channels}
}

// ParseLayout reads a layout.
//
// Parameters:
//   - s: a name such as "5.1", a list such as "FL+FR", a mask such as "0x3", a default layout such as "2c",
//     a number of channels such as "2C" or "2 channels", or a text from [ChannelLayout.String].
func ParseLayout(s string) (ChannelLayout, error) {
	if text, isField := strings.CutPrefix(s, "ambisonic "); isField {
		return parseAmbisonic(text)
	}
	if count, list, hasList := strings.Cut(s, " channels ("); hasList {
		list, isComplete := strings.CutSuffix(list, ")")
		n, err := strconv.Atoi(count)
		l, listErr := parseChannels(list)
		if isComplete && err == nil && listErr == nil && l.Channels == n {
			return l, nil
		}
		return ChannelLayout{}, fmt.Errorf("channel layout %q: the text is not valid", s)
	}
	list := s
	for _, l := range layoutNames {
		if l.name == s {
			list = l.channels
		}
	}
	layout, listErr := parseChannels(list)
	if listErr == nil {
		return layout, nil
	}
	if mask, err := strconv.ParseUint(s, 0, 64); err == nil && mask != 0 {
		return LayoutFromMask(mask), nil
	}
	digits := strings.TrimRight(s, "cC hanels")
	if n, err := strconv.Atoi(digits); err == nil && n > 0 {
		switch s[len(digits):] {
		case "c":
			if l := DefaultLayout(n); l.Mask != 0 {
				return l, nil
			}
		case "C", " channels":
			return ChannelLayout{Channels: n}, nil
		}
	}
	return ChannelLayout{}, fmt.Errorf("channel layout %q: %w", s, listErr)
}

// maxAmbisonicOrder is the largest accuracy of a sound field that a layout can have.
const maxAmbisonicOrder = 31

// parseAmbisonic reads a layout with the components of a sound field.
//
// Parameters:
//   - text: the order of the sound field. A plus sign and a layout with loudspeakers can follow.
func parseAmbisonic(text string) (ChannelLayout, error) {
	number, extra, hasExtra := strings.Cut(text, "+")
	order, err := strconv.Atoi(number)
	if err != nil || order < 0 || order > maxAmbisonicOrder {
		return ChannelLayout{}, fmt.Errorf("the order %q of the sound field is not correct", number)
	}
	channels := ambisonicChannels((order + 1) * (order + 1))
	if hasExtra {
		loudspeakers, err := ParseLayout(extra)
		if err != nil {
			return ChannelLayout{}, err
		}
		for _, c := range loudspeakers.List() {
			if c.isAmbisonic() {
				return ChannelLayout{}, fmt.Errorf("channel layout %q: there are two sound fields", text)
			}
			channels = append(channels, c)
		}
	}
	return OrderedLayout(channels), nil
}

// ambisonicChannels returns the first components of a sound field.
//
// Parameters:
//   - count: the number of components.
func ambisonicChannels(count int) []Channel {
	channels := make([]Channel, count)
	for i := range channels {
		channels[i] = ChannelAmbisonic + Channel(i)
	}
	return channels
}

// ambisonicOrder returns the accuracy of the sound field in a layout, or -1 if the channels do not start with a complete
// sound field in the usual order.
//
// Parameters:
//   - channels: the channels.
func ambisonicOrder(channels []Channel) int {
	count := 0
	for i, c := range channels {
		if c.isAmbisonic() {
			if int(c-ChannelAmbisonic) != i || count != i {
				return -1
			}
			count++
		}
	}
	order := 0
	for (order+1)*(order+1) < count {
		order++
	}
	if count == 0 || (order+1)*(order+1) != count {
		return -1
	}
	return order
}

// String returns the FFmpeg name of the layout.
func (l ChannelLayout) String() string {
	if !l.Known() {
		return fmt.Sprintf("%d channels", l.Channels)
	}
	channels := l.List()
	if order := ambisonicOrder(channels); order >= 0 {
		text := fmt.Sprintf("ambisonic %d", order)
		if extra := channels[(order+1)*(order+1):]; len(extra) != 0 {
			text += "+" + OrderedLayout(extra).String()
		}
		return text
	}
	names := make([]string, len(channels))
	for i, c := range channels {
		names[i] = c.String()
	}
	list := strings.Join(names, "+")
	for _, known := range layoutNames {
		if known.channels == list {
			return known.name
		}
	}
	return fmt.Sprintf("%d channels (%s)", l.Channels, list)
}
