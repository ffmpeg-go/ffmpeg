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

	"github.com/ffmpeg-go/ffmpeg/avcodec/nal"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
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
	timing       []byte // The message about the time of the picture. It is nil if there is none.
	period       bool   // A new period starts, from which the decoding times count.
	recovery     int    // The number of frames until the picture is correct, or -1 if the message is absent.
	encoderBuild int    // The version of the encoder x264, or -1.

	removalDelay, outputDelay int // The times in units of the stream. The value removalDelay is -1 if it is not known.
	structure                 int
}

// newMessages returns the state before the first message of a picture.
func newMessages() messages { return messages{recovery: -1, encoderBuild: -1, removalDelay: -1} }

// add reads the messages of one NAL unit.
//
// Parameters:
//   - payload: the unit without its header and without the bytes that prevent an incorrect start code.
//   - sets: the parameter sets.
func (m *messages) add(payload []byte, sets *ParameterSets) {
	for kind, data := range nal.Messages(payload) {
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
		}
	}
}
