// Replay gain tags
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

// Ported to Go from libavformat/replaygain.c and libavutil/replaygain.h in FFmpeg 9.1.

// Package replaygain reads and writes the information that a player uses to play all files with the same loudness.
package replaygain

import (
	"encoding/binary"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Unknown is a gain that the file does not give.
const Unknown = math.MinInt32

// Gain is the information about a file and its album.
type Gain struct {
	Track     int32  // The gain in units of 1/100000 dB, or [Unknown].
	TrackPeak uint32 // The largest sample. The full scale is 100000, and zero means that the peak is not known.
	Album     int32
	AlbumPeak uint32
}

// Export adds the information to the side data of a stream. It does nothing if there is no gain.
//
// Parameters:
//   - s: the parameters of the stream.
func (g Gain) Export(s *avcodec.Parameters) {
	if g.Track == Unknown && g.Album == Unknown {
		return
	}
	data := binary.LittleEndian.AppendUint32(nil, uint32(g.Track))
	data = binary.LittleEndian.AppendUint32(data, g.TrackPeak)
	data = binary.LittleEndian.AppendUint32(data, uint32(g.Album))
	s.SideData.Set(avcodec.SideReplayGain, binary.LittleEndian.AppendUint32(data, g.AlbumPeak))
}

// FromStream reads the information from the side data of a stream. The second result is false if there is none.
//
// Parameters:
//   - s: the parameters of the stream.
func FromStream(s *avcodec.Parameters) (g Gain, ok bool) {
	data := s.SideData.Get(avcodec.SideReplayGain)
	if len(data) < 16 {
		return g, false
	}
	n := binary.LittleEndian.Uint32
	return Gain{int32(n(data)), n(data[4:]), int32(n(data[8:])), n(data[12:])}, true
}

// FromMetadata reads the information from the metadata.
//
// Parameters:
//   - d: the metadata.
func FromMetadata(d *avutil.Dict) Gain {
	return Gain{
		Track: parse(d, "REPLAYGAIN_TRACK_GAIN", Unknown), TrackPeak: uint32(parse(d, "REPLAYGAIN_TRACK_PEAK", 0)),
		Album: parse(d, "REPLAYGAIN_ALBUM_GAIN", Unknown), AlbumPeak: uint32(parse(d, "REPLAYGAIN_ALBUM_PEAK", 0)),
	}
}

// parse reads a number and multiplies it by 100000.
//
// Parameters:
//   - d: the metadata.
//   - key: the key.
//   - missing: the result if there is no such number.
func parse(d *avutil.Dict, key string, missing int32) int32 {
	text, ok := d.Get(key)
	if !ok {
		return missing
	}
	text = strings.TrimLeft(text, " \t")
	negative := strings.HasPrefix(text, "-")
	digits := strings.TrimLeft(text, "+-")
	end := 0
	for end < len(digits) && digits[end] >= '0' && digits[end] <= '9' {
		end++
	}
	whole, err := strconv.ParseInt("0"+digits[:end], 10, 32)
	if err != nil {
		return missing
	}
	var fraction int64
	if rest, found := strings.CutPrefix(digits[end:], "."); found {
		scale := int64(10000)
		for i := 0; i < len(rest) && rest[i] >= '0' && rest[i] <= '9'; i++ {
			fraction += scale * int64(rest[i]-'0')
			scale /= 10
		}
	}
	if whole > (math.MaxInt32-fraction)/100000 {
		return missing
	}
	if value := int32(whole*100000 + fraction); !negative {
		return value
	} else {
		return -value
	}
}
