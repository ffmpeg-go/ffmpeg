// AVIF pictures for the output
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// pictureState contains the state for AVIF files.
type pictureState struct {
	animated  bool
	sizes     [2]uint32 // The size of the first picture of each stream.
	positions [2]int    // The positions in the header for the positions of the pictures.
}

// pictureMuxer writes AVIF files. A file has the first picture as an item, and tracks if there are more pictures.
type pictureMuxer struct{ *muxer }

// checkPictures examines the streams for an AVIF file. The second stream is the alpha channel.
func (m *muxer) checkPictures() error {
	streams := m.out.Streams
	if len(streams) == 0 || len(streams) > 2 {
		return errors.New("AVIF output requires exactly one or two streams")
	}
	for i, s := range streams {
		components := s.PixelFormat.Descriptor().Components
		switch {
		case s.Type != avcodec.Video:
			return errors.New("AVIF output supports only video streams")
		case i == 0 && s.PixelFormat == avutil.PixelNone:
			return errors.New("AVIF output requires a known pixel format")
		case i == 1 && components != 1:
			return errors.New("second stream for AVIF (alpha) output must have exactly one plane")
		}
	}
	streams[0].Disposition |= avformat.DispositionDefault
	return nil
}

// alphaTrack returns the track with the alpha channel of a picture, or nil.
func (m *muxer) alphaTrack() *outputTrack {
	if m.mode != modeAVIF || m.streams < 2 {
		return nil
	}
	return m.tracks[1]
}

// pictureFormat describes the samples of a picture.
type pictureFormat struct {
	depth, components int
	isFull            bool // The planes with the color have the same size as the picture.
}

// pictureFormat returns the format of the pictures of a track.
func (t *outputTrack) pictureFormat() (f pictureFormat, err error) {
	if d := t.format.PixelFormat.Descriptor(); d.Components > 0 {
		return pictureFormat{d.Component[0].Depth, d.Components, d.ChromaShiftX == 0 && d.ChromaShiftY == 0}, nil
	}
	// The format of a hardware decoder does not give this information.
	s, err := av1.FindSequence(t.extradata())
	f = pictureFormat{int(s.BitDepth), 3, !s.HalfWidth && !s.HalfHeight}
	if s.Monochrome {
		f.components = 1
	}
	return f, err
}

// pictureBrands writes the types of an AVIF file.
//
// Parameters:
//   - b: the function adds the names to this buffer.
func (m *muxer) pictureBrands(b *boxes) {
	if m.pictures.animated {
		b.text("avifmsf1iso8")
	}
	b.text("mif1miaf")
	if f, err := m.tracks[0].pictureFormat(); err == nil && (f.depth == 8 || f.depth == 10) {
		if f.isFull {
			b.text("MA1A") // The high profile.
		} else {
			b.text("MA1B") // The main profile.
		}
	}
}

// WriteTrailer implements [avformat.Muxer]. It writes the complete file.
func (m *pictureMuxer) WriteTrailer() error {
	pictures := &m.pictures
	pictures.animated = len(m.tracks[0].samples) > 1
	if pictures.animated && m.streams > 1 {
		m.tracks[1].refer("auxl", 1)
	}
	header := m.typeBox()
	if err := m.itemBox(&header); err != nil {
		return err
	}
	w := m.out.Writer
	m.moviePosition = w.Tell() + int64(len(header))
	if pictures.animated {
		for _, t := range m.tracks {
			t.offset = m.moviePosition + 8
		}
		movie, err := m.placeMovie()
		if err != nil {
			return err
		}
		header.bytes(movie)
	}
	header.u32(uint32(len(m.data) + 8))
	header.text("mdat")
	position := w.Tell() + int64(len(header))
	for i := range m.streams {
		if position > math.MaxUint32 {
			return fmt.Errorf("extent offset does not fit in 32 bits: %w", avutil.ErrInvalidData)
		}
		header.replace(pictures.positions[i], uint32(position))
		position += int64(pictures.sizes[i])
	}
	w.Write(header)
	w.Write(m.data)
	return w.Err()
}

// itemBox writes the box that describes the pictures. The first item is the color, and the second item is the alpha channel.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *pictureMuxer) itemBox(b *boxes) (err error) {
	tracks := m.tracks[:m.streams]
	b.fullBox("meta", 0, 0, func() {
		m.handlerBox(b, tracks[0])
		b.fullBox("pitm", 0, 0, func() { b.u16(1) })
		b.fullBox("iloc", 0, 0, func() {
			b.bytes([]byte{4<<4 | 4, 0}) // Positions and sizes have 4 bytes.
			b.u16(uint16(len(tracks)))
			for i := range tracks {
				b.halves(uint16(i+1), 0, 1)
				m.pictures.positions[i] = len(*b)
				b.numbers(0, m.pictures.sizes[i])
			}
		})
		b.fullBox("iinf", 0, 0, func() {
			b.u16(uint16(len(tracks)))
			for i := range tracks {
				name := [...]string{"Color", "Alpha"}[i]
				b.fullBox("infe", 2, uint32(i), func() { // The flag tells that a player does not show the alpha channel.
					b.halves(uint16(i+1), 0)
					b.text("av01")
					b.textZ(name)
				})
			}
		})
		if len(tracks) > 1 {
			b.fullBox("iref", 0, 0, func() { b.box("auxl", func() { b.halves(2, 1, 1) }) })
		}
		b.box("iprp", func() { err = m.itemProperties(b, tracks) })
	})
	return err
}

// itemProperties writes the properties of the pictures.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
//   - tracks: the tracks.
func (m *pictureMuxer) itemProperties(b *boxes, tracks []*outputTrack) (err error) {
	b.box("ipco", func() {
		for i, t := range tracks {
			var f pictureFormat
			if f, err = t.pictureFormat(); err != nil {
				return
			}
			b.fullBox("ispe", 0, 0, func() { b.numbers(uint32(t.format.Width), uint32(t.format.Height)) })
			b.fullBox("pixi", 0, 0, func() {
				b.byte(byte(f.components))
				for range f.components {
					b.byte(byte(f.depth))
				}
			})
			m.videoConfiguration(b, t)
			if i == 0 {
				t.colorBox(b, nil)
			} else {
				t.alphaBox(b, "auxC")
			}
		}
	})
	b.fullBox("ipma", 0, 0, func() {
		const essential, perItem = 0x80, 4
		b.u32(uint32(len(tracks)))
		next := byte(1)
		for i := range tracks {
			b.u16(uint16(i + 1))
			b.bytes([]byte{perItem, next, next + 1, essential | next + 2, next + 3})
			next += perItem
		}
	})
	return err
}
