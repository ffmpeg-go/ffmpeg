// HEVC settings and messages of the decoder
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/hevcdec.c and hevc/sei.c in FFmpeg 9.1.

package hevc

import (
	"math"
	"runtime"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avcodec/sei"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// settings has the options of the decoder.
type settings struct {
	threads     int  // The number of pictures that the decoder decodes at the same time.
	recommended bool // Also apply the recommended window for the display to the pictures.
	skip        avcodec.Discard
	skipFilter  avcodec.Discard // The pictures without the two filters.
	showDamaged bool            // Also show the pictures before the first correct one.
	crop        bool            // Remove the invisible parts of the pictures. If not, the frames tell their size.
	unaligned   bool            // Remove all invisible columns, although this moves the rows to addresses that are slow.
}

// readSettings reads the options.
//
// Parameters:
//   - o: the options.
func readSettings(o *avutil.Options) settings {
	flags := avcodec.ReadFlags(o)
	s := settings{
		threads:     o.NamedInt("threads", 0, 0, 1<<16, map[string]int{"auto": 0}),
		recommended: o.Bool("apply_defdispwin", false) || o.Bool("strict-displaywin", false),
		skip:        avcodec.ReadDiscard(o, "skip_frame"),
		skipFilter:  avcodec.ReadDiscard(o, "skip_loop_filter"),
		showDamaged: flags&avcodec.FlagOutputCorrupt != 0,
		crop:        o.Bool("apply_cropping", true),
		unaligned:   flags&avcodec.FlagUnaligned != 0,
	}
	if s.threads == 0 {
		s.threads = runtime.GOMAXPROCS(0)
	}
	if flags&avcodec.FlagLowDelay != 0 {
		s.threads = 1 // Each packet immediately supplies its picture.
	}
	return s
}

// isUnreferenced tells if no other picture of the same temporal layer uses the pictures with a type.
//
// Parameters:
//   - kind: the type of the unit.
func isUnreferenced(kind int) bool { return kind < unitBrokenLink && kind%2 == 0 }

// isRandomAccess tells if decoding can start at the pictures with a type.
//
// Parameters:
//   - kind: the type of the unit.
func isRandomAccess(kind int) bool { return kind >= unitBrokenLink && kind <= unitKeyLast }

// discards tells if a level of [avcodec.Discard] includes a slice.
//
// Parameters:
//   - level: the level.
//   - h: the header.
//   - isKey: true if the picture is a key picture.
func discards(level avcodec.Discard, h *RawSlice, isKey bool) bool {
	return level >= avcodec.DiscardAll ||
		level >= avcodec.DiscardNonKey && !isKey ||
		level >= avcodec.DiscardNonIntra && h.SliceType != sliceI ||
		level >= avcodec.DiscardBidirectional && h.SliceType == sliceB ||
		level >= avcodec.DiscardUnreferenced && isUnreferenced(h.NALUnitType)
}

// These are the types of the messages that only the decoder uses.
const (
	messageRecoveryPoint = 6
	messageTimecode      = 136
)

// timecode is the time of a picture from a clock.
type timecode struct {
	hours, minutes, seconds, frame int
	drops                          bool // The clock ignores some numbers of frames.
}

// messages has the information from the messages in the stream. It stays valid until a different message replaces it.
type messages struct {
	common       sei.Messages
	recovery     int // The distance from the current picture to the first correct one in the output sequence.
	hasRecovery  bool
	times        []timecode
	hasTimecodes bool // The stream has times for one or more pictures.
}

// readMessages reads the messages of one NAL unit.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
func (d *decoder) readMessages(payload []byte) {
	d.headers.readMessages(payload)
	m := &d.messages
	for kind, data := range nal.Messages(payload) {
		m.common.Add(kind, data)
		r := bitio.NewReader(data)
		switch kind {
		case messageRecoveryPoint:
			if count := int(r.SE()); count >= math.MinInt16 && count <= math.MaxInt16 {
				m.recovery, m.hasRecovery = count, true
			}
		case messageTimecode:
			m.readTimecodes(&r)
		}
	}
}

// readTimecodes reads the times of the current picture.
//
// Parameters:
//   - r: the message.
func (m *messages) readTimecodes(r *bitio.Reader) {
	m.times, m.hasTimecodes = make([]timecode, r.Bits(2)), true
	for i := range m.times {
		if !r.Flag() {
			continue
		}
		t := &m.times[i]
		r.Skip(6)
		isFull := r.Flag()
		r.Skip(1)
		t.drops, t.frame = r.Flag(), int(r.Bits(9))
		// Each value can be absent if the time is not full. Then the subsequent values are absent too.
		for _, value := range []struct {
			to         *int
			bits, most int
		}{{&t.seconds, 6, 59}, {&t.minutes, 6, 59}, {&t.hours, 5, 23}} {
			if !isFull && !r.Flag() {
				break
			}
			*value.to = min(int(r.Bits(value.bits)), value.most)
		}
		r.Skip(int(r.Bits(5)))
	}
}

// attach adds the information to a frame.
//
// Parameters:
//   - f: the frame.
//   - rate: the frame rate of the stream.
func (m *messages) attach(f *avutil.Frame, rate avutil.Rational) {
	m.common.Attach(f)
	if mode := m.common.StereoMode(); mode != "" {
		f.Metadata.Set("stereo_mode", mode)
	}
	if !m.hasTimecodes {
		return
	}
	codes := avcodec.FrameTimecodes{Count: len(m.times)}
	for i, t := range m.times {
		codes.Codes[i] = avutil.NewBinaryTimecode(rate, t.drops, t.hours, t.minutes, t.seconds, t.frame)
		f.Metadata.Set("timecode", codes.Codes[i].Text(rate))
	}
	f.SideData = append(f.SideData, codes)
	m.times = nil
}
