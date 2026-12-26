// Messages in H.264 streams
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_sei.c and h2645_sei.c in FFmpeg 9.1.

package h264

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avcodec/sei"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of messages.
const (
	messageBufferingPeriod = 0
	messagePictureTiming   = 1
	messageUnregistered    = 5
	messageRecoveryPoint   = 6
)

// These are the structures of a picture in a message about its time.
const (
	pictureFrame = iota
	pictureTopField
	pictureBottomField
	pictureTopBottom
	pictureBottomTop
	pictureTopBottomTop
	pictureBottomTopBottom
	pictureTwoTimes
	pictureThreeTimes
)

// messages contains the information from the messages of one picture.
type messages struct {
	common sei.Messages

	timing       []byte // The message about the time of the picture. It is nil if there is none.
	period       bool   // A new period starts, from which the decoding times count.
	recovery     int    // The number of frames until the picture is correct, or -1 if the message is absent.
	encoderBuild int    // The version of the encoder x264, or -1.

	removalDelay, outputDelay int // The times in units of the stream. The value removalDelay is -1 if it is not known.
	structure                 int
	clockTypes                int        // One bit for each type of picture in the times: 1 is progressive, and 2 is interlaced.
	times                     []timecode // The times of the fields.
}

// timecode is the time of a field from a clock.
type timecode struct {
	hours, minutes, seconds, frame int
	drops                          bool // The clock ignores some numbers of frames.
}

// newMessages returns the state before the first message of a picture.
func newMessages() messages {
	return messages{common: sei.Messages{H264: true}, recovery: -1, encoderBuild: -1, removalDelay: -1}
}

// next prepares for the messages of the next picture.
func (m *messages) next() {
	common := m.common
	common.Reset()
	*m = newMessages()
	m.common = common
}

// add reads the messages of one NAL unit.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
//   - sets: the parameter sets.
func (m *messages) add(payload []byte, sets *ParameterSets) {
	for kind, data := range nal.Messages(payload) {
		m.common.Add(kind, data)
		r := bitio.NewReader(data)
		switch kind {
		case messagePictureTiming:
			m.timing = data
		case messageBufferingPeriod:
			if id := r.UE(); id < mostSPS && sets.SPS[id] != nil {
				m.period = true
			}
		case messageRecoveryPoint:
			if count := r.UE(); count < 1<<16 {
				m.recovery = int(count)
			}
		case messageUnregistered:
			const identifier = 16
			if len(data) > identifier {
				m.readEncoder(string(data[identifier:]))
			}
		}
	}
}

// readEncoder finds the version of the encoder x264.
//
// Parameters:
//   - text: the text of the encoder.
func (m *messages) readEncoder(text string) {
	build := 0
	if n, _ := fmt.Sscanf(text, "x264 - core %d", &build); n == 1 && build > 0 {
		m.encoderBuild = build
		if strings.HasPrefix(text, "x264 - core 0000") {
			m.encoderBuild = 67
		}
	}
}

// useTiming reads the message about the time of the picture, for which the parameter set is necessary.
//
// Parameters:
//   - s: the parameter set of the picture.
func (m *messages) useTiming(s *SPS) {
	if m.timing == nil {
		return
	}
	r := bitio.NewReader(m.timing)
	if s.HasNALModel || s.HasVCLModel {
		m.removalDelay, m.outputDelay = int(r.Bits(s.RemovalDelayBits)), int(r.Bits(s.OutputDelayBits))
	}
	if s.HasPictureTiming {
		if m.structure = int(r.Bits(4)); m.structure > pictureThreeTimes {
			m.timing = nil
			return
		}
		m.readClocks(&r, s)
	}
}

// clockCounts is the number of times for each structure of a picture.
var clockCounts = [9]int{1, 1, 1, 2, 2, 3, 3, 2, 3}

// readClocks reads the times of the fields.
//
// Parameters:
//   - r: the message, after the structure.
//   - s: the parameter set of the picture.
func (m *messages) readClocks(r *bitio.Reader, s *SPS) {
	m.clockTypes, m.times = 0, nil
	for range clockCounts[m.structure] {
		if !r.Flag() {
			continue
		}
		var t timecode
		m.clockTypes |= 1 << r.Bits(2)
		r.Skip(1)
		counting := r.Bits(5)
		isFull := r.Flag()
		r.Skip(1)
		t.drops = r.Flag() && counting > 1 && counting < 7
		t.frame = int(r.Bits(8))
		// Each value can be absent if the time is not full. Then the subsequent values are absent too.
		for _, value := range []struct {
			to   *int
			bits int
		}{{&t.seconds, 6}, {&t.minutes, 6}, {&t.hours, 5}} {
			if !isFull && !r.Flag() {
				break
			}
			*value.to = int(r.Bits(value.bits))
		}
		r.Skip(s.TimeOffsetBits)
		m.times = append(m.times, t)
	}
}
