// Type of MP4 files for the output
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	format "github.com/avsuite-go/ffmpeg/avformat/iamf"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
)

// contentKinds tells which types of streams the file has. Some of them have an effect on the type of the file.
type contentKinds struct{ video, h264, av1, dolby, immersive bool }

// kinds examines the streams.
func (m *muxer) kinds() (k contentKinds) {
	for _, t := range m.tracks[:m.streams] {
		if t.isCover() {
			continue
		}
		s := t.stream
		k.video = k.video || s.Type == avcodec.Video
		k.h264 = k.h264 || s.ID == avcodec.H264
		k.av1 = k.av1 || s.ID == avcodec.AV1
		k.dolby = k.dolby || s.ID == avcodec.AC3 || s.ID == avcodec.EAC3 || s.ID == "truehd" ||
			s.SideData.Has(avcodec.SideDolbyVision)
		k.immersive = k.immersive || t.immersive != nil
	}
	return k
}

// mainBrand returns the main type of the file and its version.
//
// Parameters:
//   - k: the types of the streams.
func (m *muxer) mainBrand(k contentKinds) (brand string, version uint32) {
	const usual = 0x200
	// choose returns the first text if the condition is true.
	choose := func(condition bool, first, second string) string {
		if condition {
			return first
		}
		return second
	}
	switch {
	case len(m.brand) >= 4:
		return m.brand[:4], usual
	case m.mode == mode3GP && k.h264:
		return "3gp6", 0x100
	case m.mode == mode3GP:
		return "3gp4", usual
	case m.mode&mode3G2 != 0 && k.h264:
		return "3g2b", 0x20000
	case m.mode&mode3G2 != 0:
		return "3g2a", 0x10000
	}
	switch m.mode {
	case modeAVIF:
		return choose(m.pictures.animated, "avis", "avif"), 0
	case modePSP:
		return "MSNV", usual
	case modeIPod:
		return choose(k.video, "M4V ", "M4A "), usual
	case modeISM:
		return "isml", usual
	case modeF4V:
		return "f4v ", usual
	case modeMOV:
		return "qt  ", usual
	}
	// These types tell which properties of the specification a reader must know.
	switch {
	case m.has(fragmented) && m.has(negativeOffsets):
		return "iso6", usual
	case m.has(baseIsFragment):
		return "iso5", usual
	case m.has(negativeOffsets):
		return "iso4", usual
	}
	return "isom", usual
}

// typeBox makes the box with the type of the file.
func (m *muxer) typeBox() (b boxes) {
	k := m.kinds()
	brand, version := m.mainBrand(k)
	add := func(condition bool, name string) {
		if condition {
			b.text(name)
		}
	}
	b.box("ftyp", func() {
		b.text(brand)
		b.u32(version)
		b.text(brand)
		switch m.mode {
		case modeISM:
			b.text("piff")
		case modeAVIF:
			m.pictureBrands(&b)
		case modeMOV:
		default:
			if m.mode == modeMP4 {
				add(m.has(cmaf), "cmfc")
				add(m.has(fragmented) && !m.has(negativeOffsets), "iso6")
				add(k.av1, "av01")
				add(k.dolby, "dby1")
				add(k.immersive, "iamf")
			} else {
				add(m.has(fragmented), "iso6")
				add(m.has(baseIsFragment), "iso5")
				add(!m.has(baseIsFragment) && m.has(negativeOffsets), "iso4")
			}
			if !m.has(baseIsFragment) {
				add(m.mode != modeMP4 || m.has(negativeOffsets), "isom")
				b.text("iso2")
				add(k.h264, "avc1")
			}
		}
		add(m.mode == modeMP4, "mp41")
		add(m.has(dash) && m.has(globalIndex), "dash")
	})
	return b
}

// writeIdentification writes the type of the file.
func (m *muxer) writeIdentification() error {
	b := m.typeBox()
	if m.mode == modePSP {
		if err := m.portableProfile(&b); err != nil {
			return err
		}
	}
	m.out.Writer.Write(b)
	return m.out.Writer.Err()
}

// portableProfile writes the properties of the streams for the PlayStation Portable. The meaning of many values is not
// known.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (m *muxer) portableProfile(b *boxes) error {
	var video, audio *avformat.Stream
	count := 0
	for _, t := range m.tracks[:m.streams] {
		if t.isCover() {
			continue
		}
		count++
		switch t.stream.Type {
		case avcodec.Video:
			video = t.stream
		case avcodec.Audio:
			audio = t.stream
		}
	}
	if count != 2 || video == nil || audio == nil {
		return errors.New("PSP mode need one video and one audio stream")
	}
	frameRate := int64(0)
	if rate := video.AverageRate; rate.Den != 0 {
		frameRate = int64(rate.Num) << 16 / int64(rate.Den)
	}
	if frameRate < 0 || frameRate > math.MaxInt32 {
		return fmt.Errorf("the frame rate %v is not in the permitted range", video.AverageRate)
	}
	const largestRate = 800 // In kbit/s, for the video and the audio.
	audioRate := uint32(audio.BitRate / 1000)
	videoRate := uint32(min(video.BitRate/1000, largestRate-int64(audioRate)))
	b.box("uuid", func() {
		b.text("PROF")
		b.numbers(0x21D24FCE, 0xBB88695C, 0xFAC9C740, 0, 3)
		b.box("FPRF", func() { b.zeros(12) })
		b.box("APRF", func() {
			b.numbers(0, 2)
			b.text("mp4a")
			b.numbers(0x20F, 0, audioRate, audioRate, uint32(audio.SampleRate), uint32(audio.Layout.Channels))
		})
		b.box("VPRF", func() {
			b.numbers(0, 1)
			if video.ID == avcodec.H264 {
				b.text("avc1")
				b.u32(0x014D0015)
			} else {
				b.text("mp4v")
				b.u32(0x0103)
			}
			b.numbers(0, videoRate, videoRate, uint32(frameRate), uint32(frameRate))
			b.halves(uint16(video.Width), uint16(video.Height))
			b.u32(0x010001)
		})
	})
	return nil
}

// immersiveWriter combines the packets of the streams of immersive audio.
type immersiveWriter struct {
	sequence    format.Sequence
	first, last int              // The streams with the first and the last packet of a sample.
	sample      *avformat.Writer // The present sample.
}

// writeBox writes the description of the immersive audio.
//
// Parameters:
//   - b: the function adds the box to this buffer.
func (i *immersiveWriter) writeBox(b *boxes) error {
	descriptors, w := avformat.NewMemoryWriter(), avformat.NewMemoryWriter()
	if err := i.sequence.WriteDescriptors(descriptors); err != nil {
		return err
	}
	w.Byte(1) // The version.
	w.LEB128(uint32(len(descriptors.Contents())))
	w.Write(descriptors.Contents())
	b.simpleBox("iacb", w.Contents())
	return nil
}

// makeImmersiveTrack makes the track for the immersive audio if the output has groups for it.
//
// Parameters:
//   - add: the function adds a track.
func (m *muxer) makeImmersiveTrack(add func(*avformat.Stream) *outputTrack) error {
	i := &immersiveWriter{first: math.MaxInt, sample: avformat.NewMemoryWriter()}
	i.sequence.Warn = m.out.Warn
	exists := false
	var streams []int
	for _, g := range m.out.Groups {
		switch g.Parameters.(type) {
		case *iamf.AudioElement:
			streams, exists = append(streams, g.Streams()...), true
		case *iamf.MixPresentation:
			exists = true
		}
	}
	if !exists {
		return nil
	}
	if err := i.sequence.AddOutputGroups(m.out.Groups); err != nil {
		return err
	}
	for _, s := range streams {
		i.first, i.last = min(i.first, s), max(i.last, s)
	}
	t := add(m.out.Streams[i.first])
	t.immersive, t.tag = i, tagIAMF
	for _, s := range streams {
		if m.byStream[s] != nil {
			return fmt.Errorf("the stream %d belongs to several groups for immersive audio", s)
		}
		m.byStream[s] = t
	}
	return nil
}

// add adds a packet to the present sample. The result is true if the sample is complete. Then the packet contains it.
//
// Parameters:
//   - s: the stream of the packet.
//   - p: the packet.
func (i *immersiveWriter) add(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	if s.Index == i.first {
		if err := i.sequence.WriteParameters(i.sample, p); err != nil {
			return false, err
		}
	}
	if len(p.Data) == 0 {
		if err := i.sequence.SetConfig(uint32(s.Code), p.SideData.Get(avcodec.SideNewExtradata)); err != nil {
			return false, err
		}
	} else if err := i.sequence.WriteFrame(i.sample, uint32(s.Code), s.TimeBase, p); err != nil {
		return false, err
	}
	if s.Index != i.last {
		return false, nil
	}
	if (len(i.sample.Contents()) == 0) != (len(p.Data) == 0) {
		return false, fmt.Errorf("only some packets of a sample of immersive audio are empty: %w", avutil.ErrInvalidData)
	}
	p.SetBuffer(nil, append([]byte(nil), i.sample.Contents()...))
	i.sample.Reset()
	return true, nil
}

// writeManifest writes the description of the tracks for a server of Smooth Streaming.
func (m *muxer) writeManifest() {
	m.numberTracks()
	text := avformat.NewMemoryWriter()
	text.Printf("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<smil xmlns=\"http://www.w3.org/2001/SMIL20/Language\">\n<head>\n")
	if !m.out.BitExact {
		text.Printf("<meta name=\"creator\" content=\"%s\" />\n", m.out.Vendor())
	}
	text.Printf("</head>\n<body>\n<switch>\n")
	for _, t := range m.tracks {
		switch {
		case t.format.Type == avcodec.Video && !t.isCover():
			t.describe(text, "video")
		case t.format.Type == avcodec.Audio:
			t.describe(text, "audio")
		}
	}
	text.Printf("</switch>\n</body>\n</smil>\n")
	var b boxes
	b.box("uuid", func() {
		b.numbers(0xA5D40B30, 0xE81411DD, 0xBA2F0800, 0x200C9A66, 0)
		b.bytes(text.Contents())
	})
	m.out.Writer.Write(b)
}

// describe writes the description of a track in the manifest.
//
// Parameters:
//   - w: the writer.
//   - kind: the type of the track.
func (t *outputTrack) describe(w *avformat.Writer, kind string) {
	parameter := func(name string, value any) {
		w.Printf("<param name=\"%s\" value=\"%v\" valuetype=\"data\"/>\n", name, value)
	}
	f, s, rate := t.format, t.stream, t.bitRates().mean
	name := kind
	language, found := s.Metadata.Get("language")
	if found {
		name += "_" + language
	} else {
		language = "und"
	}
	if s.Disposition&avformat.DispositionHearingImpaired != 0 {
		name += "_cc"
	} else if s.Disposition&avformat.DispositionVisualImpaired != 0 {
		name += "_ad"
	}
	const longestName, longestConfig = 31, 74
	w.Printf("<%s systemBitrate=\"%d\">\n", kind, rate)
	parameter("systemBitrate", int32(rate))
	parameter("trackID", t.id)
	parameter("systemLanguage", language)
	parameter("trackName", name[:min(len(name), longestName)])
	config := func(data []byte) {
		parameter("CodecPrivateData", fmt.Sprintf("%X", data[:min(len(data), longestConfig)]))
	}
	if f.Type == avcodec.Video {
		switch f.ID {
		case avcodec.H264:
			config(startCodeUnits(t.extradata()))
			parameter("FourCC", "H264")
		case "vc1":
			parameter("FourCC", "WVC1")
			config(t.extradata())
		}
		parameter("MaxWidth", f.Width)
		parameter("MaxHeight", f.Height)
		parameter("DisplayWidth", f.Width)
		parameter("DisplayHeight", f.Height)
	} else {
		switch f.ID {
		case "aac":
			const highEfficiency, highEfficiency2 = 4, 28
			code := "AACL"
			switch f.Profile {
			case avcodec.KnownGrade(highEfficiency2):
				code = "AACP"
			case avcodec.KnownGrade(highEfficiency):
				code = "AACH"
			}
			parameter("FourCC", code)
		case "wmapro":
			parameter("FourCC", "WMAP")
		}
		config(t.extradata())
		sampleRate, block := f.SampleRate, f.BlockAlign
		if t.tag == tagIAMF {
			sampleRate = 0
		}
		if block == 0 {
			block = 4
		}
		parameter("AudioTag", firstTag(riff.AudioTags, f.ID))
		parameter("Channels", f.Layout.Channels)
		parameter("SamplingRate", sampleRate)
		parameter("BitsPerSample", 16)
		parameter("PacketSize", block)
	}
	w.Printf("</%s>\n", kind)
}

// startCodeUnits converts a configuration record of H.264 to the first sequence parameter set and the first picture parameter
// set with start codes. The result is the data itself if it is not a record.
//
// Parameters:
//   - data: the record.
func startCodeUnits(data []byte) []byte {
	const headerSize = 5
	if len(data) < headerSize || data[0] != 1 {
		return data
	}
	var units []byte
	rest := data[headerSize:]
	for range 2 {
		if len(rest) < 3 { // The number of units, and the size of the first unit.
			return data
		}
		size := 3 + int(binary.BigEndian.Uint16(rest[1:]))
		if size > len(rest) {
			return data
		}
		units, rest = nal.AppendLong(units, rest[3:size]), rest[size:]
	}
	return units
}
