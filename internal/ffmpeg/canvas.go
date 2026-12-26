// Subtitles as video for the filter graphs of the command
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

// Ported to Go from fftools/ffmpeg_filter.c in FFmpeg 9.1.

package ffmpeg

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
)

// clock gets the times of all packets of a file. Thus it can make frames when its own stream has no packets.
type clock interface {
	frameReceiver
	// tick tells that the file is at a new time.
	//
	// Parameters:
	//   - t: the time of a packet of any stream.
	tick(t instant) error
}

// subtitleCanvas is an input of a filter graph that gets the images of a subtitle stream. It puts them on transparent
// pictures. Between two subtitles, it repeats the picture at the times of the other packets of the file. If it did not do
// this, a filter such as overlay would have to wait for the next subtitle.
//
// It gets the methods of [frameReceiver] from the graph input, and replaces those that get subtitles.
type subtitleCanvas struct {
	*graphInput
	width, height int           // The size of the next picture.
	picture       *avutil.Frame // The last picture, or nil.

	// These times are in microseconds.
	last  int64 // The time of the last picture.
	until int64 // The time at which the last picture must go away. It is math.MaxInt64 if the picture is empty.
	fresh bool  // There was no picture since the configuration of the graph.
}

// newSubtitleCanvas prepares an input of a filter graph for the images of a subtitle stream.
//
// Parameters:
//   - in: the input.
//   - s: the stream.
func newSubtitleCanvas(in *graphInput, s *inputStream) *subtitleCanvas {
	c := &subtitleCanvas{graphInput: in, width: s.Width, height: s.Height}
	if c.width == 0 || c.height == 0 {
		for _, other := range s.file.streams {
			if other.Type == avcodec.Video {
				c.width, c.height = max(c.width, other.Width), max(c.height, other.Height)
			}
		}
	}
	if c.width == 0 || c.height == 0 {
		c.width, c.height = max(c.width, 720), max(c.height, 576)
	}
	in.canvas, in.known = c, true
	in.properties = avfilter.Properties{Type: avcodec.Video, TimeBase: avutil.Microseconds, PixelFormat: avutil.PixelFormatBGRA}
	c.restart()
	return c
}

// restart prepares the canvas for a new configuration of the graph.
func (c *subtitleCanvas) restart() {
	c.last, c.until, c.fresh = math.MinInt64, math.MinInt64, true
	c.properties.Width, c.properties.Height = c.width, c.height
}

// receive implements [frameReceiver]. The frame contains a subtitle.
func (c *subtitleCanvas) receive(frame *avutil.Frame, _ avutil.Rational) error {
	defer frame.Release()
	if frame.Width != 0 {
		c.width = frame.Width
	}
	if frame.Height != 0 {
		c.height = frame.Height
	}
	s := frame.Subtitle
	if err := c.draw(s.Regions); err != nil {
		return err
	}
	c.until = frame.PTS + int64(s.End)*1000
	return c.show(frame.PTS + int64(s.Start)*1000)
}

// tick implements [clock].
func (c *subtitleCanvas) tick(t instant) error {
	// The time is a little before the packet, because the subtitles are usually before the other streams in a file.
	pts := t.in(avutil.Microseconds) - 1
	switch {
	case pts <= c.last:
		return nil
	case pts >= c.until || c.fresh:
		return c.clear(pts + 1)
	}
	return c.show(pts)
}

// end implements [frameReceiver].
func (c *subtitleCanvas) end(instant) error {
	if !c.ended && c.until < math.MaxInt64 {
		if err := c.clear(math.MaxInt64); err != nil {
			return err
		}
	}
	c.picture.Release()
	return c.endAt(avutil.NoTimestamp)
}

// clear shows an empty picture until the next subtitle.
//
// Parameters:
//   - start: the time of the picture if it is the first one. The other pictures start at the end of the last subtitle.
func (c *subtitleCanvas) clear(start int64) error {
	if err := c.draw(nil); err != nil {
		return err
	}
	if !c.fresh {
		start = c.until
	}
	c.until = math.MaxInt64
	return c.show(start)
}

// draw makes a new picture.
//
// Parameters:
//   - regions: the parts of the subtitle.
func (c *subtitleCanvas) draw(regions []avutil.SubtitleRegion) error {
	if c.picture != nil {
		c.picture.Release()
	}
	c.picture = &avutil.Frame{PixelFormat: avutil.PixelFormatBGRA, Width: c.width, Height: c.height}
	if err := c.picture.AllocateImage(); err != nil {
		return err
	}
	clear(c.picture.Data[0])
	log := c.graph.conversion.log
	for i := range regions {
		switch r := &regions[i]; {
		case r.Pixels == nil && r.Event != "":
			log.Print(cmdutil.LogWarning, "sub2video: non-bitmap subtitle")
		case r.X < 0 || r.X+r.Width > c.width || r.Y < 0 || r.Y+r.Height > c.height:
			log.Print(cmdutil.LogWarning, "sub2video: rectangle (%d %d %d %d) overflowing %d %d", r.X, r.Y, r.Width, r.Height, c.width, c.height)
		default:
			c.paint(r)
		}
	}
	return nil
}

// paint puts an image on the picture.
//
// Parameters:
//   - r: the image. It must be in the picture.
func (c *subtitleCanvas) paint(r *avutil.SubtitleRegion) {
	var colors [256]uint32
	copy(colors[:], r.Palette)
	stride := c.picture.Linesize[0]
	for y := range r.Height {
		row := c.picture.Data[0][(r.Y+y)*stride+r.X*4:][:r.Width*4]
		for x, pixel := range r.Pixels[y*r.Linesize:][:r.Width] {
			binary.LittleEndian.PutUint32(row[x*4:], colors[pixel])
		}
	}
}

// show sends the picture to the graph. As in FFmpeg, a filter that cannot use the picture does not stop the conversion.
//
// Parameters:
//   - pts: the time of the picture in microseconds.
func (c *subtitleCanvas) show(pts int64) error {
	c.last, c.fresh = pts, false
	frame := c.picture.Share()
	frame.PTS = pts
	if err := c.pass(frame); err != nil {
		c.graph.conversion.log.Print(cmdutil.LogWarning, "Error while adding a subtitle to the filter graph: %v", err)
	}
	return c.graph.read()
}
