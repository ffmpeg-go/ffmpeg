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

package avutil

// Frame holds decoded audio or video.
//
// A video frame has a pixel format, and an audio frame has a sample format.
type Frame struct {
	// Data has one slice for each plane.
	Data [][]byte

	PTS      int64 // The presentation time in the time base of the stream, or NoTimestamp.
	Duration int64 // In the same time base.

	// These fields are for video.
	PixelFormat   PixelFormat
	Width, Height int
	Linesize      [4]int // The number of bytes from one row of a plane to the next.

	// These fields are for audio.
	SampleFormat SampleFormat
	SampleRate   int
	Layout       ChannelLayout
	Samples      int // The number of samples in each channel.

	buffer *Buffer
}

// SetBuffer connects a frame to the memory of its planes. The frame adds its own reference.
//
// Parameters:
//   - b: the memory. It can be nil if the garbage collector owns the memory.
func (f *Frame) SetBuffer(b *Buffer) { f.setBuffer(b.Retain()) }

// Buffer returns the memory of the frame, or nil. An encoder can use it to make a packet without a copy.
func (f *Frame) Buffer() *Buffer { return f.buffer }

// setBuffer replaces the memory of a frame and takes the reference of the caller.
func (f *Frame) setBuffer(b *Buffer) {
	f.buffer.Release()
	f.buffer = b
}

// Release makes the frame empty and releases its memory. Then the frame can be used again.
func (f *Frame) Release() {
	f.setBuffer(nil)
	*f = Frame{Data: f.Data[:0]}
}

// Trim keeps a part of an audio frame and changes the times to agree. It does not copy samples.
//
// Parameters:
//   - first: the first sample to keep.
//   - count: the number of samples to keep.
//   - timeBase: the time base of the frame.
func (f *Frame) Trim(first, count int, timeBase Rational) {
	_, step := f.SampleFormat.Planes(f.Layout.Channels)
	size := step * f.SampleFormat.Size()
	for p := range f.Data {
		f.Data[p] = f.Data[p][first*size : (first+count)*size]
	}
	sampleTime := Rational{1, f.SampleRate}
	f.PTS += RescaleTime(int64(first), sampleTime, timeBase)
	f.Duration = RescaleTime(int64(count), sampleTime, timeBase)
	f.Samples = count
}
