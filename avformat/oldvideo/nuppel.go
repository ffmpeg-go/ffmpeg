// The videos of NuppelVideo and MythTV
// Copyright (c) 2006 Reimar Doeffinger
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

// Ported to Go from libavformat/nuv.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "nuv", LongName: "NuppelVideo"}, GenericIndex: true,
	}, isMark("NuppelVideo\x00", mythMark), openNuppel)
}

const (
	mythMark     = "MythTVVideo\x00"
	nuppelHeader = 12 // The size of the header of a frame.

	// These are the types of the frames.
	nuppelVideo     = 'V'
	nuppelExtradata = 'D'
	nuppelAudio     = 'A'
	nuppelSeek      = 'R' // The start of a group of pictures. It has no data.
	nuppelMyth      = 'X' // The codecs of a file of MythTV.
)

// nuppelAudioTags contains the audio codecs that are not in the usual list.
var nuppelAudioTags = avformat.ParseTags(`
pcm_s16le: RAWA
mp3: LAME
`)

// nuppel reads NuppelVideo files. A stream is nil if the file does not have it.
type nuppel struct {
	*file
	video, audio *avformat.Stream
	keepsHeaders bool // The decoder must get the headers of the frames.
}

// size reads the size of a frame.
func (n *nuppel) size() int64 { return int64(n.Uint32(little) & 0xFFFFFF) }

func openNuppel(f *file) error {
	n := &nuppel{file: f}
	f.read, f.time = n.readPacket, n.readTime
	mark, err := f.exact(int64(len(mythMark)))
	if err != nil {
		return err
	}
	f.Skip(8)
	width, height := f.int32(), f.int32()
	f.Skip(12)
	aspect, rate := math.Float64frombits(f.Uint64(little)), math.Float64frombits(f.Uint64(little))
	if aspect > 0.9999 && aspect < 1.0001 {
		aspect = 4.0 / 3.0
	}
	if rate < 0 {
		f.in.Warn(fmt.Sprintf("Invalid frame rate %f, setting to 0.", rate))
		rate = 0
	}
	pictures, sounds := f.int32(), f.int32() // A negative number is not known.
	f.Skip(8)
	if pictures != 0 {
		if err := avutil.CheckImageSize(width, height); err != nil {
			return err
		}
		n.video = f.addVideo("nuv", width, height, 1, 1000)
		n.video.BitsPerCodedSample, n.video.WrapBits = 10, 32
		n.video.Aspect = avutil.FromFloat(aspect*float64(height)/float64(width), 10000)
		n.video.AverageRate = avutil.FromFloat(rate, 60000)
		n.video.BaseRate = n.video.AverageRate
	}
	if sounds != 0 {
		n.audio = f.addAudio(pcm16, 44100, 2, 16)
		n.audio.SetTimeBase(32, 1, 1000)
		setBitRate(n.audio)
	}
	if err := n.readCodecs(string(mark) == mythMark); err != nil {
		return err
	}
	n.keepsHeaders = n.video != nil && n.video.ID == "nuv"
	return nil
}

// readCodecs reads the frames before the first picture. They have the tables of the decoder and the codecs.
//
// Parameters:
//   - isMyth: the file is from MythTV, thus it has a frame with the codecs.
func (n *nuppel) readCodecs(isMyth bool) (err error) {
	const mythSize = 512
	if n.video == nil && !isMyth {
		return nil
	}
	for !n.EOF() {
		size := int64(11)
		switch kind := n.Byte(); kind {
		case nuppelSeek:
		case nuppelExtradata:
			part := n.Byte()
			n.Skip(6)
			if size = n.size(); n.video == nil || part != 'R' {
				break
			}
			if n.video.Extradata, err = n.exact(size); err != nil || !isMyth {
				return err
			}
			size = 0
		default:
			n.Skip(7)
			if size = n.size(); kind == nuppelMyth && size == mythSize {
				return n.readMyth(mythSize)
			}
		}
		n.Skip(size)
	}
	return nil
}

// readMyth reads the codecs of a file of MythTV.
//
// Parameters:
//   - size: the size of the frame.
func (n *nuppel) readMyth(size int64) error {
	const used = 24
	n.Uint32(little) // The version.
	video, audio := n.Uint32(little), n.Uint32(little)
	rate, bits, channels := n.int32(), n.int32(), n.int32()
	if v := n.video; v != nil {
		v.Tag, v.ID = video, avformat.CodecFor(riff.VideoTags, video)
		if video == avformat.MakeTag("RJPG") {
			v.ID = "nuv"
		}
	}
	if a := n.audio; a != nil {
		if rate <= 0 || channels <= 0 {
			return fmt.Errorf("the audio has %d Hz and %d channels: %w", rate, channels, avutil.ErrInvalidData)
		}
		a.Tag, a.SampleRate, a.BitsPerCodedSample = audio, rate, bits
		a.Layout, a.Parsing = avutil.ChannelLayout{Channels: channels}, avformat.ParseFull
		a.ID = riff.WaveCodec(audio, bits)
		if a.ID == avcodec.None {
			if a.ID = avformat.CodecFor(nuppelAudioTags, audio); a.ID == pcm16 {
				a.ID = riff.WaveCodec(riff.TagPCM, bits)
			}
		}
	}
	return n.Skip(size - used)
}

func (n *nuppel) readPacket(p *avcodec.Packet) error {
	for !n.EOF() {
		position := n.Tell()
		header, err := n.exact(nuppelHeader)
		if err != nil {
			return err
		}
		kind, size := header[0], int(little.Uint32(header[8:])&0xFFFFFF)
		switch {
		case kind == nuppelSeek:
			continue
		case n.video != nil && (kind == nuppelVideo || kind == nuppelExtradata && n.keepsHeaders):
			var before []byte
			if n.keepsHeaders {
				before = header
			}
			if err := n.appended(p, before, size); err != nil {
				return err
			}
			p.Stream, p.Key = n.video.Index, header[2] == 0
		case n.audio != nil && kind == nuppelAudio:
			if err := n.ReadPacket(p, size); err != nil {
				return err
			}
			p.Stream, p.Key = n.audio.Index, true
		default:
			n.Skip(int64(size))
			continue
		}
		p.Position, p.PTS = position, int64(little.Uint32(header[4:]))
		return nil
	}
	return fmt.Errorf("the file has no more frames: %w", avutil.ErrInvalidData)
}

// resync finds the next mark for a group of pictures.
//
// Parameters:
//   - limit: the search stops at this position.
func (n *nuppel) resync(limit int64) bool {
	const start, more = "RTjj", "jjjj"
	tag := "\x00\x00\x00\x00"
	for !n.EOF() && n.Tell() < limit {
		if tag = tag[1:] + string([]byte{n.Byte()}); tag != start {
			continue
		}
		if tag = n.Tag(); tag != more {
			continue
		}
		if tag = n.Tag(); tag == more {
			return true
		}
	}
	return false
}

// readTime finds the first frame of a stream after a position. The function has the parameters of [avformat.TimeReader].
func (n *nuppel) readTime(s *avformat.Stream, position, limit int64) (at, time int64) {
	if n.SeekTo(position) != nil || !n.resync(limit) {
		return position, avutil.NoTimestamp
	}
	for !n.EOF() && n.Tell() < limit {
		header := make([]byte, nuppelHeader)
		if n.Read(header) < nuppelHeader {
			break
		}
		kind, size := header[0], int(little.Uint32(header[8:])&0xFFFFFF)
		if kind == nuppelSeek {
			continue
		}
		isAudio := kind == nuppelAudio
		if isAudio && s == n.audio || kind == nuppelVideo && s == n.video {
			at, time = n.Tell()-nuppelHeader, int64(little.Uint32(header[4:]))
			s.AddEntry(avformat.IndexEntry{Position: at, Time: time, Size: size + nuppelHeader, Key: isAudio || header[2] == 0})
			return at, time
		}
		n.Skip(int64(size))
	}
	return position, avutil.NoTimestamp
}
