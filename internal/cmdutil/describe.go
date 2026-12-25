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

	"github.com/ffmpeg-go/ffmpeg/avcodec"
)

// Describe returns a short text about the format of a stream.
//
// Parameters:
//   - p: the format.
func Describe(p *avcodec.Parameters) string {
	if p.Type == avcodec.Video {
		return fmt.Sprintf("%s, %s, %dx%d", p.ID, p.PixelFormat, p.Width, p.Height)
	}
	return fmt.Sprintf("%s, %d Hz, %s", p.ID, p.SampleRate, p.Layout)
}
