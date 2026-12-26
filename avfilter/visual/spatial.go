// filter that shows the position of the frequencies between two channels
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavfilter/avf_showspatial.c in FFmpeg 9.1.

package visual

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "showspatial", Description: "Convert input audio to a spatial video output.",
		Options: []string{"size", "win_size", "win_func", "rate"}, Aliases: map[string]string{"s": "size", "r": "rate"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			size := avfilter.OptionSize(o, "size", [2]int{512, 512})
			return &spatialPlot{
				pictureOutput: pictureOutput{
					context: c, width: size[0], height: size[1],
					rate: avutil.Option(o, "rate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
				},
				spectrum: newSpectrum(o, 4096, 1024),
			}, nil
		},
	})
}

// spatialPlot is the filter showspatial. The horizontal position of a dot is the balance of a frequency, and the vertical
// position is the difference of the phases.
type spatialPlot struct {
	pictureOutput
	spectrum
	step    int          // The number of samples between two pictures.
	samples [2][]float32 // The samples that the filter did not use.
	pts     int64        // The time of the last input frame.
	used    int          // The number of used samples after this time.
}

// Negotiate implements [avfilter.Negotiator].
func (p *spatialPlot) Negotiate() error {
	sound := avfilter.AnyAudio()
	sound.SampleFormats, sound.Layouts = avfilter.NewList(avutil.SampleFloatPlanar), avfilter.NewList(avutil.Stereo)
	p.context.Inputs[0].To = sound
	p.offer(avutil.PixelFormatGBRP)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *spatialPlot) ConfigureOutput(out *avfilter.Link) error {
	p.describe(out)
	p.step = samplesOf(p.context.Inputs[0], p.rate)
	return p.prepare(len(p.samples))
}

// Activate implements [avfilter.Activator].
func (p *spatialPlot) Activate() error {
	if p.context.StopIfClosed() {
		return nil
	}
	in, out := p.context.Inputs[0], p.context.Outputs[0]
	if len(p.samples[0]) < p.size {
		if sound := in.Next(); sound != nil {
			p.pts, p.used = sound.PTS, 0
			for c := range p.samples {
				p.samples[c] = append(p.samples[c], avutil.View[float32](sound.Data[c])[:sound.Samples]...)
			}
			sound.Release()
		}
	}
	if len(p.samples[0]) >= p.size {
		picture, err := p.newPicture(p.pts + int64(p.used))
		if err != nil {
			return err
		}
		p.used += p.step
		for c, samples := range p.samples {
			p.transform(c, samples)
			p.samples[c] = append(samples[:0], samples[min(p.step, len(samples)):]...)
		}
		p.paint(picture)
		return p.send(picture)
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
		return nil
	}
	return p.context.ForwardRequest()
}

// paint draws a dot for each frequency. The low frequencies are in front of the high ones.
//
// Parameters:
//   - picture: the picture.
func (p *spatialPlot) paint(picture *avutil.Frame) {
	width, height := p.width-2, p.height-2
	for i := p.size/2 - 1; i >= 0; i-- {
		left, right := magnitude(p.bins[0][i]), magnitude(p.bins[1][i])
		sum := left + right
		turn := libm.Atan232(p.bins[1][i].Im, p.bins[1][i].Re) - libm.Atan232(p.bins[0][i].Im, p.bins[0][i].Re)
		phase := float32((float64(turn)/(2*math.Pi) + 1) * .5)
		balance, red, blue := float32(.5), float32(0), float32(0)
		if sum >= 0.000001 {
			balance = float32((right-left)/sum*.5) + .5
		}
		if sum > 0 {
			red, blue = min(libm.Cbrt32(left/sum), 1)*255, min(libm.Cbrt32(right/sum), 1)*255
		}
		x := min(max(int(float32(width)*balance), 0), width-2) + 1
		y := min(max(int(float32(height)*phase), 0), height-2) + 1
		for plane, v := range [3]float32{phase * 255, blue, red} {
			stride := picture.Linesize[plane]
			dot := picture.Data[plane][(y-1)*stride+x-1:]
			value := uint8(int32(v))
			dot[1], dot[2*stride+1] = value, value
			dot[stride], dot[stride+1], dot[stride+2] = value, value, value
		}
	}
}

// magnitude returns the absolute value of a complex number.
//
// Parameters:
//   - v: the number.
func magnitude(v tx.Complex[float32]) float32 {
	return float32(math.Sqrt(float64(float64(v.Re)*float64(v.Re)) + float64(float64(v.Im)*float64(v.Im))))
}
