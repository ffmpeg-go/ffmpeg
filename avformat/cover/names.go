// Codecs of pictures
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
// Copyright (c) 2004 Michael Niedermayer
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

// Ported to Go from libavformat/img2.c in FFmpeg 9.1.

package cover

import (
	"path/filepath"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// pictureCodecs gives the codec for each extension of the name of a picture.
var pictureCodecs = map[string]avcodec.ID{
	"jpeg": "mjpeg", "jpg": "mjpeg", "jps": "mjpeg", "mpo": "mjpeg", "ljpg": "ljpeg", "jls": "jpegls",
	"png": "png", "pns": "png", "mng": "png", "ppm": "ppm", "pnm": "ppm", "pgm": "pgm", "pgmyuv": "pgmyuv",
	"pbm": "pbm", "pam": "pam", "pfm": "pfm", "phm": "phm", "cri": "cri", "pix": "alias_pix", "dds": "dds",
	"mpg1-img": "mpeg1video", "mpg2-img": "mpeg2video", "mpg4-img": "mpeg4", "y": "rawvideo", "raw": "rawvideo",
	"bmp": "bmp", "tga": "targa", "tiff": "tiff", "tif": "tiff", "dng": "tiff", "rw2": "rw2", "sgi": "sgi",
	"ptx": "ptx", "pcd": "photocd", "pcx": "pcx", "pic": "qdraw", "pct": "qdraw", "pict": "qdraw",
	"sun": "sunrast", "ras": "sunrast", "rs": "sunrast", "im1": "sunrast", "im8": "sunrast", "im24": "sunrast",
	"im32": "sunrast", "sunras": "sunrast", "svg": "svg", "svgz": "svg", "j2c": "jpeg2000", "jp2": "jpeg2000",
	"jpc": "jpeg2000", "j2k": "jpeg2000", "dpx": "dpx", "exr": "exr", "yuv10": "v210x", "webp": "webp",
	"xbm": "xbm", "xpm": "xpm", "xface": "xface", "xwd": "xwd", "img": "gem", "ximg": "gem", "timg": "gem",
	"vbn": "vbn", "jxl": "jpegxl", "jxs": "jpegxs", "qoi": "qoi", "hdr": "hdr", "wbmp": "wbmp",
}

// CodecForName returns the codec of a picture. The result is empty if the name is not usual for a picture.
//
// Parameters:
//   - name: the name of the file.
func CodecForName(name string) avcodec.ID {
	return pictureCodecs[strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))]
}
