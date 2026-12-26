// Audio files with pictures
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

// Ported to Go from libavformat/mp3enc.c and libavformat/flacenc.c in FFmpeg 9.1.

// Package cover has the common part of the muxers for audio files that contain pictures before the audio.
package cover

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
)

// Handler is the part of a muxer that depends on the file format.
type Handler interface {
	// WritePicture gets the picture of a stream.
	WritePicture(s *avformat.Stream, p *avcodec.Packet) error

	// StartAudio completes the part of the file before the audio.
	StartAudio() error

	// WriteAudio writes a packet of audio.
	WriteAudio(p *avcodec.Packet) error
}

// Queue puts the packets of a muxer in the correct order: the audio waits until all pictures are there. A muxer embeds it
// to get the function WritePacket.
type Queue struct {
	Out     *avformat.Output
	Audio   *avformat.Stream
	Missing int // The number of pictures that did not arrive yet.

	handler Handler
	waiting []*avcodec.Packet
}

// Init connects the queue with its muxer. The muxer must set the public fields.
//
// Parameters:
//   - h: the muxer.
func (q *Queue) Init(h Handler) { q.handler = h }

// WritePacket implements [avformat.Muxer].
func (q *Queue) WritePacket(p *avcodec.Packet) error {
	s := q.Out.Streams[p.Stream]
	switch {
	case s == q.Audio && q.Missing > 0:
		q.waiting = append(q.waiting, p.Share())
		return nil
	case s == q.Audio:
		return q.handler.WriteAudio(p)
	case s.Frames > 0:
		if s.Frames == 1 { // One message is sufficient.
			q.Out.Warn(fmt.Sprintf("Got more than one picture in stream %d, ignoring.", p.Stream))
		}
		return nil
	case q.Missing == 0:
		return nil
	}
	if err := q.handler.WritePicture(s, p); err != nil {
		return err
	}
	if q.Missing--; q.Missing > 0 {
		return nil
	}
	return q.Start()
}

// Start writes the audio that waited for the pictures.
func (q *Queue) Start() error {
	q.Missing = 0
	err := q.handler.StartAudio()
	for _, p := range q.waiting {
		if err == nil {
			err = q.handler.WriteAudio(p)
		}
		p.Release()
	}
	q.waiting = nil
	return err
}

// Finish starts the audio if some pictures did not arrive.
func (q *Queue) Finish() error {
	if q.Missing == 0 {
		return nil
	}
	q.Out.Warn("No packets were sent for some of the attached pictures.")
	return q.Start()
}
