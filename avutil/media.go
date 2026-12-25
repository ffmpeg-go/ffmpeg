// types of media
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavutil/avutil.h and libavutil/utils.c in FFmpeg 9.1.

package avutil

// MediaType is the type of a stream or of a frame.
type MediaType int

// These are the values of [MediaType].
const (
	MediaUnknown MediaType = iota
	MediaAudio
	MediaVideo
)

// String returns the FFmpeg name of the type.
func (t MediaType) String() string { return [...]string{"unknown", "audio", "video"}[t] }
