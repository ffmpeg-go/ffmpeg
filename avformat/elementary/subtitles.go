// Files with DVB subtitles or DVB teletext
// Copyright (c) 2015 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2016 Marton Balint <cus@passwd.hu>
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

// Ported to Go from libavformat/dvbsub.c, dvbtxt.c and rawdec.c in FFmpeg 9.1.

package elementary

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, d := range []struct {
		name, description string
		codec             avcodec.ID
		probe             func([]byte) int
		index             bool
	}{
		{"dvbsub", "raw dvbsub", avcodec.DVBSubtitle, probeDVBSubtitles, true},
		{"dvbtxt", "dvbtxt", avcodec.DVBTeletext, probeTeletext, false},
	} {
		avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
			Descriptor: avformat.Descriptor{Name: d.name, LongName: d.description, Options: raw.Options},
			Probe:      d.probe, GenericIndex: d.index, Open: subtitleOpener(d.codec),
		})
	}
}

// subtitleOpener returns the function that makes a demuxer for a subtitle codec.
//
// Parameters:
//   - codec: the codec.
func subtitleOpener(codec avcodec.ID) func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	return func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
		s := in.AddStream(avcodec.Parameters{Type: avcodec.Subtitle, ID: codec}, avutil.Rational{Num: 1, Den: 90000})
		s.Start = 0
		demuxer := raw.New(in, s, options)
		s.Parsing = avformat.ParseNone
		return demuxer, options.Err()
	}
}

// probeDVBSubtitles is the Probe function for DVB subtitles. It searches for a sequence of segments that has all necessary
// types.
//
// Parameters:
//   - data: the start of the file.
func probeDVBSubtitles(data []byte) int {
	const (
		header, start              = 6, 0x0F
		firstKind, lastKind, atEnd = 0x10, 0x14, 0x80
		necessaryKinds             = 4
		mostNecessary              = 5
	)
	most := 0
	for i, b := range data {
		if b != start {
			continue
		}
		var counts [lastKind - firstKind + 1]uint8
		segments := 0
		for rest := data[i:]; len(rest) > header && rest[0] == start; segments++ {
			if kind := rest[1]; kind >= firstKind && kind <= lastKind {
				counts[kind-firstKind]++
			} else if kind != atEnd {
				break
			}
			size := header + int(binary.BigEndian.Uint16(rest[4:]))
			if size > len(rest) {
				break
			}
			rest = rest[size:]
		}
		if min(counts[0], counts[1], counts[2], counts[necessaryKinds-1]) > 0 {
			most = max(most, segments)
		}
	}
	if most > mostNecessary {
		return avformat.ProbeScoreExtension
	}
	return 0
}

// probeTeletext is the Probe function for DVB teletext. It is for the packets in an MPEG transport stream, thus the size of
// the data must agree with the size of the transport packets.
//
// Parameters:
//   - data: the start of the file.
func probeTeletext(data []byte) int {
	const (
		packetSize, headerSize = 184, 45
		unitSize, unitLength   = 46, 0x2C
		stuffing               = 0xFF
	)
	if len(data) == 0 || (len(data)+headerSize)%packetSize != 0 {
		return 0
	}
	if id := data[0]; !(id >= 0x10 && id <= 0x1F || id >= 0x99 && id <= 0x9B) {
		return 0
	}
	for units := data[1:]; len(units) > 0; units = units[min(unitSize, len(units)):] {
		if kind := units[0]; kind != 2 && kind != 3 && kind != stuffing || len(units) > 1 && units[1] != unitLength {
			return 0
		}
	}
	return avformat.ProbeScoreMax / 2
}
