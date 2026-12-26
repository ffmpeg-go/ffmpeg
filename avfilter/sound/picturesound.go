// The filter spectrumsynth, which makes sound from pictures of a spectrum
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavfilter/vaf_spectrumsynth.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "spectrumsynth", Description: "Convert input spectrum videos to audio output.",
		Options: []string{"sample_rate", "channels", "scale", "slide", "win_func", "overlap", "orientation"},
		Inputs:  []avfilter.Pad{{Name: "magnitude", Type: avutil.MediaVideo}, {Name: "phase", Type: avutil.MediaVideo}},
		Outputs: avfilter.AudioPads, New: newPictureSound,
	})
}

// columnMode selects the new columns in a picture of a spectrum.
type columnMode int

// These are the modes. The values are the numbers of the option.
const (
	columnNext  columnMode = iota // The column after the last one.
	columnLast                    // The column at the right.
	columnAll                     // All columns.
	columnFirst                   // The column at the left.
)

// pictureSound is the filter spectrumsynth. It makes sound from the pictures of the magnitudes and the phases of a spectrum.
type pictureSound struct {
	context       *avfilter.Context
	rate          int
	logarithmic   bool
	horizontal    bool // The frequencies go from the left to the right.
	mode          columnMode
	shape         window.Function
	overlap       float32
	size, columns int // The number of frequencies, and the number of columns in a picture.
	hop           int // The number of samples between the starts of two blocks.
	factor        float32
	inverse       *tx.Transform[float32]
	spectrum      []tx.Complex[float32]
	block         []tx.Complex[float32]
	sums          [][]float32      // The sum of the blocks of each channel, with space for two blocks.
	start         int              // The position of the next block.
	column        int              // The next column.
	pictures      [2]*avutil.Frame // The pictures of the magnitudes and the phases.
	pts           int64
	depth         int
	magnitudes    []float32    // The magnitude for each value of a pixel.
	directions    [][2]float64 // The cosine and the sine of the phase for each value of a pixel.
}

// newPictureSound makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newPictureSound(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	return &pictureSound{
		context: c, rate: o.Int("sample_rate", 44100, 15, math.MaxInt32), sums: make([][]float32, o.Int("channels", 1, 1, 8)),
		logarithmic: o.NamedInt("scale", 1, 0, 1, map[string]int{"lin": 0, "log": 1}) == 1,
		mode: columnMode(o.NamedInt("slide", int(columnAll), 0, int(columnFirst), map[string]int{
			"replace": int(columnNext), "scroll": int(columnLast), "fullframe": int(columnAll), "rscroll": int(columnFirst),
		})),
		shape:   window.Function(o.NamedInt("win_func", int(window.Rectangle), 0, int(window.Kaiser), window.Names)),
		overlap: single(o, "overlap", 1, 0, 1), horizontal: o.NamedInt("orientation", 0, 0, 1, map[string]int{"vertical": 0, "horizontal": 1}) == 1,
	}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (p *pictureSound) Negotiate() error {
	p.context.SetCommon(avfilter.Formats{
		SampleFormats: avfilter.NewList(avutil.SampleFloatPlanar), Rates: avfilter.NewList(p.rate),
		Layouts:      avfilter.NewList(avutil.ChannelLayout{Channels: len(p.sums)}),
		PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName("gray gray16 yuv444p yuvj444p yuv444p16")...),
	})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *pictureSound) ConfigureOutput(out *avfilter.Link) (err error) {
	a, b := p.context.Inputs[0], p.context.Inputs[1]
	switch {
	case a.Width != b.Width || a.Height != b.Height:
		return errors.New("the pictures of the magnitudes and the phases have different sizes")
	case a.TimeBase != b.TimeBase || a.FrameRate != b.FrameRate:
		return errors.New("the pictures of the magnitudes and the phases have different time bases or frame rates")
	}
	out.TimeBase = avutil.Rational{Num: 1, Den: p.rate}
	p.size, p.columns = a.Height/len(p.sums), a.Width
	if p.horizontal {
		p.size, p.columns = a.Width/len(p.sums), a.Height
	}
	if p.size == 0 {
		return errors.New("the picture is too small for the number of channels")
	}
	size := 2 * p.size
	if _, p.inverse, err = newTransforms(tx.FFT, size, 1); err != nil {
		return err
	}
	p.spectrum, p.block = make([]tx.Complex[float32], size), make([]tx.Complex[float32], size)
	for i := range p.sums {
		p.sums[i] = make([]float32, 2*size)
	}
	if p.overlap == 1 {
		p.overlap = p.shape.Overlap()
	}
	p.hop = int((1 - p.overlap) * float32(size))
	for _, v := range window.New(p.shape, size) {
		p.factor += float32(v * v)
	}
	p.factor = p.factor / float32(size) / max(1/(1-p.overlap)-1, 1)
	p.depth = a.PixelFormat.Descriptor().Component[0].Depth
	p.makeTables()
	return nil
}

// makeTables calculates the magnitude and the direction for each value of a pixel.
func (p *pictureSound) makeTables() {
	count := 1 << p.depth
	p.magnitudes, p.directions = make([]float32, count), make([][2]float64, count)
	for i := range p.magnitudes {
		level := float64(i) / float64(count-1)
		phase := float64(float32(float64(float64(level*2)-1) * math.Pi))
		p.directions[i] = [2]float64{libm.Cos(phase), libm.Sin(phase)}
		if p.logarithmic {
			level = libm.Exp10(float64((level - 1) * 6))
		}
		p.magnitudes[i] = float32(level)
	}
}

// Activate implements [avfilter.Activator].
func (p *pictureSound) Activate() error {
	c := p.context
	if c.StopIfClosed() {
		return nil
	}
	out := c.Outputs[0]
	for i, in := range c.Inputs {
		if p.pictures[i] != nil {
			continue
		}
		if p.pictures[i] = in.Next(); p.pictures[i] != nil {
			c.SetReady()
			return p.pushColumns()
		}
	}
	for i, in := range c.Inputs {
		if status, pts := in.Status(); status != nil {
			out.Finish(status, pts)
			c.Inputs[1-i].CloseWith(status)
			return nil
		}
	}
	if out.Wanted() {
		for i, in := range c.Inputs {
			if p.pictures[i] == nil {
				in.Request()
			}
		}
	}
	return avfilter.ErrNotReady
}

// pushColumns makes the sound from the new columns, if there are two pictures.
func (p *pictureSound) pushColumns() error {
	if p.pictures[0] == nil || p.pictures[1] == nil {
		return nil
	}
	defer p.Close()
	first, count := p.column, 1
	switch p.mode {
	case columnNext:
		p.column = (p.column + 1) % p.columns
	case columnLast:
		first = p.columns - 1
	case columnFirst:
		first = 0
	case columnAll:
		first, count = 0, p.columns
	}
	for x := first; x < first+count; x++ {
		if err := p.pushColumn(x); err != nil {
			return err
		}
	}
	return nil
}

// Close implements [avfilter.Closer]. It releases the pictures.
func (p *pictureSound) Close() {
	for i, picture := range p.pictures {
		if picture != nil {
			picture.Release()
		}
		p.pictures[i] = nil
	}
}

// pushColumn adds the sound of a column to the sums. If there is a full block, the function sends it.
//
// Parameters:
//   - x: the index of the column.
func (p *pictureSound) pushColumn(x int) error {
	size := 2 * p.size
	for channel, sums := range p.sums {
		p.readSpectrum(x, channel)
		p.inverse.Complex(p.block, p.spectrum, 1)
		for i, z := range p.block {
			sums[p.start+i] += z.Re
		}
	}
	if p.start += p.hop; p.start < size {
		return nil
	}
	p.start -= size
	out := p.context.Outputs[0]
	frame := out.NewAudioFrame(size)
	frame.PTS = p.pts
	p.pts += int64(size)
	for channel, sums := range p.sums {
		for i, dst := 0, avutil.View[float32](frame.Data[channel]); i < size; i++ {
			dst[i] = sums[i] * p.factor
		}
		clear(sums[copy(sums, sums[size:]):])
	}
	return out.Push(frame)
}

// readSpectrum reads a column of the pictures. The negative frequencies are symmetrical to the positive ones.
//
// Parameters:
//   - x: the index of the column.
//   - channel: the channel. The first one is at the bottom or at the right.
func (p *pictureSound) readSpectrum(x, channel int) {
	position := p.size * (len(p.sums) - 1 - channel)
	for i := range p.size {
		column, row := x, position+p.size-1-i
		if p.horizontal {
			column, row = position+i, x
		}
		magnitude, direction := float64(p.magnitudes[p.pixel(0, column, row)]), &p.directions[p.pixel(1, column, row)]
		z := tx.Complex[float32]{Re: float32(magnitude * direction[0]), Im: float32(magnitude * direction[1])}
		p.spectrum[i] = z
		if i > 0 {
			p.spectrum[2*p.size-i] = tx.Complex[float32]{Re: z.Re, Im: -z.Im}
		}
	}
}

// pixel returns a pixel of the first plane of a picture.
//
// Parameters:
//   - picture: the index of the picture.
//   - x, y: the position.
func (p *pictureSound) pixel(picture, x, y int) int {
	frame := p.pictures[picture]
	row := frame.Data[0][y*frame.Linesize[0]:]
	if p.depth == 8 {
		return int(row[x])
	}
	return int(row[2*x]) | int(row[2*x+1])<<8
}
