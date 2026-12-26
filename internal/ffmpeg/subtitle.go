// Subtitle streams of the command
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_dec.c, fftools/ffmpeg_enc.c and fftools/ffmpeg_mux_init.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// millisecond is the time base of the durations in [avutil.Subtitle].
var millisecond = avutil.Rational{Num: 1, Den: 1000}

// durationLimiter applies the option -fix_sub_duration. It removes a subtitle from the screen when the next one starts. Thus it
// keeps each subtitle until the next one comes. As in FFmpeg, the last subtitle does not go to the output.
type durationLimiter struct {
	enabled bool
	last    *avutil.Frame // The subtitle that waits, or nil.
}

// next keeps a subtitle and returns the one before it. The result is nil if there is no subtitle to show.
//
// Parameters:
//   - frame: the subtitle. It belongs to the function.
func (l *durationLimiter) next(frame *avutil.Frame) *avutil.Frame {
	if !l.enabled {
		return frame
	}
	previous := l.last
	l.last = frame
	if previous == nil {
		return nil
	}
	length := int32(avutil.Rescale(frame.PTS-previous.PTS, 1000, 1_000_000, avutil.RoundNearest))
	if length <= 0 {
		previous.Release()
		return nil
	}
	if uint32(length) < previous.Subtitle.End {
		shorter := *previous.Subtitle
		shorter.End = uint32(length)
		previous.Subtitle = &shorter
	}
	return previous
}

// subtitleStream is an output stream that gets subtitles from a decoder and encodes them. The subtitles do not go through a
// filter graph. It implements [frameReceiver].
type subtitleStream struct {
	streamBase
	input   *inputStream
	encoder avcodec.Encoder
}

// newSubtitleStream makes a stream with an encoder for subtitles.
//
// Parameters:
//   - base: the common part of the stream.
//   - codec: the name of the encoder, or empty for the usual codec of the file format.
//   - input: the input stream.
func newSubtitleStream(base streamBase, codec string, input *inputStream) (*subtitleStream, error) {
	descriptor, err := findEncoder(codec, base.file.format, avcodec.Subtitle, base.file.options.path)
	if err != nil {
		return nil, err
	}
	const kinds = avcodec.TextSubtitle | avcodec.BitmapSubtitle
	from, to := input.ID.Info().Properties&kinds, descriptor.ID.Info().Properties&kinds
	if from != 0 && to != 0 && from != to {
		return nil, errors.New("Subtitle encoding currently only possible from text to text or bitmap to bitmap")
	}
	s := &subtitleStream{streamBase: base, input: input}
	s.source = input.Stream
	s.setEncoderTag(descriptor)
	if err := input.decodeFor(s); err != nil {
		return nil, err
	}
	frames := avcodec.Parameters{
		Type: avcodec.Subtitle, Width: input.Width, Height: input.Height, SubtitleHeader: input.decoder.codec.Parameters().SubtitleHeader,
	}
	if text, given := s.options.text("s"); given {
		if frames.Width, frames.Height, err = avutil.ParseImageSize(text); err != nil {
			return nil, fmt.Errorf("Invalid frame size: %s", text)
		}
	}
	options := s.options.forCodec(&descriptor.Descriptor, s.file.options)
	if s.encoder, err = avcodec.OpenEncoder(descriptor, &frames, avutil.Microseconds, options); err != nil {
		return nil, fmt.Errorf("encoder %s: %w", descriptor.Name, err)
	}
	s.useEncoder(s.encoder)
	return s, s.setReady(avutil.Microseconds)
}

// advance implements [outputStream].
func (s *subtitleStream) advance() error { return s.input.file.step() }

// receive implements [frameReceiver].
func (s *subtitleStream) receive(frame *avutil.Frame, base avutil.Rational) error {
	defer frame.Release()
	f := s.file
	switch {
	case len(frame.Subtitle.Regions) == 0:
		return nil
	case frame.PTS == avutil.NoTimestamp:
		const message = "Subtitle packets must have a pts"
		if f.conversion.command.flag("xerror", false) {
			return errors.New(message)
		}
		f.conversion.log.Print(cmdutil.LogError, message)
		return nil
	case f.start != avutil.NoTimestamp && frame.PTS < f.start:
		return nil
	}
	frame.PTS -= orZero(f.start)
	s.progress = instant{frame.PTS + avutil.RescaleTime(int64(frame.Subtitle.End), millisecond, base), base}
	if f.duration != unlimited && frame.PTS >= f.duration {
		return s.stop()
	}
	err := s.encoder.Encode(frame, func(p *avcodec.Packet) error {
		own := p.Take()
		own.TimeBase = base
		return s.write(own)
	})
	if err == errFinished {
		s.done = true
	}
	return err
}

// stop ends the stream. The error is errFinished if there is no other error.
func (s *subtitleStream) stop() error {
	if s.done {
		return errFinished
	}
	s.done = true
	if err := s.write(nil); err != nil {
		return err
	}
	return errFinished
}

// end implements [frameReceiver].
func (s *subtitleStream) end(instant) error { return s.stop() }

// flush implements [outputStream]. An encoder for subtitles has no data that waits.
func (s *subtitleStream) flush() error { return s.stop() }

// close implements [outputStream].
func (s *subtitleStream) close() { avcodec.Close(s.encoder) }
