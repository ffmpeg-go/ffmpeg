// RTP payload types
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtp.c in FFmpeg 9.1.

package rtp

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// FirstDynamic is the first payload type that has no fixed codec. The description of the session tells its codec.
const FirstDynamic = 96

// payload is a payload type with a fixed codec.
type payload struct {
	number   int
	name     string
	kind     avcodec.MediaType
	id       avcodec.ID // It is empty if the program does not know the codec.
	rate     int        // The clock rate in Hz of an audio codec, or zero if each rate is possible.
	channels int        // The number of audio channels, or zero if each number is possible.
}

// payloads lists the payload types of RFC 3551. A number from 72 to 76 is not possible, because RTCP uses these values.
var payloads = []payload{
	{0, "PCMU", avcodec.Audio, "pcm_mulaw", 8000, 1},
	{3, "GSM", avcodec.Audio, "", 8000, 1},
	{4, "G723", avcodec.Audio, "g723_1", 8000, 1},
	{5, "DVI4", avcodec.Audio, "", 8000, 1},
	{6, "DVI4", avcodec.Audio, "", 16000, 1},
	{7, "LPC", avcodec.Audio, "", 8000, 1},
	{8, "PCMA", avcodec.Audio, "pcm_alaw", 8000, 1},
	{9, "G722", avcodec.Audio, "adpcm_g722", 8000, 1},
	{10, "L16", avcodec.Audio, "pcm_s16be", 44100, 2},
	{11, "L16", avcodec.Audio, "pcm_s16be", 44100, 1},
	{12, "QCELP", avcodec.Audio, "qcelp", 8000, 1},
	{13, "CN", avcodec.Audio, "", 8000, 1},
	{14, "MPA", avcodec.Audio, "mp2", 0, 0},
	{14, "MPA", avcodec.Audio, "mp3", 0, 0},
	{15, "G728", avcodec.Audio, "g728", 8000, 1},
	{16, "DVI4", avcodec.Audio, "", 11025, 1},
	{17, "DVI4", avcodec.Audio, "", 22050, 1},
	{18, "G729", avcodec.Audio, "", 8000, 1},
	{25, "CelB", avcodec.Video, "", 0, 0},
	{26, "JPEG", avcodec.Video, "mjpeg", 0, 0},
	{28, "nv", avcodec.Video, "", 0, 0},
	{31, "H261", avcodec.Video, "h261", 0, 0},
	{32, "MPV", avcodec.Video, "mpeg1video", 0, 0},
	{32, "MPV", avcodec.Video, "mpeg2video", 0, 0},
	{33, "MP2T", avcodec.Data, "mpegts", 0, 0},
	{34, "H263", avcodec.Video, "h263", 0, 0},
}

// payloadNumber returns the payload type for a stream.
//
// Parameters:
//   - p: the format of the stream.
//   - oldH263: use the fixed payload type for H.263. It has the older format of RFC 2190.
//   - index: the value to add to the first dynamic number. If it is negative, it depends on the type of the stream.
func payloadNumber(p *avcodec.Parameters, oldH263 bool, index int) int {
	for i := range payloads {
		e := &payloads[i]
		if e.id != p.ID || e.id == "" || e.id == "h263" && !oldH263 {
			continue
		}
		// The number for G.722 has a rate of 8000 Hz, although the sample rate is 16000 Hz. Refer to RFC 3551, section 4.5.2.
		special := p.ID == "adpcm_g722" && p.SampleRate == 16000 && p.Layout.Channels == 1
		if special || p.Type != avcodec.Audio ||
			(e.rate == 0 || e.rate == p.SampleRate) && (e.channels == 0 || e.channels == p.Layout.Channels) {
			return e.number
		}
	}
	if index < 0 {
		if index = 0; p.Type == avcodec.Audio {
			index = 1
		}
	}
	return FirstDynamic + index
}

// payloadName returns the name of a fixed payload type, or an empty text.
//
// Parameters:
//   - number: the payload type.
func payloadName(number int) string {
	for i := range payloads {
		if payloads[i].number == number {
			return payloads[i].name
		}
	}
	return ""
}

// describePayload sets the format of a stream with a fixed payload type. The result is false if the program does not know it.
//
// Parameters:
//   - number: the payload type.
//   - p: the format of the stream.
func describePayload(number int, p *avcodec.Parameters) bool {
	for i := range payloads {
		e := &payloads[i]
		if e.number != number || e.id == "" {
			continue
		}
		p.Type, p.ID = e.kind, e.id
		if e.channels > 0 {
			p.Layout = avutil.ChannelLayout{Channels: e.channels}
		}
		if e.rate > 0 {
			p.SampleRate = e.rate
		}
		return true
	}
	return false
}

// codecNamed returns the codec for the name of a fixed payload type, or an empty identifier.
//
// Parameters:
//   - name: the name. The function ignores the difference between capital letters and small letters.
//   - kind: the type of the stream.
func codecNamed(name string, kind avcodec.MediaType) avcodec.ID {
	for i := range payloads {
		if e := &payloads[i]; e.kind == kind && strings.EqualFold(e.name, name) {
			return e.id
		}
	}
	return ""
}

// TypeOf returns the type of the media for a fixed payload type. It is [avcodec.Unknown] if FFmpeg does not know the format.
//
// Parameters:
//   - number: the payload type.
func TypeOf(number int) avcodec.MediaType {
	for _, p := range payloads {
		if p.number == number && p.id != "" {
			return p.kind
		}
	}
	return avcodec.Unknown
}
