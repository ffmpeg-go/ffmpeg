// MP3 muxer
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/mp3enc.c and libavformat/rawenc.c in FFmpeg 9.1.

package mp3

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/cover"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/replaygain"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "mp3", LongName: "MP3 (MPEG audio layer 3)", Extensions: []string{"mp3"},
			Options: []string{"id3v2_version", "write_id3v1", "write_xing"},
		},
		AudioCodec: mpegaudio.MP3, VideoCodec: avcodec.PNG, NoTimestamps: true, New: newMuxer,
	})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "mp2", LongName: "MP2 (MPEG audio layer 2)", Extensions: []string{"mp2", "m2a", "mpa"},
		},
		AudioCodec: mpegaudio.MP2, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: avformat.NewRawMuxer,
	})
}

// muxer writes an MP3 file with ID3 tags, pictures and a Xing tag.
type muxer struct {
	cover.Queue
	tag               *id3.Writer // It is nil if the file has no ID3v2 tag, or if the tag is complete.
	oldTag, writeXing bool
	xing              *xingFrame // It is nil if the file does not have the frame.
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output. It must have one stream of MP3. The other streams are pictures.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	version := options.Int("id3v2_version", 4, 0, 4)
	m := &muxer{Queue: cover.Queue{Out: out}, oldTag: options.Bool("write_id3v1", false), writeXing: options.Bool("write_xing", true)}
	if version != 0 && version < 3 {
		return nil, fmt.Errorf("invalid ID3v2 version requested: %d. Only 3, 4 or 0 (disabled) are allowed", version)
	}
	for _, s := range out.Streams {
		switch {
		case s.Type == avcodec.Audio && m.Audio == nil && s.ID == mpegaudio.MP3:
			m.Audio = s
		case s.Type == avcodec.Audio:
			return nil, errors.New("invalid audio stream. Exactly one MP3 audio stream is required")
		case s.Type != avcodec.Video:
			return nil, errors.New("only audio streams and pictures are allowed in MP3")
		case version == 0:
			return nil, errors.New("attached pictures were requested, but the ID3v2 header is disabled")
		default:
			m.Missing++
		}
	}
	if m.Audio == nil {
		return nil, errors.New("no audio stream present")
	}
	if version != 0 {
		m.tag = id3.NewWriter(version, "ID3")
	}
	m.Init(m)
	return m, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	if m.tag != nil {
		if err := m.tag.AddMetadata(m.Out); err != nil {
			return err
		}
	}
	if m.Missing > 0 {
		return nil
	}
	return m.StartAudio()
}

// StartAudio implements [cover.Handler]. It completes the ID3v2 tag and writes the Xing tag.
func (m *muxer) StartAudio() error {
	if m.tag != nil {
		m.Out.Writer.Write(m.tag.Finish(m.Out.HeaderPadding))
		m.tag = nil
	}
	if m.writeXing && m.Out.Writer.Seekable() {
		var err error
		if m.xing, err = newXingFrame(m.Audio); err != nil {
			m.Out.Warn(err.Error() + ", not writing Xing header.")
		} else if m.xing != nil {
			m.xing.position = m.Out.Writer.Tell()
			m.Out.Writer.Write(m.xing.data)
		}
	}
	return nil
}

// WritePicture implements [cover.Handler].
func (m *muxer) WritePicture(s *avformat.Stream, p *avcodec.Packet) error {
	return m.tag.AddPicture(s, p.Data)
}

// WriteAudio implements [cover.Handler].
func (m *muxer) WriteAudio(p *avcodec.Packet) error {
	if len(p.Data) >= mpegaudio.HeaderSize {
		h, err := mpegaudio.ParseHeader(binary.BigEndian.Uint32(p.Data))
		if err != nil {
			m.Out.Warn(fmt.Sprintf("Audio packet of size %d (starting with %08X...) is invalid, writing it anyway.", len(p.Data), p.Data[:4]))
		}
		if m.xing != nil {
			if err == nil {
				if err := m.xing.checkHeader(&h); err != nil {
					return err
				}
			}
			m.xing.add(p)
		}
	}
	m.Out.Writer.Write(p.Data)
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	if err := m.Finish(); err != nil {
		return err
	}
	w := m.Out.Writer
	if m.oldTag {
		w.Write(id3.Old(&m.Out.Metadata))
	}
	if m.xing != nil {
		end := w.Tell()
		w.SeekTo(m.xing.position)
		w.Write(m.xing.finish(m.Out))
		w.SeekTo(end)
	}
	return nil
}

// These are the positions of the fields after the start of the Xing tag.
const (
	xingFrames     = 8
	xingTOC        = 16
	xingEncoder    = 120
	xingPeak       = 131
	xingTrackGain  = 135
	xingAlbumGain  = 137
	xingDelays     = 141
	xingLength     = xingSize - 8
	xingAudioCheck = xingSize - 4
	xingCheck      = xingSize - 2

	checkedSize = 190 // The number of bytes of the frame for its checksum.
	largestGap  = 1<<12 - 1
	tocMarks    = 400
)

// xingFrame is the first frame of a file. It has no audio, but it has the length of the file and a table for seeking.
type xingFrame struct {
	data     []byte
	header   mpegaudio.Header
	first    *mpegaudio.Header // The header of the first frame with audio.
	tag      int               // The position of the tag in the data.
	position int64             // The position of the frame in the file.

	bitRate  int // The bit rate of the first frame.
	variable bool

	audioCheck     uint32
	size, frames   uint32 // The size of the audio and this frame, and the number of frames with audio.
	delay, padding int64  // The numbers of samples without audio at the start and the end.

	// The marks are the positions in the file after each interval of frames. If there are too many marks, the interval
	// becomes two times longer.
	marks    []int64
	interval int
	since    int // The number of frames since the last mark.
}

// newXingFrame makes the frame without the values that are known only at the end. The result is nil if no frame is large
// enough for the tag.
//
// Parameters:
//   - s: the audio stream.
func newXingFrame(s *avformat.Stream) (*xingFrame, error) {
	h, err := mpegaudio.NewHeader(s.SampleRate, s.Layout.Channels, s.BitRate)
	if err != nil {
		return nil, err
	}
	f := &xingFrame{interval: 1, tag: mpegaudio.HeaderSize + xingOffset(&h)}
	for h.FrameSize < f.tag+xingSize {
		if h.BitRateIndex++; h.BitRateIndex > mpegaudio.LastBitRate {
			return nil, nil
		}
		if h, err = mpegaudio.ParseHeader(h.Encode()); err != nil {
			return nil, err
		}
	}
	f.header, f.data, f.size = h, make([]byte, h.FrameSize), uint32(h.FrameSize)
	binary.BigEndian.PutUint32(f.data, h.Encode())
	tag := f.data[f.tag:]
	copy(tag, "Xing")
	binary.BigEndian.PutUint32(tag[4:], hasFrames|hasSize|hasTOC|hasQuality)
	encoder, found := s.Metadata.Get("encoder")
	switch {
	case !found:
		encoder = "Lavf"
	case encoder == "Lavc libmp3lame":
		encoder = "Lavf lame"
	}
	copy(tag[xingEncoder:][:9], encoder)
	return f, nil
}

// checkHeader examines the header of a frame with audio.
//
// Parameters:
//   - h: the header.
func (f *xingFrame) checkHeader(h *mpegaudio.Header) error {
	if f.bitRate == 0 {
		f.bitRate = h.BitRate
	}
	f.variable = f.variable || h.BitRate == 0 || h.BitRate != f.bitRate
	if f.first != nil {
		return nil
	}
	if x := &f.header; h.Layer != x.Layer || h.SampleRate != x.SampleRate || h.Channels != x.Channels {
		return fmt.Errorf("first audio frame (layer %d, %d Hz, %d channels) does not match the stream (layer %d, %d Hz, %d channels): %w",
			h.Layer, h.SampleRate, h.Channels, x.Layer, x.SampleRate, x.Channels, avutil.ErrInvalidData)
	}
	first := *h
	f.first = &first
	return nil
}

// add counts a packet of audio. The method is from the file VbrTag.c of LAME.
//
// Parameters:
//   - p: the packet.
func (f *xingFrame) add(p *avcodec.Packet) {
	f.frames++
	f.size += uint32(len(p.Data))
	f.audioCheck = crc.ANSI16Reflected.Update(f.audioCheck, p.Data)
	if f.since++; f.since == f.interval {
		f.since = 0
		f.marks = append(f.marks, int64(f.size))
		if len(f.marks) == tocMarks {
			// The first half of the table keeps the last mark of each pair.
			for i := 1; i < tocMarks; i += 2 {
				f.marks[i/2] = f.marks[i]
			}
			f.marks = f.marks[:tocMarks/2]
			f.interval *= 2
		}
	}
	if f.delay == 0 {
		f.delay = max(int64(p.SkipStart)-decoderDelay, 0)
	}
	if p.SkipEnd == 0 {
		f.padding = 0
	} else {
		f.padding += int64(p.SkipEnd) // More than one packet can contain the padding.
	}
}

// finish writes the values that were not known at the start. It returns the full frame.
//
// Parameters:
//   - out: the output.
func (f *xingFrame) finish(out *avformat.Output) []byte {
	order := binary.BigEndian
	tag := f.data[f.tag:]
	if !f.variable {
		copy(tag, "Info")
	}
	if h := f.first; h != nil {
		h.Protected, h.BitRateIndex, h.Padding = f.header.Protected, f.header.BitRateIndex, f.header.Padding
		order.PutUint32(f.data, h.Encode())
	}
	order.PutUint32(tag[xingFrames:], f.frames)
	order.PutUint32(tag[xingFrames+4:], f.size)
	for i := 1; i < tocSize; i++ {
		if mark := i * len(f.marks) / tocSize; mark < len(f.marks) {
			tag[xingTOC+i] = byte(min(256*f.marks[mark]/int64(f.size), 255))
		}
	}
	if gain, ok := replaygain.FromStream(&out.Streams[0].Parameters); ok {
		order.PutUint32(tag[xingPeak:], uint32(avutil.Rescale(int64(gain.TrackPeak), 1<<23, 100000, avutil.RoundNearest)))
		putGain(tag[xingTrackGain:], 1, gain.Track)
		putGain(tag[xingAlbumGain:], 2, gain.Album)
	}
	if f.padding > 0 {
		f.padding += decoderDelay
	}
	if f.delay > largestGap {
		out.Warn("Too many samples of initial padding.")
	}
	if f.padding > largestGap {
		out.Warn("Too many samples of trailing padding.")
	}
	gaps := min(f.delay, largestGap)<<12 | min(f.padding, largestGap)
	copy(tag[xingDelays:], []byte{byte(gaps >> 16), byte(gaps >> 8), byte(gaps)})
	order.PutUint32(tag[xingLength:], f.size)
	order.PutUint16(tag[xingAudioCheck:], uint16(f.audioCheck))
	var checked [checkedSize]byte // The bytes after a small frame are zero.
	copy(checked[:], f.data)
	order.PutUint16(tag[xingCheck:], uint16(crc.ANSI16Reflected.Update(0, checked[:])))
	return f.data
}

// putGain writes a gain.
//
// Parameters:
//   - dst: the position of the 16 bits.
//   - kind: 1 for the track and 2 for the album.
//   - gain: the gain in units of 1/100000 dB.
func putGain(dst []byte, kind uint16, gain int32) {
	if gain == replaygain.Unknown {
		return
	}
	value := kind << 13
	if gain < 0 {
		value |= 1 << 9
		gain = -gain
	}
	binary.BigEndian.PutUint16(dst, value|uint16(gain/10000)&0x1FF)
}
