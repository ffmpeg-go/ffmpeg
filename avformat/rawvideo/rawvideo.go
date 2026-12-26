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

	for _, d := range []struct {
		name, longName, extension string
		format                    avutil.PixelFormat
	}{
		{"v210", "Uncompressed 4:2:2 10-bit", "v210", avutil.PixelFormatYUV422P10LE},
		{"v210x", "Uncompressed 4:2:2 10-bit", "yuv10", avutil.PixelFormatYUV422P16LE},
	} {
		avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
			Descriptor: avformat.Descriptor{
				Name: d.name, LongName: d.longName, Extensions: []string{d.extension}, Options: []string{"video_size", "framerate"},
			},
			GenericIndex: true,
			Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
				i := readImage(options)
				const block = 48 // The width of a row in the file is a multiple of this number.
				size := (i.width + block - 1) / block * block * i.height * 8 / 3
				return openPacked(in, options, i, size, avcodec.Parameters{ID: avcodec.ID(d.name), PixelFormat: d.format})
			},
		})
	}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "bitpacked", LongName: "Bitpacked", Extensions: []string{"bitpacked"}, Options: []string{"pixel_format", "video_size", "framerate"},
		},
		GenericIndex: true, Open: openBitPacked,
	})
}

// image gives the size and the rate of the frames.
type image struct {
	width, height int
	rate          avutil.Rational
}

// readImage reads the options for the size and the rate of the frames.
//
// Parameters:
//   - options: the private options.
func readImage(options *avutil.Options) image {
	return avutil.Option(options, "video_size", image{}, func(s string) (i image, err error) {
		i.width, i.height, err = avutil.ParseImageSize(s)
		return i, err
	}).withRate(avutil.Option(options, "framerate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate))
}

// withRate returns the image with a frame rate.
//
// Parameters:
//   - rate: the rate.
func (i image) withRate(rate avutil.Rational) image {
	i.rate = rate
	return i
}

// addStream adds the stream to the input.
//
// Parameters:
//   - in: the input.
//   - packetSize: the number of bytes of a frame.
//   - parameters: the codec and the pixel format.
func (i image) addStream(in *avformat.Input, packetSize int, parameters avcodec.Parameters) {
	parameters.Type, parameters.Width, parameters.Height = avcodec.Video, i.width, i.height
	parameters.BitRate = avutil.Rescale(int64(packetSize)*8, int64(i.rate.Num), int64(i.rate.Den), avutil.RoundNearest)
	in.AddStream(parameters, i.rate.Inverse())
}

// openPacked makes a demuxer for a format in which several samples share some bytes.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
//   - i: the size and the rate of the frames.
//   - packetSize: the number of bytes of a frame.
//   - parameters: the codec and the pixel format.
func openPacked(in *avformat.Input, options *avutil.Options, i image, packetSize int, parameters avcodec.Parameters) (avformat.Demuxer, error) {
	if err := options.Err(); err != nil {
		return nil, err
	}
	if err := avutil.CheckImageSize(i.width, i.height); err != nil {
		return nil, err
	}
	i.addStream(in, packetSize, parameters)
	return &demuxer{in: in, packetSize: packetSize, frameSize: packetSize}, nil
}

// openBitPacked makes a demuxer for the packed formats of RFC 4175.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openBitPacked(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	format := avutil.Option(options, "pixel_format", avutil.PixelFormatYUV420P, avutil.ParsePixelFormat)
	i := readImage(options)
	const pair = 2 // The number of pixels in a group.
	groupSize, id := 5, avcodec.ID("bitpacked")
	switch format {
	case avutil.PixelFormatYUV422P10LE:
	case avutil.PixelFormatUYVY422:
		groupSize, id = 4, avcodec.RawVideo
	default:
		return nil, fmt.Errorf("unsupported format: %s for bitpacked", format)
	}
	return openPacked(in, options, i, i.width*i.height*groupSize/pair, avcodec.Parameters{
		ID: id, Tag: avformat.MakeTag("UYVY"), PixelFormat: format, BitsPerCodedSample: format.Descriptor().BitsPerPixel(),
	})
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
	format := avutil.Option(options, "pixel_format", avutil.PixelFormatYUV420P, avutil.ParsePixelFormat)
	image := readImage(options)
	strides := avutil.Option(options, "stride", nil, parseStrides)
	if err := options.Err(); err != nil {
		return nil, err
	}
	if image.width == 0 && image.height == 0 {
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
	image.addStream(in, packetSize, avcodec.Parameters{ID: avcodec.RawVideo, Tag: rawvideo.Tag(format), PixelFormat: format})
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
	size := d.in.Reader.Size()
	if time < 0 || size < 0 || time >= (size+int64(d.frameSize)-1)/int64(d.frameSize) {
		return fmt.Errorf("frame %d is not in the file", time)
	}
	d.in.SetNextTimes(s, time)
	return d.in.Reader.SeekTo(time * int64(d.frameSize))
}
