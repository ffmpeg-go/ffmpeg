// Bitstream filter showinfo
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

// Ported to Go from libavcodec/bsf/showinfo.c and libavutil/timestamp.c in FFmpeg 9.1.

package bsf

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/adler32"
)

func init() { register("showinfo", nil, newShowInfo) }

// newShowInfo makes the filter showinfo. It writes the properties of each packet to the log.
//
// Parameters:
//   - format: refer to [avcodec.BitstreamFilterDescriptor].
func newShowInfo(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
	info, base, number := format.Info, format.TimeBase, 0
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		info(fmt.Sprintf("n:%7d size:%7d pts:%s pt:%s dts:%s dt:%s ds:%d d:%s adler32:0x%08x", number, len(p.Data), units(p.PTS),
			inSeconds(p.PTS, base), units(p.DTS), inSeconds(p.DTS, base), p.Duration, inSeconds(p.Duration, base), adler32.Update(0, p.Data)))
		number++
		return nil
	}), nil
}

// units returns the text for a time in the time base of the stream.
//
// Parameters:
//   - time: the time.
func units(time int64) string {
	if time == avutil.NoTimestamp {
		return "NOPTS"
	}
	return strconv.FormatInt(time, 10)
}

// inSeconds returns the text for a time in seconds. It has a minimum of 6 correct digits.
//
// Parameters:
//   - time: the time.
//   - base: its time base.
func inSeconds(time int64, base avutil.Rational) string {
	if time == avutil.NoTimestamp {
		return "NOPTS"
	}
	const digits = 6
	value, precision := base.Float()*float64(time), digits
	if size := math.Floor(math.Log10(math.Abs(value))); value != 0 && size < 0 {
		precision = digits - 1 - int(size)
	}
	return strings.TrimSuffix(strings.TrimRight(strconv.FormatFloat(value, 'f', precision, 64), "0"), ".")
}
