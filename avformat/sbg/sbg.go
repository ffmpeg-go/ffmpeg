// The demuxer for SBaGen scripts
// Copyright (c) 2011 Nicolas George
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

//
// Ported to Go from libavformat/sbgdec.c in FFmpeg 9.1.

// Package sbg reads the scripts of SBaGen, a program that makes binaural beats. A script is a text with definitions of tone sets
// and the times at which they start.
//
// The demuxer changes the script into a list of sine waves and noise. This list is the extradata of the codec "wavesynth". A
// packet contains only a time and a number of samples.
package sbg

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "sbg", LongName: "SBaGen binaural beats script", Extensions: []string{"sbg"},
			Options: []string{"sample_rate", "frame_size", "max_file_size"}},
		Probe: probe, Open: open,
	})
}

func probe(start []byte) int {
	s, err := parse(string(start))
	if err != nil || len(s.definitions) == 0 || len(s.entries) == 0 {
		return 0
	}
	return avformat.ProbeScoreMax / 3
}

// demuxer makes packets for the decoder.
type demuxer struct {
	next, end  int64 // The times of the next packet and of the end of the last one, in samples.
	packetSize int64 // The number of samples in a packet.
}

func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	rate := options.Int("sample_rate", 0, 0, math.MaxInt32)
	frameSize := options.Int("frame_size", 0, 0, math.MaxInt32)
	limit := options.Int("max_file_size", 5_000_000, 0, math.MaxInt32)
	if err := options.Err(); err != nil {
		return nil, err
	}
	const block = 1 << 16
	var text []byte
	for len(text) < limit {
		part := in.Reader.Next(min(limit-len(text), block))
		if len(part) == 0 {
			break
		}
		text = append(text, part...)
	}
	if err := in.Reader.Err(); err != nil {
		return nil, err
	}
	if len(text) == limit {
		return nil, fmt.Errorf("the script has more than max_file_size (%d) bytes: %w", limit, avutil.ErrInvalidData)
	}
	s, err := parse(string(text))
	if err != nil {
		return nil, err
	}
	if rate == 0 {
		rate = s.rate
	}
	if frameSize == 0 {
		const most = 19200
		frameSize = min(max(rate/10, 1), most)
	}
	if s.hasMix {
		in.Warn("Mix feature not implemented: -m is ignored and mix channels will be silent.")
	}
	if err := s.resolveTimes(in); err != nil {
		return nil, err
	}
	events, err := s.expand(4*len(text) + 16384)
	if err != nil {
		return nil, err
	}
	duration, limited := s.duration, s.duration != 0
	if s.endAtLast {
		duration, limited = events[len(events)-1].time-s.start, true
	}
	if events, err = setPeriods(events, s.fadeTime/2, rate); err != nil {
		return nil, err
	}
	g := &generator{in: in, sounds: s.sounds, rate: rate}
	if err := g.generate(events); err != nil {
		return nil, err
	}
	if limited && duration < 0 {
		return nil, fmt.Errorf("the end of the script is before its start: %w", avutil.ErrInvalidData)
	}
	return newDemuxer(in, g, s.start, duration, limited, frameSize)
}

// newDemuxer adds the stream and returns its demuxer.
//
// Parameters:
//   - in: the input.
//   - g: the sounds.
//   - start, duration: the times of the audio in microseconds.
//   - limited: false if the audio has no end.
//   - frameSize: the number of samples in a packet.
func newDemuxer(in *avformat.Input, g *generator, start, duration int64, limited bool, frameSize int) (avformat.Demuxer, error) {
	samples := func(time int64) int64 { return avutil.Rescale(time, int64(g.rate), second, avutil.RoundNearest) }
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: "wavesynth", Layout: avutil.Stereo, SampleRate: g.rate, FrameSize: frameSize, Extradata: g.encode(),
	}, avutil.Rational{Num: 1, Den: g.rate})
	s.LimitProbe(0)
	s.Start = samples(start)
	d := &demuxer{next: s.Start, end: math.MaxInt64, packetSize: int64(frameSize)}
	if limited {
		s.Duration = samples(duration)
		var err error
		if d.end, err = add(s.Start, s.Duration); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// ReadPacket makes the next packet.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	end := min(avutil.AddSaturated(d.next, d.packetSize), d.end)
	if end <= d.next {
		return io.EOF
	}
	data := binary.LittleEndian.AppendUint64(nil, uint64(d.next))
	data = binary.LittleEndian.AppendUint32(data, uint32(end-d.next))
	p.SetBuffer(nil, data)
	p.PTS, p.DTS, p.Duration, p.Position = d.next, d.next, end-d.next, -1
	d.next = end
	return nil
}

// SeekRange goes to a time. All times are possible.
func (d *demuxer) SeekRange(_ *avformat.Stream, _, time, _ int64, flags avformat.SeekFlags) error {
	if flags != 0 {
		return errors.New("a script has no positions in bytes")
	}
	d.next = time
	return nil
}
