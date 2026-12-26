// HLS playlists of the DASH muxer
// Copyright (c) 2014 Martin Storsjo
// Copyright (c) 2018 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/dashenc.c in FFmpeg 9.1.

package dash

import (
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/m3u8"
)

// The versions of the playlists.
const (
	playlistVersion = 6
	masterVersion   = 7
)

// audioGroup is the name of the group with all audio streams in the master playlist.
const audioGroup = "A1"

// playlistName returns the name of the playlist of a stream.
func (r *representation) playlistName() string { return fmt.Sprintf("media_%d.m3u8", r.index) }

// publishPlaylist writes the playlist of a stream, if the user wants playlists.
//
// Parameters:
//   - last: the stream is complete.
//   - next: the name of a segment that is not complete yet, or empty.
func (r *representation) publishPlaylist(last bool, next string) error {
	m := r.m
	segments, number := r.shown()
	if !m.playlists || len(segments) == 0 || r.container != mp4 {
		return nil
	}
	scale := float64(r.stream.TimeBase.Den)
	header := m3u8.Header{Version: playlistVersion, Cache: -1, Sequence: number}
	for _, s := range segments {
		if duration := float64(s.duration) / scale; float64(header.Target) <= duration {
			header.Target = int(math.RoundToEven(duration))
		}
	}
	w := &m3u8.Writer{}
	w.Header(header)
	if m.single {
		w.Map(r.initFile, &m3u8.Range{Size: r.header})
	} else {
		w.Map(r.initFile, nil)
	}
	date := 0.0
	for _, s := range segments {
		if date == 0 {
			if date = s.date; len(r.segments) == 1 {
				date = float64(m.started.Unix())
			}
		}
		s.date = date
		shown := m3u8.Segment{Address: s.file, Duration: float64(s.duration) / scale, Date: m3u8.Date(date)}
		if m.single {
			shown.Address, shown.Part = r.initFile, &s.Range
		}
		w.Segment(shown)
		date += shown.Duration
	}
	if next != "" {
		w.Prefetch(next)
	}
	if last {
		w.End()
	}
	return m.Tolerate(m.Write(m.directory+r.playlistName(), true, w.Bytes()))
}

// publishMaster writes the master playlist, if the user wants playlists.
//
// Parameters:
//   - last: the stream is complete.
func (m *muxer) publishMaster(last bool) error {
	if !m.playlists || m.masterWritten && (m.masterRate == 0 || m.representations[0].number%int64(m.masterRate) != 0) {
		return nil
	}
	w := &m3u8.Writer{}
	w.Version(masterVersion)
	kind := avcodec.Audio
	audioRate, audioCodecs := int64(0), ""
	if m.videos > 0 {
		kind = avcodec.Video
		audioRate, audioCodecs = m.writeAudio(w)
	}
	for _, r := range m.representations {
		if r.stream.Type != kind || r.container != mp4 {
			continue
		}
		v := m3u8.Variant{Address: r.playlistName(), Codecs: r.codec, Bandwidth: int(r.overhead + r.rate(last) + audioRate)}
		if kind == avcodec.Video {
			v.Width, v.Height = r.stream.Width, r.stream.Height
		}
		if audioRate > 0 {
			v.Audio = audioGroup
			v.Codecs += "," + audioCodecs
		}
		if v.Bandwidth == 0 {
			m.out.Warn("Bandwidth info not available, set audio and video bitrates")
			continue
		}
		w.Variant(v)
	}
	if err := m.Write(m.directory+m.masterName, true, w.Bytes()); err != nil {
		return m.Tolerate(err)
	}
	m.masterWritten = true
	return nil
}

// writeAudio writes the audio streams to a master playlist. A player combines one of them with a video stream.
//
// Parameters:
//   - w: the playlist.
//
// The results are the largest bit rate and the names of all codecs.
func (m *muxer) writeAudio(w *m3u8.Writer) (rate int64, codecs string) {
	first := true
	for _, r := range m.representations {
		if r.stream.Type != avcodec.Audio || r.container != mp4 {
			continue
		}
		w.Audio(m3u8.Rendition{
			Group: audioGroup, Name: fmt.Sprintf("audio_%d", r.index), Address: r.playlistName(), Default: first,
			Channels: r.stream.Layout.Channels,
		})
		first = false
		rate = max(rate, r.stream.BitRate+r.overhead)
		if !strings.Contains(codecs, r.codec) {
			if codecs != "" {
				codecs += ","
			}
			codecs += r.codec
		}
	}
	return rate, codecs
}
