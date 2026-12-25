// RAW video demuxer and muxer
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavformat/rawvideodec.c and libavformat/rawenc.c in FFmpeg 9.1.

// Package rawvideo contains the demuxer and the muxer for files that have only pixels and no header.
package rawvideo

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/rawvideo"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func init() {
	d := avformat.Descriptor{Name: "rawvideo", LongName: "raw video", Extensions: []string{"yuv", "rgb"}}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{Descriptor: d, VideoCodec: avcodec.RawVideo, NoTimestamps: true, New: avformat.NewRawMuxer})
	d.Extensions = []string{"yuv", "cif", "qcif", "rgb"}
	d.Options = []string{"stride", "pixel_format", "video_size", "framerate"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Open: open})
}

// demuxer reads one frame in each packet.
type demuxer struct {
	in         *avformat.Input
	packetSize int
	frameSize  int // The number of bytes from one frame to the next in the file.

	planes []plane // Empty if the file has no padding.
}

// plane describes a plane with padding at the end of each row.
type plane struct{ rows, rowSize, stride int }

// open makes a demuxer. The options give the format of the frames, because the file has no header.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	type size struct{ width, height int }
	format := avutil.Option(options, "pixel_format", avutil.PixelFormatYUV420P, avutil.ParsePixelFormat)
	rate := avutil.Option(options, "framerate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate)
	image := avutil.Option(options, "video_size", size{}, func(s string) (size, error) {
		width, height, err := avutil.ParseImageSize(s)
		return size{width, height}, err
	})
	strides := avutil.Option(options, "stride", nil, parseStrides)
	if err := options.Err(); err != nil {
		return nil, err
	}
	if image == (size{}) {
		return nil, fmt.Errorf("the file does not contain the size of the frames; give it with the option -video_size")
	}

	packetSize, err := avutil.ImageSize(format, image.width, image.height)
	if err != nil {
		return nil, err
	}
	d := &demuxer{in: in, packetSize: packetSize, frameSize: packetSize}
	if strides != nil {
		if err := d.setStrides(format, image.width, image.height, strides); err != nil {
			return nil, err
		}
	}
	in.AddStream(avcodec.Parameters{
		Type: avcodec.Video, ID: avcodec.RawVideo, Tag: rawvideo.Tag(format),
		PixelFormat: format, Width: image.width, Height: image.height,
		BitRate: avutil.Rescale(int64(packetSize)*8, int64(rate.Num), int64(rate.Den), avutil.RoundNearest),
	}, rate.Inverse())
	return d, nil
}

// parseStrides reads a list of numbers with commas between them.
//
// Parameters:
//   - s: the text.
func parseStrides(s string) ([]int, error) {
	var strides []int
	for field := range strings.SplitSeq(s, ",") {
		n, err := strconv.ParseInt(field, 10, 32)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%q is not a list of row sizes", s)
		}
		strides = append(strides, int(n))
	}
	return strides, nil
}

// setStrides prepares the demuxer for rows with padding.
//
// Parameters:
//   - format, width, height: the format of the frames.
//   - strides: the number of bytes from one row to the next, for each plane.
func (d *demuxer) setStrides(format avutil.PixelFormat, width, height int, strides []int) error {
	description := format.Descriptor()
	if want := description.Planes(); len(strides) != want {
		return fmt.Errorf("the option stride has %d values, but the pixel format has %d planes", len(strides), want)
	}
	rowSizes, err := avutil.ImageLinesizes(format, width)
	if err != nil {
		return err
	}
	var all [4]int
	hasPadding := false
	var planes []plane
	for i, stride := range strides {
		if stride < rowSizes[i] {
			return fmt.Errorf("stride %d of plane %d is less than the size of a row, which is %d", stride, i, rowSizes[i])
		}
		hasPadding = hasPadding || stride > rowSizes[i]
		all[i] = stride
		planes = append(planes, plane{description.PlaneHeight(i, height), rowSizes[i], stride})
	}
	if hasPadding {
		d.planes = planes
		d.frameSize = 0
		for _, size := range avutil.ImagePlaneSizes(format, height, all) {
			d.frameSize += size
		}
	}
	return nil
}

// ReadPacket reads the next frame.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	position := r.Tell()
	p.PTS = position / int64(d.frameSize)
	if d.planes == nil {
		return r.ReadPacket(p, d.packetSize)
	}
	p.Allocate(d.packetSize)
	p.Position = position
	left := p.Data
	for _, plane := range d.planes {
		for range plane.rows {
			n := r.Read(left[:plane.rowSize])
			if n < plane.rowSize {
				if n == 0 && len(left) == len(p.Data) {
					p.Release()
					if err := r.Err(); err != nil {
						return err
					}
					return io.EOF
				}
				clear(left)
				p.Corrupt = true
				return nil
			}
			left = left[plane.rowSize:]
			r.Skip(int64(plane.stride - plane.rowSize))
		}
	}
	return nil
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	if time < 0 || time > (1<<62)/int64(d.frameSize) {
		return fmt.Errorf("frame %d is not in the file", time)
	}
	d.in.SetNextTimes(s, time)
	return d.in.Reader.SeekTo(time * int64(d.frameSize))
}
