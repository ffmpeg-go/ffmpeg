// Parameters of gain maps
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

// Ported to Go from libavutil/gain_map.c in FFmpeg 9.1.

package avcodec

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// GainMapChannel describes the gain for one color. The gain is a power of two.
type GainMapChannel struct {
	Min, Max        SideRational // The gain for the smallest and the largest value in the map.
	Gamma           SideRational
	BaseOffset      SideRational // This value prevents a division by zero.
	AlternateOffset SideRational
}

// GainMap is the contents of [SideGainMap]: how to change a picture for a display that is brighter or darker, as in ISO 21496-1.
type GainMap struct {
	Version       int32
	BaseColors    int32        // 1 if the map applies in the color space of the base picture. Zero for the other picture.
	BaseRoom      SideRational // The display on which the base picture is correct, as a power of two.
	AlternateRoom SideRational // The display for which a program uses the full gain.
	Channels      [3]GainMapChannel
	ChannelCount  int32 // 1 or 3.
}

// These are the bits in the binary data of a gain map.
const (
	gainMapChannels   = 1 << 7
	gainMapBaseColors = 1 << 6
	gainMapReserved   = 1<<6 - 1
)

// errGainMap is the error for data that does not agree with ISO 21496-1.
var errGainMap = errors.New("the parameters of the gain map are not correct")

// Validate returns an error if the parameters are not correct.
func (g *GainMap) Validate() error {
	signed := func(r SideRational) bool { return r.Den > 0 }
	unsigned := func(r SideRational) bool { return r.Num >= 0 && r.Den > 0 }
	if g.Version != 0 || g.ChannelCount != 1 && g.ChannelCount != 3 || !unsigned(g.BaseRoom) || !unsigned(g.AlternateRoom) {
		return errGainMap
	}
	for i := range g.ChannelCount {
		c := &g.Channels[i]
		// The standard permits negative offsets, but they give an infinite gain for some values.
		correct := signed(c.Min) && signed(c.Max) && unsigned(c.Gamma) && c.Gamma.Num != 0 &&
			unsigned(c.BaseOffset) && unsigned(c.AlternateOffset) &&
			int64(c.Min.Num)*int64(c.Max.Den) <= int64(c.Max.Num)*int64(c.Min.Den)
		if !correct {
			return errGainMap
		}
	}
	return nil
}

// rationals returns the numbers in the sequence of the binary data.
func (g *GainMap) rationals() []*SideRational {
	list := []*SideRational{&g.BaseRoom, &g.AlternateRoom}
	for i := range g.ChannelCount {
		c := &g.Channels[i]
		list = append(list, &c.Min, &c.Max, &c.Gamma, &c.BaseOffset, &c.AlternateOffset)
	}
	return list
}

// ParseGainMap reads the binary data of ISO 21496-1.
//
// Parameters:
//   - data: the data.
func ParseGainMap(data []byte) (g GainMap, err error) {
	const header = 5
	if len(data) < header {
		return g, errGainMap
	}
	oldest, writer, flags := binary.BigEndian.Uint16(data), binary.BigEndian.Uint16(data[2:]), data[4]
	if oldest > 0 {
		return g, errors.New("the version of the gain map is not supported")
	}
	// Old drafts of the standard used the other bits. In a later version, they can have a new meaning.
	if writer == 0 && flags&gainMapReserved != 0 {
		return g, errGainMap
	}
	g.ChannelCount = 1
	if flags&gainMapChannels != 0 {
		g.ChannelCount = 3
	}
	if flags&gainMapBaseColors != 0 {
		g.BaseColors = 1
	}
	list := g.rationals()
	data = data[header:]
	if len(data) < 8*len(list) {
		return g, errGainMap
	}
	for i, r := range list {
		num, den := binary.BigEndian.Uint32(data[8*i:]), binary.BigEndian.Uint32(data[8*i+4:])
		if den == 0 {
			return g, errGainMap
		}
		value := int64(num)
		if i >= 2 && (i-2)%5 != 2 { // Only the first two numbers and the gamma values have no sign.
			value = int64(int32(num))
		}
		reduced, _ := avutil.Reduce(value, int64(den), 1<<31-1)
		*r = NewSideRational(reduced)
	}
	for i := g.ChannelCount; i < 3; i++ {
		g.Channels[i] = g.Channels[0]
	}
	return g, g.Validate()
}

// isSingle tells if all colors have the same gain.
func (g *GainMap) isSingle() bool {
	return g.ChannelCount == 1 || g.Channels[1] == g.Channels[0] && g.Channels[2] == g.Channels[0]
}

// XMP returns the parameters as an XMP packet for Ultra HDR. It returns false if XMP cannot describe the gain map.
func (g *GainMap) XMP() (packet string, ok bool) {
	base, alternate := g.BaseRoom.float(), g.AlternateRoom.float()
	if g.Validate() != nil || !g.isSingle() || g.BaseColors == 0 || base == alternate {
		return "", false
	}
	c := &g.Channels[0]
	smallOffset, largeOffset, name := c.BaseOffset.float(), c.AlternateOffset.float(), "False"
	if base > alternate { // The base picture is for the brighter display.
		base, alternate, smallOffset, largeOffset, name = alternate, base, largeOffset, smallOffset, "True"
	}
	return fmt.Sprintf(gainMapPacket, c.Min.float(), c.Max.float(), c.Gamma.float(), smallOffset, largeOffset, base, alternate, name), true
}

// gainMapPacket is the format of the XMP packet.
const gainMapPacket = `<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="XMP Core 5.5.0">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
    <rdf:Description rdf:about=""
     xmlns:hdrgm="http://ns.adobe.com/hdr-gain-map/1.0/"
     hdrgm:Version="1.0"
     hdrgm:GainMapMin="%.6g"
     hdrgm:GainMapMax="%.6g"
     hdrgm:Gamma="%.6g"
     hdrgm:OffsetSDR="%.6g"
     hdrgm:OffsetHDR="%.6g"
     hdrgm:HDRCapacityMin="%.6g"
     hdrgm:HDRCapacityMax="%.6g"
     hdrgm:BaseRenditionIsHDR="%s"/>
  </rdf:RDF>
</x:xmpmeta>`

// Append adds the binary data of ISO 21496-1 to a buffer. It returns an error if the parameters are not correct.
//
// Parameters:
//   - data: the buffer.
func (g *GainMap) Append(data []byte) ([]byte, error) {
	if err := g.Validate(); err != nil {
		return data, err
	}
	written := *g
	var flags byte
	if g.isSingle() {
		written.ChannelCount = 1
	}
	if written.ChannelCount == 3 {
		flags |= gainMapChannels
	}
	if g.BaseColors != 0 {
		flags |= gainMapBaseColors
	}
	data = append(data, 0, 0, 0, 0, flags) // The first two numbers are the versions.
	for _, r := range written.rationals() {
		data = binary.BigEndian.AppendUint32(data, uint32(r.Num))
		data = binary.BigEndian.AppendUint32(data, uint32(r.Den))
	}
	return data, nil
}
