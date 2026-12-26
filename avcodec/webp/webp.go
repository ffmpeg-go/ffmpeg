// This file reads the chunks of WebP files.
// Copyright (c) 2013 Aneesh Dogra <aneesh@sugarlabs.org>
// Copyright (c) 2013 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2020 Pexeso Inc.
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

// Ported to Go from libavcodec/webp.c in FFmpeg 9.1.

// Package webp decodes WebP pictures and animations.
package webp

import (
	"bytes"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/vp8"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "webp", LongName: "WebP image", Options: []string{"threads"}},
		func(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
			return &decoder{newContents(stream, options)}, nil
		})
	picture.Register(avcodec.Descriptor{Name: "webp_anim", LongName: "Animated WebP image", Options: []string{"threads"}}, newAnimation)
}

// contents reads the chunks with the pixels of one picture. The properties of its stream are those of the last picture.
type contents struct {
	picture.Base
	lossy    vp8.StillReader
	lossless lossless
	alpha    *alphaPlane // For the next lossy picture. It is nil if there is none.
}

// newContents makes a reader.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newContents(stream *avcodec.Parameters, options *avutil.Options) contents {
	return contents{Base: picture.NewBase(stream), lossy: vp8.NewStillReader(stream, options)}
}

// Close implements [avcodec.Closer].
func (c *contents) Close() { c.lossy.Close() }

// chunk is a part of a file.
type chunk struct {
	tag  string
	data []byte
}

// nextChunk reads the header of the next chunk. The position goes to the end of the chunk. The result is false at the end of the
// file, or if a chunk is not complete. Such a chunk can be other data after the end of the file.
//
// Parameters:
//   - r: the data.
func nextChunk(r *bitio.Bytes) (c chunk, found bool, err error) {
	if r.Left() <= 8 {
		return chunk{}, false, nil
	}
	c.tag = string(r.Next(4))
	size := int(r.Little32())
	if size == 1<<32-1 {
		return chunk{}, false, picture.Invalid("size of a chunk")
	}
	if size += size & 1; size > r.Left() {
		return chunk{}, false, nil
	}
	c.data = r.Next(size)
	return c, true, nil
}

// readAlpha reads a chunk with the alpha plane of the next lossy picture.
//
// Parameters:
//   - data: the chunk.
func (c *contents) readAlpha(data []byte) error {
	if len(data) == 0 {
		return picture.Invalid("size of the alpha plane")
	}
	if compression := data[0] & 3; compression <= 1 { // FFmpeg ignores the chunk if the method is unknown.
		c.alpha = &alphaPlane{data: data[1:], isCompressed: compression == 1, filter: alphaFilter(data[0] >> 2 & 3)}
	}
	return nil
}

// readPicture reads the pixels. The result is nil if the chunk has no pixels.
//
// Parameters:
//   - part: the chunk.
func (c *contents) readPicture(part chunk) (*avutil.Frame, error) {
	switch part.tag {
	case "VP8 ":
		return c.readLossy(part.data)
	case "VP8L":
		return c.readLossless(part.data)
	}
	return nil, nil
}

// readLossy reads a chunk with a frame of VP8.
//
// Parameters:
//   - data: the chunk.
func (c *contents) readLossy(data []byte) (*avutil.Frame, error) {
	format := avutil.PixelFormatYUV420P
	if c.alpha != nil {
		format = avutil.PixelFormatYUVA420P
	}
	c.lossy.Stream.PixelFormat = format
	f, err := c.lossy.ReadPicture(&avcodec.Packet{Data: data})
	if err != nil {
		return nil, err
	}
	c.Stream.PixelFormat, c.Stream.Color = format, c.lossy.Stream.Color
	c.Stream.Width, c.Stream.Height = f.Width, f.Height
	if c.alpha != nil {
		if err := c.alpha.addTo(f, &c.lossless); err != nil {
			f.Release()
			return nil, err
		}
	}
	return f, nil
}

// decoder reads files with one picture.
type decoder struct{ contents }

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (f *avutil.Frame, err error) {
	defer func() {
		if err != nil && f != nil {
			f.Release()
			f = nil
		}
	}()
	r := bitio.NewBytes(packet.Data)
	if r.Left() < 12 || string(r.Next(4)) != "RIFF" || uint32(r.Left()-4) < r.Little32() || string(r.Next(4)) != "WEBP" {
		return nil, picture.Invalid("header of the file")
	}
	d.alpha = nil
	hasSize := false
	properties := map[string][]byte{} // The first chunk of each type.
	var order []string
	for {
		part, found, err := nextChunk(&r)
		if err != nil {
			return f, err
		}
		if !found {
			break
		}
		switch part.tag {
		case "VP8 ", "VP8L":
			if f != nil {
				continue
			}
			if f, err = d.readPicture(part); err != nil {
				return nil, err
			}
		case "VP8X":
			if hasSize || f != nil {
				return f, picture.Invalid("second size")
			}
			size := bitio.NewBytes(part.data)
			size.Skip(4)
			if err := avutil.CheckImageSize(int(size.Little24())+1, int(size.Little24())+1); err != nil {
				return f, err
			}
			hasSize = true
		case "ALPH":
			if err := d.readAlpha(part.data); err != nil {
				return f, err
			}
		case "EXIF", "ICCP", "XMP ":
			if _, found := properties[part.tag]; !found {
				properties[part.tag] = part.data
				order = append(order, part.tag)
			}
		}
	}
	if f == nil {
		return nil, picture.Invalid("file without pixels")
	}
	for _, tag := range order {
		addProperty(f, chunk{tag, properties[tag]})
	}
	return f, nil
}

// addProperty adds the contents of a chunk without pixels to a frame.
//
// Parameters:
//   - f: the frame.
//   - part: the chunk.
func addProperty(f *avutil.Frame, part chunk) {
	switch part.tag {
	case "EXIF":
		// As in FFmpeg, the picture is correct if these properties are not correct.
		_ = exif.Attach(f, &f.Metadata, part.data, exif.TIFF)
	case "ICCP":
		f.SideData = append(f.SideData, avcodec.FrameICCProfile{Data: string(part.data)})
	case "XMP ":
		text, _, _ := bytes.Cut(part.data, []byte{0})
		f.Metadata.Set("xmp", string(text))
	}
}
