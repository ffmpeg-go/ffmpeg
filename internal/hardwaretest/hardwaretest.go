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

// Package hardwaretest contains a device that is only a part of the memory of the program. It shows that frames stay in
// a device, on machines without a graphics card. Only tests import it.
//
// The package registers the types of devices "memory" and "mirror". A mirror shares the frames of a memory device. The
// package also registers codecs for raw video and the filter invert_memory, which use the frames in the device.
package hardwaretest

import (
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// MemoryFormat and MirrorFormat are the pixel formats of the frames in the two types of devices.
const (
	MemoryFormat = avutil.PixelFormatVULKAN
	MirrorFormat = avutil.PixelFormatOPENCL
)

// UnsupportedWidth is the width of the images that the accelerator does not support. ChangingWidth is the width of the
// images that it does not support after the second packet.
const (
	UnsupportedWidth = 34
	ChangingWidth    = 36
)

// Statistics counts the operations of all devices of the package.
var Statistics struct {
	Uploads, Downloads, Maps          atomic.Int32
	Devices, Pools, Surfaces, Mapped  atomic.Int32 // The resources that have an owner now.
	Encoded, Decoded, Filtered, Codec atomic.Int32
}

// Reset sets the numbers of the operations to zero.
func Reset() {
	s := &Statistics
	for _, n := range []*atomic.Int32{&s.Uploads, &s.Downloads, &s.Maps, &s.Encoded, &s.Decoded, &s.Filtered} {
		n.Store(0)
	}
}

// Leaks returns an error if a resource still has an owner.
func Leaks() error {
	s := &Statistics
	if d, p, f, m, c := s.Devices.Load(), s.Pools.Load(), s.Surfaces.Load(), s.Mapped.Load(), s.Codec.Load(); d|p|f|m|c != 0 {
		return fmt.Errorf("resources in use: %d devices, %d pools, %d surfaces, %d mapped frames, %d codecs", d, p, f, m, c)
	}
	return nil
}

func init() {
	avutil.RegisterDeviceType(&avutil.DeviceType{
		Name: "memory",
		Open: func(name string, options map[string]string) (avutil.DeviceDriver, error) {
			if name == "missing" {
				return nil, errors.New("no such device")
			}
			d := &device{format: MemoryFormat}
			if _, limited := options["limited"]; limited {
				d.limit = 3
			}
			Statistics.Devices.Add(1)
			return d, nil
		},
	})
	avutil.RegisterDeviceType(&avutil.DeviceType{
		Name: "mirror",
		Open: func(string, map[string]string) (avutil.DeviceDriver, error) {
			return nil, errors.New("a mirror needs a memory device")
		},
		Derive: func(source *avutil.Device) (avutil.DeviceDriver, error) {
			if source.Type.Name != "memory" {
				return nil, avutil.ErrUnsupported
			}
			Statistics.Devices.Add(1)
			return &device{format: MirrorFormat}, nil
		},
	})
	raw := avcodec.Descriptor{
		Name: "rawvideo_memory", LongName: "raw video in a test device", ID: avcodec.RawVideo, Type: avcodec.Video,
		Devices: []avcodec.DeviceSupport{{Type: "memory", Format: MemoryFormat}},
	}
	avcodec.RegisterAccelerator(&avcodec.DecoderDescriptor{Descriptor: raw, New: newDecoder})
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{Descriptor: raw, New: newEncoder})
	avfilter.Register(&avfilter.Descriptor{
		Name: "invert_memory", Description: "Invert the pixels in a test device.",
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) { return &invert{c}, nil },
	})
}

// device is the driver for the two types.
type device struct {
	format avutil.PixelFormat
	limit  int // The largest number of frames in a pool, or zero.
}

// Constraints implements [avutil.DeviceDriver].
func (d *device) Constraints() avutil.DeviceConstraints {
	return avutil.DeviceConstraints{
		Formats:  []avutil.PixelFormat{d.format},
		Contents: []avutil.PixelFormat{avutil.PixelFormatYUV420P, avutil.PixelFormatNV12, avutil.PixelFormatGRAY8},
		MinWidth: 16, MinHeight: 16, MaxWidth: 4096, MaxHeight: 4096,
	}
}

// NewPool implements [avutil.DeviceDriver].
func (d *device) NewPool(p *avutil.SurfacePool) (avutil.PoolDriver, error) {
	Statistics.Pools.Add(1)
	return &pool{format: p.SurfaceFormat, limit: d.limit}, nil
}

// Close implements [avutil.DeviceDriver].
func (d *device) Close() { Statistics.Devices.Add(-1) }

// pool is the driver for the frames. The handle of a surface is a frame in the usual memory.
type pool struct {
	format       avutil.SurfaceFormat
	limit, count int
}

// NewSurface implements [avutil.PoolDriver].
func (p *pool) NewSurface() (any, error) {
	if p.limit > 0 && p.count == p.limit {
		return nil, errors.New("the pool has no more frames")
	}
	f := &avutil.Frame{PixelFormat: p.format.Contents, Width: p.format.Width, Height: p.format.Height}
	if err := f.AllocateImage(); err != nil {
		return nil, err
	}
	p.count++
	Statistics.Surfaces.Add(1)
	return f, nil
}

// FreeSurface implements [avutil.PoolDriver].
func (p *pool) FreeSurface(handle any) {
	handle.(*avutil.Frame).Release()
	Statistics.Surfaces.Add(-1)
}

// TransferFormats implements [avutil.PoolDriver].
func (p *pool) TransferFormats(bool) []avutil.PixelFormat {
	return []avutil.PixelFormat{p.format.Contents}
}

// Pixels returns the frame with the planes. The frame can be in a device of the package.
//
// Parameters:
//   - f: the frame.
func Pixels(f *avutil.Frame) *avutil.Frame {
	if s := f.Surface(); s != nil {
		return s.Handle.(*avutil.Frame)
	}
	return f
}

// Transfer implements [avutil.PoolDriver].
func (p *pool) Transfer(dst, src *avutil.Frame) error {
	to, from := Pixels(dst), Pixels(src)
	if to.PixelFormat != from.PixelFormat {
		return avutil.ErrUnsupported
	}
	rows, err := avutil.ImageLinesizes(to.PixelFormat, src.Width)
	if err != nil {
		return err
	}
	for i := range to.Data {
		avutil.CopyRows(to.Data[i], from.Data[i], to.Linesize[i], from.Linesize[i], rows[i],
			to.PixelFormat.Descriptor().PlaneHeight(i, src.Height))
	}
	if dst.Surface() != nil {
		Statistics.Uploads.Add(1)
	}
	if src.Surface() != nil {
		Statistics.Downloads.Add(1)
	}
	return nil
}

// Map implements [avutil.PoolMapper].
func (p *pool) Map(dst, src *avutil.Frame, _ avutil.MapMode) (func(), error) {
	if src.Surface() == nil {
		return nil, avutil.ErrUnsupported
	}
	pixels := Pixels(src)
	if s := dst.Surface(); s != nil {
		s.Handle = pixels
	} else if dst.PixelFormat == pixels.PixelFormat {
		dst.Data, dst.Linesize = pixels.Data, pixels.Linesize
	} else {
		return nil, avutil.ErrUnsupported
	}
	Statistics.Maps.Add(1)
	Statistics.Mapped.Add(1)
	return func() { Statistics.Mapped.Add(-1) }, nil
}

// Close implements [avutil.PoolDriver].
func (p *pool) Close() { Statistics.Pools.Add(-1) }

// invert is a filter that writes its result to a new frame in the device.
type invert struct{ context *avfilter.Context }

// Negotiate implements [avfilter.Negotiator].
func (i *invert) Negotiate() error {
	i.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(MemoryFormat, MirrorFormat)})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (i *invert) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	out, err := i.context.Outputs[0].NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	to, from := Pixels(out), Pixels(frame)
	for p := range to.Data {
		for n, v := range from.Data[p] {
			to.Data[p][n] = ^v
		}
	}
	Statistics.Filtered.Add(1)
	return i.context.Outputs[0].Push(out)
}

// decoder is a decoder for raw video. Its frames are in the device.
type decoder struct {
	avcodec.Decoder
	pool    *avutil.SurfacePool
	packets int
	width   int
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	if stream.Width == UnsupportedWidth {
		return nil, fmt.Errorf("width %d: %w", stream.Width, avutil.ErrUnsupported)
	}
	usual, err := avcodec.DecoderByName("rawvideo")
	if err != nil {
		return nil, err
	}
	d := &decoder{width: stream.Width}
	if d.Decoder, err = usual.New(stream, options); err != nil {
		return nil, err
	}
	format := avutil.SurfaceFormat{Format: MemoryFormat, Contents: stream.PixelFormat, Width: stream.Width, Height: stream.Height}
	if d.pool, err = stream.Device.NewPool(format, 2); err != nil {
		return nil, err
	}
	Statistics.Codec.Add(1)
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if d.packets++; d.width == ChangingWidth && d.packets > 2 {
		return avutil.ErrUnsupported
	}
	return d.Decoder.Decode(packet, func(frame *avutil.Frame) error {
		inDevice, err := d.pool.Upload(frame)
		if err != nil {
			return err
		}
		defer inDevice.Release()
		Statistics.Decoded.Add(1)
		return emit(inDevice)
	})
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() {
	d.pool.Release()
	Statistics.Codec.Add(-1)
}

// encoder is an encoder for raw video. It reads the frames in the device.
type encoder struct{ avcodec.Encoder }

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	if frames.Pool == nil {
		return nil, errors.New("the frames must be in a memory device")
	}
	usual, err := avcodec.EncoderByName("rawvideo")
	if err != nil {
		return nil, err
	}
	pixels := *frames
	pixels.PixelFormat = frames.Pool.Contents
	e := &encoder{}
	if e.Encoder, err = usual.New(&pixels, options); err != nil {
		return nil, err
	}
	Statistics.Codec.Add(1)
	return e, nil
}

// Encode implements [avcodec.Encoder].
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return e.Encoder.Encode(nil, emit)
	}
	pixels := Pixels(frame).Share()
	defer pixels.Release()
	pixels.CopyProperties(frame)
	Statistics.Encoded.Add(1)
	return e.Encoder.Encode(pixels, emit)
}

// Close implements [avcodec.Closer].
func (e *encoder) Close() { Statistics.Codec.Add(-1) }
