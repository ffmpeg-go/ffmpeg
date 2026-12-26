// MPlayer subtitle files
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

// Ported to Go from libavformat/mpsubdec.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	longestMPSub    = 1023
	mpSubUnits      = 10_000_000 // The number of units of time in one second or in one video frame.
	mpSubUnitDigits = 7
)

func init() {
	register("mpsub", "MPlayer subtitles", []string{"sub"}, probeMPSub, openMPSub)
}

// probeMPSub is the Probe function for the MPlayer format.
//
// Parameters:
//   - start: the first bytes of the file.
func probeMPSub(start []byte) int {
	for start = cText(start); len(start) > 0; {
		if bytes.HasPrefix(start, []byte("FORMAT=TIME")) {
			return avformat.ProbeScoreExtension
		}
		if bytes.HasPrefix(start, []byte("FORMAT=")) {
			return avformat.ProbeScoreExtension / 3
		}
		_, start = cutLine(start)
	}
	return 0
}

// errMPSubTime is the error if a time is negative or too large.
var errMPSubTime = fmt.Errorf("mpsub: an incorrect time: %w", avutil.ErrInvalidData)

// openMPSub reads an MPlayer subtitle file. A line before each text has the time after the end of the last subtitle and the
// duration, in seconds or in video frames.
//
// Parameters:
//   - in: the input.
func openMPSub(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	q := &queue{}
	r := &textReader{in: in.Reader}
	units, factor := int64(mpSubUnits), int64(0) // The factor is a common divisor of all times.
	now := int64(0)
	var text []byte
	for _, full := range lines(in.Reader, longestMPSub) {
		line := string(trimBreak(full))
		var rate int
		if cscan.Scan(line, "FORMAT=%d", &rate) == 1 && rate > 3 && rate < 100 {
			units = mpSubUnits * int64(rate)
			continue
		}
		wait, duration, ok := parseMPSubTimes(line)
		if !ok {
			continue
		}
		position := in.Reader.Tell()
		if text = r.chunk(text); len(text) == 0 {
			continue
		}
		start, err := addTimes(now, wait)
		if err == nil && duration < 0 {
			err = errMPSubTime
		}
		if err == nil {
			now, err = addTimes(start, duration)
		}
		if err != nil {
			return nil, err
		}
		factor = int64(int32(avutil.GCD(duration, factor)))
		factor = int64(int32(avutil.GCD(max(start, -start), factor)))
		q.add(text, position, start, duration)
	}
	if factor > 1 {
		factor = avutil.GCD(units, factor)
		for i := range q.subtitles {
			q.subtitles[i].PTS /= factor
			q.subtitles[i].Duration /= factor
		}
		units /= factor
	}
	addStream(in, avcodec.Text, avutil.Rational{Num: 1, Den: int(units)})
	q.complete(in)
	return q, nil
}

// addTimes adds two times. The error is not nil if the sum is too large.
//
// Parameters:
//   - a, b: the times.
func addTimes(a, b int64) (int64, error) {
	if sum := a + b; (sum > a) == (b > 0) {
		return sum, nil
	}
	return 0, errMPSubTime
}

// errNoNumber is the error if a text does not start with a number.
var errNoNumber = errors.New("no number")

// parseMPSubTimes reads a line with two times. The result ok is false for all other lines.
//
// Parameters:
//   - line: the line.
func parseMPSubTimes(line string) (wait, duration int64, ok bool) {
	wait, rest, err := cutMPSubTime(line)
	if err == nil {
		duration, _, err = cutMPSubTime(rest)
	}
	return wait, duration, err == nil
}

// cutMPSubTime reads one time and returns the text after it.
//
// Parameters:
//   - text: the text.
func cutMPSubTime(text string) (time int64, rest string, err error) {
	var fraction int64
	point, end := 0, 0
	count := cscan.Scan(text, "%d%n.%d%n", &time, &point, &fraction, &end)
	if count <= 0 || time < math.MinInt64/mpSubUnits || time > math.MaxInt64/mpSubUnits || fraction < 0 {
		return 0, "", errNoNumber
	}
	time *= mpSubUnits
	if count == 1 {
		return time, text[point:], nil
	}
	digits := end - point - 1
	for ; digits < mpSubUnitDigits; digits++ {
		fraction *= 10
	}
	for ; digits > mpSubUnitDigits; digits-- {
		fraction /= 10
	}
	// FFmpeg also subtracts the fraction if the integer part is zero.
	if time > 0 {
		time += min(fraction, math.MaxInt64-time)
	} else {
		time = max(time, math.MinInt64+fraction) - fraction
	}
	return time, text[end:], nil
}
