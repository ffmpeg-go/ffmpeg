// the picture that shows the gain of an equalizer
// Copyright (c) 2001-2010 Krzysztof Foltman, Markus Schmidt, Thor Harald Johansen and others
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/af_anequalizer.c in FFmpeg 9.1.

package sound

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// responseOutput is the second output of an equalizer. It shows a picture of the gain for each frequency.
type responseOutput struct {
	context       *avfilter.Context
	shown         bool // The filter has this output.
	width, height int
	picture       *avutil.Frame
}

// newResponseOutput reads the option for the size and makes the outputs of the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - shown: tells if there is an output for the picture.
//   - sound, picture: the names of the two outputs.
func newResponseOutput(c *avfilter.Context, o *avutil.Options, shown bool, sound, picture string) responseOutput {
	size := avfilter.OptionSize(o, "size", [2]int{1280, 720})
	pads := []avfilter.Pad{{Name: sound, Type: avutil.MediaAudio}}
	if shown {
		pads = append(pads, avfilter.Pad{Name: picture, Type: avutil.MediaVideo})
	}
	c.SetOutputs(pads)
	return responseOutput{context: c, shown: shown, width: size[0], height: size[1]}
}

// negotiate sets the formats of the sound and of the picture.
//
// Parameters:
//   - sample: the sample format of the input and of the output.
//   - pixel: the format of the picture.
func (r *responseOutput) negotiate(sample avutil.SampleFormat, pixel avutil.PixelFormat) {
	sound := avfilter.AnyAudio()
	sound.SampleFormats = avfilter.NewList(sample)
	r.context.Inputs[0].To, r.context.Outputs[0].From = sound, sound
	if r.shown {
		r.context.Outputs[1].From = avfilter.AnyVideo()
		r.context.Outputs[1].From.PixelFormats = avfilter.NewList(pixel)
	}
}

// configure sets the properties of the output and makes a black picture.
//
// Parameters:
//   - out: the output for the pictures.
func (r *responseOutput) configure(out *avfilter.Link) (err error) {
	out.Width, out.Height, out.SampleAspect = r.width, r.height, avutil.Rational{Num: 1, Den: 1}
	if r.picture, err = out.NewVideoFrame(); err == nil {
		clear(r.picture.Data[0])
		r.picture.PTS = avutil.NoTimestamp
	}
	return err
}

// send gives the picture to the output.
//
// Parameters:
//   - pts: the time in the time base of the output.
func (r *responseOutput) send(pts int64) error {
	r.picture.PTS = pts
	return r.context.Outputs[1].Push(r.picture.Share())
}

// Close implements [avfilter.Closer].
func (r *responseOutput) Close() {
	if r.picture != nil {
		r.picture.Release()
	}
}
