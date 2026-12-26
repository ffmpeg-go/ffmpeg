// Sample descriptions of MP4 and QuickTime files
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

// Ported to Go from libavformat/mov.c and libavformat/isom.h in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avformat/isom"
	"github.com/ffmpeg-go/ffmpeg/avformat/riff"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// noFormat is the code of a sample description without a code.
const noFormat = "\x00\x00\x00\x00"

// readDescriptions reads the table of the sample descriptions. A sample description gives the codec and its parameters.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readDescriptions(a atom) error {
	t := d.described()
	if t == nil {
		return nil
	}
	if t.extradata != nil {
		return damaged("a track has two tables of sample descriptions")
	}
	version, _ := d.readVersion()
	t.version = int(version)
	count := int64(int32(d.r.Big32()))
	if count <= 0 || count > a.size/8 || count > 1024 {
		return damaged("the number %d of sample descriptions is not correct", count)
	}
	t.extradata = make([][]byte, count)
	for i := range t.extradata {
		if d.r.EOF() {
			break
		}
		if err := d.readDescription(t, i); err != nil {
			t.descriptionCount, t.extradata = 0, nil
			return err
		}
		t.descriptionCount++
	}
	if d.r.EOF() {
		t.descriptionCount, t.extradata = 0, nil
		return io.EOF
	}
	t.stream.Extradata = t.extradata[0]
	d.finishCodec(t)
	return nil
}

// readDescription reads one sample description.
//
// Parameters:
//   - t: the track.
//   - number: the number of the description. The numbers start at 0.
func (d *demuxer) readDescription(t *track, number int) error {
	r, s := d.r, t.stream
	start := r.Tell()
	size, format, reference := int64(r.Big32()), r.Tag(), 1
	left := func() int64 { return size - (r.Tell() - start) }
	if size >= 16 {
		r.Skip(6)
		reference = int(r.Big16())
	} else if size <= 7 {
		return damaged("the size %d of a sample description is not correct", size)
	}
	if s.Tag != 0 && differs(tagText(s.Tag), format) {
		d.warn("multiple fourcc not supported")
		r.Skip(left())
		return nil
	}
	t.onlyFormat = number
	if s.Tag != 0 {
		t.onlyFormat = none
	}
	t.reference, t.format = reference, format

	s.ID = setFormat(s, format)
	switch s.Type {
	case avcodec.Video:
		d.readVideoDescription(t, start)
	case avcodec.Audio:
		if err := d.readAudioDescription(t); err != nil {
			return err
		}
	case avcodec.Subtitle:
		// The style of the text is in the extradata.
		if format != "mp4s" && format != "dfxp" {
			if err := d.readGlobal(atom{size: left()}); err != nil {
				return err
			}
		}
		s.Width, s.Height = t.width, t.height
	default:
		if err := d.readDataDescription(t, left()); err != nil {
			return err
		}
	}

	// More atoms can be after the description, for example the configuration of the decoder.
	if size := left(); size > 8 {
		if err := d.readAtoms(atom{size: size}); err != nil {
			return err
		}
	} else if size > 0 {
		r.Skip(size)
	}
	if s.ID == avcodec.H264 && len(s.Extradata) == 0 && isAVCIntra(s.Tag) {
		s.Extradata = isom.AVCIntraParameters(&s.Parameters)
	}
	t.extradata[number], s.Extradata = s.Extradata, nil
	return nil
}

// tagText returns the four characters of a tag.
//
// Parameters:
//   - tag: the tag.
func tagText(tag uint32) string { return string(binary.LittleEndian.AppendUint32(nil, tag)) }

// differs tells if a sample description has a different codec than the first one of the track. The demuxer cannot read such a
// description. But some files use two codes for the same codec.
//
// Parameters:
//   - first: the code of the first description.
//   - format: the code of the present description.
func differs(first, format string) bool {
	switch first {
	case format, "apcn", "apch", "dvpp", "dvcp", "jpeg":
		return false
	case "AV1x":
		return format != "AVup"
	}
	return true
}

// isAVCIntra tells if a code belongs to AVC-Intra.
//
// Parameters:
//   - tag: the code.
func isAVCIntra(tag uint32) bool {
	switch tagText(tag) {
	case "ai5p", "ai5q", "ai52", "ai53", "ai55", "ai56", "ai1p", "ai1q", "ai12", "ai13", "ai15", "ai16", "aivx", "AVin":
		return true
	}
	return false
}

// setFormat sets the type of a stream and its tag from the code in a sample description. The result is the codec.
//
// Parameters:
//   - s: the stream.
//   - format: the code.
func setFormat(s *avformat.Stream, format string) avcodec.ID {
	tag := avformat.MakeTag(format)
	id := avformat.CodecFor(isom.AudioTags, tag)
	if id == avcodec.None && (format[:2] == "ms" || format[:2] == "TS") { // The code contains a number of a WAV file.
		id = avformat.CodecFor(riff.AudioTags, uint32(format[2])<<8|uint32(format[3]))
	}
	switch {
	case s.Type != avcodec.Video && id != avcodec.None:
		s.Type = avcodec.Audio
	case s.Type != avcodec.Audio && format != noFormat && format != "mp4s":
		id = avformat.CodecFor(isom.VideoTags, tag)
		if id == avcodec.None {
			id = avformat.CodecFor(riff.VideoTags, tag)
		}
		if id != avcodec.None {
			s.Type = avcodec.Video
		} else if s.Type == avcodec.Data || s.Type == avcodec.Subtitle && s.ID == avcodec.None {
			if id = avformat.CodecFor(isom.SubtitleTags, tag); id == avcodec.None && (format == "stpp" || format == "dfxp") {
				id = "ttml"
			}
			if id != avcodec.None {
				s.Type = avcodec.Subtitle
			} else {
				id = avformat.CodecFor(isom.DataTags, tag)
			}
		}
	}
	s.Tag = tag
	return id
}

// readVideoDescription reads the part of a sample description for video.
//
// Parameters:
//   - t: the track.
//   - start: the position of the sample description.
func (d *demuxer) readVideoDescription(t *track, start int64) {
	r, s := d.r, t.stream
	const most = 86 + 8 + 256*8 // The fields, and the largest palette.
	r.Keep(most)
	if d.iso {
		r.Skip(16)
	} else {
		r.Skip(4)
		s.Metadata.Set("vendor_id", kindName(r.Tag()))
		r.Skip(8)
	}
	s.Width, s.Height = int(r.Big16()), int(r.Big16())
	r.Skip(14)
	length := min(int(r.Byte()), 31)
	field := r.Next(31)
	name := cString([]byte(macText(field[:min(length, len(field))])))
	if name != "" {
		s.Metadata.Set("encoder", name)
	}
	if strings.HasPrefix(name, "Planar Y'CbCr 8-bit 4:2:0") {
		s.Tag = avformat.MakeTag("I420")
		s.Width, s.Height = s.Width&^1, s.Height&^1
	}
	if tagText(s.Tag) == "H263" && strings.HasPrefix(name, "Sorenson H263") {
		s.ID = "flv1"
	}
	s.BitsPerCodedSample = int(r.Big16())

	r.SeekTo(start)
	if palette := isom.ReadPalette(r, s.ID); palette != nil {
		s.BitsPerCodedSample &= 0x1F
		t.palette = palette.Bytes()
	}
}

// pcmFormat returns the codec for uncompressed audio.
//
// Parameters:
//   - bits: the number of bits in each sample.
//   - flags: 1 is for floating point, 2 is for the big-endian byte order, and 4 is for numbers with a sign.
func pcmFormat(bits, flags int) avcodec.ID {
	const isFloat, isBig, isSigned = 1, 2, 4
	order := "le"
	if flags&isBig != 0 {
		order = "be"
	}
	if flags&isFloat != 0 {
		switch bits {
		case 32:
			return avcodec.ID("pcm_f32" + order)
		case 64:
			return avcodec.ID("pcm_f64" + order)
		}
		return avcodec.None
	}
	kind, sizes := "u", []string{"8", "16", "24", "32"}
	if flags&isSigned != 0 {
		kind, sizes = "s", append(sizes, "", "", "", "64")
	}
	size := (bits + 7) >> 3
	if bits <= 0 || bits > 64 || size > len(sizes) || sizes[size-1] == "" {
		return avcodec.None
	}
	if size == 1 {
		order = ""
	}
	return avcodec.ID("pcm_" + kind + sizes[size-1] + order)
}

// readAudioDescription reads the part of a sample description for audio.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readAudioDescription(t *track) error {
	r, s := d.r, t.stream
	version := r.Big16()
	if d.iso {
		r.Skip(6)
	} else {
		r.Skip(2)
		s.Metadata.Set("vendor_id", kindName(r.Tag()))
	}
	s.Layout = avutil.ChannelLayout{Channels: int(r.Big16())}
	s.BitsPerCodedSample = int(r.Big16())
	t.audioID = int16(r.Big16())
	r.Skip(2)
	s.SampleRate = int(r.Big32() >> 16)

	// QuickTime has two different extensions of the description. MP4 has only a different version 1 of the table.
	if !d.iso || d.quickTime || t.version == 0 && version > 0 {
		switch version {
		case 1:
			t.samplesPerFrame = r.Big32()
			r.Skip(4)
			t.bytesPerFrame = r.Big32()
			r.Skip(4)
		case 2:
			r.Skip(4)
			rate := math.Float64frombits(r.Big64())
			if !(rate >= 0 && rate <= math.MaxInt32) {
				return damaged("Invalid sample rate %s", strings.ToLower(fmt.Sprintf("%.6g", rate))) // FATE examines this message.
			}
			s.SampleRate = int(rate)
			s.Layout = avutil.ChannelLayout{Channels: int(int32(r.Big32()))}
			r.Skip(4)
			s.BitsPerCodedSample = int(int32(r.Big32()))
			flags := int(r.Big32())
			t.bytesPerFrame, t.samplesPerFrame = r.Big32(), r.Big32()
			if tagText(s.Tag) == "lpcm" {
				s.ID = pcmFormat(s.BitsPerCodedSample, flags)
			}
		}
		if (version == 0 || version == 1 && t.audioID != -2) && (s.ID == avcodec.MP2 || s.ID == avcodec.MP3) {
			s.Parsing = avformat.ParseFull // The packets do not agree with the frames.
		}
	}
	if t.format == noFormat {
		switch s.BitsPerCodedSample {
		case 8:
			s.ID = setFormat(s, "raw ")
		case 16:
			s.ID = setFormat(s, "twos")
		}
	}
	d.fixAudioFormat(t)
	if bits := s.ID.BitsPerSample(); bits != 0 && bits>>3*s.Layout.Channels <= math.MaxInt32 {
		s.BitsPerCodedSample = bits
		t.sampleSize = uint32(bits >> 3 * s.Layout.Channels)
	}
	if s.Layout.Channels < 0 {
		return damaged("the number of channels is not correct")
	}
	return nil
}

// fixAudioFormat uses the number of bits to select the codec, and sets the size of the blocks of old codecs.
//
// Parameters:
//   - t: the track.
func (d *demuxer) fixAudioFormat(t *track) {
	s := t.stream
	channels := uint32(s.Layout.Channels)
	switch s.ID {
	case "pcm_s8", avcodec.PCMU8:
		if s.BitsPerCodedSample == 16 {
			s.ID = "pcm_s16be"
		}
	case avcodec.PCMS16LE, "pcm_s16be":
		order := s.ID[len(s.ID)-2:]
		switch s.BitsPerCodedSample {
		case 8:
			s.ID = "pcm_s8"
		case 24:
			s.ID = "pcm_s24" + order
		case 32:
			s.ID = "pcm_s32" + order
		}
	case "mace3":
		t.samplesPerFrame, t.bytesPerFrame = 6, 2*channels
	case "mace6":
		t.samplesPerFrame, t.bytesPerFrame = 6, channels
	case "adpcm_ima_qt":
		t.samplesPerFrame, t.bytesPerFrame = 64, 34*channels
	case "gsm":
		t.samplesPerFrame, t.bytesPerFrame = 160, 33
	}
}

// readDataDescription reads the part of a sample description for other data.
//
// Parameters:
//   - t: the track.
//   - size: the number of bytes that the description still has.
func (d *demuxer) readDataDescription(t *track, size int64) error {
	s := t.stream
	switch {
	case s.Tag == timecodeTag:
		data, err := d.bytes(size)
		if err != nil {
			return err
		}
		s.Extradata = data
		if size <= 16 {
			return nil
		}
		big := binary.BigEndian
		t.timecodeFlags = big.Uint32(data[4:])
		s.AverageRate = avutil.Rational{Num: int(int32(big.Uint32(data[8:]))), Den: int(int32(big.Uint32(data[12:])))}
		t.timecodeFrames = data[16]
		if size <= 30 || string(data[22:26]) != "name" || size < int64(big.Uint32(data[18:]))+18 {
			return nil
		}
		if length := int(big.Uint16(data[26:])); length > 0 && len(data) >= length+30 && data[30] != 0 {
			s.Metadata.Set("reel_name", cString(data[30:30+length]))
		}
	case s.ID == "itut_t35":
		length := int64(d.r.Byte())
		if length == 0 || length >= size {
			return damaged("the size of the identifier is not correct")
		}
		data, err := d.bytes(size - 1)
		if err != nil {
			return err
		}
		s.Extradata = data[:length:length]
		if _, found := s.Metadata.Get("description"); !found && int64(len(data)) > length && data[length] != 0 {
			s.Metadata.Set("description", cString(data[length:]))
		}
	default:
		d.r.Skip(size)
	}
	return nil
}

// finishCodec corrects the properties of a stream after the program read all sample descriptions.
//
// Parameters:
//   - t: the track.
func (d *demuxer) finishCodec(t *track) {
	s := t.stream
	if s.Type == avcodec.Audio && s.SampleRate == 0 && t.timeScale > 1 {
		s.SampleRate = t.timeScale
	}
	switch s.ID {
	case "qcelp":
		s.Layout = avutil.Mono
		if tagText(s.Tag) != "Qclp" {
			s.SampleRate = 8000
		}
		t.samplesPerFrame = 160
		if t.bytesPerFrame == 0 {
			t.bytesPerFrame = 35
		}
	case "amr_nb":
		s.Layout, s.SampleRate = avutil.Mono, 8000
	case "amr_wb":
		s.Layout, s.SampleRate = avutil.Mono, 16000
	case avcodec.MP2, avcodec.MP3:
		s.Type = avcodec.Audio
	case "gsm", "adpcm_ms", "adpcm_ima_wav", "ilbc", "mace3", "mace6", "qdm2":
		s.BlockAlign = int(int32(t.bytesPerFrame))
	case avcodec.ALAC:
		if len(s.Extradata) == 36 {
			if channels := int(s.Extradata[21]); s.Layout.Channels != channels {
				s.Layout = avutil.ChannelLayout{Channels: channels}
			}
			s.SampleRate = int(int32(binary.BigEndian.Uint32(s.Extradata[32:])))
		}
	case avcodec.AC3, avcodec.EAC3, avcodec.MPEG1Video, avcodec.VC1, avcodec.VP8, avcodec.VP9:
		s.Parsing = avformat.ParseFull
	case "prores_raw", avcodec.ProRes, "apv", avcodec.EVC, "lcevc", avcodec.AV1, avcodec.H264:
		s.Parsing = avformat.ParseHeaders
	}
}
