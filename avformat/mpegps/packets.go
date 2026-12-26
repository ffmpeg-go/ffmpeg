// The codecs and the packets of MPEG program streams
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

// Ported to Go from libavformat/mpeg.c in FFmpeg 9.1.

package mpegps

import (
	"bytes"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// typeALaw and typeMuLaw are the types for the sound of cameras in the program map.
const (
	typeALaw  = 0x90
	typeMuLaw = 0x91
)

// mapped gives the codec for each type in the program map.
var mapped = map[byte]avcodec.Parameters{
	0x01:     {Type: avcodec.Video, ID: avcodec.MPEG2Video}, // The parser finds out if it is MPEG-1 video.
	0x02:     {Type: avcodec.Video, ID: avcodec.MPEG2Video},
	0x03:     {Type: avcodec.Audio, ID: avcodec.MP3},
	0x04:     {Type: avcodec.Audio, ID: avcodec.MP3},
	0x0F:     {Type: avcodec.Audio, ID: avcodec.AAC},
	0x10:     {Type: avcodec.Video, ID: avcodec.MPEG4},
	0x1B:     {Type: avcodec.Video, ID: avcodec.H264},
	0x24:     {Type: avcodec.Video, ID: avcodec.HEVC},
	0x33:     {Type: avcodec.Video, ID: avcodec.VVC},
	0x81:     {Type: avcodec.Audio, ID: avcodec.AC3},
	typeALaw: {Type: avcodec.Audio, ID: "pcm_alaw", Layout: avutil.Mono, SampleRate: 8000},
}

// codecRange gives the codec for the codes from first to last.
type codecRange struct {
	first, last int
	kind        avcodec.MediaType
	id          avcodec.ID
}

// codecs lists the codecs that the code of a stream shows. The codes of DVD sound are the first byte in the packets.
var codecs = []codecRange{
	{0x20, 0x3F, avcodec.Subtitle, "dvd_subtitle"},
	{0x49, 0x49, avcodec.Subtitle, "ivtv_vbi"},
	{0x69, 0x69, avcodec.Subtitle, "ivtv_vbi"},
	{0x80, 0x87, avcodec.Audio, avcodec.AC3},
	{0x88, 0x8F, avcodec.Audio, avcodec.DTS},
	{0x98, 0x9F, avcodec.Audio, avcodec.DTS},
	{0xB0, 0xBF, avcodec.Audio, avcodec.TrueHD},
	{0xC0, 0xCF, avcodec.Audio, avcodec.AC3}, // This can also be E-AC-3.
	{startCodes | startPrivate2, startCodes | startPrivate2, avcodec.Data, "dvd_nav_packet"},
	{0xFD55, 0xFD5F, avcodec.Video, avcodec.VC1},
}

// These are the sizes of the headers before the data of lossless sound.
const (
	headerDVD = 3
	headerMLP = headerDVD + 6
)

// losslessCodec finds the codec of the codes from 0xA0 to 0xAF.
//
// Parameters:
//   - code: the code.
//   - start: the first 6 bytes after the code.
func losslessCodec(code int, start []byte) avcodec.ID {
	const dynamicRange = 0x80 // Only sound on video DVDs has this byte at the end of the header.
	switch {
	case start[5] == dynamicRange:
		return "pcm_dvd"
	case code == 0xA0:
		return "pcm_dvda"
	default:
		return "mlp"
	}
}

// isLossless tells if a code is for PCM or MLP sound.
//
// Parameters:
//   - code: the code.
func isLossless(code int) bool { return code >= 0xA0 && code <= 0xAF }

// findCodec finds the codec of a new stream.
//
// Parameters:
//   - h: the header of its first packet.
//   - lossless: the codec from [losslessCodec], or an empty text.
//
// The second result is the score for [avformat.Stream.ProbeCodec], or zero if the codec is certain. The third result is false
// if the stream is not known.
func (d *demuxer) findCodec(h header, lossless avcodec.ID) (c avcodec.Parameters, score int, found bool) {
	kind := d.types[h.code&0xFF]
	if c, found := mapped[kind]; found {
		return c, 0, true
	}
	if d.camera && kind == typeMuLaw {
		c = mapped[typeALaw]
		c.ID = "pcm_mulaw"
		return c, 0, true
	}
	switch {
	case h.code>>8 == 1 && isVideo(byte(h.code)):
		b := d.r.Peek(8)
		if len(b) == 8 && bytes.HasPrefix(b, []byte("\x00\x00\x01\xB0")) && (b[6] != 0 || b[7] != 1) {
			return avcodec.Parameters{Type: avcodec.Video, ID: "cavs"}, 0, true
		}
		return avcodec.Parameters{Type: avcodec.Video}, 1, len(b) == 8
	case h.code>>8 == 1 && isAudio(byte(h.code)):
		const (
			probeCamera = 25
			probeWeak   = 50
		)
		switch {
		case d.disc == discSofdec:
			return avcodec.Parameters{Type: avcodec.Audio, ID: "adpcm_adx"}, probeWeak, true
		case d.camera && h.code == startCodes|startAudio && h.size > 80:
			return mapped[typeALaw], probeWeak, true
		case d.camera:
			score = probeCamera
		}
		return avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.MP2}, score, true
	case isLossless(h.code):
		if lossless == "" {
			lossless = "mlp"
		}
		return avcodec.Parameters{Type: avcodec.Audio, ID: lossless}, 0, true
	}
	for _, r := range codecs {
		if h.code >= r.first && h.code <= r.last {
			return avcodec.Parameters{Type: r.kind, ID: r.id}, 0, true
		}
	}
	return c, 0, false
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	for {
		h, err := d.readHeader()
		if err != nil {
			return err
		}
		s, err := d.readStart(&h)
		if err != nil {
			return err
		}
		if s == nil || s.Discard >= avcodec.DiscardAll {
			d.r.Skip(int64(h.size))
			continue
		}
		if isLossless(h.code) {
			size := map[avcodec.ID]int{"mlp": headerMLP, "pcm_dvd": headerDVD}[s.ID]
			if h.size <= size {
				d.r.Skip(int64(h.size))
				continue
			}
			d.r.Skip(int64(size))
			h.size -= size
		}
		if err := d.r.ReadPacket(p, h.size); err != nil {
			return err
		}
		p.Stream, p.PTS, p.DTS, p.Position = s.Index, h.pts, h.dts, h.position
		return nil
	}
}

// readStart reads the additional headers of DVD sound, and finds the stream of a packet. The result is nil if the packet is not
// useful.
//
// Parameters:
//   - h: the header of the packet. The function changes the size.
func (d *demuxer) readStart(h *header) (*avformat.Stream, error) {
	var lossless avcodec.ID
	if h.code >= 0x80 && h.code <= 0xCF {
		if h.size < 4 {
			return nil, nil
		}
		switch {
		case d.directAC3:
		case isLossless(h.code):
			if h.size < 6 {
				return nil, nil
			}
			start := d.r.Peek(6)
			if len(start) < 6 {
				return nil, avutil.ErrInvalidData
			}
			lossless = losslessCodec(h.code, start)
		default:
			size := 3
			if h.code >= 0xB0 && h.code <= 0xBF {
				size++ // TrueHD sound.
			}
			d.r.Skip(int64(size))
			h.size -= size
		}
	}
	if s := d.stream(h.code); s != nil {
		return s, nil
	}
	parameters, score, found := d.findCodec(*h, lossless)
	if !found {
		if d.r.EOF() {
			return nil, avutil.ErrInvalidData
		}
		return nil, nil
	}
	s := d.in.AddStream(parameters, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(33, 1, 90000)
	s.Code, s.Parsing = h.code, avformat.ParseFull
	if score > 0 {
		s.ProbeCodec(score)
	}
	return s, nil
}

// ReadTime implements [avformat.TimeReader].
func (d *demuxer) ReadTime(s *avformat.Stream, position, _ int64) (at, time int64) {
	if d.r.SeekTo(position) != nil {
		return position, avutil.NoTimestamp
	}
	for {
		h, err := d.readHeader()
		if err != nil {
			return position, avutil.NoTimestamp
		}
		if h.code == s.Code && h.dts != avutil.NoTimestamp {
			return h.position, h.dts
		}
		d.r.Skip(int64(h.size))
	}
}
