// Filters that move frames between the usual memory and the memory of a device.
// Copyright (c) the FFmpeg developers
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

// Ported to Go from libavfilter/vf_hwupload.c, vf_hwdownload.c and vf_hwmap.c in FFmpeg 9.1.

package flow

import (
	"errors"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, d := range []avfilter.Descriptor{
		{Name: "hwupload", Description: "Upload a normal frame to a hardware frame", Options: []string{"derive_device"}, New: newUpload},
		{Name: "hwdownload", Description: "Download a hardware frame to a normal frame", New: newDownload},
		{Name: "hwmap", Description: "Map hardware frames", Options: []string{"mode", "derive_device", "reverse"}, New: newMap},
	} {
		d.Inputs, d.Outputs, d.Hardware = avfilter.VideoPads, avfilter.VideoPads, true
		avfilter.Register(&d)
	}
}

// transfer is the part that the filters for the memory of devices have in common.
type transfer struct {
	context *avfilter.Context
	device  *avutil.Device      // The filter releases it. It can be nil.
	pool    *avutil.SurfacePool // The frames in the device. The filter releases it.
}

// Close implements [avfilter.Closer].
func (t *transfer) Close() {
	t.pool.Release()
	t.device.Release()
	t.pool, t.device = nil, nil
}

// derive replaces the device by a device of a different type for the same hardware.
//
// Parameters:
//   - source: the original device.
//   - name: the name of the type.
func (t *transfer) derive(source *avutil.Device, name string) error {
	kind, err := avutil.DeviceTypeByName(name)
	if err != nil {
		return err
	}
	derived, err := source.Derive(kind)
	if err != nil {
		return err
	}
	t.device.Release()
	t.device = derived
	return nil
}

// newPool makes the pool for the output.
//
// Parameters:
//   - contents: the format of the pixels.
func (t *transfer) newPool(contents avutil.PixelFormat) (err error) {
	in, out := t.context.Inputs[0], t.context.Outputs[0]
	format := avutil.SurfaceFormat{Format: out.PixelFormat, Contents: contents, Width: in.Width, Height: in.Height}
	t.pool, err = t.device.NewPool(format, t.context.SurfaceCount)
	return err
}

// send replaces the input frame by the output frame.
//
// Parameters:
//   - in: the input frame.
//   - out, err: the result of the operation that made the output frame.
func (t *transfer) send(in, out *avutil.Frame, err error) error {
	in.Release()
	if err != nil {
		return err
	}
	return t.context.Outputs[0].Push(out)
}

// upload copies frames to a device.
type upload struct{ transfer }

// newUpload makes the filter hwupload.
func newUpload(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	device := c.Graph.Device
	if device == nil {
		return nil, errors.New("a hardware device reference is required to upload frames to")
	}
	u := &upload{transfer{context: c, device: device.Retain()}}
	if name := o.String("derive_device", ""); name != "" {
		if err := u.derive(device, name); err != nil {
			u.Close()
			return nil, err
		}
	}
	return u, nil
}

// Negotiate implements [avfilter.Negotiator]. The filter does not change frames that are in a device.
func (u *upload) Negotiate() error {
	c := u.device.Driver.Constraints()
	u.context.Inputs[0].To.PixelFormats = avfilter.NewList(slices.Concat(c.Formats, c.Contents)...)
	u.context.Outputs[0].From.PixelFormats = avfilter.NewList(c.Formats...)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (u *upload) ConfigureOutput(out *avfilter.Link) error {
	in := u.context.Inputs[0]
	if in.PixelFormat == out.PixelFormat {
		if in.Pool == nil {
			return errors.New("the input frames have no device")
		}
		out.Pool = in.Pool
		return nil
	}
	contents := in.PixelFormat
	if in.Pool != nil {
		contents = in.Pool.Contents
	}
	err := u.newPool(contents)
	out.Pool = u.pool
	return err
}

// FilterFrame implements [avfilter.FrameFilter].
func (u *upload) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if u.pool == nil {
		return u.context.Outputs[0].Push(frame)
	}
	result, err := u.pool.Upload(frame)
	return u.send(frame, result, err)
}

// download copies frames from a device.
type download struct{ transfer }

// newDownload makes the filter hwdownload.
func newDownload(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
	return &download{transfer{context: c}}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (d *download) Negotiate() error {
	hardware := func(p *avutil.PixelDescriptor) bool { return p.Flags&avutil.PixelHardware != 0 }
	d.context.Inputs[0].To.PixelFormats = avfilter.AnyPixelFormat(hardware)
	d.context.Outputs[0].From.PixelFormats = avfilter.AnyPixelFormat(func(p *avutil.PixelDescriptor) bool { return !hardware(p) })
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *download) ConfigureInput(in *avfilter.Link) error {
	if in.Pool == nil {
		return errors.New("the input frames have no device")
	}
	d.pool = in.Pool.Retain()
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *download) ConfigureOutput(out *avfilter.Link) error {
	if formats := d.pool.Driver.TransferFormats(false); !slices.Contains(formats, out.PixelFormat) {
		return fmt.Errorf("the device cannot download frames as %s; put the filter format after hwdownload, with one of %v",
			out.PixelFormat, formats)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *download) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if frame.Pool() != d.pool {
		return d.send(frame, nil, errors.New("the input frame is not from the configured device"))
	}
	result, err := frame.Download(d.context.Outputs[0].PixelFormat)
	return d.send(frame, result, err)
}

// mapped gives access to frames with a different format or on a different device, without a copy.
type mapped struct {
	transfer
	mode       avutil.MapMode
	deviceType string // The type of the device to derive, or empty.
	reverse    bool   // Allocate the frames on the output device, and let the filter before this one write to them.
	supply     bool   // The filter supplies the memory of its input.

	inputPool *avutil.SurfacePool // The new pool of the input if reverse is true. It can be nil.
}

// newMap makes the filter hwmap.
func newMap(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	return &mapped{
		transfer: transfer{context: c, device: c.Graph.Device.Retain()},
		mode: avutil.Flags(o, "mode", avutil.MapRead|avutil.MapWrite, map[string]avutil.MapMode{
			"read": avutil.MapRead, "write": avutil.MapWrite, "overwrite": avutil.MapOverwrite, "direct": avutil.MapDirect,
		}),
		deviceType: o.String("derive_device", ""),
		reverse:    o.Int("reverse", 0, 0, 1) != 0,
	}, nil
}

// Close implements [avfilter.Closer].
func (m *mapped) Close() {
	m.inputPool.Release()
	m.inputPool = nil
	m.transfer.Close()
}

// Negotiate implements [avfilter.Negotiator]. The two sides can have different formats.
func (m *mapped) Negotiate() error {
	m.context.Inputs[0].To.PixelFormats = avfilter.AnyPixelFormat(nil)
	m.context.Outputs[0].From.PixelFormats = avfilter.AnyPixelFormat(nil)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *mapped) ConfigureOutput(out *avfilter.Link) error {
	in := m.context.Inputs[0]
	var err error
	if in.Pool != nil {
		err = m.connect(in, out)
	} else if m.device != nil {
		m.supply = true
		err = m.newPool(in.PixelFormat)
	} else {
		err = errors.New("mapping requires a device, or input frames that are in a device")
	}
	out.Pool = m.pool
	return err
}

// connect selects the pool for the output if the input frames have a pool.
//
// Parameters:
//   - in, out: the input and the output of the filter.
func (m *mapped) connect(in, out *avfilter.Link) (err error) {
	source := in.Pool
	if m.deviceType != "" {
		if err := m.derive(source.Device, m.deviceType); err != nil {
			return err
		}
	}
	fromDevice := in.PixelFormat == source.Format
	toDevice := out.PixelFormat.Descriptor().Flags&avutil.PixelHardware != 0
	switch {
	case fromDevice && toDevice:
		if m.device == nil {
			return errors.New("a device is required to map to a hardware format")
		}
		if !m.reverse {
			m.pool, err = source.Derive(m.device, out.PixelFormat, m.mode)
			return err
		}
		if err = m.newPool(source.Contents); err != nil {
			return err
		}
		// The filter before this one now gets frames of the new pool.
		m.inputPool, err = m.pool.Derive(source.Device, in.PixelFormat, m.mode)
		in.Pool = m.inputPool
		return err
	case fromDevice, out.PixelFormat == source.Format && in.PixelFormat == source.Contents:
		m.pool = source.Retain()
		return nil
	}
	return fmt.Errorf("the filter cannot map from %s (%s) to %s", in.PixelFormat, source.Format, out.PixelFormat)
}

// SupplyFrame implements [avfilter.FrameSupplier].
func (m *mapped) SupplyFrame(in *avfilter.Link) (*avutil.Frame, error) {
	if !m.supply {
		return nil, nil
	}
	frame, err := m.pool.NewFrame()
	if err != nil {
		return nil, err
	}
	defer frame.Release()
	return frame.Map(in.PixelFormat, nil, m.mode)
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *mapped) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	format, pool := m.context.Outputs[0].PixelFormat, m.pool
	if format != pool.Format {
		pool = nil
	}
	result, err := frame.Map(format, pool, m.mode)
	if errors.Is(err, avutil.ErrUnsupported) && frame.Surface() == nil && pool != nil && m.mode&avutil.MapDirect == 0 {
		// The filter before this one did not write to the memory of the device.
		result, err = pool.Upload(frame)
	}
	return m.send(frame, result, err)
}
