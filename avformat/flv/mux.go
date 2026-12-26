// FLV muxer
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

// Ported to Go from libavformat/flvenc.c in FFmpeg 9.1.

package flv

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/amf"
)

// muxFlags selects optional parts of the file.
type muxFlags int

const (
	detectAAC      muxFlags = 1 << iota // Make the configuration of AAC if the stream has none.
	noSequenceEnd                       // Do not write a tag at the end of the video.
	addKeyframes                        // Write a list of the key frames. The output must be seekable.
	noMetadata                          // Do not write the metadata.
	noDurationSize                      // Do not write the duration and the size of the file.
)

// muxFlagNames gives the names of the flags in the option "flvflags".
var muxFlagNames = map[string]muxFlags{
	"aac_seq_header_detect": detectAAC, "no_sequence_end": noSequenceEnd, "add_keyframe_index": addKeyframes,
	"no_metadata": noMetadata, "no_duration_filesize": noDurationSize,
}

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "flv", LongName: "FLV (Flash Video)", Extensions: []string{"flv"}, Options: []string{"flvflags"},
		},
		AudioCodec: "adpcm_swf", VideoCodec: "flv1", Tags: avformat.TagTables{videoTags, audioTags},
		GlobalHeader: true, VariableRate: true, EqualTimes: true, New: newMuxer,
	})
}

// outputTrack is the state of a stream.
type outputTrack struct {
	*avformat.Stream
	track    byte   // The number of the track. Zero is the first video or the first audio of the file.
	enhanced bool   // The stream needs the header of enhanced RTMP.
	flags    byte   // The first byte of an audio tag without the header of enhanced RTMP.
	codec    string // The code of the codec in the header of enhanced RTMP.
	last     int64  // The largest decoding time, or -1.
	hasColor bool   // The description of the colors is in the file.
}

// keyframe is an entry in the list of the key frames.
type keyframe struct {
	position int64
	time     float64 // In seconds.
}

// muxer writes FLV files.
type muxer struct {
	out                *avformat.Output
	flags              muxFlags
	tracks             []*outputTrack
	video, audio, data *outputTrack // The first stream of each type, or nil.
	reserved           uint32       // The value of the field for the stream number.
	delay              int64        // The first decoding time with the opposite sign, or avutil.NoTimestamp.
	duration           int64        // In milliseconds.
	buffer             amf.Buffer   // The start of the contents of a tag.
	converted          []byte       // Memory for frames that the muxer changes.

	metadata             metadataTag
	start                int64 // The position of the first packet.
	videoSize, audioSize int64
	lastTime             float64 // The time of the last video packet, in seconds.
	keyframes            []keyframe
}

// newMuxer makes a muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, flags: avutil.Flags(options, "flvflags", 0, muxFlagNames), delay: avutil.NoTimestamp}
	videos, audios := 0, 0
	for _, s := range out.Streams {
		t := &outputTrack{Stream: s, last: -1, codec: fourCC(s.ID)}
		var err error
		switch s.Type {
		case avcodec.Video:
			t.track = byte(videos)
			videos++
			err = m.addVideo(t)
		case avcodec.Audio:
			t.track = byte(audios)
			audios++
			err = m.addAudio(t)
		case avcodec.Data:
			if m.data = t; s.ID != "text" && s.ID != avcodec.None {
				err = unsupported(s)
			}
		case avcodec.Subtitle:
			if m.data = t; s.ID != "text" {
				err = unsupported(s)
			}
		default:
			err = fmt.Errorf("codec type %q for stream %d is not compatible with FLV", s.Type, s.Index)
		}
		if err != nil {
			return nil, err
		}
		m.tracks = append(m.tracks, t)
		s.SetTimeBase(32, 1, 1000)
		if s.Tag == videoVP6A {
			m.reserved = videoVP6A
		}
	}
	return m, nil
}

// unsupported returns the error for a codec that the format cannot have.
//
// Parameters:
//   - s: the stream.
func unsupported(s *avformat.Stream) error {
	return fmt.Errorf("%s codec %s not compatible with flv: %w", s.Type, s.ID, avutil.ErrUnsupported)
}

// addVideo examines a video stream.
//
// Parameters:
//   - t: the stream.
func (m *muxer) addVideo(t *outputTrack) error {
	if _, found := (avformat.TagTables{videoTags}).Tag(t.ID); !found {
		return unsupported(t.Stream)
	}
	t.enhanced = t.track > 0 || t.codec != "" && t.ID != avcodec.H264
	switch {
	case t.track > 0 && t.codec == "":
		return errors.New("unsupported multi-track video codec")
	case t.track > 0 && m.flags&addKeyframes != 0:
		return errors.New("at most one video stream is supported in flv with keyframe index")
	case t.track > 0:
		m.out.Warn("more than one video stream is not supported by most flv demuxers.")
	default:
		m.video = t
	}
	switch t.ID {
	case avcodec.MPEG4, avcodec.H263:
		message := fmt.Sprintf("Codec %s is not supported in the official FLV specification", t.ID)
		if m.out.Strict > avutil.ComplianceUnofficial {
			return fmt.Errorf("%s. Use '-strict -1' to use it", message)
		}
		m.out.Warn(message)
	case "vp6":
		m.out.Warn("Muxing VP6 in flv will produce flipped video on playback.")
	}
	return nil
}

// addAudio examines an audio stream.
//
// Parameters:
//   - t: the stream.
func (m *muxer) addAudio(t *outputTrack) error {
	if t.track > 0 {
		if t.codec == "" {
			return errors.New("unsupported multi-track audio codec")
		}
		m.out.Warn("more than one audio stream is not supported by most flv demuxers.")
	} else {
		m.audio = t
	}
	t.enhanced = t.track > 0 || t.codec != "" && t.ID != avcodec.AAC && t.ID != avcodec.MP3
	if t.ID == "pcm_s16be" {
		m.out.Warn("16-bit big-endian audio in flv is valid but most likely unplayable (hardware dependent); use s16le")
	}
	var err error
	t.flags, err = audioFlags(&t.Parameters)
	return err
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w := m.out.Writer
	streams := byte(0)
	if m.audio != nil {
		streams |= hasAudio
	}
	if m.video != nil {
		streams |= hasVideo
	}
	const version, headerSize = 1, 9
	w.Write([]byte{'F', 'L', 'V', version, streams, 0, 0, 0, headerSize, 0, 0, 0, 0})
	for _, t := range m.tracks {
		if t.Tag == videoVP6A {
			w.Write([]byte{tagAudio, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, tagHeaderSize})
		}
	}
	if m.flags&noMetadata == 0 {
		m.writeMetadata()
	}
	for _, t := range m.tracks {
		if err := m.writeConfiguration(t, 0); err != nil {
			return err
		}
	}
	m.start = w.Tell()
	return w.Err()
}

// writeTag writes a tag.
//
// Parameters:
//   - kind: the type of the tag.
//   - time: the time in milliseconds.
//   - reserved: the value of the field for the stream number.
//   - parts: the contents.
func (m *muxer) writeTag(kind byte, time int64, reserved uint32, parts ...[]byte) error {
	size := 0
	for _, part := range parts {
		size += len(part)
	}
	if size >= 1<<24 {
		return fmt.Errorf("too large packet with size %d >= %d", size, 1<<24)
	}
	w := m.out.Writer
	w.Byte(kind)
	w.Big24(uint32(size))
	w.Big24(uint32(time) & 0xFFFFFF)
	w.Byte(byte(time>>24) & 0x7F) // The number has a sign in FLV, but not in RTMP.
	w.Big24(reserved)
	for _, part := range parts {
		w.Write(part)
	}
	w.Big32(uint32(size + tagHeaderSize))
	return w.Err()
}

// startEnhanced starts the contents of a tag with the header of enhanced RTMP.
//
// Parameters:
//   - t: the stream.
//   - kind: the packet type.
//   - frame: the frame type of a video tag.
func (m *muxer) startEnhanced(t *outputTrack, kind, frame byte) {
	first, multitrack := byte(audioEnhanced), byte(packetAudioMultitrack)
	if t.Type == avcodec.Video {
		first, multitrack = videoEnhanced|frame, packetMultitrack
	}
	if t.track == 0 {
		m.buffer = append(append(m.buffer[:0], first|kind), t.codec...)
		return
	}
	// The high bits of the second byte are zero, because the tag has one track.
	m.buffer = append(append(m.buffer[:0], first|multitrack, kind), t.codec...)
	m.buffer = append(m.buffer, t.track)
}

// convert changes a frame with start codes to the format of the file, which has the sizes of the units. The other frames stay as
// they are.
//
// Parameters:
//   - t: the stream.
//   - data: the frame.
func (m *muxer) convert(t *outputTrack, data []byte) []byte {
	if len(t.Extradata) == 0 {
		return data
	}
	first := t.Extradata[0]
	switch t.ID {
	case avcodec.H264, avcodec.MPEG4, avcodec.HEVC:
		if first == 1 {
			return data
		}
	case avcodec.VVC:
		if first&0xF8 == 0xF8 {
			return data
		}
	default:
		return data
	}
	m.converted = nal.AppendWithSizes(m.converted[:0], data)
	return m.converted
}

// needsPTS tells if the program must know when to show a frame.
//
// Parameters:
//   - id: the codec.
func needsPTS(id avcodec.ID) bool {
	return id == avcodec.H264 || id == avcodec.MPEG4 || id == avcodec.HEVC || id == avcodec.VVC || id == avcodec.AV1 || id == avcodec.VP9
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	t := m.tracks[p.Stream]
	start := m.out.Writer.Tell()
	if side := p.SideData.Get(avcodec.SideNewExtradata); len(side) > 0 && !bytes.Equal(side, t.Extradata) && hasChanges(t.ID) {
		t.Extradata = slices.Clone(side)
		if err := m.writeConfiguration(t, p.DTS); err != nil {
			return err
		}
	}
	if err := m.writeColors(t, p.DTS); err != nil {
		return err
	}
	if m.delay == avutil.NoTimestamp {
		m.delay = -p.DTS
	}
	switch {
	case p.DTS < -m.delay:
		return errors.New("packets are not in the proper order with respect to DTS")
	case needsPTS(t.ID) && p.PTS == avutil.NoTimestamp:
		return errors.New("packet is missing PTS")
	case t.ID == avcodec.AAC && len(p.Data) > 2 && isADTS(p.Data):
		if t.Frames == 0 {
			return fmt.Errorf("malformed AAC bitstream detected: use the audio bitstream filter 'aac_adtstoasc' to fix it: %w", avutil.ErrInvalidData)
		}
		m.out.Warn("aac bitstream error")
	case t.ID == avcodec.Speex && int64(uint32(p.DTS))-t.last > 160:
		m.out.Warn("Speex stream has more than 8 frames per packet. Adobe Flash Player cannot handle this!")
	}
	t.last = max(t.last, int64(uint32(p.DTS)))

	kind, data := byte(tagScript), p.Data
	switch t.Type {
	case avcodec.Video:
		kind, data = tagVideo, m.convert(t, p.Data)
		m.startVideo(t, p)
	case avcodec.Audio:
		kind = tagAudio
		m.startAudio(t)
	default:
		if m.buffer = m.buffer[:0]; t.ID == "text" {
			if err := m.addText(p.Data); err != nil {
				return err
			}
			data = nil
		}
	}
	if err := m.writeTag(kind, p.DTS, m.reserved, m.buffer, data); err != nil {
		return err
	}
	if kind != tagScript {
		m.duration = max(m.duration, p.PTS+m.delay+p.Duration)
	}
	m.count(kind, p, start)
	return nil
}

// startVideo makes the bytes before a video frame.
//
// Parameters:
//   - t: the stream.
//   - p: the packet.
func (m *muxer) startVideo(t *outputTrack, p *avcodec.Packet) {
	const frameInter, codedFramesX = 0x20, 3
	frame := byte(frameInter)
	if p.Key {
		frame = frameKey
	}
	hasDifference := t.ID == avcodec.H264 || t.ID == avcodec.HEVC || t.ID == avcodec.VVC
	if t.enhanced {
		kind := byte(packetCodedFrames)
		if hasDifference && p.PTS == p.DTS {
			kind = codedFramesX // This type has no composition time.
		}
		if m.startEnhanced(t, kind, frame); hasDifference && kind == packetCodedFrames {
			m.addDifference(p.PTS - p.DTS)
		}
		return
	}
	m.buffer = append(m.buffer[:0], byte(t.Tag)|frame)
	switch t.ID {
	case "vp6":
		m.buffer = append(m.buffer, 0)
	case "vp6f", "vp6a":
		// The byte tells how many rows and columns of the picture are not visible.
		hidden := byte(-t.Width&15<<4 | -t.Height&15)
		if len(t.Extradata) > 0 {
			hidden = t.Extradata[0]
		}
		m.buffer = append(m.buffer, hidden)
	case avcodec.H264, avcodec.MPEG4:
		m.buffer = append(m.buffer, packetCodedFrames)
		m.addDifference(p.PTS - p.DTS)
	}
}

// addDifference adds the composition time to the contents of the tag.
//
// Parameters:
//   - v: the time in milliseconds.
func (m *muxer) addDifference(v int64) { m.buffer = append(m.buffer, byte(v>>16), byte(v>>8), byte(v)) }

// startAudio makes the bytes before an audio frame.
//
// Parameters:
//   - t: the stream.
func (m *muxer) startAudio(t *outputTrack) {
	if t.enhanced {
		m.startEnhanced(t, packetCodedFrames, 0)
		return
	}
	if m.buffer = append(m.buffer[:0], t.flags); t.ID == avcodec.AAC {
		m.buffer = append(m.buffer, packetCodedFrames)
	}
}

// addText makes the contents of a tag with a text.
//
// Parameters:
//   - data: the text. It ends before the first zero byte.
func (m *muxer) addText(data []byte) error {
	text, _, _ := bytes.Cut(data, []byte{0})
	if len(text) > math.MaxUint16 {
		return errors.New("text packet is too long for FLV")
	}
	b := &m.buffer
	b.String("onTextData")
	b.MixedArray(2)
	b.Key("type")
	b.String("Text")
	b.Key("text")
	b.String(string(text))
	b.End()
	return nil
}

// count collects the data for the list of the key frames.
//
// Parameters:
//   - kind: the type of the tag.
//   - p: the packet.
//   - start: the position of the first tag for the packet.
func (m *muxer) count(kind byte, p *avcodec.Packet, start int64) {
	if m.flags&addKeyframes == 0 {
		return
	}
	size := m.out.Writer.Tell() - start
	switch kind {
	case tagAudio:
		m.audioSize += size
	case tagVideo:
		m.videoSize += size
		if m.lastTime = float64(p.DTS) / 1000; p.Key {
			m.keyframes = append(m.keyframes, keyframe{start, m.lastTime})
		}
	}
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	if err := m.writeKeyframes(); err != nil {
		return err
	}
	if m.flags&noSequenceEnd == 0 {
		for _, t := range m.tracks {
			if t.ID == avcodec.H264 || t.ID == avcodec.MPEG4 {
				const endOfSequence = 2
				err := m.writeTag(tagVideo, t.last, 0, []byte{frameKey | byte(videoNumber(t.ID)), endOfSequence, 0, 0, 0})
				if err != nil {
					return err
				}
			}
		}
	}
	m.metadata.update(m)
	return m.out.Writer.Err()
}

// CheckStream implements [avformat.StreamChecker].
func (m *muxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	if s.ID == avcodec.AAC {
		if len(p.Data) > 2 && isADTS(p.Data) {
			return true, m.out.AddFilter(s, "aac_adtstoasc", nil)
		}
		return true, nil
	}
	switch s.ID {
	case avcodec.H264, avcodec.HEVC, avcodec.VVC, avcodec.AV1, avcodec.MPEG4:
		if len(s.Extradata) == 0 {
			return true, m.out.AddFilter(s, "extract_extradata", nil)
		}
	}
	return true, nil
}

// isADTS tells if an AAC frame starts with an ADTS header.
//
// Parameters:
//   - data: the frame.
func isADTS(data []byte) bool { return binary.BigEndian.Uint16(data)&0xFFF0 == 0xFFF0 }

// audioFlags returns the first byte of the tags of an audio stream.
//
// Parameters:
//   - p: the format of the stream.
func audioFlags(p *avcodec.Parameters) (flags byte, err error) {
	number, found := (avformat.TagTables{audioTags}).Tag(p.ID)
	switch p.ID {
	case avcodec.AAC:
		return byte(number<<4) | rate44100 | audio16Bits | audioStereo, nil // The specification gives these values.
	case avcodec.Opus, avcodec.FLAC, avcodec.AC3, avcodec.EAC3:
		return audioEnhanced, nil
	case avcodec.Speex:
		if p.SampleRate != 16000 || p.Layout.Channels != 1 {
			return 0, errors.New("FLV only supports mono wideband (16kHz) Speex audio")
		}
		return byte(number<<4) | rate11025 | audio16Bits, nil
	}
	isMP3 := p.ID == avcodec.MP3
	switch rate := p.SampleRate; {
	case rate == 44100, rate == 48000 && isMP3: // The specification has no number for 48 kHz.
		flags = rate44100
	case rate == 22050:
		flags = rate22050
	case rate == 11025:
		flags = rate11025
	case !isMP3 && (rate == 16000 || rate == 8000 || rate == 5512):
		flags = 0
	default:
		return 0, fmt.Errorf("FLV does not support sample rate %d, choose from (44100, 22050, 11025)", rate)
	}
	if p.Layout.Channels > 1 {
		flags |= audioStereo
	}
	if p.ID != avcodec.PCMU8 {
		flags |= audio16Bits
	}
	switch {
	case p.ID == "nellymoser" && p.SampleRate == 8000:
		number = 5
	case p.ID == "nellymoser" && p.SampleRate == 16000:
		number = 4
	case p.ID == avcodec.None:
		if number = p.Tag; p.BitsPerCodedSample != 16 {
			flags &^= audio16Bits
		}
	case !found:
		return 0, fmt.Errorf("audio codec %q not compatible with FLV: %w", p.ID, avutil.ErrUnsupported)
	}
	return byte(number<<4) | flags, nil
}
