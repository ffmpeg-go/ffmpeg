// H.264 encoding with the port of x264
// Copyright (C) 2005  Mans Rullgard <mans@mansr.com>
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

// Ported to Go from libavcodec/libx264.c in FFmpeg 9.1.

// Package libx264 registers the encoders libx264 and libx264rgb, which make H.264 streams with the package x264.
//
// A program that imports this package must follow the GPL, version 2 or later.
package libx264

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/x264"
)

// lambdaScale is the Lagrange factor for the quantizer 1.
const lambdaScale = 118

func init() {
	register("libx264", "libx264 H.264 / AVC / MPEG-4 AVC / MPEG-4 part 10", avcodec.VideoSupport{
		PixelFormats: []avutil.PixelFormat{
			avutil.PixelFormatYUV420P, avutil.PixelFormatYUVJ420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUVJ422P,
			avutil.PixelFormatYUV444P, avutil.PixelFormatYUVJ444P, avutil.PixelFormatNV12, avutil.PixelFormatNV16,
			avutil.PixelFormatNV21, avutil.PixelFormatYUV420P10LE, avutil.PixelFormatYUV422P10LE, avutil.PixelFormatYUV444P10LE,
			avutil.PixelFormatNV20LE, avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY10LE,
		},
		Ranges: []avutil.ColorRange{avutil.RangeLimited, avutil.RangeFull},
	})
	register("libx264rgb", "libx264 H.264 / AVC / MPEG-4 AVC / MPEG-4 part 10 RGB", avcodec.VideoSupport{
		PixelFormats: []avutil.PixelFormat{avutil.PixelFormatBGR0, avutil.PixelFormatBGR24, avutil.PixelFormatRGB24},
	})
}

// register adds an encoder.
//
// Parameters:
//   - name, longName: the names.
//   - support: the formats of the frames.
func register(name, longName string, support avcodec.VideoSupport) {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor:   avcodec.Descriptor{Name: name, LongName: longName, Type: avcodec.Video, ID: avcodec.H264, Options: optionNames},
		VideoSupport: support, StatisticsFile: true, New: newEncoder,
	})
}

// colorspaces has the format in the package x264 for each pixel format.
var colorspaces = map[avutil.PixelFormat]x264.Colorspace{
	avutil.PixelFormatYUV420P: x264.YUV420, avutil.PixelFormatYUVJ420P: x264.YUV420, avutil.PixelFormatYUV420P10LE: x264.YUV420,
	avutil.PixelFormatYUV422P: x264.YUV422, avutil.PixelFormatYUVJ422P: x264.YUV422, avutil.PixelFormatYUV422P10LE: x264.YUV422,
	avutil.PixelFormatYUV444P: x264.YUV444, avutil.PixelFormatYUVJ444P: x264.YUV444, avutil.PixelFormatYUV444P10LE: x264.YUV444,
	avutil.PixelFormatNV12: x264.NV12, avutil.PixelFormatNV16: x264.NV16, avutil.PixelFormatNV20LE: x264.NV16, avutil.PixelFormatNV21: x264.NV21,
	avutil.PixelFormatGRAY8: x264.Gray, avutil.PixelFormatGRAY10LE: x264.Gray,
	avutil.PixelFormatBGR0: x264.BGRA, avutil.PixelFormatBGR24: x264.BGR, avutil.PixelFormatRGB24: x264.RGB,
}

// encoder connects an encoder of the package x264 to the framework. It implements [avcodec.Encoder] and [avcodec.Closer].
type encoder struct {
	parameters avcodec.Parameters
	options    options
	settings   *x264.Parameters // The present settings of the encoder.
	encoder    *x264.Encoder
	format     *avutil.PixelDescriptor
	message    []byte // The message of x264 about its settings. It must be in the first packet. It is nil if it is in the stream.
	warnings   func(string)
	warned     bool // The program has the warning about the regions of interest.
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options of the user.
func newEncoder(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{parameters: *frames, format: frames.PixelFormat.Descriptor()}
	e.warnings = func(text string) { o.Warnings = append(o.Warnings, strings.TrimSpace(text)) }
	if e.parameters.SampleAspect.Den == 0 {
		e.parameters.SampleAspect = avutil.Rational{Num: 0, Den: 1}
	}
	e.options = readOptions(o)
	var err error
	if e.settings, err = e.configure(); err != nil {
		return nil, err
	}

	p := &e.parameters
	p.ID, p.Tag, p.BitRate = avcodec.H264, 0, int64(e.settings.Rate.Bitrate)*1000
	switch {
	case e.settings.BFrames == 0:
		p.VideoDelay = 0
	case e.settings.BPyramid == x264.PyramidNone:
		p.VideoDelay = 1
	default:
		p.VideoDelay = 2
	}

	// The goroutines of the encoder can also send messages, but the program reads the warnings only one time after the start.
	var started atomic.Bool
	e.settings.LogLevel = x264.LogDebug // With a lower level, x264 does not measure the quality.
	e.settings.Log = func(level x264.LogLevel, message string) {
		if level == x264.LogWarning && !started.Load() {
			e.warnings(message)
		}
	}
	e.encoder, err = x264.NewEncoder(e.settings)
	started.Store(true)
	if err != nil {
		return nil, err
	}
	if e.options.flags.Has(avcodec.FlagGlobalHeader) {
		if err := e.makeExtradata(); err != nil {
			e.Close()
			return nil, err
		}
	}
	r := &e.settings.Rate
	p.SideData.Set(avcodec.SideCPBProperties, avcodec.PackSideData(avcodec.CodedPicture{
		BufferSize: int64(r.BufferSize) * 1000, MaxRate: int64(r.BufferRate) * 1000, AverageRate: int64(r.Bitrate) * 1000, Delay: math.MaxUint64,
	}))
	return e, nil
}

// Parameters implements [avcodec.Encoder].
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Close implements [avcodec.Closer]. It also completes the file with the statistics.
func (e *encoder) Close() {
	if e.encoder != nil {
		e.encoder.Close()
		e.encoder = nil
	}
}

// makeExtradata puts the parameter sets in the extradata, and keeps the message of x264 for the first packet.
func (e *encoder) makeExtradata() error {
	var sets, pictures []byte
	for _, unit := range e.encoder.Headers() {
		switch unit.Type {
		case x264.UnitMessage:
			e.message = slices.Clone(unit.Data)
		case x264.UnitSequenceSet:
			sets = append(sets, unit.Data...)
		case x264.UnitPictureSet:
			pictures = append(pictures, unit.Data...)
		}
	}
	if e.settings.AnnexB {
		e.parameters.Extradata = append(sets, pictures...)
		return nil
	}
	const prefix, lengthSize = 4, 2 // Each set has a prefix of four bytes with its size. The configuration keeps two of them.
	if len(sets) < prefix+4 || len(pictures) < prefix {
		return errors.New("the encoder made no parameter sets")
	}
	profile := sets[prefix+1 : prefix+4]
	record := append([]byte{1}, profile...)
	record = append(record, 0xFF, 0xE1)
	record = append(record, sets[prefix-lengthSize:]...)
	record = append(record, 1)
	record = append(record, pictures[prefix-lengthSize:]...)
	depth := byte(e.settings.Depth - 8)
	e.parameters.Extradata = append(record, 0xFC|e.chromaFormat(), 0xF8|depth, 0xF8|depth, 0)
	return nil
}

// chromaFormat returns the number of the chroma format in the standard.
func (e *encoder) chromaFormat() byte {
	switch d := e.format; {
	case d.Components < 3:
		return 0
	case d.ChromaShiftY == 1:
		return 1
	case d.ChromaShiftX == 1:
		return 2
	}
	return 3
}

// Encode implements [avcodec.Encoder].
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame != nil {
		picture, err := e.newPicture(frame)
		if err != nil {
			return err
		}
		return e.encode(picture, emit)
	}
	for e.encoder.Delayed() > 0 {
		if err := e.encode(nil, emit); err != nil {
			return err
		}
	}
	return nil
}

// encode sends a picture to the encoder, and sends the complete picture to the receiver.
//
// Parameters:
//   - in: the picture, or nil at the end of the stream.
//   - emit: the receiver.
func (e *encoder) encode(in *x264.Picture, emit func(*avcodec.Packet) error) error {
	units, out, err := e.encoder.Encode(in)
	if err != nil || len(units) == 0 {
		return err
	}
	size := len(e.message)
	for _, unit := range units {
		size += len(unit.Data)
	}
	p := &avcodec.Packet{PTS: out.PTS, DTS: out.DTS, Key: out.Keyframe}
	p.Duration, _ = out.Opaque.(int64)
	defer p.Release()
	p.Allocate(size)
	data := append(p.Data[:0], e.message...)
	for _, unit := range units {
		data = append(data, unit.Data...)
	}
	e.message = nil

	stats := avcodec.QualityStats{Lambda: (out.QuantizerPlus - 1) * lambdaScale}
	switch out.Type {
	case x264.TypeIDR, x264.TypeI:
		stats.Picture = avutil.PictureI
	case x264.TypeP:
		stats.Picture = avutil.PictureP
	case x264.TypeB, x264.TypeReferenceB:
		stats.Picture = avutil.PictureB
	default:
		return fmt.Errorf("x264: the picture type %d is not known", out.Type)
	}
	if e.options.flags.Has(avcodec.FlagPSNR) {
		stats.SquaredErrors = e.squaredErrors(&out.Quality)
	}
	p.SideData.Set(avcodec.SideQualityStats, stats.Pack())
	return emit(p)
}

// squaredErrors calculates the sum of the squared errors of each plane.
//
// Parameters:
//   - q: the quality of the picture.
func (e *encoder) squaredErrors(q *x264.Quality) []int {
	largest := float64(int(1)<<e.format.Component[0].Depth - 1)
	sums := make([]int, e.format.Components)
	for i := range sums {
		if i >= len(q.PSNR) {
			break // The formats with padding have a fourth component.
		}
		samples := float64(e.parameters.Width) * float64(e.parameters.Height)
		if i > 0 {
			samples /= float64(int(1) << (e.format.ChromaShiftX + e.format.ChromaShiftY))
		}
		mean := float64(largest*largest) / libm.Pow(10, q.PSNR[i]/10)
		sums[i] = int(math.Floor(float64(mean*samples) + 0.5))
	}
	return sums
}
