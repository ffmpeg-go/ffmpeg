// Muxer for AMV files
// Copyright (C) 2020 Zane van Iperen (zane@zanevaniperen.com)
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

// Ported to Go from libavformat/amvenc.c in FFmpeg 9.1.

package avi

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	amvAudio = avcodec.ID("adpcm_ima_amv")

	// These are the numbers of the streams. The players know only this order.
	amvVideoStream = 0
	amvAudioStream = 1

	amvShortestFrame = 15873 // The shortest permitted duration of a picture in microseconds. This is 63 pictures in one second.
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "amv", LongName: "AMV", Extensions: []string{"amv"}},
		AudioCodec: amvAudio, VideoCodec: avcodec.AMV, OneStreamPerType: true, OnlyUsualCodecs: true, New: newAMV,
	})
}

// amvMuxer writes files for small media players. The format is similar to AVI, but it has no index, and some sizes and fields in the
// header must be zero. The players stop if two pictures, or two parts of the audio, are not separated. Thus the muxer repeats a picture
// or adds silence between them.
type amvMuxer struct {
	out              *avformat.Output
	frameDuration    int64 // In microseconds.
	samples          int   // The number of samples for one picture.
	blockSize        int   // The usual size of an audio packet.
	durationField    int64 // The position of the duration in the header.
	last             int   // The stream of the last packet, or -1.
	silence, picture avcodec.Packet
	streamDurations  [2]int64
}

// newAMV examines the streams.
//
// Parameters:
//   - out: the output.
//   - options: the private options. There are none.
func newAMV(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	if len(out.Streams) != 2 {
		return nil, errors.New("AMV files only support 2 streams")
	}
	video, audio := out.Streams[amvVideoStream], out.Streams[amvAudioStream]
	if video.ID != avcodec.AMV {
		return nil, fmt.Errorf("the first AMV stream must be %s", avcodec.AMV)
	}
	if !out.Writer.Seekable() {
		return nil, errors.New("stream not seekable, unable to write output file")
	}
	m := &amvMuxer{out: out, last: -1, frameDuration: avutil.RescaleTime(1, video.TimeBase, avutil.Microseconds)}
	m.samples = int(avutil.Rescale(int64(audio.SampleRate), m.frameDuration, 1000000, avutil.RoundNearest))
	m.blockSize = 8 + (m.samples+1)/2
	if m.frameDuration < amvShortestFrame {
		return nil, errors.New("refusing to mux >63fps video")
	}
	if err := m.checkAudio(audio); err != nil {
		return nil, err
	}
	m.silence = avcodec.Packet{Stream: amvAudioStream, Data: make([]byte, m.blockSize)}
	binary.LittleEndian.PutUint32(m.silence.Data[4:], uint32(m.samples))
	m.picture = avcodec.Packet{Stream: amvVideoStream, Duration: 1}
	return m, nil
}

// checkAudio examines if each audio packet has the duration of one picture.
//
// Parameters:
//   - s: the audio stream.
func (m *amvMuxer) checkAudio(s *avformat.Stream) error {
	switch {
	case s.FrameSize == 0: // The packets are from a file, not from an encoder.
		if avutil.RescaleTime(1, s.TimeBase, avutil.Microseconds) != m.frameDuration {
			return errors.New("cannot remux streams with a different time base")
		}
	case s.FrameSize != m.samples:
		return fmt.Errorf("invalid audio frame size: got %d, wanted %d. Try -block_size %d", s.FrameSize, m.samples, m.samples)
	case s.BlockAlign != m.blockSize:
		return fmt.Errorf("invalid audio block align: got %d, wanted %d. Try -block_size %d", s.BlockAlign, m.blockSize, m.samples)
	case s.SampleRate%m.samples != 0:
		return errors.New("audio sample rate not a multiple of the frame size. Change the video frame rate. Suggested rates: 10,14,15,18,21,25,30")
	}
	return nil
}

// startChunk writes the header of a chunk.
//
// Parameters:
//   - tag: the type of the chunk.
//   - size: the size of the contents. It is zero for a list, because some players do not accept the correct size.
//   - contents: the type of a list, or an empty text.
func (m *amvMuxer) startChunk(tag string, size int, contents string) {
	m.out.Writer.WriteString(tag)
	m.out.Writer.Uint32(uint32(size))
	m.out.Writer.WriteString(contents)
}

// WriteHeader implements [avformat.Muxer].
func (m *amvMuxer) WriteHeader() error {
	const headerSize, videoHeaderSize, videoFormatSize, audioHeaderSize, audioFormatSize = 56, 56, 36, 48, 20
	w := m.out.Writer
	video, audio := m.out.Streams[amvVideoStream], m.out.Streams[amvAudioStream]
	m.startChunk("RIFF", 0, "AMV ")
	m.startChunk("LIST", 0, "hdrl")
	m.startChunk("amvh", headerSize, "")
	w.Uint32(uint32(m.frameDuration))
	w.Zeros(28)
	w.Uint32(uint32(video.Width))
	w.Uint32(uint32(video.Height))
	w.Uint32(uint32(video.TimeBase.Den))
	w.Uint32(uint32(video.TimeBase.Num))
	w.Uint32(0)
	m.durationField = w.Tell()
	w.Uint32(0)

	m.startChunk("LIST", 0, "strl")
	m.startChunk("strh", videoHeaderSize, "")
	w.Zeros(videoHeaderSize)
	m.startChunk("strf", videoFormatSize, "")
	w.Zeros(videoFormatSize)

	// The description of the audio is the one for PCM.
	const sampleSize = 2
	m.startChunk("LIST", 0, "strl")
	m.startChunk("strh", audioHeaderSize, "")
	w.Zeros(audioHeaderSize)
	m.startChunk("strf", audioFormatSize, "")
	w.Uint16(1)
	w.Uint16(uint16(audio.Layout.Channels))
	w.Uint32(uint32(audio.SampleRate))
	w.Uint32(uint32(audio.SampleRate * audio.Layout.Channels * sampleSize))
	w.Uint16(sampleSize)
	w.Uint16(8 * sampleSize)
	w.Uint32(0)

	m.startChunk("LIST", 0, "movi")
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *amvMuxer) WritePacket(p *avcodec.Packet) error {
	if p.Stream == m.last {
		if p.Stream == amvVideoStream {
			m.write(&m.silence)
		} else {
			m.write(&m.picture)
		}
	}
	m.write(p)
	if p.Stream == amvVideoStream {
		m.picture.Data = append(m.picture.Data[:0], p.Data...)
		m.picture.Duration = p.Duration
	}
	return nil
}

// write writes one packet.
//
// Parameters:
//   - p: the packet.
func (m *amvMuxer) write(p *avcodec.Packet) {
	tag := "00dc"
	if p.Stream == amvAudioStream {
		tag = "01wb"
		if len(p.Data) != m.blockSize {
			m.out.Warn(fmt.Sprintf("Invalid audio packet size (%d != %d)", len(p.Data), m.blockSize))
		}
	}
	m.startChunk(tag, len(p.Data), "")
	m.out.Writer.Write(p.Data)
	m.streamDurations[p.Stream] += p.Duration
	m.last = p.Stream
}

// WriteTrailer implements [avformat.Muxer]. It also writes the duration into the header.
func (m *amvMuxer) WriteTrailer() error {
	if m.last == amvVideoStream {
		m.write(&m.silence)
	}
	w := m.out.Writer
	w.Zeros(int(w.Tell() & 1))
	w.WriteString("AMV_END_")
	longest := int64(0)
	for i, s := range m.out.Streams {
		longest = max(longest, avutil.RescaleTime(m.streamDurations[i], s.TimeBase, avutil.Microseconds))
	}
	seconds := longest / 1000000
	w.SeekTo(m.durationField)
	w.Byte(byte(seconds % 60))
	w.Byte(byte(seconds / 60 % 60))
	w.Uint16(uint16(seconds / 3600))
	return nil
}
