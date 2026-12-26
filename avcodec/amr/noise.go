// Comfort noise of the AMR decoders
// Copyright (c) 2009 Colin McQuillan
// Copyright (c) 2010 Marcelo Galvao Povoa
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

// Ported to Go from libavcodec/amrnbdec.c and libavcodec/amrwbdec.c in FFmpeg 9.1.

package amr

// reception is the condition of a frame.
type reception int

const (
	goodSpeech reception = iota
	badSpeech
	lostSpeech
	firstNoise // The silence starts. The frame has no description of the noise.
	newNoise   // The frame describes the noise.
	badNoise
	noData
)

// activity tells what the decoder makes.
type activity int

const (
	speaking activity = iota
	silent
	muted // The last description of the noise is too old. The noise becomes less loud.
)

// These are the numbers of frames that control the noise.
const (
	historySize   = 8
	mostEmpty     = 50 // The noise becomes less loud after this time without a description.
	hangover      = 7  // The encoder sends this number of speech frames after the end of the voice.
	mostElapsed   = 30
	longestPeriod = 32
	manyFrames    = 32767
	noiseSeed     = 21845
)

// spectrum contains line spectral pairs or frequencies.
type spectrum = [wideOrder]float32

// noise contains the state that both decoders use to make noise in silence (3GPP TS 26.092 and TS 26.192). The formats of the
// energy and of the spectrum are different in the two decoders.
type noise struct {
	activity activity // The activity of the last frame.

	sinceUpdate   int     // The number of frames after the last description.
	inversePeriod float32 // The step for the change from the last description to the present one.
	hangover      int     // The number of speech frames that remain.
	elapsed       int     // The number of frames after the last hangover.
	hasHangover   bool    // The frames before this one contain only noise.
	isNoiseFrame  bool    // The present frame is a noise frame.
	hasValues     bool    // The present frame describes the noise.
	isUpdated     bool    // There is a description.

	energy, lastEnergy     float32 // The logarithm of the energy, from the present description and the one before.
	spectrum, lastSpectrum spectrum

	// These are the values of the last speech frames.
	energies  [historySize]float32
	spectra   [historySize]spectrum
	newestOne int
}

// makeNoise returns the state before the first frame.
//
// Parameters:
//   - energy, history: the energy of the description and of the last frames.
//   - s: the spectrum of the description.
//   - past: the spectrum of the last frames.
func makeNoise(energy, history float32, s, past spectrum) noise {
	n := noise{
		inversePeriod: 0.25, hangover: hangover, elapsed: manyFrames,
		energy: energy, lastEnergy: energy, spectrum: s, lastSpectrum: s,
	}
	for i := range historySize {
		n.energies[i], n.spectra[i] = history, past
	}
	return n
}

// receive examines the next frame. It returns the activity for the frame. The caller then sets the field activity.
//
// Parameters:
//   - frame: the condition of the frame.
//   - isQuiet: the frames before this one have no voice.
func (n *noise) receive(frame reception, isQuiet bool) activity {
	isNoise := frame == firstNoise || frame == newNoise || frame == badNoise
	isEmpty := frame == noData || frame == lostSpeech
	next := speaking
	if isNoise || n.activity != speaking && (isEmpty || frame == badSpeech) {
		next = silent
		n.sinceUpdate = min(n.sinceUpdate+1, manyFrames)
		if n.activity == muted && (frame == badNoise || frame == firstNoise || isEmpty) ||
			frame != newNoise && n.sinceUpdate > mostEmpty {
			next = muted
		}
	} else {
		n.sinceUpdate = 0
	}

	if !n.isUpdated && frame == newNoise {
		n.elapsed = 0
	}
	n.elapsed = min(n.elapsed+1, manyFrames)
	n.hasHangover = false
	switch {
	case !isNoise && (frame != noData || n.activity == speaking && !isQuiet): // The encoder found a voice.
		n.hangover = hangover
	case n.elapsed > mostElapsed:
		n.hasHangover, n.elapsed, n.hangover = true, 0, 0
	case n.hangover == 0:
		n.elapsed = 0
	default:
		n.hangover--
	}

	if next != speaking {
		n.isNoiseFrame, n.hasValues = isNoise, frame == newNoise
		n.hasHangover = n.hasHangover && frame != badNoise
	}
	return next
}

// remember keeps the values of a speech frame.
//
// Parameters:
//   - energy: the logarithm of the energy.
//   - s: the spectrum. It can have fewer numbers than the type spectrum.
func (n *noise) remember(energy float32, s []float32) {
	n.newestOne = (n.newestOne + 1) % historySize
	n.energies[n.newestOne] = energy
	copy(n.spectra[n.newestOne][:], s)
}

// average returns the mean values of the last speech frames.
func (n *noise) average() (energy float32, mean spectrum) {
	oldest := (n.newestOne + 1) % historySize
	n.spectra[oldest], n.energies[oldest] = n.spectra[n.newestOne], n.energies[n.newestOne]
	for i, s := range &n.spectra {
		energy += n.energies[i]
		for j, v := range s {
			mean[j] += v
		}
	}
	for j := range mean {
		mean[j] = float32(mean[j] / historySize)
	}
	return float32(energy / historySize), mean
}

// describe prepares the state for a noise frame.
//
// Parameters:
//   - set: the function that sets the fields energy and spectrum if the frame has values for them.
func (n *noise) describe(set func()) {
	n.lastSpectrum, n.lastEnergy = n.spectrum, n.energy
	if !n.hasValues {
		return
	}
	n.inversePeriod = 0.5
	if period := min(n.sinceUpdate, longestPeriod); period >= 2 {
		n.inversePeriod = 1 / float32(period)
	}
	n.sinceUpdate = 0
	set()
	if !n.isUpdated || n.activity == speaking { // There is no change from an earlier noise.
		n.lastSpectrum, n.lastEnergy = n.spectrum, n.energy
	}
}

// interpolate returns the values between the last two descriptions.
//
// Parameters:
//   - frames: the number of frames after the present description.
func (n *noise) interpolate(frames int) (energy float32, s spectrum) {
	part := min(float32(float32(frames)*n.inversePeriod), 1)
	for i, v := range n.spectrum {
		s[i] = float32(part*v) + float32((1-part)*n.lastSpectrum[i])
	}
	return float32(part*n.energy) + float32((1-part)*n.lastEnergy), s
}

// finish prepares the state for the next frame.
//
// Parameters:
//   - next: the activity of the present frame.
func (n *noise) finish(next activity) {
	if next == muted {
		period := min(n.sinceUpdate, longestPeriod)
		if period <= 0 {
			period = 8
		}
		n.inversePeriod, n.sinceUpdate = 1/float32(period), 0
		n.lastEnergy = n.energy
		n.energy -= 0.125
	}
	if n.isNoiseFrame && (n.hasValues || n.hasHangover) {
		n.sinceUpdate, n.isUpdated = 0, true
	}
}
