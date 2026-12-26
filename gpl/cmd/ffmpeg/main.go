// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Command ffmpeg converts media files. It has the components of the core module, and the components with the licence GPL. Thus
// the licence of the program is the GPL, version 2 or later.
package main

import (
	_ "github.com/ffmpeg-go/ffmpeg/gpl/adpcm"
	_ "github.com/ffmpeg-go/ffmpeg/gpl/picture"
	"github.com/ffmpeg-go/ffmpeg/internal/ffmpeg"
	_ "github.com/ffmpeg-go/ffmpeg/x264/libx264"
)

func main() { ffmpeg.Main() }
