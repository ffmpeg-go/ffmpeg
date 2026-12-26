// Demuxer for Flash movies
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2003 Tinic Uro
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

// Ported to Go from libavformat/swfdec.c and libavformat/swf.c in FFmpeg 9.1.

// Package swf reads and writes SWF files, the movies of Adobe Flash. It reads only the video, the audio and the pictures, and not the
// drawings and the programs.
//
// After the header, a file is a list of tags. A tag has a type and a size. A compressed file has the same contents after the first 8 bytes.
package swf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

func init() {
	d := avformat.Descriptor{Name: "swf", LongName: "SWF (ShockWave Flash)"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, Open: open})
	register := func(d avformat.Descriptor) {
		avformat.RegisterMuxer(&avformat.MuxerDescriptor{
			Descriptor: d, AudioCodec: "mp3", VideoCodec: "flv1", OneStreamPerType: true, EqualTimes: true, New: newMuxer,
		})
	}
	d.Extensions = []string{"swf"}
	register(d)
	register(avformat.Descriptor{Name: scriptVariant, LongName: "SWF (ShockWave Flash) (AVM2)"})
}

// These are the types of the tags that the package uses.
const (
	tagEnd              = 0
	tagShowFrame        = 1
	tagShape            = 2
	tagFreeCharacter    = 3
	tagPlaceObject      = 4
	tagRemoveObject     = 5
	tagSound            = 14
	tagStreamHeader     = 18
	tagStreamBlock      = 19
	tagBitmap           = 20
	tagPicture          = 21
	tagPlaceObject2     = 26
	tagAlphaBitmap      = 36
	tagStreamHeader2    = 45
	tagVideoStream      = 60
	tagVideoFrame       = 61
	tagFileAttributes   = 69
	hasLongSize         = 0x3F // The value of the size if a number with 32 bits follows.
	compressedSignature = "CWS"
	signature           = "FWS"
)

// These are the numbers of the streams that do not have a number in the file.
const (
	streamedSound = -1
	pictures      = -2
	bitmaps       = -3
)

const (
	keyFrame      = 0x10 // The type of a frame of Flash Screen Video.
	otherFrame    = 0x20
	frameTypeMask = 0xF0
)

var little = binary.LittleEndian

// videoCodes lists the codes of the video codecs.
var videoCodes = []avformat.CodecTag{{ID: "flv1", Tag: 2}, {ID: "flashsv", Tag: 3}, {ID: "vp6f", Tag: 4}, {ID: "vp6a", Tag: 5}}

// audioCodes lists the codes of the audio codecs.
var audioCodes = []avformat.CodecTag{
	{ID: avcodec.PCMS16LE, Tag: 0}, {ID: "adpcm_swf", Tag: 1}, {ID: "mp3", Tag: 2}, {ID: avcodec.PCMS16LE, Tag: 3}, {ID: "nellymoser", Tag: 6},
}

// probe examines the start of a file. The picture must start at the position 0.
//
// Parameters:
//   - data: the first bytes.
func probe(data []byte) int {
	const (
		least   = 15
		highest = 20 // The largest usual version.
	)
	if len(data) < least {
		return 0
	}
	name, version := string(data[:3]), data[3]
	switch {
	case name == compressedSignature && version <= highest:
		return avformat.ProbeScoreMax/4 + 1
	case name != compressedSignature && name != signature:
		return 0
	}
	r := bitio.NewReader(data[8:])
	size := int(r.Bits(5))
	if size == 0 {
		return 0
	}
	left, right, top, bottom := r.Bits(size), r.Bits(size), r.Bits(size), r.Bits(size)
	if left != 0 || top != 0 || right == 0 || bottom == 0 {
		return 0
	}
	if version >= highest || int32(right) < 16 || int32(bottom) < 16 {
		return avformat.ProbeScoreMax / 4
	}
	return avformat.ProbeScoreExtension + 1
}

// demuxer reads SWF files.
type demuxer struct {
	*avformat.Reader // It reads the data after the decompression.
	in               *avformat.Input
	rate             int64 // The frame rate multiplied by 256.
}

// open reads the header.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{Reader: in.Reader, in: in}
	name := string(in.Reader.Next(3))
	d.Skip(1 + 4) // The version and the size.
	switch name {
	case compressedSignature:
		z := &compressed{input: in.Reader}
		z.decoder.Reset(inflate.Zlib)
		d.Reader = avformat.NewReaderSize(z, blockSize)
	case signature:
	default:
		return nil, fmt.Errorf("the file has no SWF signature: %w", avutil.ErrInvalidData)
	}
	// The picture size has 4 numbers with the same number of bits.
	bits := int64(d.Byte() >> 3)
	d.Skip((4*bits - 3 + 7) / 8)
	d.rate = int64(d.Uint16(little))
	d.Skip(2) // The number of frames.
	in.NoHeader = true
	return d, nil
}

// find returns the stream with a number, or nil.
//
// Parameters:
//   - kind: the type.
//   - code: the number.
func (d *demuxer) find(kind avcodec.MediaType, code int) *avformat.Stream {
	i := slices.IndexFunc(d.in.Streams, func(s *avformat.Stream) bool { return s.Type == kind && s.Code == code })
	if i < 0 {
		return nil
	}
	return d.in.Streams[i]
}

// addAudio adds an audio stream.
//
// Parameters:
//   - code: the number of the stream.
//   - format: the byte that describes the format.
func (d *demuxer) addAudio(code int, format byte) *avformat.Stream {
	p := avcodec.Parameters{
		Type: avcodec.Audio, ID: avformat.CodecFor(audioCodes, uint32(format>>4)), SampleRate: 44100 >> (3 - format>>2&3),
		Layout: avutil.DefaultLayout(1 + int(format&1)),
	}
	if isShort := format&2 != 0; !isShort && p.ID == avcodec.PCMS16LE {
		p.ID = "pcm_u8"
	}
	s := d.in.AddStream(p, avutil.Rational{Num: 1, Den: p.SampleRate})
	s.Code, s.Parsing = code, avformat.ParseFull
	return s
}

// addVideo adds a video stream.
//
// Parameters:
//   - code: the number of the stream.
//   - id: the codec.
//   - wrapBits: the number of bits of the times.
func (d *demuxer) addVideo(code int, id avcodec.ID, wrapBits int) *avformat.Stream {
	s := d.in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: id}, avutil.Rational{Num: 1, Den: 90000})
	s.WrapBits = 33
	s.SetTimeBase(wrapBits, 256, d.rate)
	s.Code = code
	return s
}

// tag is a part of the file.
type tag struct {
	kind     uint16
	position int64
	left     int // The number of bytes that the program did not read.
}

// ReadPacket implements [avformat.Demuxer].
//
// Parameters:
//   - p: receives the packet.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	for {
		t := &tag{position: d.Tell()}
		if d.EOF() {
			return io.EOF
		}
		v := d.Uint16(little)
		t.kind, t.left = v>>6, int(v&hasLongSize)
		if t.left == hasLongSize {
			t.left = int(int32(d.Uint32(little)))
		}
		if t.left < 0 {
			return fmt.Errorf("a tag has the size %d: %w", t.left, avutil.ErrInvalidData)
		}
		found, err := d.readTag(t, p)
		if err != nil {
			return err
		}
		if found {
			p.Position = t.position
			return nil
		}
		d.Skip(int64(max(t.left, 0)))
	}
}

// readTag reads the contents of a tag. The first result is true if the tag contains a packet.
//
// Parameters:
//   - t: the tag.
//   - p: receives the packet.
func (d *demuxer) readTag(t *tag, p *avcodec.Packet) (bool, error) {
	switch t.kind {
	case tagVideoStream:
		d.readVideoStream(t)
	case tagStreamHeader, tagStreamHeader2:
		if d.find(avcodec.Audio, streamedSound) == nil {
			d.Skip(1) // The recommended format for the output.
			d.addAudio(streamedSound, d.Byte())
			d.Skip(2) // The number of samples for each frame.
			t.left -= 4
		}
	case tagSound:
		return d.readSound(t, p)
	case tagVideoFrame:
		return d.readFrame(t, p)
	case tagStreamBlock:
		s := d.find(avcodec.Audio, streamedSound)
		if s == nil {
			break
		}
		if s.ID == "mp3" {
			d.Skip(4) // The number of samples and the position of the first one.
			t.left -= 4
		}
		return d.readData(s, t, p)
	case tagPicture:
		return d.readPicture(t, p)
	case tagBitmap, tagAlphaBitmap:
		return d.readBitmap(t, p)
	}
	return false, nil
}

// readData reads the rest of a tag as a packet. The first result is false if there is no data.
//
// Parameters:
//   - s: the stream.
//   - t: the tag.
//   - p: receives the packet.
func (d *demuxer) readData(s *avformat.Stream, t *tag, p *avcodec.Packet) (bool, error) {
	if t.left <= 0 {
		return false, nil
	}
	err := d.Reader.ReadPacket(p, t.left)
	p.Stream = s.Index
	return err == nil, err
}

// readVideoStream reads the description of a video stream.
//
// Parameters:
//   - t: the tag.
func (d *demuxer) readVideoStream(t *tag) {
	code := int(d.Uint16(little))
	t.left -= 2
	if d.find(avcodec.Video, code) != nil {
		return
	}
	d.Skip(2 + 2 + 2 + 1) // The number of frames, the picture size and the filters.
	d.addVideo(code, avformat.CodecFor(videoCodes, uint32(d.Byte())), 16)
	t.left -= 8
}

// readSound reads a full sound.
//
// Parameters:
//   - t: the tag.
//   - p: receives the packet.
func (d *demuxer) readSound(t *tag, p *avcodec.Packet) (bool, error) {
	code := int(d.Uint16(little))
	if d.find(avcodec.Audio, code) != nil {
		return false, nil // As in FFmpeg, the program does not subtract the size of the number.
	}
	s := d.addAudio(code, d.Byte())
	s.Duration = int64(d.Uint32(little))
	if t.left -= 7; s.ID == "mp3" {
		s.SkipSamples(int(d.Uint16(little)))
		t.left -= 2
	}
	err := d.Reader.ReadPacket(p, t.left)
	p.Stream = s.Index
	return err == nil, err
}

// readFrame reads a frame of a video stream.
//
// Parameters:
//   - t: the tag.
//   - p: receives the packet.
func (d *demuxer) readFrame(t *tag, p *avcodec.Packet) (bool, error) {
	s := d.find(avcodec.Video, int(d.Uint16(little)))
	if t.left -= 2; s == nil {
		return false, nil
	}
	number := d.Uint16(little)
	if t.left -= 2; t.left <= 0 {
		return false, nil
	}
	isKey := false
	if s.ID == "flashsv" {
		isKey = d.Byte()&frameTypeMask == keyFrame
		t.left--
	}
	found, err := d.readData(s, t, p)
	if found {
		p.PTS, p.Key = int64(number), isKey
	}
	return found, err
}

// readPicture reads a JPEG picture.
//
// Parameters:
//   - t: the tag.
//   - p: receives the packet.
func (d *demuxer) readPicture(t *tag, p *avcodec.Packet) (bool, error) {
	const (
		markerSize = 4
		dummy      = "\xFF\xD8\xFF\xD9" // An empty picture, which old files have before the real picture.
		reversed   = "\xFF\xD9\xFF\xD8" // The program Swink writes this value.
	)
	s := d.find(avcodec.Video, pictures)
	if s == nil {
		s = d.addVideo(pictures, avcodec.MJPEG, 64)
	}
	d.Skip(2) // The number of the picture.
	if t.left -= 2; t.left < markerSize {
		return false, nil
	}
	if err := d.Reader.ReadPacket(p, t.left); err != nil {
		return false, err
	}
	if len(p.Data) < markerSize {
		return false, avutil.ErrInvalidData
	}
	if len(p.Data) == markerSize && t.left > markerSize {
		return false, io.EOF
	}
	if start := string(p.Data[:markerSize]); start == dummy || start == reversed {
		p.Data = p.Data[markerSize:]
	}
	p.Stream, p.Corrupt = s.Index, false
	return true, nil
}

// bitmap describes a picture without a video codec.
type bitmap struct {
	format        avutil.PixelFormat
	width, height int
	colors        int // The number of colors in the palette.
	colorSize     int // The number of bytes of a color.
	row           int // The number of bytes in a row.
}

// size returns the number of bytes without compression, or an error if the picture is too large.
func (b *bitmap) size() (int, error) {
	if err := avutil.CheckImageSize(b.width, b.height); err != nil {
		return 0, err
	}
	palette := b.colors * b.colorSize
	if b.row >= math.MaxInt32/b.height || b.row*b.height >= math.MaxInt32-palette {
		return 0, errors.New("the picture is too large")
	}
	return palette + b.row*b.height, nil
}

// readBitmap reads a picture that uses the compression of zlib.
//
// Parameters:
//   - t: the tag.
//   - p: receives the packet.
func (d *demuxer) readBitmap(t *tag, p *avcodec.Packet) (bool, error) {
	const (
		withPalette  = 3
		with15Bits   = 4
		with24Bits   = 5
		highestRatio = 17373 // The largest compression that the program accepts.
	)
	d.Skip(2) // The number of the bitmap.
	kind := d.Byte()
	b := &bitmap{width: int(d.Uint16(little)), height: int(d.Uint16(little)), colorSize: 3}
	t.left -= 7
	if t.kind == tagAlphaBitmap {
		b.colorSize = 4
	}
	switch kind {
	case withPalette:
		b.format, b.row, b.colors = avutil.PixelFormatPAL8, b.width, int(d.Byte())+1
		t.left--
	case with15Bits:
		b.format, b.row = avutil.PixelFormatRGB555LE, 2*b.width
	case with24Bits:
		b.format, b.row = avutil.PixelFormat0RGB, 4*b.width
		if t.kind == tagAlphaBitmap {
			b.format = avutil.PixelFormatARGB
		}
	default:
		d.in.Warn(fmt.Sprintf("the type %d of a bitmap is not known", kind))
		return false, nil
	}
	b.row = (b.row + 3) &^ 3
	size, err := b.size()
	if err != nil {
		d.in.Warn(err.Error())
		return false, nil
	}
	if t.left < 0 || t.left*highestRatio < size {
		return false, nil
	}
	var source avcodec.Packet
	if t.left > 0 && d.Reader.ReadPacket(&source, t.left) != nil {
		t.left = 0
		return false, nil
	}
	defer source.Release()
	// As in FFmpeg, if there is an error, the program ignores the same number of bytes after the tag.
	t.left = len(source.Data)
	data, err := expand(source.Data, size)
	if err != nil {
		d.in.Warn("the data of a bitmap is not correct")
		return false, nil
	}
	s := d.find(avcodec.Video, bitmaps)
	if s == nil {
		s = d.addVideo(bitmaps, avcodec.RawVideo, 64)
	}
	palette := size - b.row*b.height
	if len(data) < palette {
		return false, avutil.ErrInvalidData // The stream does not get the size of the picture.
	}
	setSize(s, b, p)
	if len(data) < size {
		return false, avutil.ErrInvalidData
	}
	p.SetBuffer(nil, data[palette:])
	if palette > 0 {
		b.setPalette(data[:palette], p)
	}
	if s.PixelFormat != avutil.PixelNone && s.PixelFormat != b.format {
		d.in.Warn("the pixel format of the bitmaps changes, and this is not possible")
	} else {
		s.PixelFormat = b.format
	}
	return true, nil
}

// expand decompresses data. Differently from the decoder, it accepts only data that is complete.
//
// Parameters:
//   - data: the data.
//   - limit: the largest number of bytes in the result.
func expand(data []byte, limit int) ([]byte, error) {
	var d inflate.Decoder
	d.Reset(inflate.Zlib)
	out := make([]byte, limit)
	written, _, err := d.Decode(out, data)
	if err != io.EOF {
		return nil, avutil.ErrInvalidData
	}
	return out[:written], nil
}

// setSize gives the size of a bitmap to its stream. If the stream already has a size, the packet gets the new size.
//
// Parameters:
//   - s: the stream.
//   - b: the bitmap.
//   - p: the packet.
func setSize(s *avformat.Stream, b *bitmap, p *avcodec.Packet) {
	p.Stream = s.Index
	if s.Width == 0 && s.Height == 0 {
		s.Width, s.Height = b.width, b.height
		return
	}
	const newDimensions = 1 << 3
	var change []byte
	for _, v := range []int{newDimensions, b.width, b.height} {
		change = little.AppendUint32(change, uint32(v))
	}
	p.SideData.Set(avcodec.SideParameterChange, change)
}

// setPalette adds the palette to a packet. As in FFmpeg, all colors have the alpha value of the first color.
//
// Parameters:
//   - palette: the colors in the file.
//   - p: the packet.
func (b *bitmap) setPalette(palette []byte, p *avcodec.Packet) {
	alpha := uint32(math.MaxUint8)
	if b.colorSize == 4 {
		alpha = uint32(palette[3])
	}
	colors := make([]byte, 256*4)
	for i := range b.colors {
		c := palette[i*b.colorSize:]
		little.PutUint32(colors[4*i:], alpha<<24|uint32(c[0])<<16|uint32(c[1])<<8|uint32(c[2]))
	}
	p.SideData.Set(avcodec.SidePalette, colors)
}

// blockSize is the size of the blocks that the program decompresses.
const blockSize = 4096

// compressed decompresses a file. It implements [avformat.Resource].
//
// As in FFmpeg, the last block is not available, because the decompression of this block gives the end of the data.
type compressed struct {
	input   *avformat.Reader
	decoder inflate.Decoder
	source  []byte // The compressed data that the program did not use.
	ready   []byte // The data after the decompression that the program did not use.
	block   [blockSize]byte
	output  [blockSize]byte
	at      int64 // The position after the data that the program used.
}

// Read implements [io.Reader].
//
// Parameters:
//   - b: receives the data.
func (c *compressed) Read(b []byte) (int, error) {
	if len(c.ready) > 0 {
		n := copy(b, c.ready)
		c.ready = c.ready[n:]
		c.at += int64(n)
		return n, nil
	}
	n, err := c.expand(b)
	c.at += int64(n)
	return n, err
}

// expand decompresses the next data.
//
// Parameters:
//   - b: receives the data.
func (c *compressed) expand(b []byte) (int, error) {
	for {
		if len(c.source) == 0 {
			if c.source = c.block[:c.input.Read(c.block[:])]; len(c.source) == 0 {
				return 0, io.EOF
			}
		}
		written, read, err := c.decoder.Decode(b, c.source)
		if c.source = c.source[read:]; err != nil {
			return 0, err
		}
		if written > 0 {
			return written, nil
		}
	}
}

// Seek implements [io.Seeker]. It can only go forward.
//
// Parameters:
//   - offset: the number of bytes.
//   - whence: the start position. Only [io.SeekStart] is possible.
func (c *compressed) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart || offset < c.at {
		return 0, avutil.ErrUnsupported
	}
	for c.at < offset {
		if len(c.ready) == 0 {
			n, err := c.expand(c.output[:])
			if err != nil {
				return c.at, err
			}
			c.ready = c.output[:n]
		}
		n := min(int64(len(c.ready)), offset-c.at)
		c.ready = c.ready[n:]
		c.at += n
	}
	return c.at, nil
}

// Seekable implements [avformat.Resource].
func (c *compressed) Seekable() bool { return true }

// Size implements [avformat.Resource].
func (c *compressed) Size() int64 { return -1 }

// Write implements [io.Writer].
func (c *compressed) Write([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Close implements [io.Closer]. The input closes its reader.
func (c *compressed) Close() error { return nil }
