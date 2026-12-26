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

// Package all makes all SoX effects of this module available. Import it only for this result.
package all

import (
	_ "github.com/avsuite-go/ffmpeg/sox/effect/analysis"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/channel"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/dither"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/echo"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/edit"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/filter"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/level"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/modulation"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/noise"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/rate"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/spectrogram"
	_ "github.com/avsuite-go/ffmpeg/sox/effect/tempo"
)
