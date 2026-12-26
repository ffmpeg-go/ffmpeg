// The formats of pictures
// Copyright (c) 2000-2002 Fabrice Bellard, 2004 Michael Niedermayer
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

// Ported to Go from libavformat/img2dec.c, img2.c, img2_alias_pix.c and img2_brender_pix.c in FFmpeg 9.1.

package image2

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"path/filepath"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/jpegxl"
)

// extensions gives the codec for the extension of a file name.
var extensions = map[string]avcodec.ID{
	"jpeg": "mjpeg", "jpg": "mjpeg", "jps": "mjpeg", "mpo": "mjpeg", "ljpg": "ljpeg", "jls": "jpegls",
	"png": "png", "pns": "png", "mng": "png",
	"ppm": "ppm", "pnm": "ppm", "pgm": "pgm", "pgmyuv": "pgmyuv", "pbm": "pbm", "pam": "pam", "pfm": "pfm", "phm": "phm",
	"cri": "cri", "pix": aliasPix, "dds": "dds",
	"mpg1-img": "mpeg1video", "mpg2-img": "mpeg2video", "mpg4-img": "mpeg4", "y": avcodec.RawVideo, "raw": avcodec.RawVideo,
	"bmp": "bmp", "tga": "targa", "tiff": "tiff", "tif": "tiff", "dng": "tiff", "rw2": "rw2", "sgi": "sgi", "ptx": "ptx",
	"pcd": "photocd", "pcx": "pcx", "pic": "qdraw", "pct": "qdraw", "pict": "qdraw",
	"sun": "sunrast", "ras": "sunrast", "rs": "sunrast", "im1": "sunrast", "im8": "sunrast", "im24": "sunrast", "im32": "sunrast",
	"sunras": "sunrast", "svg": "svg", "svgz": "svg", "j2c": "jpeg2000", "jp2": "jpeg2000", "jpc": "jpeg2000", "j2k": "jpeg2000",
	"dpx": "dpx", "exr": "exr", "yuv10": "v210x", "webp": "webp", "xbm": "xbm", "xpm": "xpm", "xface": "xface", "xwd": "xwd",
	"img": "gem", "ximg": "gem", "timg": "gem", "vbn": "vbn", "jxl": "jpegxl", "jxs": "jpegxs", "qoi": "qoi", "hdr": "hdr", "wbmp": "wbmp",
}

const aliasPix = avcodec.ID("alias_pix")

// codecForName returns the codec for the name of a file, or an empty identifier.
//
// Parameters:
//   - name: the name of the file.
func codecForName(name string) avcodec.ID {
	return extensions[strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))]
}

// format is a format of pictures that the start of a file shows.
type format struct {
	name, longName string
	codec          avcodec.ID
	probe          func(name string, start []byte) int
}

// formats lists the formats in the order of FFmpeg. If two formats agree with a file, the first one has priority.
var formats []format

// These are common scores.
const (
	usual  = avformat.ProbeScoreExtension + 1
	sure   = avformat.ProbeScoreMax - 1
	low    = avformat.ProbeScoreExtension / 4
	noForm = 0
)

func init() {
	// The functions get zeros after the end of a short file.
	pipe := func(name string, codec avcodec.ID, probe func(start []byte) int) format {
		return format{name + "_pipe", "piped " + name + " sequence", codec, func(_ string, start []byte) int { return probe(pad(start)) }}
	}
	signature := func(score int, signatures ...string) func([]byte) int {
		return func(start []byte) int {
			for _, s := range signatures {
				if bytes.HasPrefix(start, []byte(s)) {
					return score
				}
			}
			return noForm
		}
	}
	pnm := func(name string, types string) format {
		return pipe(name, avcodec.ID(name), func(start []byte) int { return probePNM(start, types) })
	}
	aliasFormat, brender := pipe("alias", aliasPix, nil), pipe("brender", "brender_pix", probeBRender)
	aliasFormat.name, aliasFormat.longName = "alias_pix", "Alias/Wavefront PIX image"
	aliasFormat.probe = func(_ string, start []byte) int { return probeAlias(start) }
	brender.name, brender.longName = "brender_pix", "BRender PIX image"
	pgm, pgmyuv := pnm("pgm", "25"), pnm("pgmyuv", "25")
	pgm.probe, pgmyuv.probe = withExtension(pgm.probe, "pgmyuv", false), withExtension(pgmyuv.probe, "pgmyuv", true)
	formats = []format{
		aliasFormat, brender,
		pipe("bmp", "bmp", probeBMP),
		pipe("cri", "cri", signature(sure, "\x01\x00\x00\x00\x04\x00\x00\x00DVCC")),
		pipe("dds", "dds", probeDDS),
		pipe("dpx", "dpx", probeDPX),
		pipe("exr", "exr", signature(usual, "\x76\x2f\x31\x01")),
		pipe("gem", "gem", probeGEM),
		pipe("gif", "gif", probeGIF),
		pipe("hdr", "hdr", signature(avformat.ProbeScoreMax, "#?RADIANCE\n", "#?RGBE\n")),
		pipe("j2k", "jpeg2000", signature(usual, "\x00\x00\x00\x0cjP  ", "\xff\x4f\xff\x51")),
		pipe("jpeg", "mjpeg", nil),
		pipe("jpegls", "jpegls", signature(usual, "\xff\xd8\xff\xf7")),
		pipe("jpegxl", "jpegxl", nil),
		pipe("jpegxs", "jpegxs", signature(usual, "\xff\x10\xff\x50")),
		pnm("pam", "7"), pnm("pbm", "14"),
		pipe("pcx", "pcx", nil),
		pnm("pfm", "Ff"), pgm, pgmyuv,
		pipe("pgx", "pgx", signature(usual, "PG ML ")),
		pnm("phm", "Hh"),
		pipe("photocd", "photocd", probePhotoCD),
		pipe("pictor", "pictor", signature(low, "\x34\x12")),
		pipe("png", "png", nil),
		pnm("ppm", "36"),
		pipe("psd", "psd", probePSD),
		pipe("qdraw", "qdraw", nil),
		pipe("qoi", "qoi", probeQOI),
		pipe("rw2", "rw2", probeRW2),
		pipe("sgi", "sgi", probeSGI),
		pipe("sunrast", "sunrast", signature(usual, "\x59\xa6\x6a\x95")),
		pipe("svg", "svg", nil),
		pipe("tiff", "tiff", signature(usual, "II*\x00", "MM\x00*")),
		pipe("vbn", "vbn", signature(sure, "\x1e\xf1\x0d\x90\x03\x00\x00\x00\x04\x00\x00\x00")),
		pipe("webp", "webp", probeWebP),
		pipe("xbm", "xbm", probeXBM),
		pipe("xpm", "xpm", signature(sure, "/* XPM */")),
		pipe("xwd", "xwd", nil),
	}
	// These functions need the correct size of the data.
	exact := map[string]func([]byte) int{
		"jpeg_pipe": probeJPEG, "jpegxl_pipe": probeJPEGXL, "pcx_pipe": probePCX, "png_pipe": probePNG, "qdraw_pipe": probeQuickDraw,
		"svg_pipe": probeSVG, "xwd_pipe": probeXWD,
	}
	for i, f := range formats {
		if probe := exact[f.name]; probe != nil {
			formats[i].probe = func(_ string, start []byte) int { return probe(start) }
		}
	}
	register()
}

// pad adds zeros to a short start of a file.
//
// Parameters:
//   - start: the start of the file.
func pad(start []byte) []byte {
	const enough = 32
	if len(start) >= enough {
		return start
	}
	return append(start[:len(start):len(start)], make([]byte, enough)...)
}

// withExtension returns a function that also examines the extension of the file name.
//
// Parameters:
//   - probe: the function that examines the start of the file.
//   - extension: the extension.
//   - want: true if the file must have the extension, or false if it must not have it.
func withExtension(probe func(string, []byte) int, extension string, want bool) func(string, []byte) int {
	return func(name string, start []byte) int {
		if avformat.HasExtension(name, extension) != want {
			return noForm
		}
		return probe(name, start)
	}
}

// choose returns a score if a condition is true.
//
// Parameters:
//   - condition: the condition.
//   - score: the score.
func choose(condition bool, score int) int {
	if condition {
		return score
	}
	return noForm
}

var (
	big    = binary.BigEndian
	little = binary.LittleEndian
)

// probeAlias examines the start of an Alias/Wavefront picture, which has no signature. It decodes two rows.
//
// Parameters:
//   - start: the start of the file.
func probeAlias(start []byte) int {
	at := 10
	next := func(i int) int {
		if i < len(start) {
			return int(start[i])
		}
		return 0
	}
	width, height, bitsPerPixel := next(0)<<8|next(1), next(2)<<8|next(3), next(8)<<8|next(9)
	if width == 0 || height == 0 || bitsPerPixel != 24 && bitsPerPixel != 8 {
		return noForm
	}
	for range min(2, height) {
		for x := 0; x < width; {
			count := next(at)
			at++
			if count == 0 || x+count > width {
				return noForm
			}
			if at > len(start) {
				return avformat.ProbeScoreMax / 8
			}
			at += bitsPerPixel / 8
			x += count
		}
	}
	return usual
}

// The next functions examine the start of a file. Their parameter is this start.

func probeBRender(start []byte) int {
	const signature = "\x00\x00\x00\x12\x00\x00\x00\x08\x00\x00\x00\x02\x00\x00\x00\x02"
	kind := big.Uint32(start[16:])
	return choose(string(start[:16]) == signature && (kind == 3 || kind == 0x3D), avformat.ProbeScoreMax-10)
}

func probeBMP(start []byte) int {
	if headerSize := little.Uint32(start[14:]); string(start[:2]) != "BM" || headerSize < 12 || headerSize > 255 {
		return noForm
	}
	if little.Uint32(start[6:]) == 0 {
		return usual
	}
	return low
}

func probeDDS(start []byte) int {
	return choose(string(start[:8]) == "DDS \x7c\x00\x00\x00" && little.Uint32(start[8:]) != 0 && little.Uint32(start[12:]) != 0, sure)
}

func probeDPX(start []byte) int {
	const sizeAt = 0x304
	if len(start) < sizeAt+8 {
		return noForm
	}
	var order binary.ByteOrder = little
	if string(start[:4]) == "SDPX" {
		order = big
	} else if string(start[:4]) != "XPDS" {
		return noForm
	}
	return choose(int32(order.Uint32(start[sizeAt:])) > 0 && int32(order.Uint32(start[sizeAt+4:])) > 0, usual)
}

func probeGEM(start []byte) int {
	at := func(i int) uint16 { return big.Uint16(start[i:]) }
	version, headerSize, planes, patternSize := at(0), at(2), at(4), at(6)
	if version < 1 || version > 3 || headerSize < 8 || headerSize > 779 || planes < 1 || planes > 32 || patternSize < 1 || patternSize > 8 ||
		at(8) == 0 || at(10) == 0 || at(12) == 0 || at(14) == 0 {
		return noForm
	}
	switch string(start[16:20]) {
	case "STTT", "TIMG", "XIMG":
		return usual
	}
	return low
}

func probeGIF(start []byte) int {
	signature := string(start[:6])
	return choose((signature == "GIF87a" || signature == "GIF89a") && little.Uint16(start[6:]) != 0 && little.Uint16(start[8:]) != 0, sure)
}

func probeJPEGXL(start []byte) int {
	if bytes.HasPrefix(start, []byte(jpegxl.Container)) {
		return usual
	}
	if !bytes.HasPrefix(start, []byte(jpegxl.Codestream)) {
		return noForm
	}
	_, err := jpegxl.Parse(start, jpegxl.Level5)
	return choose(err == nil, avformat.ProbeScoreMax-2)
}

func probePCX(start []byte) int {
	const headerSize = 128
	if len(start) < headerSize || start[0] != 10 || start[1] > 5 || start[2] > 1 || bits.OnesCount8(start[3]) != 1 || start[3] > 8 ||
		little.Uint16(start[4:]) > little.Uint16(start[8:]) || little.Uint16(start[6:]) > little.Uint16(start[10:]) || start[64] != 0 {
		return noForm
	}
	if len(bytes.Trim(start[74:headerSize], "\x00")) > 0 {
		return low
	}
	return usual
}

func probePhotoCD(start []byte) int {
	const at = 0x800
	return choose(string(start[:7]) == "PCD_OPA" || len(start) >= at+7 && string(start[at:at+7]) == "PCD_IPI", sure)
}

func probePSD(start []byte) int {
	if string(start[:6]) != "8BPS\x00\x01" {
		return noForm
	}
	score := avformat.ProbeScoreExtension + 2
	if string(start[6:12]) == "\x00\x00\x00\x00\x00\x00" {
		score++
	}
	if mode := big.Uint16(start[24:]); mode <= 9 && mode != 5 && mode != 6 {
		score++
	}
	return score
}

func probeQuickDraw(start []byte) int {
	const version = "\x00\x11\x02\xff\x0c\x00"
	// examine tells if the header is at a position.
	examine := func(at int) bool {
		return len(start) >= at+16 && string(start[at+10:at+16]) == version && big.Uint16(start[at+8:]) != 0 && big.Uint16(start[at+6:]) != 0
	}
	switch {
	case examine(512):
		return avformat.ProbeScoreMax * 3 / 4
	case examine(0):
		return low
	}
	return noForm
}

func probeQOI(start []byte) int {
	return choose(string(start[:4]) == "qoif" && big.Uint32(start[4:]) != 0 && big.Uint32(start[8:]) != 0 &&
		(start[12] == 3 || start[12] == 4) && start[13] <= 1, sure)
}

func probeRW2(start []byte) int {
	return choose(string(start[:4]) == "IIU\x00" && little.Uint32(start[4:]) >= 8, avformat.ProbeScoreMax)
}

func probeSGI(start []byte) int {
	dimensions := big.Uint16(start[4:])
	return choose(big.Uint16(start) == 474 && start[2] <= 1 && start[3] >= 1 && start[3] <= 3 && dimensions >= 1 && dimensions <= 7, usual)
}

func probeWebP(start []byte) int {
	return choose(string(start[:4]) == "RIFF" && string(start[8:12]) == "WEBP", sure)
}

func probeXBM(start []byte) int {
	if string(start[:20]) == "/* XBM X10 format */" {
		return avformat.ProbeScoreMax
	}
	return choose(string(start[:7]) == "#define", sure)
}

// These are the markers of a JPEG picture.
const (
	markerTEM  = 0x01
	markerSOF0 = 0xC0
	markerSOF3 = 0xC3
	markerSOF5 = 0xC5
	markerSOF7 = 0xC7
	markerJPG  = 0xC8
	markerSOI  = 0xD8
	markerEOI  = 0xD9
	markerSOS  = 0xDA
	markerDQT  = 0xDB
	markerAPP0 = 0xE0
	markerAPP1 = 0xE1
	markerAPPF = 0xEF
	markerCOM  = 0xFE
)

// probeJPEG examines the order of the markers.
//
// Parameters:
//   - start: the start of the file.
func probeJPEG(start []byte) int {
	if len(start) < 3 || start[0] != 0xFF || start[1] != markerSOI || string(start[2:min(len(start), 4)]) == "\xff\xf7" {
		return noForm
	}
	at := func(i int) byte {
		if i < len(start) {
			return start[i]
		}
		return 0
	}
	state, hasHeader := byte(markerSOI), 0
	for i := 2; i < len(start)-1; i++ {
		if start[i] != 0xFF {
			continue
		}
		c := at(i + 1)
		size := int(at(i+2))<<8 | int(at(i+3))
		skip := size + 1
		name := string([]byte{at(i + 4), at(i + 5), at(i + 6), at(i + 7)})
		switch {
		case c == markerSOI:
			return noForm
		case c >= markerSOF0 && c <= markerSOF3 || c >= markerSOF5 && c <= markerSOF7:
			if state != markerSOI {
				return noForm
			}
			state = markerSOF0
		case c == markerSOS:
			if state != markerSOF0 && state != markerSOS {
				return noForm
			}
			state = markerSOS
		case c == markerEOI:
			if state != markerSOS {
				return noForm
			}
			state, skip = markerEOI, 0
		case c == markerAPP0 && name == "JFIF" || c == markerAPP1 && name == "Exif":
			hasHeader = 1
		case c >= markerAPP0 && c <= markerAPPF || c == markerDQT || c == markerCOM:
		case c > markerTEM && c < markerSOF0 || c == markerJPG:
			return noForm
		default:
			skip = 0
		}
		i += skip
	}
	switch state {
	case markerEOI:
		return usual
	case markerSOS:
		return avformat.ProbeScoreExtension/2 + hasHeader
	}
	return avformat.ProbeScoreExtension/8 + 1
}

// probePNG examines the chunks. After a complete picture there must be the next picture. Otherwise the file has a different
// format, and the PNG picture is only at its start.
//
// Parameters:
//   - start: the start of the file.
func probePNG(start []byte) int {
	const signature = "\x89PNG\r\n\x1a\n"
	if !bytes.HasPrefix(start, []byte(signature)) {
		return noForm
	}
	const chunkSize = 12 // Without the contents.
	for rest := start[len(signature):]; len(rest) >= chunkSize; {
		size := int64(big.Uint32(rest))
		if size > int64(len(rest)-chunkSize) {
			break
		}
		isEnd := string(rest[4:8]) == "IEND"
		rest = rest[chunkSize+size:]
		if isEnd {
			n := min(len(rest), len(signature))
			if string(rest[:n]) != signature[:n] {
				return avformat.ProbeScoreRetry
			}
			rest = rest[n:]
		}
	}
	return sure
}

// probeSVG examines the first lines of an XML file.
//
// Parameters:
//   - start: the start of the file.
func probeSVG(start []byte) int {
	text := bytes.TrimLeft(start, " \t\n\v\f\r")
	isSVG := func() bool { return bytes.HasPrefix(text, []byte("<svg")) }
	switch {
	case len(text) <= 5:
		return noForm
	case isSVG():
		return usual
	case !bytes.HasPrefix(start, []byte("<?xml")) && !bytes.HasPrefix(text, []byte("<!--")):
		return noForm
	}
	for {
		end := bytes.IndexAny(text, "\r\n")
		if end < 0 {
			return noForm
		}
		if text[end] == '\r' { // One or more of these characters can be before the end of a line.
			for end < len(text) && text[end] == '\r' {
				end++
			}
			if end < len(text) && text[end] == '\n' {
				end++
			}
		} else {
			end++
		}
		if text = text[end:]; len(text) <= 4 {
			return noForm
		}
		if isSVG() {
			return usual
		}
	}
}

// probePNM examines the start of a picture of the PNM family.
//
// Parameters:
//   - start: the start of the file.
//   - types: the possible characters after the letter P.
func probePNM(start []byte, types string) int {
	if start[0] != 'P' || !strings.Contains(types, string(rune(start[1]))) {
		return noForm
	}
	text := bytes.TrimLeft(start[2:], "\r")
	return choose(len(text) > 1 && text[0] == '\n' && (text[1] == '#' || text[1] >= '0' && text[1] <= '9'), avformat.ProbeScoreExtension+2)
}

// probeXWD examines all fields of the header, because the format has no signature.
//
// Parameters:
//   - start: the start of the file.
func probeXWD(start []byte) int {
	const headerSize = 100
	if len(start) < headerSize {
		return noForm
	}
	at := func(i int) uint32 { return big.Uint32(start[i:]) }
	// unit tells if a number of bits is 8, 16 or 32.
	unit := func(v uint32) bool { return v == 8 || v == 16 || v == 32 }
	const version, pixmap = 7, 2
	depth, width, height, rowUnit, bitsPerPixel := at(12), at(16), at(20), at(40), at(44)
	if at(0) < headerSize || at(4) != version || at(8) != pixmap || depth < 1 || depth > 32 || width == 0 || height == 0 ||
		at(28) > 1 || !unit(at(32)) || at(36) > 1 || !unit(rowUnit) || bitsPerPixel < 1 || bitsPerPixel > 32 || at(68) > 256 {
		return noForm
	}
	if rowSize := (width*bitsPerPixel + rowUnit - 1) &^ (rowUnit - 1) >> 3; at(48) < rowSize {
		return noForm
	}
	return avformat.ProbeScoreMax/2 + 1
}
