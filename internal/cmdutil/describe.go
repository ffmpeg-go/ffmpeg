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

package cmdutil

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// CommonCodecOptions lists the options that all codecs accept. Many codecs ignore them.
var CommonCodecOptions = strings.Fields("flags flags2 threads thread_type err_detect b q global_quality compression_level cutoff minrate " +
	"maxrate bufsize bt profile level strict frame_size trellis idct dct color_primaries color_trc colorspace color_range " +
	"chroma_sample_location alpha_mode field_order sar apply_cropping export_side_data side_data_prefer_packet")

// ScanAllPrograms is the option that makes the demuxer of transport streams read all programs before the first packet. The
// commands set it if the user does not.
const ScanAllPrograms = "scan_all_pmts"

// Describe returns a short text about the format of a stream.
//
// Parameters:
//   - p: the format.
func Describe(p *avcodec.Parameters) string {
	if p.Type == avcodec.Video {
		return fmt.Sprintf("%s, %s, %dx%d", p.ID, p.PixelFormat, p.Width, p.Height)
	}
	if p.Type != avcodec.Audio {
		return fmt.Sprintf("%s, %s", p.ID, p.Type)
	}
	return fmt.Sprintf("%s, %d Hz, %s", p.ID, p.SampleRate, p.Layout)
}
