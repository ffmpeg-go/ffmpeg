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
// The channels are always in the order of the bits in Mask. Custom orders and Ambisonics are not supported yet.
type ChannelLayout struct {
	Channels int
	Mask     uint64 // One bit for each loudspeaker, or zero if only the number of channels is known.
}

// These are the masks of single loudspeakers and of small layouts.
const (
	maskMono   = 0x4
	maskStereo = 0x3
)

var (
	Mono   = ChannelLayout{1, maskMono}
	Stereo = ChannelLayout{2, maskStereo}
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

// parseChannels converts a list such as "FL+FR" to a mask.
//
// Parameters:
//   - list: the names of the channels, in the order of the bits in the mask.
func parseChannels(list string) (uint64, error) {
	var mask uint64
	for name := range strings.SplitSeq(list, "+") {
		bit := -1
		for b, channel := range channelNames {
			if channel == name && name != "" {
				bit = b
			}
		}
		if bit < 0 {
			return 0, fmt.Errorf("unknown channel %q", name)
		}
		if mask>>bit != 0 {
			return 0, fmt.Errorf("channel order %q: %w", list, ErrUnsupported)
		}
		mask |= 1 << bit
	}
	return mask, nil
}

// LayoutFromMask returns the layout with a mask.
//
// Parameters:
//   - mask: one bit for each channel.
func LayoutFromMask(mask uint64) ChannelLayout { return ChannelLayout{bits.OnesCount64(mask), mask} }

// DefaultLayout returns the usual layout for a number of channels. If there is none, the mask is zero.
//
// Parameters:
//   - channels: the number of channels.
func DefaultLayout(channels int) ChannelLayout {
	for _, l := range layoutNames {
		if strings.Count(l.channels, "+")+1 == channels {
			mask, _ := parseChannels(l.channels)
			return LayoutFromMask(mask)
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
	if count, list, hasList := strings.Cut(s, " channels ("); hasList {
		list, isComplete := strings.CutSuffix(list, ")")
		n, err := strconv.Atoi(count)
		mask, listErr := parseChannels(list)
		if l := LayoutFromMask(mask); isComplete && err == nil && listErr == nil && l.Channels == n {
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
	mask, listErr := parseChannels(list)
	if listErr == nil {
		return LayoutFromMask(mask), nil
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

// String returns the FFmpeg name of the layout.
func (l ChannelLayout) String() string {
	if l.Mask == 0 {
		return fmt.Sprintf("%d channels", l.Channels)
	}
	var names []string
	for b := range channelNames {
		if l.Mask>>b&1 != 0 {
			name := channelNames[b]
			if name == "" {
				name = fmt.Sprintf("USR%d", b)
			}
			names = append(names, name)
		}
	}
	list := strings.Join(names, "+")
	for _, known := range layoutNames {
		if known.channels == list {
			return known.name
		}
	}
	return fmt.Sprintf("%d channels (%s)", l.Channels, list)
}
