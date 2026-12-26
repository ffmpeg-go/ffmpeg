// Devices, such as graphics cards, that can keep frames in their own memory.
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

// Ported to Go from libavutil/hwcontext.c in FFmpeg 9.1.

package avutil

import (
	"errors"
	"fmt"
	"iter"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/internal/registry"
)

// DeviceType describes an interface to devices, such as Vulkan. A module for a device registers its type.
type DeviceType struct {
	Name string // The name in FFmpeg, such as "vulkan".

	// Open connects to a device. The name of the device is empty if the user did not select one.
	Open func(name string, options map[string]string) (DeviceDriver, error)

	// Derive connects to the same hardware as a device of a different type. The error is [ErrUnsupported] if
	// this is not possible. The function can be nil.
	Derive func(source *Device) (DeviceDriver, error)
}

// DeviceDriver is the part of a device that is different for each type.
type DeviceDriver interface {
	// Constraints tells which frames the device can hold.
	Constraints() DeviceConstraints
	// NewPool prepares the memory for a new pool. If the field Source of the pool is not nil, the frames come from
	// that pool, and the driver only maps them.
	NewPool(p *SurfacePool) (PoolDriver, error)
	// Close releases the device. There are no more pools.
	Close()
}

// DeviceConstraints tells which frames a device can hold.
type DeviceConstraints struct {
	Formats  []PixelFormat // The formats of the frames in the device. The first one is the usual one.
	Contents []PixelFormat // The formats of the pixels that the device can hold.

	// The largest size is zero if it has no limit.
	MinWidth, MinHeight, MaxWidth, MaxHeight int
}

// PoolDriver is the part of a pool that is different for each type of device.
type PoolDriver interface {
	// NewSurface allocates the memory for one frame in the device. The result has a meaning only for the type.
	NewSurface() (handle any, err error)
	// FreeSurface releases the memory.
	FreeSurface(handle any)
	// TransferFormats lists the pixel formats for the transfer to or from the device, with the best one first.
	TransferFormats(toDevice bool) []PixelFormat
	// Transfer copies the pixels between two frames. At least one of them is in a pool of the type. The error is
	// [ErrUnsupported] if the driver cannot copy between them.
	Transfer(dst, src *Frame) error
	// Close releases the pool. All surfaces are free.
	Close()
}

// PoolMapper is a [PoolDriver] that can give access to a frame without a copy.
type PoolMapper interface {
	// Map gives access to a frame with a different format. For a result in a device, the function sets the handle of
	// the surface. For a different result, it sets the planes. The caller sets all other fields.
	//
	// The result is a function that stops the access. It can be nil. The error is [ErrUnsupported] if the
	// driver cannot map between the two formats.
	Map(dst, src *Frame, mode MapMode) (unmap func(), err error)
}

// MapMode tells how a program uses a mapped frame.
type MapMode int

const (
	MapRead      MapMode = 1 << iota // The program reads the pixels.
	MapWrite                         // The program changes the pixels.
	MapOverwrite                     // The program replaces all pixels. The old pixels are not necessary.
	MapDirect                        // The device must not make a copy.
)

var deviceTypes registry.Registry[DeviceType]

// RegisterDeviceType adds a type of device. Call it only from an init function.
func RegisterDeviceType(t *DeviceType) { deviceTypes.Add(t.Name, t) }

// DeviceTypes returns the types of devices that this program supports, in the order of their names.
func DeviceTypes() iter.Seq[*DeviceType] { return deviceTypes.All() }

// DeviceTypeByName returns the type of device with a name.
func DeviceTypeByName(name string) (*DeviceType, error) {
	if t := deviceTypes.Get(name); t != nil {
		return t, nil
	}
	return nil, fmt.Errorf("device type %q is not in this program: %w", name, ErrUnsupported)
}

// owners counts the owners of a resource. The maker of the resource is the first owner.
type owners struct{ others atomic.Int32 }

// add adds an owner.
func (o *owners) add() { o.others.Add(1) }

// remove removes an owner. The result is true if it was the last owner.
func (o *owners) remove() bool {
	left := o.others.Add(-1)
	if left < -1 {
		panic("avutil: device resource released too many times")
	}
	return left == -1
}

// Device is a connection to a device. It closes when its last owner releases it.
type Device struct {
	Type   *DeviceType
	Driver DeviceDriver

	source *Device // The device that Derive used, or nil.
	owners owners
}

// OpenDevice connects to a device of the type. The caller must release the device.
//
// Parameters:
//   - name: the name of the device, or empty for the usual one.
//   - options: the options for the type.
func (t *DeviceType) OpenDevice(name string, options map[string]string) (*Device, error) {
	driver, err := t.Open(name, options)
	if err != nil {
		return nil, fmt.Errorf("device of type %s: %w", t.Name, err)
	}
	return &Device{Type: t, Driver: driver}, nil
}

// Retain adds an owner and returns the same device. A nil device stays nil.
func (d *Device) Retain() *Device {
	if d != nil {
		d.owners.add()
	}
	return d
}

// Release removes an owner. A nil device is permitted.
func (d *Device) Release() {
	if d != nil && d.owners.remove() {
		d.Driver.Close()
		d.source.Release()
	}
}

// origins returns the device, the device that it comes from, and so on.
func (d *Device) origins() iter.Seq[*Device] {
	return func(yield func(*Device) bool) {
		for ; d != nil && yield(d); d = d.source {
		}
	}
}

// Derive returns a device of a different type for the same hardware. The caller must release the result. If the device
// comes from a device of that type, the result is the original device.
//
// Parameters:
//   - t: the type.
func (d *Device) Derive(t *DeviceType) (*Device, error) {
	for origin := range d.origins() {
		if origin.Type == t {
			return origin.Retain(), nil
		}
	}
	if t.Derive != nil {
		for origin := range d.origins() {
			driver, err := t.Derive(origin)
			if err == nil {
				return &Device{Type: t, Driver: driver, source: d.Retain()}, nil
			}
			if !errors.Is(err, ErrUnsupported) {
				return nil, fmt.Errorf("device of type %s from type %s: %w", t.Name, origin.Type.Name, err)
			}
		}
	}
	return nil, fmt.Errorf("device of type %s from type %s: %w", t.Name, d.Type.Name, ErrUnsupported)
}

// SurfaceFormat describes the frames of a pool.
type SurfaceFormat struct {
	Format        PixelFormat // The format of the frames, which shows the type of the device.
	Contents      PixelFormat // The format of the pixels in the device.
	Width, Height int
}

// SurfacePool supplies frames in the memory of a device. All frames have the same format. A frame goes back to the pool
// when its last owner releases it. The pool closes when it has no owners and no frames.
//
// A pool is safe for concurrent use.
type SurfacePool struct {
	SurfaceFormat
	Device *Device
	Source *SurfacePool // The pool that supplies the memory, or nil if the pool has its own memory.
	Driver PoolDriver

	mode   MapMode // The access to the memory of the source.
	owners owners
	lock   sync.Mutex
	free   []any // The handles of the surfaces without a use.
}

// NewPool makes a pool. The caller must release it.
//
// Parameters:
//   - format: describes the frames.
//   - count: the number of frames to allocate immediately. Some devices cannot add more frames later.
func (d *Device) NewPool(format SurfaceFormat, count int) (*SurfacePool, error) {
	c := d.Driver.Constraints()
	switch {
	case !slices.Contains(c.Formats, format.Format):
		return nil, fmt.Errorf("a device of type %s does not support the format %s", d.Type.Name, format.Format)
	case !slices.Contains(c.Contents, format.Contents):
		return nil, fmt.Errorf("a device of type %s cannot hold pixels in the format %s", d.Type.Name, format.Contents)
	case format.Width < c.MinWidth || format.Height < c.MinHeight ||
		c.MaxWidth > 0 && format.Width > c.MaxWidth || c.MaxHeight > 0 && format.Height > c.MaxHeight:
		return nil, fmt.Errorf("a device of type %s does not support the size %dx%d", d.Type.Name, format.Width, format.Height)
	}
	p, err := d.newPool(&SurfacePool{SurfaceFormat: format})
	if err != nil {
		return nil, err
	}
	for range count {
		handle, err := p.Driver.NewSurface()
		if err != nil {
			p.Release()
			return nil, fmt.Errorf("memory of a device of type %s: %w", d.Type.Name, err)
		}
		p.free = append(p.free, handle)
	}
	return p, nil
}

// newPool connects a pool to the device.
//
// Parameters:
//   - p: the pool, with its format and its source.
func (d *Device) newPool(p *SurfacePool) (*SurfacePool, error) {
	if err := CheckImageSize(p.Width, p.Height); err != nil {
		return nil, err
	}
	p.Device = d
	var err error
	if p.Driver, err = d.Driver.NewPool(p); err != nil {
		return nil, fmt.Errorf("frames of a device of type %s: %w", d.Type.Name, err)
	}
	d.Retain()
	p.Source.Retain()
	return p, nil
}

// Derive returns a pool for the same memory on a different device. The caller must release the result. If the pool
// comes from a pool of that device, the result is the original pool.
//
// Parameters:
//   - d: the device.
//   - format: the format of the frames on the device.
//   - mode: the access to the memory.
func (p *SurfacePool) Derive(d *Device, format PixelFormat, mode MapMode) (*SurfacePool, error) {
	if p.Source != nil && p.Source.Device == d {
		return p.Source.Retain(), nil
	}
	derived := &SurfacePool{SurfaceFormat: p.SurfaceFormat, Source: p, mode: mode}
	derived.Format = format
	return d.newPool(derived)
}

// Retain adds an owner and returns the same pool. A nil pool stays nil.
func (p *SurfacePool) Retain() *SurfacePool {
	if p != nil {
		p.owners.add()
	}
	return p
}

// Release removes an owner. A nil pool is permitted.
func (p *SurfacePool) Release() {
	if p == nil || !p.owners.remove() {
		return
	}
	for _, handle := range p.free {
		p.Driver.FreeSurface(handle)
	}
	p.free = nil
	p.Driver.Close()
	p.Source.Release()
	p.Device.Release()
}

// take returns the handle of a free surface.
func (p *SurfacePool) take() (any, error) {
	p.lock.Lock()
	defer p.lock.Unlock()
	if last := len(p.free) - 1; last >= 0 {
		handle := p.free[last]
		p.free = p.free[:last]
		return handle, nil
	}
	return p.Driver.NewSurface()
}

// give puts a surface back in the pool.
//
// Parameters:
//   - handle: the handle of the surface.
func (p *SurfacePool) give(handle any) {
	p.lock.Lock()
	defer p.lock.Unlock()
	p.free = append(p.free, handle)
}

// NewFrame returns a frame in the memory of the device. The contents are not defined.
func (p *SurfacePool) NewFrame() (*Frame, error) {
	if p.Source != nil {
		frame, err := p.Source.NewFrame()
		if err != nil {
			return nil, err
		}
		defer frame.Release()
		return frame.Map(p.Format, p, p.mode)
	}
	handle, err := p.take()
	if err != nil {
		return nil, fmt.Errorf("memory of a device of type %s: %w", p.Device.Type.Name, err)
	}
	return p.frame(&Surface{Pool: p.Retain(), Handle: handle}), nil
}

// frame returns a frame for a surface of the pool.
//
// Parameters:
//   - s: the surface. The frame becomes its owner.
func (p *SurfacePool) frame(s *Surface) *Frame {
	return &Frame{PixelFormat: p.Format, Width: p.Width, Height: p.Height, PTS: NoTimestamp, surface: s}
}

// Surface is the memory of a frame in a device.
type Surface struct {
	Pool   *SurfacePool
	Handle any // The driver of the device sets it and knows its type.

	mapping *mapping // It is nil if the memory is from the pool.
	owners  owners
}

// retain adds an owner. A nil surface is permitted.
func (s *Surface) retain() {
	if s != nil {
		s.owners.add()
	}
}

// release removes an owner. A nil surface is permitted.
func (s *Surface) release() {
	if s == nil || !s.owners.remove() {
		return
	}
	if s.mapping != nil {
		s.mapping.end()
	} else {
		s.Pool.give(s.Handle)
	}
	s.Pool.Release()
}

// mapping is the connection between a mapped frame and the original frame.
type mapping struct {
	source *Frame
	unmap  func()
}

// end stops the access to the original frame and releases it.
func (m *mapping) end() {
	if m.unmap != nil {
		m.unmap()
	}
	m.source.Release()
}

// Surface returns the memory of the frame in a device. The result is nil if the frame is not in a device.
func (f *Frame) Surface() *Surface { return f.surface }

// Pool returns the pool that the frame comes from. The result is nil if the frame is not in a device.
func (f *Frame) Pool() *SurfacePool {
	if f.surface == nil {
		return nil
	}
	return f.surface.Pool
}

// eachDriver calls a function with the driver for each frame that is in a device, until the function supports the
// operation.
//
// Parameters:
//   - operation: the function.
//   - first, second: the frames.
func eachDriver(operation func(PoolDriver) error, first, second *Frame) error {
	err := ErrUnsupported
	for _, f := range []*Frame{first, second} {
		if p := f.Pool(); p != nil {
			if err = operation(p.Driver); !errors.Is(err, ErrUnsupported) {
				return err
			}
		}
	}
	return err
}

// Transfer copies the pixels between two frames that have the same size. At least one of them is in a device.
//
// Parameters:
//   - dst, src: the frames. They have memory.
func Transfer(dst, src *Frame) error {
	err := eachDriver(func(d PoolDriver) error { return d.Transfer(dst, src) }, src, dst)
	if err != nil {
		return fmt.Errorf("copy of a frame from %s to %s: %w", src.PixelFormat, dst.PixelFormat, err)
	}
	return nil
}

// transferTo copies a frame and its properties. The result is the new frame.
//
// Parameters:
//   - dst: the new frame. The function releases it after an error.
func (f *Frame) transferTo(dst *Frame) (*Frame, error) {
	dst.Width, dst.Height = f.Width, f.Height
	if err := Transfer(dst, f); err != nil {
		dst.Release()
		return nil, err
	}
	dst.CopyProperties(f)
	return dst, nil
}

// Upload returns a copy of a frame in the memory of the device.
//
// Parameters:
//   - src: the frame. It is not larger than the frames of the pool.
func (p *SurfacePool) Upload(src *Frame) (*Frame, error) {
	if src.Width > p.Width || src.Height > p.Height {
		return nil, fmt.Errorf("a frame of %dx%d is too large for a device frame of %dx%d", src.Width, src.Height, p.Width, p.Height)
	}
	dst, err := p.NewFrame()
	if err != nil {
		return nil, err
	}
	return src.transferTo(dst)
}

// Download returns a copy of a device frame in the usual memory.
//
// Parameters:
//   - format: the pixel format of the result, or PixelNone for the best format of the device.
func (f *Frame) Download(format PixelFormat) (*Frame, error) {
	if f.surface == nil {
		return nil, errors.New("the frame is not in the memory of a device")
	}
	if format == PixelNone {
		formats := f.Pool().Driver.TransferFormats(false)
		if len(formats) == 0 {
			return nil, fmt.Errorf("download from a device of type %s: %w", f.Pool().Device.Type.Name, ErrUnsupported)
		}
		format = formats[0]
	}
	// Some devices copy the full surface, thus the memory has the size of the surface.
	dst := &Frame{PixelFormat: format, Width: f.Pool().Width, Height: f.Pool().Height}
	if err := dst.AllocateImage(); err != nil {
		return nil, err
	}
	return f.transferTo(dst)
}

// Map gives access to a frame as a frame with a different format. It does not copy the pixels if the device permits
// this. The two frames must be released. To map a mapped frame back gives the original frame.
//
// Parameters:
//   - format: the format of the result.
//   - pool: the pool for a result in a device. It is nil if the result is not in a device.
//   - mode: the access to the pixels.
func (f *Frame) Map(format PixelFormat, pool *SurfacePool, mode MapMode) (*Frame, error) {
	if m := f.mapping(); m != nil && pool != nil && m.source.Pool() == pool {
		original := m.source.Share()
		original.CopyProperties(f)
		return original, nil
	}
	dst := &Frame{PixelFormat: format, Width: f.Width, Height: f.Height}
	if pool != nil {
		dst.surface = &Surface{Pool: pool}
	}
	link := &mapping{}
	err := eachDriver(func(d PoolDriver) (err error) {
		if mapper, ok := d.(PoolMapper); ok {
			link.unmap, err = mapper.Map(dst, f, mode)
			return err
		}
		return ErrUnsupported
	}, f, dst)
	if err != nil {
		return nil, fmt.Errorf("access to a frame in the format %s as %s: %w", f.PixelFormat, format, err)
	}
	link.source = f.Share()
	if pool != nil {
		pool.Retain()
		dst.surface.mapping = link
	} else {
		dst.buffer = &Buffer{mapping: link, readOnly: mode&(MapWrite|MapOverwrite) == 0}
		dst.buffer.references.Store(1)
	}
	dst.CopyProperties(f)
	return dst, nil
}

// mapping returns the connection to the original frame, or nil if the frame is not a mapped frame.
func (f *Frame) mapping() *mapping {
	switch {
	case f.surface != nil:
		return f.surface.mapping
	case f.buffer != nil:
		return f.buffer.mapping
	}
	return nil
}
