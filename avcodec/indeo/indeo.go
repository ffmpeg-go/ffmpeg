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

// Package indeo decodes the video codecs of Intel: Indeo 2, 3, 4 and 5.
package indeo

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "indeo2", LongName: "Intel Indeo 2"}, openIndeo2)
	picture.Register(avcodec.Descriptor{Name: "indeo3", LongName: "Intel Indeo 3"}, openIndeo3)
	picture.Register(avcodec.Descriptor{Name: "indeo4", LongName: "Intel Indeo Video Interactive 4"}, openIndeo4)
	picture.Register(avcodec.Descriptor{Name: "indeo5", LongName: "Intel Indeo Video Interactive 5"}, openIndeo5)
}
