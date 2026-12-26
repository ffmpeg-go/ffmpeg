// The x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/encoder.c in x264 core 165, commit b35605ac.

package x264

// encoder is the part of [engine] that does not depend on the size of a sample.
type encoder interface {
	encode(in *Picture) ([]Unit, *Picture, error)
	headers() []Unit
	reconfigure(p *Parameters) error
	refresh()
	invalidate(pts int64) error
	delayed() int
	mostDelayed() int
	settings() *Parameters
	close() error
}

// Encoder encodes a video in the format H.264. Only one goroutine can use it at the same time.
type Encoder struct{ encoder encoder }

// NewEncoder starts an encoder.
//
// Parameters:
//   - p: the settings. The encoder uses a copy.
func NewEncoder(p *Parameters) (*Encoder, error) {
	settings := *p
	var err error
	e := &Encoder{}
	switch p.Depth {
	case 8:
		e.encoder, err = openEngine[uint8](&settings)
	case 10:
		e.encoder, err = openEngine[uint16](&settings)
	default:
		err = settings.fail("not compiled with %d bit depth support", p.Depth)
	}
	if err != nil {
		return nil, err
	}
	return e, nil
}

// Encode adds a picture to the video.
//
// Parameters:
//   - in: the picture, or nil to get the pictures that wait in the encoder. The encoder makes a copy of the samples.
//
// The function returns the units of the oldest complete picture, and the properties of that picture. It returns nil if there is no
// complete picture. After the last picture, call the function with nil until [Encoder.Delayed] is zero.
func (e *Encoder) Encode(in *Picture) ([]Unit, *Picture, error) { return e.encoder.encode(in) }

// Headers returns the units that a decoder needs before the first picture. Call it before the first picture.
func (e *Encoder) Headers() []Unit { return e.encoder.headers() }

// Reconfigure changes some settings from the next picture. The encoder ignores changes of the other settings.
//
// Parameters:
//   - p: the new settings.
func (e *Encoder) Reconfigure(p *Parameters) error { return e.encoder.reconfigure(p) }

// Refresh starts an intra refresh at the next P picture.
func (e *Encoder) Refresh() { e.encoder.refresh() }

// InvalidateReference tells that the decoder does not have a picture. The encoder does not use it, or the pictures after it.
//
// Parameters:
//   - pts: the time of the picture.
func (e *Encoder) InvalidateReference(pts int64) error { return e.encoder.invalidate(pts) }

// Delayed returns the number of pictures that wait in the encoder.
func (e *Encoder) Delayed() int { return e.encoder.delayed() }

// MaximumDelayed returns the largest number of pictures that wait in the encoder.
func (e *Encoder) MaximumDelayed() int { return e.encoder.mostDelayed() }

// Parameters returns a copy of the current settings.
func (e *Encoder) Parameters() *Parameters { return new(*e.encoder.settings()) }

// Close stops the encoder. It reports the statistics and completes the files.
func (e *Encoder) Close() error { return e.encoder.close() }
