// Metadata and configurations in FLV files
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
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/amf"
)

// metadataTag remembers where the numbers are that the muxer knows only at the end.
type metadataTag struct {
	start   int64            // The position of the tag.
	size    int              // The number of bytes in the tag.
	index   int64            // The position for the list of the key frames.
	numbers map[string]int64 // The positions of the numbers.
}

// ownKeys lists the values that the muxer calculates. Values with the same names in the metadata of the user are not written.
var ownKeys = map[string]bool{
	"width": true, "height": true, "videodatarate": true, "framerate": true, "videocodecid": true, "audiodatarate": true,
	"audiosamplerate": true, "audiosamplesize": true, "stereo": true, "audiocodecid": true, "duration": true, "onMetaData": true,
	"datasize": true, "lasttimestamp": true, "totalframes": true, "hasAudio": true, "hasVideo": true, "hasCuePoints": true,
	"hasMetadata": true, "hasKeyframes": true,
}

// writeMetadata writes the tag with the metadata.
func (m *muxer) writeMetadata() {
	b := amf.Buffer{}
	b.String("onMetaData")
	countAt := len(b) + 1
	b.MixedArray(0)
	count := 0
	at := map[string]int64{}
	number := func(key string, v float64) {
		b.Key(key)
		at[key] = int64(len(b))
		b.Number(v)
		count++
	}
	flag := func(key string, v bool) {
		b.Key(key)
		b.Bool(v)
		count++
	}

	if m.flags&noDurationSize == 0 {
		number("duration", float64(m.out.Duration/1_000_000)) // The muxer corrects the value later.
	}
	if v := m.video; v != nil {
		number("width", float64(v.Width))
		number("height", float64(v.Height))
		number("videodatarate", float64(v.BitRate)/1024)
		if rate := m.frameRate(); rate != 0 {
			number("framerate", rate)
		}
		number("videocodecid", float64(v.Tag))
	}
	if a := m.audio; a != nil {
		bits := 16.0
		if a.ID == avcodec.PCMU8 {
			bits = 8
		}
		number("audiodatarate", float64(a.BitRate)/1024)
		number("audiosamplerate", float64(a.SampleRate))
		number("audiosamplesize", bits)
		flag("stereo", a.Layout.Channels == 2)
		number("audiocodecid", float64(a.Tag))
	}
	if m.data != nil {
		number("datastream", 0)
	}
	const creationTime = "creation_time"
	if text, found := m.out.Metadata.Get(creationTime); found {
		if date, err := avutil.ParseDate(text); err != nil {
			m.out.Warn("Failed to parse creation_time " + text)
		} else {
			m.out.Metadata.Set(creationTime, avutil.FormatDate(date))
		}
	}
	for key, text := range m.out.Metadata.All() {
		if !ownKeys[key] {
			b.Key(key)
			b.String(text)
			count++
		}
	}
	if m.flags&noDurationSize == 0 {
		number("filesize", 0)
	}
	if m.flags&addKeyframes != 0 {
		flag("hasVideo", m.video != nil)
		flag("hasKeyframes", true)
		flag("hasAudio", m.audio != nil)
		flag("hasMetadata", true)
		flag("canSeekToEnd", true)
		for _, key := range []string{"datasize", "videosize", "audiosize", "lasttimestamp", "lastkeyframetimestamp", "lastkeyframelocation"} {
			number(key, 0)
		}
		b.Key("keyframes")
		b.Object()
		count++
	}
	contents := m.out.Writer.Tell() + tagHeaderSize
	for key := range at {
		at[key] += contents
	}
	m.metadata = metadataTag{start: contents - tagHeaderSize, index: contents + int64(len(b)), numbers: at}
	b.End()
	m.metadata.size = len(b)
	copy(b[countAt:], []byte{byte(count >> 24), byte(count >> 16), byte(count >> 8), byte(count)})
	m.writeTag(tagScript, 0, 0, b)
}

// frameRate returns the frame rate of the last video stream that has one, or zero.
func (m *muxer) frameRate() float64 {
	for _, t := range slices.Backward(m.tracks) {
		if rate := t.AverageRate; t.Type == avcodec.Video && rate.Num != 0 && rate.Den != 0 {
			return rate.Float()
		}
	}
	return 0
}

// writeKeyframes puts the list of the key frames in the metadata.
func (m *muxer) writeKeyframes() error {
	w := m.out.Writer
	if m.flags&addKeyframes == 0 || m.flags&noMetadata != 0 || !w.Seekable() {
		return w.Err()
	}
	b := amf.Buffer{}
	b.Key("filepositions")
	b.Array(len(m.keyframes))
	positions := len(b)
	for range m.keyframes {
		b.Number(0) // The size of the list is not known here.
	}
	b.Key("times")
	b.Array(len(m.keyframes))
	for _, k := range m.keyframes {
		b.Number(k.time)
	}
	b.End()
	added := int64(len(b))
	moved := b[positions:positions]
	for _, k := range m.keyframes {
		moved.Number(float64(k.position + added))
	}

	if err := w.MakeSpace(m.metadata.index, added); err != nil {
		return err
	}
	end := w.Tell()
	size := uint32(m.metadata.size) + uint32(added)
	w.SeekTo(m.metadata.start + 1)
	w.Big24(size)
	w.SeekTo(m.metadata.index)
	w.Write(b)
	w.SeekTo(m.metadata.start + tagHeaderSize + int64(size))
	w.Big32(size + tagHeaderSize)
	w.SeekTo(end)
	return w.Err()
}

// update writes the numbers that the muxer knows only at the end of the file.
//
// Parameters:
//   - m: the muxer.
func (t *metadataTag) update(m *muxer) {
	w := m.out.Writer
	if m.flags&noMetadata != 0 || !w.Seekable() {
		return
	}
	end := w.Tell()
	values := map[string]float64{
		"duration": float64(m.duration) / 1000, "filesize": float64(end), "datasize": float64(end - m.start),
		"videosize": float64(m.videoSize), "audiosize": float64(m.audioSize), "lasttimestamp": m.lastTime,
	}
	if n := len(m.keyframes); n > 0 {
		last := m.keyframes[n-1]
		// As in FFmpeg, the location is the position without the list of the key frames, which moves the packets.
		values["lastkeyframetimestamp"], values["lastkeyframelocation"] = last.time, float64(last.position)
	}
	for key, v := range values {
		if at, found := t.numbers[key]; found {
			b := amf.Buffer{}
			b.Number(v)
			w.SeekTo(at)
			w.Write(b)
		}
	}
	w.SeekTo(end)
}

// hasChanges tells if a new configuration of a codec can come during the stream.
//
// Parameters:
//   - id: the codec.
func hasChanges(id avcodec.ID) bool {
	return needsPTS(id) || id == avcodec.AAC || id == avcodec.Opus || id == avcodec.FLAC
}

// writeConfiguration writes the tags with the configuration of the codec and with the channels.
//
// Parameters:
//   - t: the stream.
//   - time: the time in milliseconds.
func (m *muxer) writeConfiguration(t *outputTrack, time int64) (err error) {
	const sequenceStart = 0
	switch {
	case t.Type == avcodec.Video && (t.codec != "" || t.ID == avcodec.MPEG4):
		if t.enhanced {
			m.startEnhanced(t, sequenceStart, frameKey)
		} else {
			m.buffer = append(m.buffer[:0], byte(t.Tag)|frameKey, sequenceStart, 0, 0, 0)
		}
		if err = m.addVideoRecord(t); err == nil {
			err = m.writeTag(tagVideo, time, 0, m.buffer)
		}
	case t.Type == avcodec.Audio && (t.enhanced || t.ID == avcodec.AAC):
		if t.enhanced {
			m.startEnhanced(t, sequenceStart, 0)
		} else {
			m.buffer = append(m.buffer[:0], t.flags, sequenceStart)
		}
		if err = m.addAudioRecord(t); err == nil {
			err = m.writeTag(tagAudio, time, 0, m.buffer)
		}
	}
	if err != nil || t.Type != avcodec.Audio {
		return err
	}
	if t.enhanced || t.Layout != avutil.DefaultLayout(1) && t.Layout != avutil.DefaultLayout(2) {
		return m.writeChannels(t, time)
	}
	return nil
}

// addVideoRecord adds the configuration of a video codec to the contents of the tag. If the stream has no configuration, the
// function adds nothing, because the first packet has it.
//
// Parameters:
//   - t: the stream.
func (m *muxer) addVideoRecord(t *outputTrack) error {
	var data []byte
	var err error
	switch t.ID {
	case avcodec.VP9:
		data, err = isom.AppendVP9(m.buffer, &t.Parameters, t.Extradata)
	case avcodec.MPEG4:
		data = append(m.buffer, t.Extradata...)
	default:
		if len(t.Extradata) == 0 {
			return nil
		}
		switch t.ID {
		case avcodec.H264:
			data, err = isom.AppendAVC(m.buffer, t.Extradata)
		case avcodec.HEVC:
			data, err = isom.AppendHEVC(m.buffer, t.Extradata, false)
		case avcodec.VVC:
			data, err = isom.AppendVVC(m.buffer, t.Extradata, true)
		case avcodec.AV1:
			data, err = isom.AppendAV1(m.buffer, t.Extradata, true)
		}
	}
	if err == nil {
		m.buffer = data
	}
	return err
}

// addAudioRecord adds the configuration of an audio codec to the contents of the tag.
//
// Parameters:
//   - t: the stream.
func (m *muxer) addAudioRecord(t *outputTrack) error {
	switch t.ID {
	case avcodec.AAC:
		if len(t.Extradata) == 0 && m.flags&detectAAC != 0 {
			m.addAACRecord(t)
		}
	case avcodec.Opus, avcodec.FLAC:
		if len(t.Extradata) == 0 {
			return fmt.Errorf("the %s stream has no configuration: %w", t.ID, avutil.ErrInvalidData)
		}
	default:
		return nil
	}
	m.buffer = append(m.buffer, t.Extradata...)
	return nil
}

// addAACRecord makes the configuration of an AAC stream from its other properties.
//
// Parameters:
//   - t: the stream.
func (m *muxer) addAACRecord(t *outputTrack) {
	const unknownProfile = -99
	rate := slices.Index(mpeg4audio.SampleRates[:], t.SampleRate)
	if rate < 0 {
		rate = len(mpeg4audio.SampleRates)
	}
	channels := t.Layout.Channels
	if channels == 8 {
		channels = 7 // The number 7 is for 8 channels.
	}
	record := uint16(t.Profile.Or(unknownProfile)+1)<<11 | uint16(rate)<<7 | uint16(channels)<<3
	m.buffer = append(m.buffer, byte(record>>8), byte(record))
	m.out.Warn(fmt.Sprintf("AAC sequence header: %02x %02x.", byte(record>>8), byte(record)))
}

// writeChannels writes the tag with the positions of the channels.
//
// Parameters:
//   - t: the stream.
//   - time: the time in milliseconds.
func (m *muxer) writeChannels(t *outputTrack, time int64) error {
	const unused, unknown = 0xFE, 0xFF
	if t.codec == "" {
		// The tag needs a code. FFmpeg stops with an assertion here.
		return fmt.Errorf("the codec %s cannot have %d channels in FLV", t.ID, t.Layout.Channels)
	}
	m.startEnhanced(t, packetAudioChannels, 0)
	switch {
	case t.Layout.Mask != 0:
		mask := uint32(t.Layout.Mask&(1<<equalChannels-1)) | uint32(t.Layout.Mask>>(lowFrequency2-equalChannels))&0xFC0000
		m.buffer = append(m.buffer, channelOrderNative, byte(t.Layout.Channels),
			byte(mask>>24), byte(mask>>16), byte(mask>>8), byte(mask))
	case t.Layout.Known():
		m.buffer = append(m.buffer, channelOrderCustom, byte(t.Layout.Channels))
		for _, c := range t.Layout.List() {
			number := byte(unknown)
			switch {
			case c < equalChannels:
				number = byte(c)
			case c >= lowFrequency2 && c < lowFrequency2+6:
				number = byte(c - lowFrequency2 + equalChannels)
			case c == avutil.ChannelUnused:
				number = unused
			}
			m.buffer = append(m.buffer, number)
		}
	default:
		const unspecified = 0
		m.buffer = append(m.buffer, unspecified, byte(t.Layout.Channels))
	}
	return m.writeTag(tagAudio, time, 0, m.buffer)
}

// writeColors writes the description of the colors of a video stream before its first packet.
//
// Parameters:
//   - t: the stream.
//   - time: the time in milliseconds.
func (m *muxer) writeColors(t *outputTrack, time int64) error {
	if t.hasColor || t.Type != avcodec.Video || t.codec == "" || t.ID == avcodec.H264 {
		return nil
	}
	t.hasColor = true
	m.buffer = append(append(m.buffer[:0], videoEnhanced|packetMetadata|frameCommand), t.codec...)
	b := &m.buffer
	b.String("colorInfo")
	b.Object()
	b.Key("colorConfig")
	b.Object()
	for _, c := range []struct {
		key  string
		code uint16
	}{
		{"transferCharacteristics", uint16(avutil.ColorCode(t.Color.Transfer))},
		{"matrixCoefficients", uint16(avutil.ColorCode(t.Color.Space))},
		{"colorPrimaries", uint16(avutil.ColorCode(t.Color.Primaries))},
	} {
		const unspecified = 2
		if c.code != unspecified {
			b.Key(c.key)
			b.Number(float64(c.code))
		}
	}
	b.End()
	if light, ok := avcodec.UnpackSideData[avcodec.ContentLight](t.SideData.Get(avcodec.SideContentLightLevel)); ok {
		b.Key("hdrCll")
		b.Object()
		b.Key("maxFall")
		b.Number(float64(light.MaxAverage))
		b.Key("maxCLL")
		b.Number(float64(light.Max))
		b.End()
	}
	if display, ok := avcodec.UnpackSideData[avcodec.MasteringDisplay](t.SideData.Get(avcodec.SideMasteringDisplay)); ok {
		addDisplay(b, &display)
	}
	b.End()
	return m.writeTag(tagVideo, time, m.reserved, m.buffer)
}

// addDisplay writes the properties of the display on which the video was made.
//
// Parameters:
//   - b: the function adds the properties to this buffer.
//   - d: the properties.
func addDisplay(b *amf.Buffer, d *avcodec.MasteringDisplay) {
	if d.HasPrimaries == 0 && d.HasLuminance == 0 {
		return
	}
	b.Key("hdrMdcv")
	b.Object()
	number := func(key string, v avcodec.SideRational) {
		b.Key(key)
		b.Number(v.Rational().Float())
	}
	if d.HasPrimaries != 0 {
		for i, color := range []string{"red", "green", "blue"} {
			number(color+"X", d.Primaries[i][0])
			number(color+"Y", d.Primaries[i][1])
		}
		number("whitePointX", d.WhitePoint[0])
		number("whitePointY", d.WhitePoint[1])
	}
	if d.HasLuminance != 0 {
		number("maxLuminance", d.MaxLuminance)
		number("minLuminance", d.MinLuminance)
	}
	b.End()
}

// These are the codecs that the muxer can write, and their numbers in the first byte of a tag or their codes in enhanced RTMP.
var (
	videoTags = []avformat.CodecTag{
		{ID: "flv1", Tag: 2}, {ID: avcodec.H263, Tag: videoH263Plus}, {ID: avcodec.MPEG4, Tag: videoMPEG4},
		{ID: "flashsv", Tag: 3}, {ID: "flashsv2", Tag: 6}, {ID: "vp6f", Tag: videoVP6}, {ID: "vp6", Tag: videoVP6},
		{ID: "vp6a", Tag: videoVP6A}, {ID: avcodec.H264, Tag: 7}, {ID: avcodec.HEVC, Tag: code("hvc1")},
		{ID: avcodec.VVC, Tag: code("vvc1")}, {ID: avcodec.AV1, Tag: code("av01")}, {ID: avcodec.VP9, Tag: code("vp09")},
	}
	audioTags = []avformat.CodecTag{
		{ID: avcodec.MP3, Tag: 2}, {ID: avcodec.PCMU8, Tag: 0}, {ID: "pcm_s16be", Tag: 0}, {ID: avcodec.PCMS16LE, Tag: 3},
		{ID: "adpcm_swf", Tag: 1}, {ID: avcodec.AAC, Tag: 10}, {ID: "nellymoser", Tag: 6}, {ID: avcodec.PCMMulaw, Tag: 8},
		{ID: avcodec.PCMAlaw, Tag: 7}, {ID: avcodec.Speex, Tag: 11}, {ID: avcodec.Opus, Tag: code("Opus")},
		{ID: avcodec.FLAC, Tag: code("fLaC")}, {ID: avcodec.AC3, Tag: code("ac-3")}, {ID: avcodec.EAC3, Tag: code("ec-3")},
	}
)

// videoNumber returns the number of a video codec.
//
// Parameters:
//   - id: the codec.
func videoNumber(id avcodec.ID) uint32 {
	number, _ := (avformat.TagTables{videoTags}).Tag(id)
	return number
}

// fourCC returns the code of a codec in enhanced RTMP, or an empty text if the codec has none.
//
// Parameters:
//   - id: the codec.
func fourCC(id avcodec.ID) string {
	switch id {
	case avcodec.H264:
		return "avc1"
	case avcodec.HEVC:
		return "hvc1"
	case avcodec.VVC:
		return "vvc1"
	case avcodec.AV1:
		return "av01"
	case avcodec.VP9:
		return "vp09"
	case avcodec.AAC:
		return "mp4a"
	case avcodec.MP3:
		return ".mp3"
	case avcodec.Opus:
		return "Opus"
	case avcodec.FLAC:
		return "fLaC"
	case avcodec.AC3:
		return "ac-3"
	case avcodec.EAC3:
		return "ec-3"
	}
	return ""
}
