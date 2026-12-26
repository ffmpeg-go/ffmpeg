// Codecs of FLV files
// Copyright (c) 2003 The FFmpeg Project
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

// Ported to Go from libavformat/flvdec.c and libavformat/flv.h in FFmpeg 9.1.

package flv

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the parts of the first byte of an audio tag.
const (
	audioStereo    = 0x01
	audio16Bits    = 0x02
	audioRateMask  = 0x0C
	rate11025      = 0x04
	rate22050      = 0x08
	rate44100      = 0x0C
	audioCodecMask = 0xF0
	audioEnhanced  = 0x90 // The tag has the header of enhanced RTMP.
)

// videoCodecMask is the part of the first byte of a video tag with the codec or the packet type.
const videoCodecMask = 0x0F

// videoEnhanced shows in the first byte of a video tag that the tag has the header of enhanced RTMP.
const videoEnhanced = 0x80

// These channels have a different number in the file and in the masks of the port.
const (
	equalChannels = 18 // The channels before this one have the same number.
	lowFrequency2 = 35 // The number in the masks of the channel 18 in the file. Five more channels follow it.
)

// audioCodec is an entry in the table of the audio codecs.
type audioCodec struct {
	id   avcodec.ID
	rate int // The sample rate, or zero if the tag gives it.
}

// audioCodecs gives the codec for the value in the first byte of an audio tag. The entries for PCM are the codec for 16 bits.
var audioCodecs = map[byte]audioCodec{
	0x00: {avcodec.PCMS16LE, 0},
	0x10: {"adpcm_swf", 0},
	0x20: {avcodec.MP3, 0},
	0x30: {avcodec.PCMS16LE, 0},
	0x40: {"nellymoser", 16000},
	0x50: {"nellymoser", 8000},
	0x60: {"nellymoser", 0},
	0x70: {avcodec.PCMAlaw, 8000},
	0x80: {avcodec.PCMMulaw, 8000},
	0xA0: {avcodec.AAC, 0},
	0xB0: {avcodec.Speex, 16000},
}

// enhancedAudio gives the codec for the code in a tag of enhanced RTMP.
var enhancedAudio = map[uint32]audioCodec{
	code("mp4a"): {avcodec.AAC, 0},
	code("Opus"): {avcodec.Opus, 48000},
	code(".mp3"): {avcodec.MP3, 0},
	code("fLaC"): {avcodec.FLAC, 0},
	code("ac-3"): {avcodec.AC3, 0},
	code("ec-3"): {avcodec.EAC3, 0},
}

// videoCodec is an entry in the table of the video codecs.
type videoCodec struct {
	id     avcodec.ID
	parsed bool // The parser finds more properties in the headers of the frames.
}

// These are the codes of video codecs that need special operations.
const (
	videoH263Plus = 8
	videoMPEG4    = 9
	videoVP6      = 4
	videoVP6A     = 5
)

// videoCodecs gives the codec for the value in the first byte of a video tag, or for the code of enhanced RTMP.
var videoCodecs = map[uint32]videoCodec{
	2:             {"flv1", false},
	3:             {"flashsv", false},
	videoVP6:      {"vp6f", false},
	videoVP6A:     {"vp6a", false},
	6:             {"flashsv2", false},
	7:             {avcodec.H264, true},
	videoH263Plus: {avcodec.H263, false},
	videoMPEG4:    {avcodec.MPEG4, false},
	12:            {avcodec.HEVC, true}, // This is not in the standard, but some programs use it.
	code("avc1"):  {avcodec.H264, true},
	code("hvc1"):  {avcodec.HEVC, true},
	code("vvc1"):  {avcodec.VVC, true},
	code("av01"):  {avcodec.AV1, true},
	code("vp09"):  {avcodec.VP9, true},
}

// code returns the number for the 4 letters of a codec.
//
// Parameters:
//   - letters: the letters.
func code(letters string) uint32 { return binary.BigEndian.Uint32([]byte(letters)) }

// codedBits returns the number of bits for each sample.
//
// Parameters:
//   - flags: the first byte of the audio tag.
func codedBits(flags byte) int {
	if flags&audio16Bits != 0 {
		return 16
	}
	return 8
}

// findAudioCodec returns the codec for the first byte of an audio tag.
//
// Parameters:
//   - flags: the first byte.
//   - bits: the number of bits for each sample.
func findAudioCodec(flags byte, bits int) (audioCodec, bool) {
	c, found := audioCodecs[flags&audioCodecMask]
	if c.id == avcodec.PCMS16LE && bits == 8 {
		c.id = avcodec.PCMU8
	}
	return c, found
}

// sameAudioCodec tells if an audio tag can belong to a stream.
//
// Parameters:
//   - p: the format of the stream.
//   - flags: the first byte of the tag.
//   - fourCC: the code in a tag of enhanced RTMP, or zero.
func sameAudioCodec(p *avcodec.Parameters, flags byte, fourCC uint32) bool {
	if fourCC != 0 {
		return enhancedAudio[fourCC].id == p.ID
	}
	bits := codedBits(flags)
	if p.ID == avcodec.None && p.Tag == 0 {
		return true
	}
	if p.BitsPerCodedSample != bits {
		return false
	}
	c, found := findAudioCodec(flags, bits)
	if !found {
		return p.Tag == uint32(flags>>4)
	}
	return c.id == p.ID && (c.id != avcodec.PCMAlaw && c.id != avcodec.PCMMulaw || p.SampleRate == c.rate)
}

// sameVideoCodec tells if a video tag can belong to a stream.
//
// Parameters:
//   - p: the format of the stream.
//   - fourCC: the codec in the tag.
func sameVideoCodec(p *avcodec.Parameters, fourCC uint32) bool {
	if p.ID == avcodec.None && p.Tag == 0 {
		return true
	}
	c, found := videoCodecs[fourCC]
	if !found || fourCC == videoH263Plus || fourCC == videoMPEG4 {
		return p.Tag == fourCC // FFmpeg starts a new stream for each packet of these two codecs.
	}
	return c.id == p.ID
}

// changedCodec returns an error if the codec of a stream changed after the first packet.
//
// Parameters:
//   - s: the stream.
//   - before: the codec before the change.
func changedCodec(s *avformat.Stream, before avcodec.ID) error {
	if s.ID != before && !s.IsChanged() {
		return fmt.Errorf("flv: changing the codec id midstream: %w", avutil.ErrUnsupported)
	}
	return nil
}

// setAudioCodec sets the codec of an audio stream.
//
// Parameters:
//   - s: the stream.
//   - p: the format that the function changes. It can be different from the format of the stream.
//   - flags: the first byte of the tag.
//   - fourCC: the code in a tag of enhanced RTMP, or zero.
func (d *demuxer) setAudioCodec(s *avformat.Stream, p *avcodec.Parameters, flags byte, fourCC uint32) error {
	before := s.ID
	c, found := findAudioCodec(flags, p.BitsPerCodedSample)
	number := uint32(flags >> 4)
	if fourCC != 0 {
		c, found = enhancedAudio[fourCC]
		number = uint32(int32(fourCC) >> 4)
	}
	if !found {
		d.in.Warn(fmt.Sprintf("Audio codec (%x) is not implemented", number))
		p.Tag = number
		return changedCodec(s, before)
	}
	p.ID = c.id
	if c.rate != 0 {
		p.SampleRate = c.rate
	}
	if c.id == avcodec.MP3 && fourCC == 0 {
		s.Parsing = avformat.ParseFull
	}
	return changedCodec(s, before)
}

// setVideoCodec sets the codec of a video stream.
//
// Parameters:
//   - s: the stream.
//   - fourCC: the codec in the tag.
//   - next: reads the next byte of the tag. It is nil if the codec comes from the metadata.
func setVideoCodec(s *avformat.Stream, fourCC uint32, next func() byte) error {
	before := s.ID
	c, found := videoCodecs[fourCC]
	if !found {
		s.Tag = fourCC
		return changedCodec(s, before)
	}
	s.ID = c.id
	if c.parsed {
		s.Parsing = avformat.ParseHeaders
	}
	if next != nil && (fourCC == videoVP6 || fourCC == videoVP6A) {
		// The first byte tells how many rows and columns of the picture are not visible.
		s.Extradata = []byte{next()}
	}
	return changedCodec(s, before)
}

// setAudio sets the format of an audio stream from the header of a tag.
//
// Parameters:
//   - s: the stream.
//   - t: the tag.
//
// The first result is true if the tag has only the positions of the channels.
func (d *demuxer) setAudio(s *avformat.Stream, t *tag) (configured bool, err error) {
	if t.enhanced {
		if s.ID == avcodec.None {
			if err := d.setAudioCodec(s, &s.Parameters, t.flags, t.codec); err != nil {
				return false, err
			}
		}
		if t.packet != packetAudioChannels {
			return false, nil
		}
		return true, d.readChannels(s, t)
	}

	t.audio = audioFormat{rate: 44100 << (t.flags & audioRateMask >> 2) >> 3, channels: 1 + int(t.flags&audioStereo)}
	bits := codedBits(t.flags)
	if s.Layout.Channels <= 0 || s.SampleRate == 0 || s.BitsPerCodedSample == 0 {
		s.Layout, s.SampleRate, s.BitsPerCodedSample = avutil.DefaultLayout(t.audio.channels), t.audio.rate, bits
	}
	if s.ID == avcodec.None {
		if err := d.setAudioCodec(s, &s.Parameters, t.flags, 0); err != nil {
			return false, err
		}
		t.audio = audioFormat{s.SampleRate, s.Layout.Channels}
		d.lastAudio = t.audio
		return false, nil
	}
	p := avcodec.Parameters{SampleRate: t.audio.rate, BitsPerCodedSample: bits}
	err = d.setAudioCodec(s, &p, t.flags, 0)
	t.audio.rate = p.SampleRate
	return false, err
}

// readChannels reads the positions of the channels.
//
// Parameters:
//   - s: the stream.
//   - t: the tag.
func (d *demuxer) readChannels(s *avformat.Stream, t *tag) error {
	r := d.in.Reader
	order, count := r.Byte(), int(r.Byte())
	t.size -= 2
	switch order {
	case channelOrderCustom:
		if count == 0 {
			t.unchecked = true
			return errTag
		}
		channels := make([]avutil.Channel, count)
		for i := range channels {
			switch id := avutil.Channel(r.Byte()); {
			case id < equalChannels:
				channels[i] = id
			case id <= 23:
				channels[i] = id - equalChannels + lowFrequency2
			case id == 0xFE:
				channels[i] = avutil.ChannelUnused
			default:
				channels[i] = avutil.ChannelUnknown
			}
		}
		t.size -= count
		s.Layout = avutil.OrderedLayout(channels)
	case channelOrderNative:
		mask := uint64(r.Big32())
		t.size -= 4
		if mask = mask&0x3FFFF | mask&0xFC0000<<(lowFrequency2-equalChannels); mask == 0 {
			t.unchecked = true
			return errTag
		}
		s.Layout = avutil.LayoutFromMask(mask)
	default:
		s.Layout = avutil.DefaultLayout(count)
	}
	return nil
}
