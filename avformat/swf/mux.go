// Muxer for Flash movies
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

// Ported to Go from libavformat/swfenc.c in FFmpeg 9.1.

package swf

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	scriptVariant = "avm2" // The name of the format for the third version of ActionScript.

	dummyFileSize = 100 * 1024 * 1024 // The size in the header if the output is not seekable.
	dummyDuration = 600               // The number of seconds in this case.
	dummyFrames   = 15000             // The number of frames of the video stream in this case.
	mostFrames    = 16000             // The largest number of frames for Flash Player.
	mostSound     = 65536             // The largest number of bytes with audio before a frame.
	twips         = 20                // The number of units of a movie in one pixel.
	one           = 1 << 16           // The number 1.0 in a matrix.

	// These are the numbers of the objects in the movie.
	videoObject  = 0
	bitmapObject = 0
	shapeObject  = 1
	depth        = 1
)

// muxer writes SWF files.
type muxer struct {
	*avformat.Writer
	out          *avformat.Output
	audio, video *avformat.Stream
	sound        []byte // The audio before the next frame.
	samples      int64  // The number of samples in this audio.
	frames       int    // The number of frames of the movie.
	videoFrames  int
	durationAt   int64 // The position of the number of frames in the header.
	videoCountAt int64 // The position of the number of frames in the description of the video stream.
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &muxer{Writer: out.Writer, out: out}, nil
}

// writeTag writes a tag. The result is the position of its contents.
//
// Parameters:
//   - kind: the type.
//   - contents: the parts of the contents.
func (m *muxer) writeTag(kind int, contents ...[]byte) int64 {
	size := 0
	for _, part := range contents {
		size += len(part)
	}
	if kind == tagVideoFrame || kind == tagPicture || kind == tagStreamBlock {
		m.Uint16(uint16(kind<<6 | hasLongSize))
		m.Uint32(uint32(size))
	} else {
		m.Uint16(uint16(kind<<6 | size))
	}
	start := m.Tell()
	for _, part := range contents {
		m.Write(part)
	}
	return start
}

// numbers returns numbers with 16 bits.
//
// Parameters:
//   - values: the numbers.
func numbers(values ...int) []byte {
	b := make([]byte, 0, 2*len(values))
	for _, v := range values {
		b = little.AppendUint16(b, uint16(v))
	}
	return b
}

// signedBits returns the number of bits for all numbers with their sign.
//
// Parameters:
//   - least: the smallest result.
//   - values: the numbers.
func signedBits(least int, values ...int) int {
	for _, v := range values {
		if v != 0 {
			least = max(least, bits.Len(uint(max(v, -v)))+1)
		}
	}
	return least
}

// rectangle returns a rectangle that starts at the position 0.
//
// Parameters:
//   - width, height: the size.
func rectangle(width, height int) []byte {
	var w bitio.Writer
	n := signedBits(0, width, height)
	w.Bits(5, uint32(n))
	for _, v := range []int{0, width, 0, height} {
		w.Bits(n, uint32(v))
	}
	return w.Bytes()
}

// matrix returns a matrix that changes the size of an object.
//
// Parameters:
//   - scale: the factor.
func matrix(scale int) []byte {
	var w bitio.Writer
	pair := func(v int) {
		n := signedBits(1, v)
		w.Bits(5, uint32(n))
		w.Bits(n, uint32(v))
		w.Bits(n, uint32(v))
	}
	w.Flag(true)
	pair(scale)
	w.Flag(true)
	pair(0) // The rotation.
	pair(0) // The position.
	return w.Bytes()
}

// writeLine adds a horizontal or vertical line to a shape.
//
// Parameters:
//   - w: the writer for the shape.
//   - dx, dy: the size of the line. One of them is zero.
func writeLine(w *bitio.Writer, dx, dy int) {
	n := signedBits(2, dx, dy)
	w.Bits(2, 3) // A straight line.
	w.Bits(4, uint32(n-2))
	w.Flag(false)
	w.Flag(dx == 0)
	w.Bits(n, uint32(dx+dy))
}

// shape returns a rectangle that has the bitmap as its color.
//
// Parameters:
//   - width, height: the size.
func shape(width, height int) []byte {
	const (
		clippedBitmap = 0x41
		moveTo        = 1
		setFill       = 2
	)
	var w bitio.Writer
	w.Bits(4, 1) // The number of bits for the number of a color.
	w.Bits(4, 0)
	w.Bits(1, 0)
	w.Bits(5, moveTo|setFill)
	w.Bits(5, 1)
	w.Bits(2, 0) // The start position.
	w.Bits(1, 1) // The number of the color.
	writeLine(&w, width, 0)
	writeLine(&w, 0, height)
	writeLine(&w, -width, 0)
	writeLine(&w, 0, -height)
	w.Bits(6, 0) // The end.

	b := append(numbers(shapeObject), rectangle(width, height)...)
	b = append(b, 1, clippedBitmap)
	b = append(append(b, numbers(bitmapObject)...), matrix(one)...)
	b = append(b, 0) // There are no lines.
	return append(b, w.Bytes()...)
}

// isPicture tells if each frame of the video stream is a picture.
//
// Parameters:
//   - id: the codec.
func isPicture(id avcodec.ID) bool { return id == avcodec.MJPEG || id == "png" }

// videoCode returns the code of a video codec, or 0.
//
// Parameters:
//   - id: the codec.
func videoCode(id avcodec.ID) byte {
	code, _ := avformat.TagTables{videoCodes}.Tag(id)
	return byte(code)
}

// version returns the smallest version of Flash that can play the movie.
func (m *muxer) version() int {
	if m.out.Format.Name == scriptVariant {
		return 9
	}
	if m.video != nil {
		switch m.video.ID {
		case "vp6a", "vp6f", "png":
			return 8
		case "flashsv":
			return 7
		case "flv1":
			return 6
		}
	}
	return 4
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	for _, s := range m.out.Streams {
		switch {
		case s.Type == avcodec.Audio && s.ID == "mp3":
			m.audio = s
		case s.Type == avcodec.Audio:
			return fmt.Errorf("the audio codec %s is not possible in SWF files, only mp3", s.ID)
		case videoCode(s.ID) != 0 || isPicture(s.ID):
			m.video = s
		default:
			return fmt.Errorf("the video codec %s is not possible in SWF files, only flv1, flashsv, vp6f, vp6a, mjpeg and png", s.ID)
		}
	}
	width, height, rate := 320, 200, avutil.Rational{Num: 10, Den: 1}
	if m.video != nil {
		width, height, rate = m.video.Width, m.video.Height, m.video.TimeBase.Inverse()
	}
	version := m.version()
	m.WriteString(signature)
	m.Byte(byte(version))
	m.Uint32(dummyFileSize)
	m.Write(rectangle(width*twips, height*twips))
	fixedRate := int64(rate.Num) * 256 / int64(rate.Den)
	if fixedRate >= 1<<16 {
		return fmt.Errorf("the frame rate %v is too large for SWF files", rate)
	}
	m.Uint16(uint16(fixedRate))
	m.durationAt = m.Tell()
	m.Uint16(uint16(dummyDuration * int64(rate.Num) / int64(rate.Den)))
	if version >= 8 {
		script := byte(0)
		if version >= 9 {
			script = 1 << 3
		}
		m.writeTag(tagFileAttributes, []byte{script, 0, 0, 0})
	}
	if m.video != nil && isPicture(m.video.ID) {
		m.writeTag(tagShape, shape(width, height))
	}
	if m.audio != nil {
		return m.writeAudioHeader(rate)
	}
	return m.Err()
}

// writeAudioHeader writes the description of the audio.
//
// Parameters:
//   - rate: the frame rate.
func (m *muxer) writeAudioHeader(rate avutil.Rational) error {
	const has16Bits, isMP3 = 2, 0x20
	codes := map[int]byte{11025: 1, 22050: 2, 44100: 3}
	code := codes[m.audio.SampleRate]
	if code == 0 {
		return fmt.Errorf("the sample rate %d is not possible in SWF files, only 11025, 22050 and 44100", m.audio.SampleRate)
	}
	format := code<<2 | has16Bits
	if m.audio.Layout.Channels == 2 {
		format |= 1
	}
	perFrame := int64(int32(m.audio.SampleRate*rate.Den)) / int64(rate.Num)
	m.writeTag(tagStreamHeader2, []byte{format, format | isMP3}, numbers(int(perFrame), 0))
	return m.Err()
}

// WritePacket implements [avformat.Muxer].
//
// Parameters:
//   - p: the packet.
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s := m.out.Streams[p.Stream]
	if s.Type != avcodec.Audio {
		m.writeFrame(p)
		return m.Err()
	}
	m.checkLimit()
	if len(m.sound)+len(p.Data) > mostSound {
		return errors.New("there is too much audio between two video frames")
	}
	m.sound = append(m.sound, p.Data...)
	m.samples += s.SamplesIn(len(p.Data))
	if m.video == nil {
		m.writeFrame(nil)
	}
	return m.Err()
}

// checkLimit gives a warning if the movie is too long for Flash Player.
func (m *muxer) checkLimit() {
	if m.frames == mostFrames {
		m.out.Warn(fmt.Sprintf("the movie has more than %d frames, and Flash Player cannot play it", mostFrames))
	}
}

// writeFrame writes a frame of the movie, with its video and its audio.
//
// Parameters:
//   - p: the video packet, or nil if the file has no video.
func (m *muxer) writeFrame(p *avcodec.Packet) {
	m.checkLimit()
	switch {
	case p == nil:
	case isPicture(m.video.ID):
		m.writePicture(p)
	default:
		m.writeVideo(p)
	}
	m.frames++
	// The audio must be immediately before the end of the frame.
	if len(m.sound) > 0 {
		m.writeTag(tagStreamBlock, numbers(int(m.samples), 0), m.sound)
		m.sound, m.samples = m.sound[:0], 0
	}
	m.writeTag(tagShowFrame)
}

// writeVideo writes a frame of a video codec. Before the first frame, it writes the description of the stream.
//
// Parameters:
//   - p: the packet.
func (m *muxer) writeVideo(p *avcodec.Packet) {
	const (
		change      = 0x11
		newObject   = 0x36
		defaultName = "video\x00"
	)
	code := videoCode(m.video.ID)
	if m.videoFrames == 0 {
		start := m.writeTag(tagVideoStream, numbers(videoObject, dummyFrames, m.video.Width, m.video.Height), []byte{0, code})
		m.videoCountAt = start + 2
		m.writeTag(tagPlaceObject2, []byte{newObject}, numbers(depth, videoObject), matrix(one), numbers(m.videoFrames), []byte(defaultName))
	} else {
		m.writeTag(tagPlaceObject2, []byte{change}, numbers(depth, m.videoFrames))
	}
	var flags []byte
	if m.video.ID == "flashsv" {
		if flags = []byte{code | otherFrame}; p.Key {
			flags[0] = code | keyFrame
		}
	}
	m.writeTag(tagVideoFrame, numbers(videoObject, m.videoFrames), flags, p.Data)
	m.videoFrames++
}

// writePicture writes a picture. It replaces the picture before it.
//
// Parameters:
//   - p: the packet.
func (m *muxer) writePicture(p *avcodec.Packet) {
	if m.frames > 0 {
		m.writeTag(tagRemoveObject, numbers(shapeObject, depth))
		m.writeTag(tagFreeCharacter, numbers(bitmapObject))
	}
	dummy := ""
	if m.video.ID == avcodec.MJPEG {
		dummy = "\xFF\xD8\xFF\xD9" // An empty picture, which is necessary for old programs.
	}
	m.writeTag(tagPicture, numbers(bitmapObject), []byte(dummy), p.Data)
	m.writeTag(tagPlaceObject, numbers(shapeObject, depth), matrix(twips*one))
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	m.writeTag(tagEnd)
	if !m.Seekable() || m.video == nil {
		return m.Err()
	}
	end := m.Tell()
	m.SeekTo(4)
	m.Uint32(uint32(end))
	m.SeekTo(m.durationAt)
	m.Uint16(uint16(m.videoFrames))
	if m.videoCountAt != 0 {
		m.SeekTo(m.videoCountAt)
		m.Uint16(uint16(m.videoFrames))
	}
	m.SeekTo(end)
	return m.Err()
}
