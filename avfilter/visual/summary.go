// common parts of filters that make one picture for the complete sound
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

// Ported to Go from libavfilter/avf_showwaves.c;avf_showspectrum.c in FFmpeg 9.1.

package visual

import (
	"io"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// summary collects the complete sound and then sends one picture. The filters that make one picture embed it.
type summary struct {
	pictureOutput
	sounds []*avutil.Frame
	total  int                           // The number of samples in sounds.
	make   func() (*avutil.Frame, error) // Returns the picture.
}

// newSummary makes the common part of a filter.
//
// Parameters:
//   - c: the filter in the graph.
//   - size: the width and the height of the picture.
func newSummary(c *avfilter.Context, size [2]int) summary {
	return summary{pictureOutput: pictureOutput{context: c, width: size[0], height: size[1], rate: avutil.Rational{Num: 1, Den: 1}}}
}

// Activate implements [avfilter.Activator].
func (s *summary) Activate() error {
	if s.context.StopIfClosed() {
		return nil
	}
	in, out := s.context.Inputs[0], s.context.Outputs[0]
	for sound := in.Next(); sound != nil; sound = in.Next() {
		s.sounds = append(s.sounds, sound)
		s.total += sound.Samples
	}
	status, _ := in.Status()
	if status == nil {
		return s.context.ForwardRequest()
	}
	if status == io.EOF && s.total > 0 {
		picture, err := s.make()
		if err != nil {
			return err
		}
		if err := s.send(picture); err != nil {
			return err
		}
	}
	out.Finish(status, 1)
	return nil
}

// Close implements [avfilter.Closer].
func (s *summary) Close() {
	for _, sound := range s.sounds {
		sound.Release()
	}
	s.pictureOutput.Close()
}
