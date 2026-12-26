// Decoder for VP9
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9.c in FFmpeg 9.1.

// Package vp9 decodes VP9 video.
package vp9

import (
	"encoding/binary"
	"errors"
	"runtime"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "vp9", LongName: "Google VP9", ID: avcodec.VP9, Type: avcodec.Video, Options: []string{"threads"},
		},
		New: newDecoder,
	})
}

// decoder makes pictures from the packets of a VP9 stream.
type decoder struct {
	parameters avcodec.Parameters
	stream     *cbs.Stream // Reads the first part of the headers.
	work       work
	models     [4]model
	times      avcodec.TimeGuesser

	references [8]*picture
	previous   *picture   // The last decoded frame, if the current frame can use its vectors.
	segmented  *picture   // The frame with the last map of segments.
	pictures   []*picture // All pictures. The decoder uses their memory again.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: threads is the number of blocks that the decoder decodes at the same time. The value 1 stops all other threads.
//     With a larger value, the decoder uses one thread for each column of tiles and one thread for the loop filter.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	reader, err := cbs.NewStream(avcodec.VP9)
	if err != nil {
		return nil, err
	}
	threads := options.NamedInt("threads", 0, 0, 1<<16, map[string]int{"auto": 0})
	if threads == 0 {
		threads = runtime.GOMAXPROCS(0)
	}
	return &decoder{parameters: *stream, stream: reader, work: work{parallel: threads > 1}}, nil
}

// Parameters implements [avcodec.Decoder].
func (d *decoder) Parameters() *avcodec.Parameters { return &d.parameters }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) == 0 {
		return nil
	}
	// A damaged frame does not stop the other frames of the packet.
	var damage, stop error
	err := vpx.SplitSuperframe(packet, func(p *avcodec.Packet) error {
		shown, err := d.decodeFrame(p)
		if err != nil {
			damage = errors.Join(damage, err)
			return nil
		}
		if shown != nil {
			stop = d.show(shown, p, emit)
		}
		return stop
	})
	if stop != nil {
		return stop
	}
	return errors.Join(damage, err)
}

// show gives a picture to the user.
//
// Parameters:
//   - p: the picture.
//   - packet: the packet that shows the picture.
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) show(p *picture, packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet.Discard {
		return nil
	}
	f := p.frame
	f.PTS = d.times.Guess(packet.PTS, packet.DTS)
	f.SetBuffer(p.buffer)
	defer f.Release()
	return emit(&f)
}

// decodeFrame decodes one frame. It returns the picture that the frame shows, or nil if the frame is hidden.
//
// Parameters:
//   - packet: the packet with the frame.
func (d *decoder) decodeFrame(packet *avcodec.Packet) (*picture, error) {
	units, err := d.stream.Read(packet.Data, false)
	if err != nil {
		return nil, err
	}
	if len(units) == 0 {
		return nil, invalid("packet")
	}
	raw, _ := units[0].Content.(*vpx.RawVP9Frame)
	if raw == nil {
		return nil, invalid("header")
	}
	if raw.ShowExistingFrame {
		if p := d.references[raw.FrameToShowMapIdx]; p != nil {
			return p, nil
		}
		return nil, invalid("number of a reference")
	}

	w := &d.work
	h := &w.header
	retainSegments := d.segmented != nil && (!h.segmented || !h.updatesMap)
	last := w.picture
	f, err := d.readHeader(raw)
	if err != nil {
		return nil, err
	}
	coder, ok := newRangeCoder(raw.Data, raw.HeaderSizeInBytes)
	if !ok || raw.HeaderSizeInBytes > len(raw.Data) || coder.bit(128) {
		return nil, invalid("header")
	}
	h.readModel(&coder, &d.models[raw.FrameContextIdx], &w.used)

	if h.withoutMotion() || h.resilient {
		last = nil
	}
	if d.previous = last; !retainSegments || h.withoutMotion() {
		d.segmented = last
	}
	if last == nil || last.width != f.width || last.height != f.height {
		d.segmented = nil
	}
	w.picture = d.newPicture(f, packet)
	d.prepareWork(f)
	if h.keepsModel && h.parallel {
		w.used.keep(&d.models[h.model], h.transform)
	}
	total, err := w.decode(raw.Data[raw.HeaderSizeInBytes:])
	if err != nil {
		return nil, err
	}
	if h.keepsModel && !h.parallel {
		d.models[h.model].adapt(h, &w.used.probabilities, total)
	}
	if w.hasInvalidReference() {
		return nil, invalid("size of a reference")
	}

	for i := range d.references {
		if h.refresh>>uint(i)&1 != 0 {
			d.references[i] = w.picture
		}
	}
	if h.hidden {
		return nil, nil
	}
	return w.picture, nil
}

// readHeader reads the first part of the header of a frame, and prepares the references and the probabilities. It returns the
// format of the frame.
//
// Parameters:
//   - raw: the elements in the stream.
func (d *decoder) readHeader(raw *vpx.RawVP9Frame) (f format, err error) {
	w := &d.work
	h := &w.header
	h.setKind(raw)
	f = w.format
	if h.withoutMotion() {
		if f, err = d.readFormat(raw); err != nil {
			return f, err
		}
	} else if err = d.findReferences(raw, &f); err != nil {
		return f, err
	}
	h.setCoding(raw, f.depth)
	if err = avutil.CheckImageSize(f.width, f.height); err != nil {
		return f, err
	}
	w.format = f
	d.parameters.Width, d.parameters.Height, d.parameters.PixelFormat = f.width, f.height, f.pixels

	if !h.withoutMotion() {
		valid := false
		for i, index := range h.references {
			p := d.references[index]
			if p.pixels != f.pixels {
				return f, invalid("pixel format of a reference")
			}
			w.sources[i] = newReference(p, f.width, f.height)
			valid = valid || !w.sources[i].invalid
		}
		if !valid {
			return f, invalid("size of the references")
		}
	}

	switch {
	case h.key || h.resilient || h.intraOnly && h.reset == 3:
		d.models = [4]model{initialModel, initialModel, initialModel, initialModel}
	case h.intraOnly && h.reset == 2:
		d.models[raw.FrameContextIdx] = initialModel
	}
	return f, nil
}

// readFormat finds the format of a frame without motion.
//
// Parameters:
//   - raw: the elements in the stream.
func (d *decoder) readFormat(raw *vpx.RawVP9Frame) (f format, err error) {
	color, profile := raw.RawVP9Color, raw.Profile()
	if raw.IsInter && profile == 0 {
		color = vpx.RawVP9Color{ColorSpace: 1, SubsamplingX: true, SubsamplingY: true} // The header does not have the format.
	}
	f = format{
		pixels: color.PixelFormat(profile), depth: color.Depth(profile), smallX: color.SubsamplingX, smallY: color.SubsamplingY,
		width: raw.FrameWidthMinus1 + 1, height: raw.FrameHeightMinus1 + 1,
	}
	properties := color.Color()
	isRGB, isOdd := properties.Space == avutil.SpaceRGB, profile&1 != 0
	if isRGB && !isOdd || isOdd && f.smallX && f.smallY {
		return f, invalid("pixel format")
	}
	d.parameters.Color.Space, d.parameters.Color.Range = properties.Space, properties.Range
	return f, nil
}

// findReferences reads the elements for the references and finds the size of a frame with motion.
//
// Parameters:
//   - raw: the elements in the stream.
//   - f: the function changes the size.
func (d *decoder) findReferences(raw *vpx.RawVP9Frame, f *format) error {
	h, last := &d.work.header, d.work.picture
	h.setReferences(raw)
	for _, index := range h.references {
		if d.references[index] == nil {
			return invalid("number of a reference")
		}
	}
	f.width, f.height = raw.FrameWidthMinus1+1, raw.FrameHeightMinus1+1
	for i, found := range raw.FoundRef {
		if found {
			p := d.references[h.references[i]]
			f.width, f.height = p.width, p.height
			break
		}
	}
	h.usesLastVectors = h.usesLastVectors && last != nil && last.width == f.width && last.height == f.height
	h.setMotion(raw)
	return nil
}

// newPicture makes the picture for the current frame.
//
// Parameters:
//   - f: the format.
//   - packet: the packet of the frame.
func (d *decoder) newPicture(f format, packet *avcodec.Packet) *picture {
	inUse := map[*picture]bool{d.previous: true, d.segmented: true}
	for _, p := range d.references {
		inUse[p] = true
	}
	for _, r := range d.work.sources {
		inUse[r.picture] = true
	}
	var p *picture
	for _, old := range d.pictures {
		if !inUse[old] {
			old.buffer.Release()
			old.buffer = nil
			p = old
		}
	}
	if p == nil {
		p = &picture{}
		d.pictures = append(d.pictures, p)
	}
	p.allocate(f)
	h := &d.work.header
	p.frame.Duration, p.frame.Key, p.frame.Picture = packet.Duration, h.key, avutil.PictureP
	if h.withoutMotion() {
		p.frame.Picture = avutil.PictureI
	}
	p.frame.SampleAspect, p.frame.Color = d.parameters.SampleAspect, d.parameters.Color
	return p
}

// prepareWork prepares the decoding of the blocks after the header.
//
// Parameters:
//   - f: the format of the frame.
func (d *decoder) prepareWork(f format) {
	w := &d.work
	w.format = f
	w.lastMotion, w.lastSegments = nil, nil
	if w.header.usesLastVectors && d.previous != nil {
		w.lastMotion = d.previous.motion
	}
	if d.segmented != nil {
		w.lastSegments = d.segmented.segments
	}
	w.prepare()
}

// splitTiles finds the data of the tiles. It stops at the first incorrect tile.
//
// Parameters:
//   - data: the data after the header.
//   - columns, rows: the number of tiles.
func splitTiles(data []byte, columns, rows int) (coders []rangeCoder, err error) {
	for i := range columns * rows {
		size := len(data)
		if i < columns*rows-1 {
			if len(data) < 4 {
				return coders, invalid("size of a tile")
			}
			size = int(binary.BigEndian.Uint32(data))
			data = data[4:]
		}
		if size > len(data) {
			return coders, invalid("size of a tile")
		}
		coder, ok := newRangeCoder(data, size)
		if !ok || coder.bit(128) {
			return coders, invalid("start of a tile")
		}
		coders = append(coders, coder)
		data = data[size:]
	}
	return coders, nil
}
