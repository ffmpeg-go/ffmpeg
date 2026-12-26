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

import (
	"math/bits"
	"slices"
)

// Frame holds decoded audio, video or subtitles.
//
// A video frame has a pixel format, and an audio frame has a sample format.
type Frame struct {
	// Data has one slice for each plane.
	Data [][]byte

	PTS      int64 // The presentation time in the time base of the stream, or NoTimestamp.
	Duration int64 // In the same time base.
	Removed  int64 // The duration of the samples that a decoder removed from the start of the frame.

	Key bool // True if a decoder can start with this frame.

	Metadata Dict          // For example, the new title of a radio program.
	SideData FrameDataList // More information from the decoder.
	Source   *FrameSource  // It is nil if the data is in the last packet that the decoder got.

	// These fields are for video.
	PixelFormat   PixelFormat
	Width, Height int
	Linesize      [4]int // The number of bytes from one row of a plane to the next.
	SampleAspect  Rational
	Color         Color
	Interlaced    bool
	TopFieldFirst bool // The top field is shown first. This is important only for an interlaced frame.
	// ExtraFields is the number of additional fields for which a device shows the frame. The usual time is two fields.
	ExtraFields int
	Picture     PictureType
	Crop        Crop

	// These fields are for audio.
	SampleFormat SampleFormat
	SampleRate   int
	Layout       ChannelLayout
	Samples      int // The number of samples in each channel.
	// RawBits is the number of bits with information in each sample, or zero if all bits can have it. A filter that
	// changes the samples must not copy it.
	RawBits int
	// Padding is the number of samples at the end that are only there to fill the last frame of an encoder.
	Padding int

	Subtitle *Subtitle // It is nil for audio and video.

	buffer  *Buffer
	surface *Surface // It is nil if the frame is not in the memory of a device. Then Data is empty.
}

// FrameSource describes the packet that contains the data of a frame. A decoder that changes the order of the frames uses it.
type FrameSource struct {
	PTS      int64 // The time in the packet, or NoTimestamp. The decoder possibly found a better time for the frame.
	Position int64 // The position in the file, or a negative number if it is not known.
	Size     int   // The number of bytes.
}

// Crop is the part of the image at each side that a device must not show. A frame in a device has it, because it is not
// possible to change the start of its planes. A decoder can also give it to a program that calls [Frame.ApplyCrop].
type Crop struct{ Left, Top, Right, Bottom int }

// PictureType tells which other pictures a codec used for the data of a picture.
type PictureType byte

// These are the usual values of [PictureType]. The value is the letter that FFmpeg shows.
const (
	PictureUnknown PictureType = 0
	PictureI       PictureType = 'I' // No other pictures.
	PictureP       PictureType = 'P' // Pictures before it.
	PictureB       PictureType = 'B' // Pictures before and after it.
	PictureS       PictureType = 'S' // Pictures before it, with a motion of the full picture.
	PictureSI      PictureType = 'i' // No other pictures. The picture is for a change to a different stream.
	PictureSP      PictureType = 'p' // Pictures before it. The picture is for a change to a different stream.
	PictureBI      PictureType = 'b' // No other pictures, but other pictures do not use the picture.
)

// String returns the letter for the type.
func (t PictureType) String() string {
	if t == PictureUnknown {
		return "?"
	}
	return string(rune(t))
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
	f.surface.release()
	*f = Frame{Data: f.Data[:0]}
}

// Share returns a new frame that uses the same memory. Both frames must be released.
func (f *Frame) Share() *Frame {
	shared := *f
	shared.Data = slices.Clone(f.Data)
	shared.Metadata.entries = slices.Clone(f.Metadata.entries)
	shared.buffer.Retain()
	shared.surface.retain()
	return &shared
}

// Take moves the contents to a new frame. The old frame becomes empty.
func (f *Frame) Take() *Frame {
	moved := *f
	*f = Frame{}
	return &moved
}

// Writable tells if nothing else uses the memory of the frame.
func (f *Frame) Writable() bool {
	if f.surface != nil {
		return f.surface.owners.others.Load() == 0
	}
	return f.buffer != nil && f.buffer.references.Load() == 1 && !f.buffer.readOnly
}

// ApplyCrop removes the parts of the image that a device must not show. It does not copy samples.
//
// Parameters:
//   - exact: remove all columns at the left side. If false, the function can keep some of them, so that the address of each
//     row stays a multiple of 32.
func (f *Frame) ApplyCrop(exact bool) {
	c, d := f.Crop, f.PixelFormat.Descriptor()
	if c == (Crop{}) {
		return
	}
	f.Crop = Crop{}
	if c.Left+c.Right >= f.Width || c.Top+c.Bottom >= f.Height {
		return
	}
	steps := d.PixelSteps()
	// column returns the distance in bytes from the start of a row to the first visible sample.
	column := func(plane int) int {
		if plane == 1 || plane == 2 {
			return c.Left >> d.ChromaShiftX * steps[plane]
		}
		return c.Left * steps[plane]
	}
	const alignment = 5
	if c.Left != 0 && !exact {
		lowest := bits.UintSize
		for plane := range f.Data {
			lowest = min(lowest, bits.TrailingZeros(uint(column(plane))))
		}
		if lowest < alignment {
			c.Left &^= 1<<(alignment+bits.TrailingZeros(uint(c.Left))-lowest) - 1
		}
	}
	for plane := range f.Data {
		top := c.Top
		if plane == 1 || plane == 2 {
			top >>= d.ChromaShiftY
		}
		f.Data[plane] = f.Data[plane][top*f.Linesize[plane]+column(plane):]
	}
	f.Width -= c.Left + c.Right
	f.Height -= c.Top + c.Bottom
}

// Type returns the type of the frame.
func (f *Frame) Type() MediaType {
	switch {
	case f.SampleFormat != SampleNone:
		return MediaAudio
	case f.PixelFormat != PixelNone:
		return MediaVideo
	}
	return MediaUnknown
}

// CopyProperties copies all information except the planes and the format of the audio or of the image.
//
// Parameters:
//   - src: the frame with the information.
func (f *Frame) CopyProperties(src *Frame) {
	f.PTS, f.Duration = src.PTS, src.Duration
	f.SampleAspect, f.Color = src.SampleAspect, src.Color
	f.Interlaced, f.TopFieldFirst, f.ExtraFields = src.Interlaced, src.TopFieldFirst, src.ExtraFields
	f.Key, f.Picture, f.Crop = src.Key, src.Picture, src.Crop
	f.Metadata = Dict{}
	f.Metadata.Merge(&src.Metadata)
	f.SideData = src.SideData
}

// Trim keeps a part of an audio frame and changes the times to agree. It does not copy samples.
//
// Parameters:
//   - first: the first sample to keep.
//   - count: the number of samples to keep.
//   - timeBase: the time base of the frame. If it is zero, the times do not change.
func (f *Frame) Trim(first, count int, timeBase Rational) {
	_, step := f.SampleFormat.Planes(f.Layout.Channels)
	size := step * f.SampleFormat.Size()
	for p := range f.Data {
		f.Data[p] = f.Data[p][first*size : (first+count)*size]
	}
	f.Samples = count
	if timeBase.Num == 0 {
		return
	}
	sampleTime := Rational{1, f.SampleRate}
	if f.PTS != NoTimestamp {
		f.PTS += RescaleTime(int64(first), sampleTime, timeBase)
	}
	f.Duration = RescaleTime(int64(count), sampleTime, timeBase)
}
