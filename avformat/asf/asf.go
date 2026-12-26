// The common parts of the demuxer and the muxers for ASF
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/asf.c, libavformat/asf_tags.c and libavformat/asf.h in FFmpeg 9.1.

// Package asf reads and writes ASF files. These are the files of Windows Media, with the extensions .asf, .wma and .wmv.
//
// A file is a list of objects. An object starts with an identifier of 16 bytes and its size. The first object is the header,
// and it contains other objects. The second object contains the packets, which usually have equal sizes. A packet contains
// parts of one or more media objects, which are the packets of the streams.
package asf

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

// These are the identifiers of the objects.
const (
	guidHeader            = "\x30\x26\xB2\x75\x8E\x66\xCF\x11\xA6\xD9\x00\xAA\x00\x62\xCE\x6C"
	guidFile              = "\xA1\xDC\xAB\x8C\x47\xA9\xCF\x11\x8E\xE4\x00\xC0\x0C\x20\x53\x65"
	guidStream            = "\x91\x07\xDC\xB7\xB7\xA9\xCF\x11\x8E\xE6\x00\xC0\x0C\x20\x53\x65"
	guidExtendedStream    = "\xCB\xA5\xE6\x14\x72\xC6\x32\x43\x83\x99\xA9\x69\x52\x06\x5B\x5A"
	guidContent           = "\x33\x26\xB2\x75\x8E\x66\xCF\x11\xA6\xD9\x00\xAA\x00\x62\xCE\x6C"
	guidExtendedContent   = "\x40\xA4\xD0\xD2\x07\xE3\xD2\x11\x97\xF0\x00\xA0\xC9\x5E\xA8\x50"
	guidCodecs            = "\x40\x52\xD1\x86\x1D\x31\xD0\x11\xA3\xA4\x00\xA0\xC9\x03\x48\xF6"
	guidData              = "\x36\x26\xB2\x75\x8E\x66\xCF\x11\xA6\xD9\x00\xAA\x00\x62\xCE\x6C"
	guidExtension         = "\xB5\x03\xBF\x5F\x2E\xA9\xCF\x11\x8E\xE3\x00\xC0\x0C\x20\x53\x65"
	guidIndex             = "\x90\x08\x00\x33\xB1\xE5\xCF\x11\x89\xF4\x00\xA0\xC9\x03\x49\xCB"
	guidMetadata          = "\xEA\xCB\xF8\xC5\xAF\x5B\x77\x48\x84\x67\xAA\x8C\x44\xFA\x4C\xCA"
	guidMetadataLibrary   = "\x94\x1C\x23\x44\x98\x94\xD1\x49\xA1\x41\x1D\x13\x4E\x45\x70\x54"
	guidMarkers           = "\x01\xCD\x87\xF4\x51\xA9\xCF\x11\x8E\xE6\x00\xC0\x0C\x20\x53\x65"
	guidLanguages         = "\xA9\x46\x43\x7C\xE0\xEF\xFC\x4B\xB2\x29\x39\x3E\xDE\x41\x5C\x85"
	guidEncryption        = "\xFB\xB3\x11\x22\x23\xBD\xD2\x11\xB4\xB7\x00\xA0\xC9\x55\xFC\x6E"
	guidExtendedEncrypted = "\x14\xE6\x8A\x29\x22\x26\x17\x4C\xB9\x35\xDA\xE0\x7E\xE9\x28\x9C"
	guidExclusion         = "\x40\x5A\x46\xD1\x79\x5A\x38\x43\xB7\x1B\xE3\x6B\x8F\xD6\xC2\x49"
)

// These are the identifiers of the types of streams.
const (
	guidAudio         = "\x40\x9E\x69\xF8\x4D\x5B\xCF\x11\xA8\xFD\x00\x80\x5F\x5C\x44\x2B"
	guidVideo         = "\xC0\xEF\x19\xBC\x4D\x5B\xCF\x11\xA8\xFD\x00\x80\x5F\x5C\x44\x2B"
	guidJPEG          = "\x00\xE1\x1B\xB6\x4E\x5B\xCF\x11\xA8\xFD\x00\x80\x5F\x5C\x44\x2B"
	guidCommand       = "\xC0\xCF\xDA\x59\xE6\x59\xD0\x11\xA3\xAC\x00\xA0\xC9\x03\x48\xF6"
	guidEmbedded      = "\xE2\x65\xFB\x3A\xEF\x47\xF2\x40\xAC\x2C\x70\xA9\x0D\x71\xD3\x43"
	guidEmbeddedAudio = "\x9D\x8C\x17\x31\xE1\x03\x28\x45\xB5\x82\x3D\xF9\xDB\x22\xF5\x03"
)

// These identifiers are values in the objects that the muxers write.
const (
	guidNoConcealment = "\x00\x57\xFB\x20\x55\x5B\xCF\x11\xA8\xFD\x00\x80\x5F\x5C\x44\x2B"
	guidSpreadAudio   = "\x50\xCD\xC3\xBF\x8F\x61\xCF\x11\x8B\xB2\x00\xAA\x00\xB4\xE2\x20"
	guidExtensionKind = "\x11\xD2\xD3\xAB\xBA\xA9\xCF\x11\x8E\xE6\x00\xC0\x0C\x20\x53\x65"
	guidCodecsKind    = "\x41\x52\xD1\x86\x1D\x31\xD0\x11\xA3\xA4\x00\xA0\xC9\x03\x48\xF6"
	guidMarkersKind   = "\x20\xDB\xFE\x4C\xF6\x75\xCF\x11\x9C\x0F\x00\xA0\xC9\x03\x49\xCB"
	guidByLanguage    = "\x00\x2A\xE2\xD6\xDA\x35\xD1\x11\x90\x34\x00\xA0\xC9\x03\x49\xBE"
	guidNone          = "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"
)

const (
	objectHeaderSize = 24  // The size of the identifier and the size of an object.
	noLanguage       = 128 // The number of the language if the stream has none.
	streamCount      = 128 // The number of streams that the format can have.

	ticksPerMillisecond = 10_000
	ticksPerSecond      = 10_000_000

	// epoch is the difference between the years 1601 and 1970 in microseconds. The dates in the file start in the year 1601.
	epoch = 11_644_473_600_000_000
)

// ticks is the unit of the times in the header.
var ticks = avutil.Rational{Num: 1, Den: ticksPerSecond}

// MetadataNames gives the general names of the tags.
var MetadataNames = []avutil.TagName{
	{Native: "WM/AlbumArtist", Generic: "album_artist"},
	{Native: "WM/AlbumTitle", Generic: "album"},
	{Native: "Author", Generic: "artist"},
	{Native: "Description", Generic: "comment"},
	{Native: "WM/Composer", Generic: "composer"},
	{Native: "WM/EncodedBy", Generic: "encoded_by"},
	{Native: "WM/EncodingSettings", Generic: "encoder"},
	{Native: "WM/Genre", Generic: "genre"},
	{Native: "WM/Language", Generic: "language"},
	{Native: "WM/OriginalFilename", Generic: "filename"},
	{Native: "WM/PartOfSet", Generic: "disc"},
	{Native: "WM/SetSubTitle", Generic: "disc_subtitle"},
	{Native: "WM/Publisher", Generic: "publisher"},
	{Native: "WM/Tool", Generic: "encoder"},
	{Native: "WM/TrackNumber", Generic: "track"},
	{Native: "WM/MediaStationCallSign", Generic: "service_provider"},
	{Native: "WM/MediaStationName", Generic: "service_name"},
}

// descriptor describes the format.
var descriptor = avformat.Descriptor{Name: "asf", LongName: "ASF (Advanced / Active Streaming Format)"}
