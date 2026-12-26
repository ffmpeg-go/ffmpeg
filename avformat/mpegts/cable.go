// Subtitles and alerts of cable television in the tables of transport streams
// Copyright (C) 2016 VideoLAN Authors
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

// Ported to Go from modules/demux/mpeg/ts_psi.c and modules/demux/mpeg/ts_psip.c in VLC 4.0 (development version).

package mpegts

import (
	"encoding/binary"
	"slices"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/captions"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// FFmpeg does not read these streams. This file adds them only for programs that have a registration of American television, and
// for alerts that a receiver must show.

const (
	pidCable           = 0x1FFB // The tables of American television.
	typeCableSubtitles = 0x82
	tableSubtitles     = 0xC6
	tableAlert         = 0xD8
)

// cableRegistrations are the registrations of the programs with the stream types of American television.
var cableRegistrations = []uint32{avformat.MakeTag("GA94"), avformat.MakeTag("SCTE"), registrationSCTE}

// isCableSubtitle tells if a stream has the subtitles of SCTE 27.
//
// Parameters:
//   - kind: the type of the stream.
func (t *programTable) isCableSubtitle(kind int) bool {
	return kind == typeCableSubtitles && slices.Contains(cableRegistrations, t.registration)
}

// readCableSubtitle makes a packet from a section with subtitles. Refer to [handler].
func (d *demuxer) readCableSubtitle(f *filter, h header, _ fields, section []byte) {
	s := d.streamWithCode(f.pid)
	if s == nil || d.out == nil || h.table != tableSubtitles {
		return
	}
	d.sendTimedSection(s, section)
	const hasParts, isImmediate, numberMask = 0x40, 0x40, 0xFFF
	message := section[4:]
	if section[3]&hasParts != 0 {
		if number := binary.BigEndian.Uint16(message[3:]) & numberMask; number > 0 {
			return // Only the first part has the time.
		}
		message = message[5:]
	}
	if len(message) < 8 || message[3]&isImmediate != 0 {
		return
	}
	// The message has only the low 32 bits of the time.
	start := int64(binary.BigEndian.Uint32(message[4:]))
	if clock := d.out.PTS; clock != avutil.NoTimestamp && start < clock-1<<31 {
		start += 1 << 32
	}
	d.out.PTS, d.out.DTS = start, start
}

// readAlert makes a packet from an emergency alert. It ignores alerts that are only for the receiver, and alerts that it already
// read. Refer to [handler].
func (d *demuxer) readAlert(f *filter, h header, body fields, _ []byte) {
	if h.table != tableAlert || d.out == nil {
		return
	}
	alert, ok := captions.ReadAlert(body)
	if !ok || alert.Priority != captions.PriorityHigh && alert.Priority != captions.PriorityMaximum || f.sections.unchanged(h) {
		return
	}
	s := d.streamWithCode(f.pid)
	if s == nil {
		s = d.newStream(f.pid)
		s.Type, s.ID = avcodec.Subtitle, "scte_18"
		for _, p := range d.in.Programs {
			d.in.AddToProgram(p.Code, s.Index)
		}
	}
	d.sendTimedSection(s, body)
	d.out.Duration = int64(alert.Duration/time.Second) * int64(timeBase.Den)
}
