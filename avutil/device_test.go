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

package avutil_test

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/hardwaretest"
)

// openMemory opens a test device. The test fails if a resource of the package hardwaretest is still in use at the end.
//
// Parameters:
//   - tb: the test.
//   - options: the options of the device.
func openMemory(tb testing.TB, options map[string]string) *avutil.Device {
	tb.Helper()
	kind, err := avutil.DeviceTypeByName("memory")
	if err != nil {
		tb.Fatal(err)
	}
	device, err := kind.OpenDevice("", options)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		device.Release()
		if err := hardwaretest.Leaks(); err != nil {
			tb.Error(err)
		}
	})
	return device
}

// grayFormat describes the frames of the tests.
var grayFormat = avutil.SurfaceFormat{Format: hardwaretest.MemoryFormat, Contents: avutil.PixelFormatGRAY8, Width: 32, Height: 16}

// newMemoryPool makes a pool on a device.
//
// Parameters:
//   - tb: the test.
//   - device: the device.
func newMemoryPool(tb testing.TB, device *avutil.Device) *avutil.SurfacePool {
	tb.Helper()
	pool, err := device.NewPool(grayFormat, 0)
	if err != nil {
		tb.Fatal(err)
	}
	return pool
}

// must stops a test after an error.
//
// Parameters:
//   - frame, err: the result of a function.
func must(tb testing.TB) func(frame *avutil.Frame, err error) *avutil.Frame {
	return func(frame *avutil.Frame, err error) *avutil.Frame {
		tb.Helper()
		if err != nil {
			tb.Fatal(err)
		}
		return frame
	}
}

// TestDeviceFrames copies and maps a frame in all directions.
func TestDeviceFrames(t *testing.T) {
	device := openMemory(t, nil)
	pool := newMemoryPool(t, device)
	defer pool.Release()
	src := &avutil.Frame{PixelFormat: grayFormat.Contents, Width: 30, Height: 12, PTS: 7}
	if err := src.AllocateImage(); err != nil {
		t.Fatal(err)
	}
	defer src.Release()
	image := make([]byte, 30*12)
	for y := range 12 {
		for x := range 30 {
			image[y*30+x] = byte(y*30 + x)
			src.Data[0][y*src.Linesize[0]+x] = image[y*30+x]
		}
	}
	// check compares the pixels and the properties of a frame with the original frame.
	check := func(name string, f *avutil.Frame) {
		t.Helper()
		got := make([]byte, len(image))
		pixels := *hardwaretest.Pixels(f)
		pixels.Width, pixels.Height = f.Width, f.Height
		if err := pixels.CopyImage(got); err != nil || !bytes.Equal(got, image) || f.PTS != 7 || f.Width != 30 {
			t.Errorf("%s: the frame is not correct: %v", name, err)
		}
	}

	uploaded := must(t)(pool.Upload(src))
	defer uploaded.Release()
	check("upload", uploaded)
	if uploaded.Pool() != pool || !uploaded.Writable() {
		t.Error("the uploaded frame is not a new frame of the pool")
	}
	copied := must(t)(uploaded.Copy())
	defer copied.Release()
	check("copy", copied)
	if copied.Surface() == uploaded.Surface() {
		t.Error("the copy uses the memory of the original frame")
	}
	for _, format := range []avutil.PixelFormat{avutil.PixelNone, grayFormat.Contents} {
		downloaded := must(t)(uploaded.Download(format))
		check("download", downloaded)
		downloaded.Release()
	}
	if _, err := uploaded.Download(avutil.PixelFormatNV12); !errors.Is(err, avutil.ErrUnsupported) {
		t.Errorf("the download in a different format gives the error %v", err)
	}
	if _, err := src.Download(avutil.PixelNone); err == nil {
		t.Error("the download of a usual frame gives no error")
	}

	readable := must(t)(uploaded.Map(grayFormat.Contents, nil, avutil.MapRead))
	check("map", readable)
	if readable.Writable() || uploaded.Writable() {
		t.Error("a frame that is mapped for reading is writable")
	}
	readable.PTS = 8
	original := must(t)(readable.Map(pool.Format, pool, avutil.MapRead))
	readable.Release()
	if original.Surface() != uploaded.Surface() || original.PTS != 8 {
		t.Error("the frame that is mapped back is not the original frame")
	}
	original.Release()
	if !uploaded.Writable() {
		t.Error("the frame is not writable after the release of the mapped frames")
	}
}

// TestDerivedDevice examines the frames that two devices share.
func TestDerivedDevice(t *testing.T) {
	memory := openMemory(t, nil)
	kind, err := avutil.DeviceTypeByName("mirror")
	if err != nil {
		t.Fatal(err)
	}
	mirror, err := memory.Derive(kind)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.Release()
	if same, err := mirror.Derive(memory.Type); err != nil || same != memory {
		t.Errorf("the origin of the device is %p instead of %p: %v", same, memory, err)
	}
	memory.Release() // This is for the result of the function above.

	pool := newMemoryPool(t, memory)
	derived, err := pool.Derive(mirror, hardwaretest.MirrorFormat, avutil.MapRead|avutil.MapWrite)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := derived.Derive(memory, pool.Format, avutil.MapRead); err != nil || same != pool {
		t.Errorf("the origin of the pool is %p instead of %p: %v", same, pool, err)
	}
	pool.Release()
	pool.Release() // The derived pool is now the only owner.
	frame := must(t)(derived.NewFrame())
	derived.Release()
	if frame.PixelFormat != hardwaretest.MirrorFormat || frame.Pool() != derived || hardwaretest.Statistics.Mapped.Load() != 1 {
		t.Error("the frame does not come from the derived pool")
	}
	frame.Release()
}

// TestDeviceErrors examines the errors for frames that a device does not support.
func TestDeviceErrors(t *testing.T) {
	device := openMemory(t, map[string]string{"limited": "1"})
	for name, change := range map[string]func(f *avutil.SurfaceFormat){
		"does not support the format":       func(f *avutil.SurfaceFormat) { f.Format = avutil.PixelFormatCUDA },
		"cannot hold pixels":                func(f *avutil.SurfaceFormat) { f.Contents = avutil.PixelFormatRGB24 },
		"does not support the size 8":       func(f *avutil.SurfaceFormat) { f.Width = 8 },
		"does not support the size 32x5000": func(f *avutil.SurfaceFormat) { f.Height = 5000 },
	} {
		format := grayFormat
		change(&format)
		if _, err := device.NewPool(format, 0); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("the error is %v instead of %q", err, name)
		}
	}
	if _, err := device.NewPool(grayFormat, 4); err == nil {
		t.Error("the device allocated more frames than its limit")
	}
	pool := newMemoryPool(t, device)
	defer pool.Release()
	var frames []*avutil.Frame
	for range 3 {
		frames = append(frames, must(t)(pool.NewFrame()))
	}
	if _, err := pool.NewFrame(); err == nil {
		t.Error("the pool supplied more frames than its limit")
	}
	for _, f := range frames {
		f.Release()
	}
	must(t)(pool.NewFrame()).Release()
	if _, err := pool.Upload(&avutil.Frame{PixelFormat: avutil.PixelFormatGRAY8, Width: 64, Height: 16}); err == nil {
		t.Error("the pool accepted a frame that is too large")
	}
}

// TestPoolConcurrency uses one pool in many goroutines.
func TestPoolConcurrency(t *testing.T) {
	pool := newMemoryPool(t, openMemory(t, nil))
	var group sync.WaitGroup
	for n := range 8 {
		pool.Retain()
		group.Go(func() {
			defer pool.Release()
			for range 1000 {
				f, err := pool.NewFrame()
				if err != nil {
					t.Error(err)
					return
				}
				pixels := hardwaretest.Pixels(f).Data[0]
				pixels[0] = byte(n)
				shared := f.Share()
				f.Release()
				if pixels[0] != byte(n) {
					t.Error("two goroutines use the same surface")
				}
				shared.Release()
			}
		})
	}
	pool.Release()
	group.Wait()
}

// BenchmarkDeviceFrame measures the time to get a frame from a pool and to release it.
func BenchmarkDeviceFrame(b *testing.B) {
	pool := newMemoryPool(b, openMemory(b, nil))
	defer pool.Release()
	b.ReportAllocs()
	for b.Loop() {
		must(b)(pool.NewFrame()).Release()
	}
}
