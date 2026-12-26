// The filter dialoguenhance, which makes a channel with the voices of a stereo sound.
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavfilter/af_dialoguenhance.c and libavfilter/dialoguenhance_template.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "dialoguenhance", Description: "Audio Dialogue Enhancement.", Options: []string{"original", "enhance", "voice"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &dialogueEnhancer{
				upmixer:  upmixer{context: c, layout: "3.0", formats: realFormats},
				original: o.Float("original", 1, 0, 1), enhance: o.Float("enhance", 1, 0, 3), voice: o.Float("voice", 2, 2, 32),
			}, nil
		},
	})
}

// dialogueEnhancer puts the part that is in both channels into a third channel. This channel is louder while persons speak.
type dialogueEnhancer struct {
	upmixer
	original, enhance, voice float64
	block                    int // The number of samples in a frame. Each transform has four blocks.
	run                      func(planes [][]byte, samples int)
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *dialogueEnhancer) ConfigureInput(in *avfilter.Link) (err error) {
	size := 2048
	for limit := 50000; in.SampleRate > limit && limit <= 100000; limit *= 2 {
		size *= 2
	}
	d.block = size / 4
	if in.SampleFormat == avutil.SampleDoublePlanar {
		d.run, err = runDialogue[float64](d, size, 0x1p-52)
	} else {
		d.run, err = runDialogue[float32](d, size, 0x1p-23)
	}
	return err
}

// Activate implements [avfilter.Activator].
func (d *dialogueEnhancer) Activate() error {
	if d.context.StopIfClosed() {
		return nil
	}
	in, out := d.context.Inputs[0], d.context.Outputs[0]
	if frame := in.NextSamples(d.block, d.block); frame != nil {
		return d.add(frame, func(planes [][]byte) { d.run(planes, frame.Samples) })
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
		return nil
	}
	return d.context.ForwardRequest()
}

// spectrum is the result of a transform. The two lists are the same memory.
type spectrum[F real] struct {
	values []tx.Complex[F]
	parts  []F
}

// dialogueSpectra has the spectra of a block of sound.
type dialogueSpectra[F real] struct{ left, right, center spectrum[F] }

// newDialogueSpectra makes empty spectra.
//
// Parameters:
//   - size: the number of values.
func newDialogueSpectra[F real](size int) dialogueSpectra[F] {
	empty := func() spectrum[F] {
		parts := make([]F, 2*size)
		return spectrum[F]{tx.ToComplex(parts), parts}
	}
	return dialogueSpectra[F]{empty(), empty(), empty()}
}

// dialogue is the algorithm for one precision.
type dialogue[F real] struct {
	*dialogueEnhancer
	least             F
	window            []F
	forward, inverse  *tx.Transform[F]
	left, right       []F // The last samples of the input.
	center            []F // The sum of the last results.
	buffer            []F
	current, previous dialogueSpectra[F]
	speech            F // It is 1 while persons speak, and 0 if not.
}

// runDialogue returns the function that changes the planes of a frame. The planes for the left and the right channel contain the
// input at the start.
//
// Parameters:
//   - options: the filter.
//   - size: the size of the transforms.
//   - least: a small number that prevents a division by zero.
func runDialogue[F real](options *dialogueEnhancer, size int, least F) (func(planes [][]byte, samples int), error) {
	d := &dialogue[F]{
		dialogueEnhancer: options, least: least, window: make([]F, size), left: make([]F, size), right: make([]F, size),
		center: make([]F, size), buffer: make([]F, size), current: newDialogueSpectra[F](size/2 + 1), previous: newDialogueSpectra[F](size/2 + 1),
	}
	sine := mathOf[F]().sin
	for i := range d.window {
		d.window[i] = sine(F(math.Pi * float64(i) / float64(size-1)))
	}
	var err error
	if d.forward, err = tx.New[F](tx.RDFT, size, false, 1, 0); err != nil {
		return nil, err
	}
	if d.inverse, err = tx.New[F](tx.RDFT, size, true, float64(1/(F(size)*1.5)), 0); err != nil {
		return nil, err
	}
	return d.process, nil
}

// process changes the planes of a frame. The left and the right channel get a delay.
//
// Parameters:
//   - planes: the planes.
//   - samples: the number of samples.
func (d *dialogue[F]) process(planes [][]byte, samples int) {
	left, right, center := avutil.View[F](planes[0]), avutil.View[F](planes[1]), avutil.View[F](planes[2])
	start := len(d.window) - d.block
	d.analyze(d.current.left, d.left, left[:samples])
	d.analyze(d.current.right, d.right, right[:samples])
	copy(d.center, d.center[d.block:])
	clear(d.center[start:])

	d.findCenter()
	common := spectrumChange(d.current.center.values, d.previous.center.values, nil, nil)
	different := spectrumChange(d.current.left.values, d.previous.left.values, d.current.right.values, d.previous.right.values)
	speech := limited(F(F(d.voice)*(common/(common+different)-0.5)), 0, 1)
	d.speech = F(float64(float64(speech)*0.1) + float64(0.9*float64(d.speech)))
	// FFmpeg does not keep the last value of the spectra.
	last := len(d.current.left.values) - 1
	copy(d.previous.left.values, d.current.left.values[:last])
	copy(d.previous.right.values, d.current.right.values[:last])
	copy(d.previous.center.values, d.current.center.values[:last])
	d.raiseSpeech()

	d.inverse.Real(d.buffer, d.current.center.parts, 1)
	for i, x := range d.buffer {
		d.center[i] += F(x * d.window[i])
	}
	copy(left, d.left[:samples])
	copy(right, d.right[:samples])
	copy(center, d.center[:samples])
	if d.context.Disabled {
		clear(center)
	}
}

// analyze adds samples to the last samples of a channel. Then it calculates the spectrum.
//
// Parameters:
//   - spectrum: receives the spectrum.
//   - recent: the last samples.
//   - samples: the new samples.
func (d *dialogue[F]) analyze(spectrum spectrum[F], recent, samples []F) {
	copy(recent, recent[d.block:])
	copy(recent[len(recent)-d.block:], samples)
	for i, x := range recent {
		d.buffer[i] = F(x * d.window[i])
	}
	d.forward.Real(spectrum.parts, d.buffer, 1)
}

// energy returns the square of the absolute value of a complex number.
//
// Parameters:
//   - re, im: the two parts of the number.
func energy[F real](re, im F) F { return F(re*re) + F(im*im) }

// findCenter calculates the spectrum of the sound that the two channels have in common.
func (d *dialogue[F]) findCenter() {
	left := d.current.left.values
	right, center := d.current.right.values[:len(left)], d.current.center.values[:len(left)]
	for i, l := range left {
		r := right[i]
		ratio := energy(l.Re-r.Re, l.Im-r.Im) / (energy(l.Re+r.Re, l.Im+r.Im) + d.least)
		part := F(0.5 * (1 - F(math.Sqrt(float64(ratio)))))
		center[i] = tx.Complex[F]{Re: F(part * (l.Re + r.Re)), Im: F(part * (l.Im + r.Im))}
	}
}

// spectrumChange returns the difference between the volumes of two spectra. If there is a second channel, the function uses the
// difference between the channels.
//
// Parameters:
//   - current, previous: the spectra.
//   - currentOther, previousOther: the spectra of the second channel, or nil.
func spectrumChange[F real](current, previous, currentOther, previousOther []tx.Complex[F]) (sum F) {
	previous = previous[:len(current)]
	for i, c := range current {
		p := previous[i]
		if currentOther != nil {
			c.Re, c.Im = c.Re-currentOther[i].Re, c.Im-currentOther[i].Im
			p.Re, p.Im = p.Re-previousOther[i].Re, p.Im-previousOther[i].Im
		}
		change := length(c) - length(p)
		sum += F(change * change)
	}
	return sum
}

// length returns the absolute value of a complex number.
//
// Parameters:
//   - z: the number.
func length[F real](z tx.Complex[F]) F {
	if z, ok := any(z).(tx.Complex[float32]); ok {
		return F(math.Sqrt(float64(float64(z.Re)*float64(z.Re)) + float64(float64(z.Im)*float64(z.Im))))
	}
	return F(libm.Hypot(float64(z.Re), float64(z.Im)))
}

// raiseSpeech increases the volume of the common sound.
func (d *dialogue[F]) raiseSpeech() {
	original, enhance := F(d.original), F(d.enhance)
	center := d.current.center.values
	left, right := d.current.left.values[:len(center)], d.current.right.values[:len(center)]
	for i, c := range center {
		l, r := left[i], right[i]
		power := energy(c.Re, c.Im)
		part := power / (power + energy(l.Re-r.Re, l.Im-r.Im) + d.least)
		gain := original + F(F(d.speech*part)*enhance)
		center[i] = tx.Complex[F]{Re: F(c.Re * gain), Im: F(c.Im * gain)}
	}
}
