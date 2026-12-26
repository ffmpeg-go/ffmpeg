// AQTitle files
// Copyright (c) 2012 Clément Bœsch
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

// Ported to Go from libavformat/aqtitledec.c in FFmpeg 9.1.

package textsub

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	register("aqtitle", "AQTitle subtitles", []string{"aqt"}, probeAQTitle, openAQTitle, "subfps")
}

// probeAQTitle is the Probe function for AQTitle.
//
// Parameters:
//   - start: the first bytes of the file.
func probeAQTitle(start []byte) int {
	var frame int
	if cscan.Scan(string(start[:min(len(start), longestLine)]), "-->> %d", &frame) == 1 {
		return avformat.ProbeScoreExtension
	}
	return 0
}

// openAQTitle reads an AQTitle file. A line with the number of a video frame comes before each text, and after its last line.
// The file does not give the frame rate, thus there is an option for it.
//
// Parameters:
//   - in: the input.
//   - options: the options of the demuxer.
func openAQTitle(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	rate := avutil.Option(options, "subfps", avutil.Rational{Num: 25, Den: 1}, avutil.ParseRational)
	addStream(in, avcodec.Text, avutil.Rational{Num: rate.Den, Den: rate.Num})
	q := &queue{}
	position, frame := int64(0), int64(avutil.NoTimestamp)
	inText := false // The last line was a part of a text.
	for _, line := range lines(in.Reader, longestLine) {
		line = trimBreak(line)
		switch {
		case cscan.Scan(string(line), "-->> %d", &frame) == 1:
			position = in.Reader.Tell()
			if inText {
				last := &q.subtitles[len(q.subtitles)-1]
				last.Duration = max(difference(last.PTS, frame), last.Duration)
			}
			inText = false
		case len(line) > 0:
			q.addLine(line, inText, position, frame, -1)
			inText = true
		}
	}
	q.complete(in)
	return q, nil
}
