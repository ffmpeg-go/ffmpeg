// All effects of this module
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Package dolby makes the effects for the noise reduction of tapes available in the package effect of the module sox. Import it
// only for this result.
//
// It is a separate module because its licence is the GPL version 2 only. The other parts of the SoX port also permit later
// versions.
package dolby

import (
	_ "github.com/avsuite-go/ffmpeg/sox/dolby/typea"
	_ "github.com/avsuite-go/ffmpeg/sox/dolby/typeb"
	_ "github.com/avsuite-go/ffmpeg/sox/dolby/typec"
	_ "github.com/avsuite-go/ffmpeg/sox/dolby/types"
	_ "github.com/avsuite-go/ffmpeg/sox/dolby/typesr"
)
