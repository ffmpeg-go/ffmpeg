// Flags that all codecs have
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/options_table.h in FFmpeg 9.1.

package avcodec

import "github.com/ffmpeg-go/ffmpeg/avutil"

// Flags has the bits of the option "flags". All codecs accept all names. A codec ignores the bits that it does not use.
type Flags int

const (
	FlagUnaligned     Flags = 1 << 0  // Remove all invisible columns, although this moves the rows to slow addresses.
	FlagOutputCorrupt Flags = 1 << 3  // Also show the frames that can be damaged.
	FlagLowDelay      Flags = 1 << 19 // Do not wait for later frames.
	FlagBitExact      Flags = 1 << 23 // The output must not depend on the version of the program.
)

// flagNames has the names of the bits.
var flagNames = map[string]Flags{
	"unaligned": FlagUnaligned, "qscale": 1 << 1, "mv4": 1 << 2, "output_corrupt": FlagOutputCorrupt, "qpel": 1 << 4,
	"recon_frame": 1 << 6, "copy_opaque": 1 << 7, "frame_duration": 1 << 8, "pass1": 1 << 9, "pass2": 1 << 10,
	"loop": 1 << 11, "gray": 1 << 13, "psnr": 1 << 15, "ildct": 1 << 18, "low_delay": FlagLowDelay,
	"global_header": 1 << 22, "bitexact": FlagBitExact, "aic": 1 << 24, "ilme": 1 << 29, "cgop": 1 << 31,
}

// ReadFlags reads the option "flags".
//
// Parameters:
//   - o: the options of the codec.
func ReadFlags(o *avutil.Options) Flags { return avutil.Flags(o, "flags", 0, flagNames) }
