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

// Ported to Go from libavcodec/decode.c in FFmpeg 9.1.

// Package picture has the parts that decoders have in common if each packet contains one picture.
//
// Such a decoder embeds [Base] and implements [Reader]. If it keeps nothing from one packet to the next, a [Function] is
// sufficient.
package picture

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Reader makes a picture from a packet.
type Reader interface {
	// ReadPicture returns the picture of a packet, or nil if the packet has none. The caller releases the picture.
	ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error)
	// base returns the common part of the decoder.
	base() *Base
}

// Follower is a [Reader] that can have more than one picture in a packet. It sets the duration of all pictures.
type Follower interface {
	// NextPicture returns the next picture of the last packet, or nil. The method sets the time.
	NextPicture() *avutil.Frame
}

// Base is the common part of the decoders.
type Base struct {
	// Stream has the properties of the frames. A decoder changes them when it reads a header.
	Stream avcodec.Parameters

	times avcodec.TimeGuesser
	intra bool // Each packet is independent from the other packets.
}

// NewBase returns the common part of a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func NewBase(stream *avcodec.Parameters) Base {
	return Base{Stream: *stream, intra: stream.ID.Has(avcodec.IntraOnly)}
}

// base implements [Reader].
func (b *Base) base() *Base { return b }

// Parameters implements [avcodec.Decoder].
func (b *Base) Parameters() *avcodec.Parameters { return &b.Stream }

// Tag returns the four characters of the code of the codec.
func (b *Base) Tag() string { return string(binary.LittleEndian.AppendUint32(nil, b.Stream.Tag)) }

// SetSize changes the size of the frames. The size becomes zero if it is not possible.
//
// Parameters:
//   - width, height: the size in pixels.
func (b *Base) SetSize(width, height int) error {
	err := avutil.CheckImageSize(width, height)
	if err != nil {
		width, height = 0, 0
		err = fmt.Errorf("%w: %w", err, avutil.ErrInvalidData)
	}
	b.Stream.Width, b.Stream.Height = width, height
	return err
}

// NewFrame returns a frame with the properties of the stream. All its bytes are zero. If the codec has only independent
// pictures, the frame has the properties of such a picture.
func (b *Base) NewFrame() (*avutil.Frame, error) {
	return b.newFrame(b.Stream.Width, b.Stream.Height, 0, b.Stream.Height)
}

// NewBlockFrame is [Base.NewFrame] for a codec that divides the picture into blocks. Each plane has sufficient space after its
// last row and column for blocks that are only partially visible.
//
// Parameters:
//   - width, height: the size of the frame, which can be larger than the size in the stream.
func (b *Base) NewBlockFrame(width, height int) (*avutil.Frame, error) {
	largest := 32 // Two fields with the largest blocks.
	if b.Stream.PixelFormat.Descriptor().ChromaShiftY == 2 {
		largest = 64 // The blocks have the same size in all planes.
	}
	return b.newFrame(width, height, (width+alignment-1)&^(alignment-1), (height+largest-1)/largest*largest)
}

// newSmallBlockFrame is [Base.NewBlockFrame] for blocks with four rows and columns, and with the size in the stream. There is
// also a row for the end of a block that is partially to the right of the last column.
func (b *Base) newSmallBlockFrame() (*avutil.Frame, error) {
	width, height := b.Stream.Width, b.Stream.Height
	return b.newFrame(width, height, 0, (height+BlockSize-1)/BlockSize*BlockSize+1)
}

// alignment is the alignment of a row of a plane in bytes. FFmpeg examines the size of the picture after it adds the padding
// of the rows.
const alignment = 64

// newFrame returns a frame.
//
// Parameters:
//   - width, height: the size.
//   - columns, rows: the size of the memory. If columns is zero, the memory has the smallest number of columns that FFmpeg uses.
//     Damaged pictures of some codecs show this number.
func (b *Base) newFrame(width, height, columns, rows int) (*avutil.Frame, error) {
	s := &b.Stream
	if err := avutil.CheckImageSize((width+alignment-1)&^(alignment-1), height); err != nil {
		return nil, err
	}
	if columns == 0 {
		columns = alignedWidth(s.PixelFormat, width)
	}
	f := &avutil.Frame{PixelFormat: s.PixelFormat, Width: columns, Height: rows, SampleAspect: s.SampleAspect, Color: s.Color}
	if b.intra {
		f.Key, f.Picture = true, avutil.PictureI
	}
	if err := f.AllocateImage(); err != nil {
		return nil, err
	}
	for _, plane := range f.Data {
		clear(plane)
	}
	f.Width, f.Height = width, height
	return f, nil
}

// alignedWidth returns the first number of columns, in the sequence that FFmpeg uses, for which each row of the memory has the
// correct alignment.
//
// Parameters:
//   - format: the pixel format.
//   - width: the number of visible columns.
func alignedWidth(format avutil.PixelFormat, width int) int {
	for {
		sizes, err := avutil.ImageLinesizes(format, width)
		if err != nil {
			return width
		}
		all := 0
		for _, size := range sizes {
			all |= size
		}
		if all%alignment == 0 {
			return width
		}
		width += width & -width
	}
}

// NewFlipped returns the visible part of a frame with the opposite sequence of rows. Some codecs start a picture with the lowest row.
//
// Parameters:
//   - f: the frame. The size of the visible part is that in the stream.
//   - left, top: the position of the visible part, after the change of the sequence.
func (b *Base) NewFlipped(f *avutil.Frame, left, top int) (*avutil.Frame, error) {
	out, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	out.Key, out.Picture, out.Interlaced = f.Key, f.Picture, f.Interlaced
	descriptor := out.PixelFormat.Descriptor()
	for plane := range descriptor.Planes() {
		first, column := descriptor.PlaneHeight(plane, f.Height)-1-top, left
		if plane == 1 || plane == 2 {
			first, column = descriptor.PlaneHeight(plane, f.Height)-1-top>>descriptor.ChromaShiftY, left>>descriptor.ChromaShiftX
		}
		for y := range descriptor.PlaneHeight(plane, out.Height) {
			copy(Row(out, plane, y), Row(f, plane, first-y)[column:])
		}
	}
	return out, nil
}

// Kept is the common part of the decoders in which a packet changes the previous picture. It keeps this picture.
type Kept struct {
	Base
	// Blocks is true if the pictures must have space for blocks that are only partially visible.
	Blocks bool

	frame *avutil.Frame
}

// NewKept returns the common part of a decoder. The parameter is the same as for [NewBase].
func NewKept(stream *avcodec.Parameters) Kept { return Kept{Base: NewBase(stream)} }

// Previous returns the previous picture, which the decoder can change. If there is none with the current size and format, the
// result is an empty picture. The object keeps the frame, thus the caller must not release it.
func (k *Kept) Previous() (*avutil.Frame, error) {
	s, old := &k.Stream, k.frame
	same := old != nil && old.Width == s.Width && old.Height == s.Height && old.PixelFormat == s.PixelFormat
	if same && old.Writable() {
		return old, nil
	}
	var f *avutil.Frame
	var err error
	if k.Blocks {
		f, err = k.newSmallBlockFrame()
	} else {
		f, err = k.NewFrame()
	}
	if same && err == nil {
		f.CopyProperties(old)
		for i, plane := range f.Data {
			copy(plane, old.Data[i])
		}
	}
	k.Close()
	k.frame = f
	return f, err
}

// IsEmpty tells if there is no previous picture.
func (k *Kept) IsEmpty() bool { return k.frame == nil }

// Show returns the current picture for the user.
func (k *Kept) Show() (*avutil.Frame, error) { return k.frame.Share(), nil }

// Close implements [avcodec.Closer].
func (k *Kept) Close() {
	if k.frame != nil {
		k.frame.Release()
		k.frame = nil
	}
}

// decoder connects a [Reader] to the interface [avcodec.Decoder].
type decoder struct{ Reader }

// Parameters implements [avcodec.Decoder].
func (d decoder) Parameters() *avcodec.Parameters { return d.base().Parameters() }

// Decode implements [avcodec.Decoder].
func (d decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil || len(packet.Data) == 0 {
		return nil
	}
	f, err := d.ReadPicture(packet)
	if err != nil || f == nil {
		return err
	}
	defer func() { f.Release() }()
	if packet.Discard {
		return nil
	}
	f.PTS = d.base().times.Guess(packet.PTS, packet.DTS)
	follower, isFollower := d.Reader.(Follower)
	if !isFollower {
		f.Duration = packet.Duration
	}
	if err := emit(f); err != nil {
		return err
	}
	if isFollower {
		for next := follower.NextPicture(); next != nil; next = follower.NextPicture() {
			f.Release()
			f = next
			if err := emit(f); err != nil {
				return err
			}
		}
	}
	return nil
}

// Close implements [avcodec.Closer].
func (d decoder) Close() { avcodec.Close(d.Reader) }

// Register adds a decoder.
//
// Parameters:
//   - descriptor: the name and the options. The function sets the type, and also the codec if it is empty.
//   - open: makes the decoder of a stream.
func Register(descriptor avcodec.Descriptor, open func(stream *avcodec.Parameters, options *avutil.Options) (Reader, error)) {
	descriptor.Type = avcodec.Video
	if descriptor.ID == "" {
		descriptor.ID = avcodec.ID(descriptor.Name)
	}
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: descriptor,
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			reader, err := open(stream, options)
			if err != nil {
				return nil, err
			}
			return decoder{reader}, nil
		},
	})
}

// Function reads the picture of a packet. Refer to [Reader].
//
// Parameters:
//   - b: the properties of the stream.
//   - data: the bytes of the packet.
type Function func(b *Base, data []byte) (*avutil.Frame, error)

// simple is the [Reader] for a [Function].
type simple struct {
	Base
	read Function
}

// ReadPicture implements [Reader].
func (s *simple) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	return s.read(&s.Base, packet.Data)
}

// RegisterFunction adds a decoder that keeps nothing from one packet to the next.
//
// Parameters:
//   - name: the name of the decoder, which is also the name of the codec.
//   - longName: the description.
//   - read: reads a picture.
func RegisterFunction(name, longName string, read Function) {
	Register(avcodec.Descriptor{Name: name, LongName: longName},
		func(stream *avcodec.Parameters, _ *avutil.Options) (Reader, error) {
			return &simple{NewBase(stream), read}, nil
		})
}

// Invalid returns the error for data that is not correct.
//
// Parameters:
//   - what: the part of the data.
func Invalid(what string) error { return fmt.Errorf("%s: %w", what, avutil.ErrInvalidData) }

// Unsupported returns the error for correct data that the decoder, and also FFmpeg, does not support.
//
// Parameters:
//   - what: the part of the data.
func Unsupported(what string) error { return fmt.Errorf("%s: %w", what, avutil.ErrUnsupported) }

// Row returns one row of a plane, with its padding.
//
// Parameters:
//   - f: the frame.
//   - plane: the number of the plane.
//   - y: the number of the row.
func Row(f *avutil.Frame, plane, y int) []byte {
	stride := f.Linesize[plane]
	return f.Data[plane][y*stride:][:stride]
}

// Palette returns the colors of a frame with the format pal8. Each color has an alpha, a red, a green and a blue value. The
// blue value is in the low bits.
//
// Parameters:
//   - f: the frame.
func Palette(f *avutil.Frame) []uint32 { return avutil.View[uint32](f.Data[1]) }

// Opaque is the alpha value of a color that hides the pixels below it. Refer to [Palette].
const Opaque = 0xFF << 24

// Unpack makes one byte from each value of a row. The first value is in the high bits.
//
// Parameters:
//   - dst: the values.
//   - src: the packed values.
//   - bits: the number of bits in a value: 1, 2 or 4.
func Unpack(dst, src []byte, bits int) {
	each, mask := 8/bits, byte(1<<bits-1)
	for x := range dst {
		dst[x] = src[x/each] >> (8 - bits - x%each*bits) & mask
	}
}

// Repeat repeats a pixel.
//
// Parameters:
//   - dst: the destination.
//   - pixel: the bytes of the pixel. The size of dst is a multiple of its size.
func Repeat(dst, pixel []byte) {
	for n := copy(dst, pixel); n < len(dst); n *= 2 {
		copy(dst[n:], dst[:n])
	}
}

// UpdatePalette replaces a palette if a packet has a new one.
//
// Parameters:
//   - palette: the colors. Refer to [Palette].
//   - packet: the packet.
//
// The result is true if there was a new palette.
func UpdatePalette(palette *[256]uint32, packet *avcodec.Packet) bool {
	side := packet.SideData.Get(avcodec.SidePalette)
	return len(side) == 4*len(palette) && copy(palette[:], avutil.View[uint32](side)) > 0
}

// PlanarFormat returns the planar pixel format for a color model with separate luma and chroma. The result is
// [avutil.PixelNone] if there is no such format.
//
// Parameters:
//   - depth: the number of bits of a value.
//   - shiftX, shiftY: the base-2 logarithms of the chroma subsampling.
//   - alpha: true if the format has an alpha plane.
func PlanarFormat(depth, shiftX, shiftY int, alpha bool) avutil.PixelFormat {
	return findPlanar(depth, shiftX, shiftY, alpha, false)
}

// PlanarRGBFormat is [PlanarFormat] for red, green and blue.
//
// Parameters:
//   - depth: the number of bits of a value.
//   - alpha: true if the format has an alpha plane.
func PlanarRGBFormat(depth int, alpha bool) avutil.PixelFormat {
	return findPlanar(depth, 0, 0, alpha, true)
}

// findPlanar finds a format in which each component has its own plane.
//
// Parameters:
//   - depth, shiftX, shiftY, alpha: refer to [PlanarFormat].
//   - isRGB: true for red, green and blue.
func findPlanar(depth, shiftX, shiftY int, alpha, isRGB bool) avutil.PixelFormat {
	components := 3
	if alpha {
		components = 4
	}
	for _, f := range avutil.PixelFormats() {
		d := f.Descriptor()
		first := d.Component[0]
		if d.IsYUV() != isRGB && (!isRGB || d.Flags&avutil.PixelRGB != 0) && !d.ForcedFullRange() && d.Components == components &&
			d.Planes() == components && first.Depth == depth && first.Shift == 0 &&
			d.Flags&(avutil.PixelBigEndian|avutil.PixelFloat) == 0 && d.ChromaShiftX == shiftX && d.ChromaShiftY == shiftY {
			return f
		}
	}
	return avutil.PixelNone
}
