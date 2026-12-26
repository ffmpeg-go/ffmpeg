// General DV muxer/demuxer
// Copyright (c) 2003 Roman Shaposhnik
//
// Many thanks to Dan Dennedy <dan@dennedy.org> for providing wealth
// of DV technical info.
//
// Raw DV format
// Copyright (c) 2002 Fabrice Bellard
//
// 50 Mbps (DVCPRO50) support
// Copyright (c) 2006 Daniel Maas <dmaas@maasdigital.com>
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

// Ported to Go from libavformat/dvenc.c in FFmpeg 9.1.

package dv

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/dv"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of more packs that the muxer writes.
const (
	packAudioControl = 0x51
	packAudioDate    = 0x52
	packAudioTime    = 0x53
	packVideoDate    = 0x62
	packVideoTime    = 0x63
	packNone         = 0xFF
)

const (
	mostWritten    = 2            // The largest number of audio streams.
	mostWaiting    = 100 * 192000 // The largest number of bytes of audio that can wait.
	bytesPerSample = 4            // For the two channels of a stream.
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "dv", LongName: "DV (Digital Video)", Extensions: []string{"dv"}},
		AudioCodec: "pcm_s16le", VideoCodec: videoCodec, OnlyUsualCodecs: true, New: newMuxer,
	})
}

// videoCodec is the codec of the frames.
const videoCodec = avcodec.ID("dvvideo")

// writtenAudio is an audio stream that the muxer writes.
type writtenAudio struct {
	*avformat.Stream
	rate    int    // The position of the sample rate in [sampleRates].
	waiting []byte // The samples that are not in the file.
}

// muxer writes DV frames. It puts the audio and the time into the frames of the video.
type muxer struct {
	out      *avformat.Output
	profile  *dv.Profile
	audio    []*writtenAudio
	frame    []byte // The frame that waits for its audio, or nil.
	frames   int    // The number of frames in the file.
	started  time.Time
	timecode *avutil.Timecode
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - _: the private options. There are none.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, started: time.Unix(0, 0).UTC()}
	var video *avformat.Stream
	for _, s := range out.Streams {
		switch s.Type {
		case avcodec.Video:
			if video != nil {
				return nil, errors.New("more than one video stream found, only one is accepted")
			}
			video = s
		case avcodec.Audio:
			if len(m.audio) == mostWritten {
				return nil, fmt.Errorf("more than %d audio streams found", mostWritten)
			}
			rate := slices.Index(sampleRates[:], s.SampleRate)
			if s.Layout.Channels != 2 || rate < 0 {
				return nil, fmt.Errorf("stream %d has %d channels and a sample rate of %d, but only 2 channels and 32000, 44100, and 48000 are supported",
					s.Index, s.Layout.Channels, s.SampleRate)
			}
			m.audio = append(m.audio, &writtenAudio{Stream: s, rate: rate})
		default:
			return nil, fmt.Errorf("invalid media type for stream %d, only audio and video are supported", s.Index)
		}
	}
	if video == nil {
		return nil, errors.New("missing video stream, must be present")
	}
	if m.profile = dv.FindProfile(video.Width, video.Height, video.PixelFormat, video.TimeBase); m.profile == nil {
		return nil, fmt.Errorf("could not find a valid video profile for size:%dx%d format:%s tb:%s",
			video.Width, video.Height, video.PixelFormat, video.TimeBase)
	}
	for _, a := range m.audio {
		if !m.isConstant() && a.rate != 0 {
			return nil, fmt.Errorf("invalid sample rate %d for audio stream #%d for this video profile, must be 48000", a.SampleRate, a.Index)
		}
	}
	if len(m.audio) == mostWritten && m.profile.Channels < mostWritten {
		return nil, errors.New("only 1 audio stream is allowed for this video profile")
	}
	if text, found := out.Metadata.Get("creation_time"); found {
		if date, err := avutil.ParseDate(text); err == nil {
			m.started = date.UTC().Truncate(time.Second)
		} else {
			out.Warn("Failed to parse creation_time " + text)
		}
	}
	return m, m.findTimecode()
}

// findTimecode finds the time of the first frame in the metadata.
func (m *muxer) findTimecode() (err error) {
	rate := avutil.Rational{Num: m.profile.Divisor, Den: 1}
	text, found := m.out.Metadata.Get("timecode")
	for _, s := range m.out.Streams {
		if !found {
			text, found = s.Metadata.Get("timecode")
		}
	}
	if found {
		if m.timecode, err = avutil.ParseTimecode(rate, text); err == nil {
			return nil
		}
		m.out.Warn(err.Error())
	}
	m.timecode, err = avutil.NewTimecode(rate, false)
	return err
}

// WriteHeader implements [avformat.Muxer]. The format has no header.
func (m *muxer) WriteHeader() error { return nil }

// isConstant tells if all frames have the same number of samples.
func (m *muxer) isConstant() bool {
	return m.profile.TimeBase == avutil.Rational{Num: 1, Den: 25} || m.profile.TimeBase == avutil.Rational{Num: 1, Den: 50}
}

// samples returns the number of samples of a stream in the present frame.
//
// Parameters:
//   - a: the stream.
func (m *muxer) samples(a *writtenAudio) int {
	if m.isConstant() {
		return [...]int{1920, 1764, 1280}[a.rate]
	}
	return m.profile.AudioSequence[m.frames%len(m.profile.AudioSequence)]
}

// decimal returns a number with 2 digits as binary-coded decimal.
//
// Parameters:
//   - v: the number.
func decimal(v int) byte { return byte(v/10%10<<4 | v%10) }

// writePack writes a pack with a date or a time.
//
// Parameters:
//   - to: the position for the pack.
//   - kind: the type of the pack.
func (m *muxer) writePack(to []byte, kind byte) {
	base := m.profile.TimeBase
	now := m.started.Add(time.Duration(m.frames*base.Num/base.Den) * time.Second)
	to[0] = kind
	fields := to[1:packSize]
	switch kind {
	case packTimecode:
		const flags = 1<<23 | 1<<15 | 1<<7 | 1<<6
		hours, minutes, seconds, frames := m.timecode.Digits(m.frames)
		code := avutil.NewBinaryTimecode(m.timecode.Rate, m.timecode.Drop, hours, minutes, seconds, frames)
		binary.BigEndian.PutUint32(fields, uint32(code)|flags)
	case packAudioDate, packVideoDate:
		fields[0] = 0xFF // The time zone is not known.
		fields[1] = 0xC0 | decimal(now.Day())
		fields[2] = decimal(int(now.Month()))
		fields[3] = decimal(now.Year() % 100)
	case packAudioTime, packVideoTime:
		fields[0] = 0xFF // The number of the frame is not known.
		fields[1] = 0x80 | decimal(now.Second())
		fields[2] = 0x80 | decimal(now.Minute())
		fields[3] = 0xC0 | decimal(now.Hour())
	case packAudioControl:
		fields[0] = 1<<4 | 3<<2 // The source is digital. The compression is not known.
		fields[1] = 0xCF        // An original recording that does not start or end here.
		if fields[2] = 0x80 | byte(m.profile.Divisor*4); m.profile.Format == avutil.PixelFormatYUV420P {
			fields[2] = 0x80 | 0x20
		}
		fields[3] = 0xFF
	default:
		copy(fields, "\xFF\xFF\xFF\xFF")
	}
}

// writeFormat writes the pack with the format of the audio.
//
// Parameters:
//   - to: the position for the pack.
//   - a: the stream.
//   - second: the segment contains the second channel.
func (m *muxer) writeFormat(to []byte, a *writtenAudio, second bool) {
	const (
		locked   = 1 << 7 // The clock of the audio is the clock of the video.
		reserved = 1 << 6
		oneText  = 1 << 6
		plain    = 1 << 7 // There is no emphasis.
	)
	to[0] = packAudio
	to[1] = byte(locked | reserved | (m.samples(a) - m.profile.AudioSamples[a.rate]))
	if to[2] = 0; second {
		to[2] = 1
	}
	to[3] = 1<<7 | oneText
	if m.profile.Second {
		to[3] |= 1 << 5
	}
	const high = 0x10 // The type is for high definition.
	if m.profile.Type&high != 0 {
		to[3] |= 3
	} else if m.profile.Type != 0 {
		to[3] |= 2
	}
	to[4] = byte(plain | a.rate<<3)
}

// writeAudio puts the samples of a stream into the frame.
//
// Parameters:
//   - number: the number of the audio stream.
func (m *muxer) writeAudio(number int) {
	a, p := m.audio[number], m.profile
	samples := a.waiting[:m.samples(a)*bytesPerSample]
	channel := m.frame[number*p.Segments*segmentSize:]
	for segment := range p.Segments {
		data := channel[segment*segmentSize:]
		for sequence := range 9 {
			block := data[(6+16*sequence)*blockSize:][:blockSize]
			// The position of the 4 packs is different in the odd segments.
			kind := byte(packNone)
			first := 3 - segment%2*3
			if sequence >= first && sequence < first+4 {
				kind = byte(packAudio + sequence - first)
			}
			if kind == packAudio {
				m.writeFormat(block[3:], a, segment >= p.Segments/2)
			} else {
				m.writePack(block[3:], kind)
			}
			at := 2 * int(p.AudioShuffle[segment][sequence])
			for d := 8; d < blockSize && at < len(samples); d += 2 {
				block[d], block[d+1] = samples[at+1], samples[at]
				at += 2 * p.AudioStride
			}
		}
	}
	a.waiting = a.waiting[len(samples):]
}

// writeTimes puts the timecode and the date into the frame.
func (m *muxer) writeTimes() {
	const (
		firstCode  = 1 // The first block with timecodes.
		firstVideo = 3 // The first block with the properties of the video.
		firstAudio = 6
	)
	for number := range len(m.frame) / segmentSize {
		segment := m.frame[number*segmentSize:]
		for block := firstCode; block < firstVideo; block++ {
			packs := segment[block*blockSize+6:]
			for i := range 6 {
				m.writePack(packs[8*i:], packTimecode)
			}
			if number%m.profile.Segments > 5 {
				for _, i := range []int{1, 4} {
					m.writePack(packs[8*i:], packVideoDate)
					m.writePack(packs[8*(i+1):], packVideoTime)
				}
			}
		}
		for block := firstVideo; block < firstAudio; block++ {
			packs := segment[block*blockSize+3:]
			for _, i := range []int{2, 11} {
				m.writePack(packs[packSize*i:], packVideoDate)
				m.writePack(packs[packSize*(i+1):], packVideoTime)
			}
		}
	}
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if m.out.Streams[p.Stream].Type == avcodec.Video {
		if m.frame != nil {
			return fmt.Errorf("can't process DV frame #%d. Insufficient audio data or severe sync problem", m.frames)
		}
		if len(p.Data) != m.profile.FrameSize {
			return fmt.Errorf("unexpected frame size, %d != %d", len(p.Data), m.profile.FrameSize)
		}
		m.frame = slices.Clone(p.Data)
	} else {
		a := m.audio[slices.IndexFunc(m.audio, func(a *writtenAudio) bool { return a.Index == p.Stream })]
		if len(a.waiting)+len(p.Data) > mostWaiting {
			return fmt.Errorf("can't process DV frame #%d. Insufficient video data or severe sync problem", m.frames)
		}
		a.waiting = append(a.waiting, p.Data...)
	}
	return m.writeFrame()
}

// writeFrame writes the frame if there are sufficient samples for it.
func (m *muxer) writeFrame() error {
	if m.frame == nil {
		return nil
	}
	for _, a := range m.audio {
		if len(a.waiting) < m.samples(a)*bytesPerSample {
			return nil
		}
	}
	m.writeTimes()
	for i := range m.audio {
		m.writeAudio(i)
	}
	m.out.Writer.Write(m.frame)
	m.frame = nil
	m.frames++
	return m.out.Writer.Err()
}

// WriteTrailer implements [avformat.Muxer]. A frame without sufficient audio is not in the file.
func (m *muxer) WriteTrailer() error { return nil }
