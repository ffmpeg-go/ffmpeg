// AVI muxer
// Copyright (c) 2000 Fabrice Bellard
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

// Ported to Go from libavformat/avienc.c in FFmpeg 9.1.

package avi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avcodec/rawvideo"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/language"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	maxStreams = 100
	maxSkipped = 60000      // The largest number of frames that can be missing between two packets.
	maxRIFF    = 0x40000000 // After this number of bytes the muxer starts a new RIFF chunk.
	xsub       = avcodec.ID("xsub")

	// These are the sizes in an OpenDML index that contains the positions of other indexes.
	masterPrefix  = 32
	masterEntry   = 16
	masterEntries = 256

	// These flags are in the main header.
	hasIndex     = 0x10
	interleaved  = 0x100
	trustKeys    = 0x800
	keyFlag      = 0x10    // In the index: the packet is a key frame.
	noTimeFlag   = 0x100   // In the index: the chunk does not change the time.
	paletteFlag  = 0x10000 // In the header of a stream: the palette changes.
	usualPadding = 1016
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "avi", LongName: "AVI (Audio Video Interleaved)", Extensions: []string{"avi"},
			Options: []string{"reserve_index_space", "write_channel_mask", "flipped_raw_rgb"},
		},
		AudioCodec: avcodec.AC3, VideoCodec: avcodec.MPEG4, Tags: avformat.TagTables{riff.VideoTags, riff.AudioTags}, New: newMuxer,
	})
}

// writtenChunk is an entry of the index.
type writtenChunk struct {
	stream   *writtenStream
	tag      string
	flags    uint32
	position uint32 // The number of bytes from the start of the list with the packets.
	size     uint32
}

// writtenStream is the state of a stream that the muxer writes.
type writtenStream struct {
	*avformat.Stream

	tag        string // The name of the chunks of this stream.
	sampleSize int64
	packets    int   // The number of packets.
	bytes      int64 // The number of bytes of audio.
	riffBytes  int64 // The value of bytes at the start of the present RIFF chunk.
	largest    int
	end        int64 // The end of the last packet that has a time.

	entries   int   // The number of index entries in the present RIFF chunk.
	master    int64 // The position of the OpenDML index of this stream.
	firstRIFF int   // The number of RIFF chunks before the first entry of this index.

	// These fields are positions in the header.
	flags, frames, palette int64

	colors  []byte // The last palette, as the file contains it at the start.
	warning bool   // The program made a message about packets with a part of a sample.
}

// muxer writes AVI files.
type muxer struct {
	out          *avformat.Output
	streams      []*writtenStream
	reserved     int  // The size that the user gives for each OpenDML index.
	channelMask  bool // Write the layout of the channels.
	flipped      bool // The first row of a raw RGB picture is the bottom row.
	masterLength int  // The largest number of entries of an OpenDML index of indexes.

	riffs   int
	entries []writtenChunk // The packets of the present RIFF chunk.

	// These fields are positions in the file.
	riff, list, frames, extended int64
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{
		out:         out,
		reserved:    options.Int("reserve_index_space", 0, 0, math.MaxInt32),
		channelMask: options.Bool("write_channel_mask", true),
		flipped:     options.Bool("flipped_raw_rgb", false),
	}
	m.masterLength = masterEntries
	if m.reserved > 0 {
		m.masterLength = max((m.reserved-masterPrefix)/masterEntry, 16)
	}
	if len(out.Streams) > maxStreams {
		return nil, fmt.Errorf("AVI does not support more than %d streams", maxStreams)
	}
	for i, s := range out.Streams {
		kind := "wb"
		switch s.Type {
		case avcodec.Video:
			kind = "dc"
		case avcodec.Subtitle:
			kind = "sb" // This is not an official name.
		}
		m.streams = append(m.streams, &writtenStream{Stream: s, tag: fmt.Sprintf("%02d%s", i, kind)})
	}
	return m, nil
}

// startRIFF starts a RIFF chunk and the first list in it. The result is the position of the list.
//
// Parameters:
//   - name: the type of the RIFF chunk.
//   - list: the type of the list.
func (m *muxer) startRIFF(name, list string) int64 {
	m.riffs++
	m.entries = m.entries[:0]
	for _, s := range m.streams {
		s.entries, s.riffBytes = 0, s.bytes
	}
	w := m.out.Writer
	m.riff = riff.StartChunk(w, "RIFF")
	w.WriteString(name)
	start := riff.StartChunk(w, "LIST")
	w.WriteString(list)
	return start
}

// timing returns the unit of time of a stream: scale/rate seconds.
func (s *writtenStream) timing() (scale, rate int64) {
	samples := s.SamplesIn(0)
	if samples == 0 {
		samples = int64(s.FrameSize)
	}
	switch {
	case samples != 0 && s.SampleRate != 0:
		scale, rate = samples, int64(s.SampleRate)
	case s.Type != avcodec.Audio:
		scale, rate = int64(s.TimeBase.Num), int64(s.TimeBase.Den)
	default:
		if scale = int64(s.BlockAlign) * 8; scale == 0 {
			scale = 8
		}
		if rate = s.BitRate; rate == 0 {
			rate = 8 * int64(s.SampleRate)
		}
	}
	if divisor := avutil.GCD(scale, rate); divisor != 0 {
		scale, rate = scale/divisor, rate/divisor
	}
	return scale, rate
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w := m.out.Writer
	list := m.startRIFF("AVI ", "hdrl")
	m.writeMainHeader()
	for _, s := range m.streams {
		start := riff.StartChunk(w, "LIST")
		w.WriteString("strl")
		if err := m.writeStream(s); err != nil {
			return fmt.Errorf("stream %d: %w", s.Index, err)
		}
		riff.EndChunk(w, start)
	}
	if w.Seekable() {
		// If the file becomes large, the program makes this chunk visible.
		const size = 248
		m.extended = riff.StartChunk(w, "JUNK")
		w.WriteString("odmldmlh")
		w.Uint32(size)
		w.Zeros(size)
		riff.EndChunk(w, m.extended)
	}
	riff.EndChunk(w, list)
	riff.WriteInfo(m.out)
	padding := m.out.HeaderPadding
	if padding < 0 {
		padding = usualPadding
	}
	if padding > 0 {
		start := riff.StartChunk(w, "JUNK")
		w.Zeros((padding + 3) / 4 * 4)
		riff.EndChunk(w, start)
	}
	m.list = riff.StartChunk(w, "LIST")
	w.WriteString("movi")
	return w.Err()
}

// writeMainHeader writes the chunk that describes the file.
func (m *muxer) writeMainHeader() {
	w := m.out.Writer
	var video *writtenStream
	bitRate, duration := int64(0), int64(0)
	for _, s := range m.streams {
		bitRate = min(bitRate+s.BitRate, math.MaxInt32)
		if s.Duration > 0 {
			duration = max(duration, avutil.RescaleTime(s.Duration, s.TimeBase, avutil.Rational{Num: 1, Den: 1_000_000}))
		}
		if s.Type == avcodec.Video {
			video = s
		}
	}
	if m.reserved == 0 {
		m.estimateIndex(max(m.out.Duration, 0), duration, bitRate)
	}

	w.WriteString("avih")
	w.Uint32(14 * 4)
	width, height := 0, 0
	if video != nil {
		w.Uint32(uint32(1_000_000 * int64(video.TimeBase.Num) / int64(video.TimeBase.Den)))
		width, height = video.Width, video.Height
	} else {
		w.Uint32(0)
	}
	w.Uint32(uint32(bitRate / 8))
	w.Uint32(0) // The padding.
	flags := uint32(trustKeys | interleaved)
	if w.Seekable() {
		flags |= hasIndex
	}
	w.Uint32(flags)
	m.frames = w.Tell()
	w.Uint32(0) // The number of frames.
	w.Uint32(0) // The initial frame.
	w.Uint32(uint32(len(m.streams)))
	w.Uint32(1024 * 1024) // The size of the buffer.
	w.Uint32(uint32(width))
	w.Uint32(uint32(height))
	w.Zeros(4 * 4)
}

// estimateIndex calculates the length of the OpenDML indexes from the probable size of the file.
//
// Parameters:
//   - file: the duration of the file in microseconds, or zero if it is not known.
//   - longest: the duration of the longest stream, or zero.
//   - bitRate: the sum of the bit rates.
func (m *muxer) estimateIndex(file, longest, bitRate int64) {
	seconds := 10 * 60 * 60.0
	if file > 0 {
		seconds = float64(file) / 1_000_000
	} else if longest > 0 {
		seconds = float64(longest) / 1_000_000
	}
	const margin = 1.10
	if count := math.Ceil(seconds * float64(bitRate/8) * margin / maxRIFF); count < math.MaxInt32 {
		m.masterLength = max(m.masterLength, int(count)+1)
	}
}

// writeStream writes the chunks that describe a stream.
//
// Parameters:
//   - s: the stream.
func (m *muxer) writeStream(s *writtenStream) error {
	w := m.out.Writer
	if err := m.writeStreamHeader(s); err != nil {
		return err
	}
	if s.Type != avcodec.Data {
		start := riff.StartChunk(w, "strf")
		if err := m.writeFormat(s); err != nil {
			return err
		}
		riff.EndChunk(w, start)
		if title, found := s.Metadata.Get("title"); found {
			writeName(w, title)
		}
		if name, found := s.Metadata.Get("language"); found && s.ID == xsub {
			if short := language.Convert(name, language.Short); short != "" {
				writeName(w, "Subtitle - "+short+"-xx;02")
			}
		}
	}
	if w.Seekable() {
		m.reserveIndex(s)
	}
	if s.Type == avcodec.Video && s.SampleAspect.Num > 0 && s.SampleAspect.Den > 0 {
		writeShape(w, s)
	}
	return nil
}

// writeName writes the name of a stream.
//
// Parameters:
//   - w: the writer.
//   - name: the name.
func writeName(w *avformat.Writer, name string) {
	if name != "" {
		start := riff.StartChunk(w, "strn")
		w.WriteString(name + "\x00")
		riff.EndChunk(w, start)
	}
}

// writeStreamHeader writes the general properties of a stream. It also sets the time base.
//
// Parameters:
//   - s: the stream.
func (m *muxer) writeStreamHeader(s *writtenStream) error {
	w := m.out.Writer
	start := riff.StartChunk(w, "strh")
	kind, handler := "", uint32(1)
	switch s.Type {
	case avcodec.Video:
		kind, handler = "vids", s.Tag
	case avcodec.Subtitle:
		if s.ID != xsub {
			return errors.New("subtitle streams other than DivX XSUB are not possible in AVI")
		}
		kind, handler = "vids", s.Tag
	case avcodec.Audio:
		kind = "auds"
	case avcodec.Data:
		kind = "dats"
	}
	w.WriteString(kind)
	w.Uint32(handler)
	s.flags = w.Tell()
	w.Uint32(0)
	w.Uint32(0) // The priority and the language.
	w.Uint32(0) // The initial frame.

	s.sampleSize = int64(s.BlockAlign)
	scale, rate := s.timing()
	if s.Type == avcodec.Video && rate > 1000*scale {
		scale, rate = 1, 600
	}
	s.SetTimeBase(64, scale, rate)
	if s.ID == xsub {
		scale, rate = 0, 0
	}
	w.Uint32(uint32(scale))
	w.Uint32(uint32(rate))
	w.Uint32(0) // The start.
	s.frames = w.Tell()
	if w.Seekable() {
		w.Uint32(0)
	} else {
		w.Uint32(maxRIFF)
	}
	switch s.Type { // The size of the buffer.
	case avcodec.Video:
		w.Uint32(1024 * 1024)
	case avcodec.Audio:
		w.Uint32(12 * 1024)
	default:
		w.Uint32(0)
	}
	w.Uint32(math.MaxUint32) // The quality.
	w.Uint32(uint32(s.sampleSize))
	w.Uint32(0)
	if s.Width > math.MaxUint16 || s.Height > math.MaxUint16 {
		return fmt.Errorf("%dx%d dimensions are too big", s.Width, s.Height)
	}
	w.Uint16(uint16(s.Width))
	w.Uint16(uint16(s.Height))
	riff.EndChunk(w, start)
	return nil
}

// writeFormat writes the properties that depend on the codec.
//
// Parameters:
//   - s: the stream.
func (m *muxer) writeFormat(s *writtenStream) error {
	w := m.out.Writer
	switch s.Type {
	case avcodec.Audio:
		return riff.WriteWaveHeader(w, &s.Parameters, riff.WaveOptions{
			NoChannelMask: !m.channelMask, Unofficial: m.out.Strict < avutil.ComplianceNormal, Warn: m.out.Warn,
		})
	case avcodec.Video, avcodec.Subtitle:
	default:
		return errors.New("invalid or not supported codec type")
	}
	if s.Tag == 0 && s.ID == avcodec.RawVideo {
		if s.PixelFormat == avutil.PixelFormatRGB555LE && s.BitsPerCodedSample == 15 {
			s.BitsPerCodedSample = 16 // Some players need this value.
		}
		if s.PixelFormat != avutil.PixelNone && s.PixelFormat != rawvideo.AVIFormat(s.BitsPerCodedSample) {
			m.out.Warn(fmt.Sprintf("%s rawvideo cannot be written to avi, output file will be unreadable", s.PixelFormat))
		}
	}
	if s.PixelFormat == avutil.PixelFormatPAL8 && (s.BitsPerCodedSample < 0 || s.BitsPerCodedSample > 8) {
		return fmt.Errorf("PAL8 with %d bps is not allowed", s.BitsPerCodedSample)
	}
	s.palette = w.Tell() + 40
	riff.WriteBitmapHeader(w, &s.Parameters, riff.BitmapOptions{Flipped: m.flipped})
	return nil
}

// reserveIndex writes the empty OpenDML index of a stream. While the file is small, its name tells a player to ignore it.
//
// Parameters:
//   - s: the stream.
func (m *muxer) reserveIndex(s *writtenStream) {
	w := m.out.Writer
	s.master = riff.StartChunk(w, "JUNK")
	w.Uint16(4) // The number of words of each entry.
	w.Uint16(0) // The entries are indexes.
	w.Uint32(0) // The number of entries.
	w.WriteString(s.tag)
	w.Zeros(3*4 + masterEntry*m.masterLength)
	riff.EndChunk(w, s.master)
}

// writeShape writes the chunk with the aspect ratio and the fields of a picture.
//
// Parameters:
//   - w: the writer.
//   - s: the stream.
func writeShape(w *avformat.Writer, s *writtenStream) {
	start := riff.StartChunk(w, "vprp")
	shape := s.SampleAspect.Mul(avutil.Rational{Num: s.Width, Den: s.Height})
	shape, _ = avutil.Reduce(int64(shape.Num), int64(shape.Den), 0xFFFF)
	fields := 1
	var firstLines [2]uint32
	switch s.FieldOrder {
	case avcodec.FieldTopTop, avcodec.FieldTopBottom:
		fields, firstLines[1] = 2, 1
	case avcodec.FieldBottomBottom, avcodec.FieldBottomTop:
		fields, firstLines[0] = 2, 1
	}
	numerator, denominator := int64(s.TimeBase.Num), int64(s.TimeBase.Den)
	width, height := uint32(s.Width), uint32(s.Height)
	w.Uint64(0) // The format and the standard are not known.
	w.Uint32(uint32((2*denominator + numerator - 1) / (2 * numerator)))
	w.Uint32(width)
	w.Uint32(height)
	w.Uint16(uint16(shape.Den))
	w.Uint16(uint16(shape.Num))
	w.Uint32(width)
	w.Uint32(height)
	w.Uint32(uint32(fields))
	for i := range fields {
		for range 2 { // The size of the compressed picture and of the valid picture.
			w.Uint32(height / uint32(fields))
			w.Uint32(width)
		}
		w.Zeros(3 * 4) // The offsets of the picture.
		w.Uint32(firstLines[i])
	}
	riff.EndChunk(w, start)
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s := m.streams[p.Stream]
	if s.ID == avcodec.H264 && s.Tag == h264Tag && len(p.Data) > 0 && (len(p.Data) < 5 || !nal.HasStartCode(p.Data)) {
		const message = "the h264 packet has no start code"
		if s.packets == 0 {
			return fmt.Errorf("%s. The bitstream filter h264_mp4toannexb can correct it: %w", message, avutil.ErrInvalidData)
		}
		m.out.Warn(message)
	}
	if err := m.writeSkipped(s, p.DTS); err != nil {
		return err
	}
	if len(p.Data) > 0 && s.Type == avcodec.Video {
		var palette []byte
		var err error
		if s.ID == avcodec.RawVideo && s.Tag == 0 {
			if palette, err = avformat.AlignRows(p, &s.Parameters, 32); err != nil {
				return err
			}
		}
		if s.PixelFormat == avutil.PixelFormatPAL8 {
			if palette, err = avformat.PacketPalette(p, palette); err != nil {
				return err
			}
			if palette != nil {
				m.writePalette(s, palette)
			}
		}
	}
	if p.DTS != avutil.NoTimestamp {
		s.end = p.DTS + p.Duration
	}
	flags := uint32(0)
	if p.Key {
		flags = keyFlag
	}
	m.writeChunk(s, p.Data, flags)
	return m.out.Writer.Err()
}

// h264Tag is the usual code of H.264 in this format. Its packets must have start codes.
const h264Tag = 'H' | '2'<<8 | '6'<<16 | '4'<<24

// writeSkipped writes an empty packet for each frame that is missing.
//
// Parameters:
//   - s: the stream.
//   - time: the time of the next packet.
func (m *muxer) writeSkipped(s *writtenStream, time int64) error {
	if s.BlockAlign != 0 || time == avutil.NoTimestamp || s.ID == xsub || s.packets == 0 {
		return nil
	}
	if skipped := time - int64(s.packets); skipped > maxSkipped {
		return fmt.Errorf("too large number of skipped frames %d > %d", skipped, maxSkipped)
	}
	for int64(s.packets) < time {
		m.writeChunk(s, nil, 0)
	}
	return nil
}

// writePalette writes the palette if it changes.
//
// Parameters:
//   - s: the stream.
//   - palette: the palette.
func (m *muxer) writePalette(s *writtenStream, palette []byte) {
	w := m.out.Writer
	colors := bytes.Clone(palette[:4<<s.BitsPerCodedSample])
	if s.palette != 0 && w.Seekable() {
		m.patch(s.palette, func() {
			for i := 0; i < len(colors); i += 4 {
				w.Uint32(binary.LittleEndian.Uint32(colors[i:]) & 0xFFFFFF) // The file has no alpha values.
			}
		})
		s.colors, s.palette = colors, 0
	}
	if s.colors == nil {
		s.colors = make([]byte, len(colors))
	}
	if bytes.Equal(colors, s.colors) {
		return
	}
	s.colors = colors
	tag := s.tag[:2] + "pc"
	if w.Seekable() {
		if s.flags != 0 {
			m.patch(s.flags, func() { w.Uint32(paletteFlag) })
			s.flags = 0
		}
		m.addEntry(s, tag, noTimeFlag, len(colors)+4)
	}
	start := riff.StartChunk(w, tag)
	w.Byte(0)                     // The first color.
	w.Byte(byte(len(colors) / 4)) // The number of colors. Zero is 256.
	w.Uint16(0)
	for i := 0; i < len(colors); i += 4 {
		w.Big32(binary.LittleEndian.Uint32(colors[i:]) << 8)
	}
	riff.EndChunk(w, start)
}

// patch writes data at an earlier position. Then it returns to the present position.
//
// Parameters:
//   - position: the position.
//   - write: the function that writes the data.
func (m *muxer) patch(position int64, write func()) {
	w := m.out.Writer
	end := w.Tell()
	w.SeekTo(position)
	write()
	w.SeekTo(end)
}

// addEntry adds a chunk at the present position to the index.
//
// Parameters:
//   - s: the stream.
//   - tag: the name of the chunk.
//   - flags: the flags.
//   - size: the number of bytes.
func (m *muxer) addEntry(s *writtenStream, tag string, flags uint32, size int) {
	m.entries = append(m.entries, writtenChunk{s, tag, flags, uint32(m.out.Writer.Tell() - m.list), uint32(size)})
	s.entries++
	s.largest = max(s.largest, size)
}

// writeChunk writes the chunk for a packet. If the present RIFF chunk is too large, it starts a new one.
//
// Parameters:
//   - s: the stream.
//   - data: the data of the packet.
//   - flags: the flags for the index.
func (m *muxer) writeChunk(s *writtenStream, data []byte, flags uint32) {
	w := m.out.Writer
	s.packets++
	if w.Seekable() && w.Tell()-m.riff > maxRIFF {
		m.writeIndexes()
		riff.EndChunk(w, m.list)
		if m.riffs == 1 {
			m.writeOldIndex()
		}
		riff.EndChunk(w, m.riff)
		m.list = m.startRIFF("AVIX", "movi")
	}
	if s.Type == avcodec.Audio {
		s.bytes += int64(len(data))
	}
	if w.Seekable() {
		m.addEntry(s, s.tag, flags, len(data))
	}
	w.WriteString(s.tag)
	w.Uint32(uint32(len(data)))
	w.Write(data)
	w.Zeros(len(data) % 2)
}

// writeIndexes writes the OpenDML index of each stream for the present RIFF chunk.
func (m *muxer) writeIndexes() {
	w := m.out.Writer
	for _, s := range m.streams {
		if m.riffs-s.firstRIFF == m.masterLength {
			// The index of indexes is full. Its last entry is the position of a new index of indexes.
			m.addIndex(s, w.Tell(), masterPrefix+masterEntry*m.masterLength)
			m.reserveIndex(s)
			s.firstRIFF = m.riffs - 1
		}
	}
	for i, s := range m.streams {
		start := w.Tell()
		w.WriteString("ix0")
		w.Byte(byte('0' + i))
		w.Uint32(uint32(s.entries*8 + 24))
		w.Uint16(2)      // The number of words of each entry.
		w.Uint16(1 << 8) // The entries are chunks.
		w.Uint32(uint32(s.entries))
		w.WriteString(s.tag)
		w.Uint64(uint64(m.list))
		w.Uint32(0)
		for _, e := range m.entries {
			if e.stream != s {
				continue
			}
			const notKey = 1 << 31
			size := e.size &^ notKey
			if e.flags&keyFlag == 0 {
				size |= notKey
			}
			w.Uint32(e.position + 8)
			w.Uint32(size)
		}
		m.addIndex(s, start, int(w.Tell()-start))
	}
}

// addIndex adds an entry to the index of indexes of a stream.
//
// Parameters:
//   - s: the stream.
//   - position: the position of the index.
//   - size: the number of bytes of the index.
func (m *muxer) addIndex(s *writtenStream, position int64, size int) {
	w := m.out.Writer
	number := m.riffs - s.firstRIFF
	duration := int64(s.entries)
	if s.Type == avcodec.Audio && s.sampleSize > 0 {
		length := int64(uint32(s.bytes - s.riffBytes))
		if length%s.sampleSize != 0 && !s.warning {
			s.warning = true
			m.out.Warn("OpenDML index duration for audio packets with partial frames is not implemented")
		}
		duration = length / s.sampleSize
	}
	m.patch(s.master-8, func() {
		w.WriteString("indx") // This makes the index visible.
		w.SeekTo(s.master + 4)
		w.Uint32(uint32(number))
		w.SeekTo(s.master + 8 + int64(masterEntry*number))
		w.Uint64(uint64(position))
		w.Uint32(uint32(size))
		w.Uint32(uint32(duration))
	})
}

// writeOldIndex writes the index that all players know. It has only the packets in the first RIFF chunk.
func (m *muxer) writeOldIndex() {
	w := m.out.Writer
	start := riff.StartChunk(w, "idx1")
	for _, e := range m.entries {
		w.WriteString(e.tag)
		w.Uint32(e.flags)
		w.Uint32(e.position)
		w.Uint32(e.size)
	}
	riff.EndChunk(w, start)
	m.writeCounters()
}

// writeCounters writes the numbers of packets into the header.
func (m *muxer) writeCounters() {
	w := m.out.Writer
	most := 0
	for _, s := range m.streams {
		length := int64(s.packets)
		if s.sampleSize != 0 {
			length = s.bytes / s.sampleSize
		}
		m.patch(s.frames, func() { w.Uint32(uint32(length)) })
		if s.Type == avcodec.Video {
			most = max(most, s.packets)
		}
	}
	if m.riffs == 1 {
		m.patch(m.frames, func() { w.Uint32(uint32(most)) })
	}
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.out.Writer
	for _, s := range m.streams {
		if err := m.writeSkipped(s, s.end); err != nil {
			m.out.Warn(err.Error())
		}
	}
	if w.Seekable() {
		if m.riffs == 1 {
			riff.EndChunk(w, m.list)
			m.writeOldIndex()
			riff.EndChunk(w, m.riff)
		} else {
			m.writeIndexes()
			riff.EndChunk(w, m.list)
			riff.EndChunk(w, m.riff)
			m.writeExtended()
			m.writeCounters()
		}
	}
	if m.riffs >= m.masterLength {
		m.out.Warn(fmt.Sprintf("Output file not strictly OpenDML compliant, consider re-muxing with 'reserve_index_space' option value >= %d",
			masterPrefix+masterEntry*m.riffs))
	}
	if w.Seekable() {
		for _, s := range m.streams {
			m.patch(s.frames+4, func() { w.Uint32(uint32(s.largest)) })
		}
	}
	return w.Err()
}

// writeExtended makes the OpenDML header visible and writes the number of frames of the file into it.
func (m *muxer) writeExtended() {
	w := m.out.Writer
	frames := 0
	for _, s := range m.streams {
		if s.Type == avcodec.Video {
			frames = max(frames, s.packets)
		} else if s.ID == avcodec.MP2 || s.ID == avcodec.MP3 {
			frames += s.packets // As in FFmpeg.
		}
	}
	m.patch(m.extended-8, func() { w.WriteString("LIST") })
	m.patch(m.extended+12, func() { w.Uint32(uint32(frames)) })
}
