// Decoder and parser of IPU video
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg12dec.c and libavcodec/ipu_parser.c in FFmpeg 9.1.

package mpegvideo

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: "ipu", LongName: "IPU Video", Type: avcodec.Video, ID: avcodec.IPU},
		New:        newIPUDecoder,
	})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "ipu", Codecs: []avcodec.ID{avcodec.IPU}, New: func() avcodec.FrameParser { return &ipuParser{} },
	})
}

// codeIPUEnd is the code at the end of each picture.
const codeIPUEnd = 0x1B0

// ipuParser finds the pictures in a stream. The files are for the image processing unit (IPU) of a video game console.
type ipuParser struct{ combiner avcodec.Combiner }

// Parse implements [avcodec.FrameParser].
func (i *ipuParser) Parse(p *avcodec.Parser, _ *avcodec.Parameters, data []byte) ([]byte, int) {
	p.Duration = 1
	return i.combiner.Split(p, data, i.findEnd)
}

// findEnd returns the position of the end of the picture, or [avcodec.NotFound].
//
// Parameters:
//   - data: the bytes after those of the last call.
func (i *ipuParser) findEnd(data []byte) int {
	for at := 0; at < len(data); {
		next, state := avcodec.NextCode(data[at:], i.combiner.State)
		i.combiner.State = state
		if at += next; state == codeIPUEnd {
			return at
		}
	}
	return avcodec.NotFound
}

// ipuDecoder makes pictures from macroblocks that have only a short header for the complete picture. The macroblocks are the
// same as those in the I pictures of MPEG-1 and MPEG-2, but they are in the order of the rows and have no slices.
type ipuDecoder struct {
	slice
	sequence sequence
	coding   coding
	layout   layout
	picture  picture

	parameters avcodec.Parameters
	times      avcodec.TimeGuesser
}

// newIPUDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the private options. There are none.
func newIPUDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	if stream.Width <= 0 || stream.Height <= 0 {
		return nil, invalid("size of the stream")
	}
	d := &ipuDecoder{parameters: *stream}
	d.sequence = sequence{width: stream.Width, height: stream.Height, chroma: 1, progressive: true}
	d.layout = newLayout(&d.sequence)
	d.parameters.PixelFormat = d.layout.pixels
	d.coding.structure = avcodec.StructureFrame
	d.coding.resetWeights(true)
	return d, options.Err()
}

// Parameters implements [avcodec.Decoder].
func (d *ipuDecoder) Parameters() *avcodec.Parameters { return &d.parameters }

// Decode implements [avcodec.Decoder].
func (d *ipuDecoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	// The smallest macroblock has 2 bits for the header, 3 bits for each mean value of luma and 2 for each of chroma, and 2 bits
	// for the end of each block.
	const leastBits = 2 + 4*3 + 2*2 + 6*2
	if 8*len(packet.Data) < d.layout.columns*d.layout.rows*leastBits {
		return invalid("size of a picture")
	}
	d.picture.allocate(&d.layout, false)
	d.readHeader(packet.Data)
	for d.y = range d.layout.rows {
		for d.x = range d.layout.columns {
			if err := d.readMacroblock(); err != nil {
				return err
			}
			d.reconstruct()
		}
	}
	const endSize = 32
	if d.Align(); d.Left() != endSize {
		return invalid("end of a picture")
	}

	f := d.picture.frame
	f.PTS, f.Duration = d.times.Guess(packet.PTS, packet.DTS), packet.Duration
	f.Picture, f.Key, f.Source = avutil.PictureI, true, packet.Source()
	f.SampleAspect, f.Color = d.parameters.SampleAspect, d.parameters.Color
	if packet.Discard {
		return nil
	}
	f.SetBuffer(d.picture.buffer)
	defer f.Release()
	return emit(&f)
}

// readHeader reads the header of a picture and prepares for its macroblocks.
//
// Parameters:
//   - data: the picture.
func (d *ipuDecoder) readHeader(data []byte) {
	r := bitio.NewReader(data)
	c := &d.coding
	c.isMPEG2 = !r.Flag()
	c.usesNonLinearScales = r.Flag()
	c.usesIntraBook = r.Flag()
	c.alternateOrder = r.Flag()
	r.Skip(1)
	c.frameOnly = !r.Flag() // If not, each macroblock has a flag for the type of its transform. FFmpeg ignores this flag.
	c.precision = int(r.Bits(2))
	d.prepare(scene{sequence: &d.sequence, coding: c, layout: &d.layout, picture: &d.picture})
	d.Reader = r
	d.scale = 1
	d.previousType = typeIntra
	d.resetMeans()
}

// readMacroblock reads the header and the coefficients of a macroblock.
func (d *ipuDecoder) readMacroblock() error {
	if d.number() > 0 && !d.Flag() {
		return invalid("start of a macroblock")
	}
	hasScale := !d.Flag()
	if hasScale && !d.Flag() {
		return invalid("type of a macroblock")
	}
	if !d.coding.frameOnly {
		d.Skip(1)
	}
	if hasScale {
		d.readScale()
	}
	for i := range d.blockCount() {
		if !d.readIntra(&d.blocks[i], max(i-3, 0), &d.coding.intraWeights[0]) {
			return invalid("coefficients of a block")
		}
	}
	return nil
}
