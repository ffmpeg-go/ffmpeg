// Demuxer for the text of a terminal
// Copyright (c) 2010 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/tty.c and libavformat/sauce.c in FFmpeg 9.1.

package textscreen

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// terminalExtensions are the extensions of the files.
var terminalExtensions = []string{"ans", "art", "asc", "diz", "ice", "nfo", "txt", "vt"}

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "tty", LongName: "Tele-typewriter", Extensions: terminalExtensions,
			Options: []string{"chars_per_frame", "video_size", "framerate"},
		},
		GenericIndex: true, ProbeFile: probeTerminal, Open: openTerminal,
	})
}

// isTerminalByte tells if a byte is a character or a usual control code.
//
// Parameters:
//   - c: the byte.
func isTerminalByte(c byte) bool {
	return c == 0x1B || c == '\n' || c == '\r' || c >= ' ' && c < 0x7F
}

func probeTerminal(name string, start []byte) int {
	const first, fewest = 8, 400
	count := 0
	for i, c := range start {
		if isTerminalByte(c) {
			count++
		} else if i < first {
			return 0
		}
	}
	if count <= fewest || !avformat.HasExtension(name, terminalExtensions...) {
		return 0
	}
	return count * 99 / len(start)
}

// terminal reads text with the control codes of a terminal. Each packet has the text that a slow terminal shows in one frame.
type terminal struct{ *screen }

func openTerminal(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	const recordSize = 51
	d := &terminal{newScreen(in, options, "chars_per_frame", "ansi")}
	s := d.stream
	s.Width, s.Height = d.width, d.height
	s.AverageRate = s.TimeBase.Inverse()
	if !d.Seekable() || d.Size() <= 0 {
		return d, nil
	}
	d.size = d.Size()
	part := int64(d.part)
	s.Duration = (d.size + part - 1) / part
	if found, _ := d.readSauce(false); !found {
		start := d.size - recordSize
		d.SeekTo(start)
		if d.Byte() == 0x1A && d.readFields(true, field{"filename", 12}, field{"title", 36}) {
			d.size = start
		}
	}
	return d, d.SeekTo(0)
}

// ReadPacket implements [avformat.Demuxer].
func (d *terminal) ReadPacket(p *avcodec.Packet) error {
	if d.EOF() {
		return io.EOF
	}
	position, n := d.Tell(), int64(d.part)
	if d.size > 0 {
		if position == d.size {
			return io.EOF
		}
		n = min(n, d.size-position)
	}
	if n < 0 || n > math.MaxInt32 {
		return fmt.Errorf("the position %d is after the text: %w", position, avutil.ErrInvalidData)
	}
	if err := d.Reader.ReadPacket(p, int(n)); err != nil {
		return err
	}
	p.PTS, p.Key = position/int64(d.part), true
	return nil
}
