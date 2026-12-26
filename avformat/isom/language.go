// Codes of subtitles, data, languages and types of tracks in MP4 and QuickTime files
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2002 Francois Revol <revol@free.fr>
// Copyright (c) 2006 Baptiste Coudurier <baptiste.coudurier@free.fr>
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

// Ported to Go from libavformat/isom.c in FFmpeg 9.1.

package isom

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// SubtitleTags lists the codes of the subtitle sample descriptions. The first code of a codec is the usual one.
var SubtitleTags = avformat.ParseTags(`
mov_text: text tx3g
eia_608: c608
`)

// DataTags lists the codes of the sample descriptions for other data.
var DataTags = avformat.ParseTags(`
bin_data: gpmd
itut_t35: it35
`)

// languages lists the languages that old QuickTime files represent by a number.
var languages = [...]string{
	"eng", "fra", "ger", "ita", "dut", "sve", "spa", "dan", "por", "nor", "heb", "jpn", "ara", "fin", "gre", "ice",
	"mlt", "tur", "hr ", "chi", "urd", "hin", "tha", "kor", "lit", "pol", "hun", "est", "lav", "smi", "fo ", "per",
	"rus", "chi", "", "iri", "alb", "ron", "ces", "slk", "slv", "yid", "sr ", "mac", "bul", "ukr", "bel", "uzb", "kaz",
	"aze", "aze", "arm", "geo", "mol", "kir", "tgk", "tuk", "mon", "", "pus", "kur", "kas", "snd", "tib", "nep", "san",
	"mar", "ben", "asm", "guj", "pa ", "ori", "mal", "kan", "tam", "tel", "sin", "bur", "khm", "lao", "vie", "ind",
	"tgl", "may", "may", "amh", "tir", "orm", "som", "swa", "kin", "run", "nya", "mlg", "epo",
	128: "wel", "baq", "cat", "lat", "que", "grn", "aym", "tat", "uig", "dzo", "jav",
}

// Language returns the ISO 639 code of a language, or an empty text if the number is not known.
//
// Parameters:
//   - code: the number in the file. MP4 files use 5 bits for each letter.
func Language(code uint16) string {
	if code >= 0x400 && code != 0x7FFF {
		return string([]byte{byte(0x60 + code>>10&0x1F), byte(0x60 + code>>5&0x1F), byte(0x60 + code&0x1F)})
	}
	if int(code) >= len(languages) {
		return ""
	}
	return languages[code]
}

// LanguageCode returns the number of a language in a file. The second result is false if there is no number.
//
// Parameters:
//   - language: the ISO 639 code.
//   - mp4: true for MP4 files, and false for QuickTime files.
func LanguageCode(language string, mp4 bool) (code uint16, ok bool) {
	if !mp4 {
		for i, name := range languages {
			if name == language && name != "" {
				return uint16(i), true
			}
		}
		return 0, false
	}
	if language == "" {
		language = "und"
	}
	for i := range 3 {
		letter := byte(0)
		if i < len(language) {
			letter = language[i]
		}
		if letter -= 0x60; letter > 0x1F {
			return 0, false
		}
		code = code<<5 | uint16(letter)
	}
	return code, true
}

// Role connects the use of a track with its name in the kind box.
type Role struct {
	Disposition avformat.Disposition
	Name        string
}

// RoleScheme is the name of the scheme in the kind box to which [Roles] belong.
const RoleScheme = "urn:mpeg:dash:role:2011"

// Roles lists the uses of a track.
var Roles = []Role{
	{avformat.DispositionHearingImpaired | avformat.DispositionCaptions, "caption"},
	{avformat.DispositionComment, "commentary"},
	{avformat.DispositionVisualImpaired | avformat.DispositionDescriptions, "description"},
	{avformat.DispositionDub, "dub"},
	{avformat.DispositionForced, "forced-subtitle"},
}

// DispositionFor returns the disposition for a kind box. It is zero if the program does not know the use.
//
// Parameters:
//   - scheme: the scheme.
//   - name: the name of the use.
func DispositionFor(scheme, name string) (d avformat.Disposition) {
	if !strings.HasPrefix(scheme, RoleScheme) {
		return 0
	}
	for _, role := range Roles {
		if strings.HasPrefix(name, role.Name) {
			d |= role.Disposition
		}
	}
	return d
}
