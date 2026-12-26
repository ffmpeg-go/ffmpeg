// Detection of MP4 and QuickTime files
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// These are the scores of the probe.
const (
	weakScore   = 5
	commonScore = avformat.ProbeScoreMax - 5
)

// startScores gives a score for each atom that can be at the start of a file.
var startScores = map[string]int{
	"moov": avformat.ProbeScoreMax, "mdat": avformat.ProbeScoreMax, "pnot": avformat.ProbeScoreMax,
	"udta": avformat.ProbeScoreMax, "ftyp": avformat.ProbeScoreMax,

	// These names are words that other files can also contain.
	"ediw": commonScore, "wide": commonScore, "free": commonScore, "junk": commonScore, "pict": commonScore,
	"\x82\x82\x7f\x7d": avformat.ProbeScoreExtension - 5,
	"skip":             avformat.ProbeScoreExtension, "uuid": avformat.ProbeScoreExtension, "prfl": avformat.ProbeScoreExtension,
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) (score int) {
	movie, order := none, binary.BigEndian
	for offset := int64(0); offset+8 <= int64(len(start)); {
		data := start[offset:]
		size, least := int64(order.Uint32(data)), int64(8)
		if size == 1 && len(data) >= 16 {
			size, least = int64(order.Uint64(data[8:])), 16
		} else if size == 0 {
			size = int64(len(data))
		}
		if size < least {
			offset += 4
			continue
		}
		kind := string(data[4:8])
		value := startScores[kind]
		if kind == "moov" {
			movie = int(offset) + 4
		}
		if kind == "ftyp" && len(data) >= 12 {
			switch string(data[8:12]) {
			case "jp2 ", "jpx ", "jxl ": // Pictures have the same structure.
				value = weakScore
			}
		}
		score = max(score, value)
		if size > math.MaxInt64-offset {
			break
		}
		offset += size
	}
	if score <= avformat.ProbeScoreMax-50 || movie == none {
		return score
	}

	// A QuickTime file can contain an MPEG program stream. The demuxer for this format reads such a file.
	for i := movie; i < len(start)-16; i += 2 {
		if data := start[i:]; string(data[:4]) == "hdlr" && string(data[8:16]) == "mhlrMPEG" {
			return weakScore
		}
	}
	return score
}
