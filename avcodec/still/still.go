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

// Package still decodes the picture files of older computers and programs: BMP, Targa, QOI, SGI, PCX, Sun Rasterfile, XBM, XWD
// and WBMP.
package still

import "github.com/avsuite-go/ffmpeg/avcodec/picture"

func init() {
	picture.RegisterFunction("bmp", "BMP (Windows and OS/2 bitmap)", readBMP)
	picture.RegisterFunction("pcx", "PC Paintbrush PCX image", readPCX)
	picture.RegisterFunction("qoi", "QOI (Quite OK Image format) image", readQOI)
	picture.RegisterFunction("sgi", "SGI image", readSGI)
	picture.RegisterFunction("sunrast", "Sun Rasterfile image", readSun)
	picture.RegisterFunction("targa", "Truevision Targa image", readTarga)
	picture.RegisterFunction("wbmp", "WBMP (Wireless Application Protocol Bitmap) image", readWBMP)
	picture.RegisterFunction("xbm", "XBM (X BitMap) image", readXBM)
	picture.RegisterFunction("xwd", "XWD (X Window Dump) image", readXWD)
}
