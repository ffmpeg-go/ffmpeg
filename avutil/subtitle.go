// Subtitles in frames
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

package avutil

// Subtitle is the contents of a frame from a subtitle decoder. It is AVSubtitle in FFmpeg. The time of the frame is in
// [Microseconds]. A frame shares its subtitle with other frames, thus the contents must not change.
type Subtitle struct {
	Start, End uint32 // The times at which a player shows and removes the subtitle, in milliseconds after the time of the frame.

	// Regions has the parts of the subtitle. An empty list removes the subtitle before it from the screen.
	Regions []SubtitleRegion
}

// SubtitleRegion is an image or an event with text.
type SubtitleRegion struct {
	// These fields are for an image.
	X, Y, Width, Height int
	Linesize            int      // The number of bytes from one row to the next.
	Pixels              []byte   // The image, with one index into the palette for each pixel. It is nil if the region has text.
	Palette             []uint32 // The colors. The bits are, from the highest: the alpha, red, green and blue.

	// Event is the text as an event of an ASS script, without its times. Refer to the package avcodec/ass.
	Event string

	Forced bool // A player must show the region although the user did not select subtitles.
}
