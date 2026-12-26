// Tracks of the Matroska muxer
// Copyright (c) 2007 David Conrad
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

// Ported to Go from libavformat/matroskaenc.c in FFmpeg 9.1.

package matroska

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/flac"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avformat/vorbiscomment"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// storage tells how the file contains a codec.
type storage int

// These are the values of [storage].
const (
	storeWindows   storage = iota // With the header that the codec has in AVI or WAV files.
	storeNative                   // With a name from the specification of Matroska.
	storeQuickTime                // With the description that the codec has in MOV files.
)

// These are the numbers of elements that the muxer uses in different functions.
const (
	idTrackType    = 0x83
	idCodecID      = 0x86
	idCodecPrivate = 0x63A2
	idMaxAddition  = 0x55EE
	idMapping      = 0x41E4
	idMappingType  = 0x41E7
	idMappingName  = 0x41A4
	idMappingData  = 0x41ED
	idSampleRate   = 0xB5
	idOutputRate   = 0x78B5
)

// second is the number of nanoseconds in a second.
const second = 1_000_000_000

// writeTracks writes the description of all tracks.
func (m *muxer) writeTracks() error {
	if m.attachments == len(m.tracks) {
		return nil
	}
	m.trackList.data = m.newSection(nil)
	inferred := m.inferDefaults()
	for _, t := range m.tracks {
		if t.Type == avcodec.Attachment {
			continue
		}
		isDefault := t.Disposition&avformat.DispositionDefault != 0 || slices.Contains(inferred, t)
		if err := m.addTrack(t, isDefault); err != nil {
			return fmt.Errorf("stream %d: %w", t.Index, err)
		}
	}
	m.writeFirst(idTracks, &m.trackList)
	return nil
}

// inferDefaults returns the first track of each type that has no default track, if the user wants it.
func (m *muxer) inferDefaults() (inferred []*outputTrack) {
	types := []avcodec.MediaType{avcodec.Video, avcodec.Audio, avcodec.Subtitle}
	switch m.defaults {
	case keepDefault:
		return nil
	case inferDefaultNoSubtitle:
		types = types[:2]
	}
	for _, kind := range types {
		first := slices.IndexFunc(m.tracks, func(t *outputTrack) bool { return t.Type == kind })
		marked := slices.ContainsFunc(m.tracks, func(t *outputTrack) bool {
			return t.Type == kind && t.Disposition&avformat.DispositionDefault != 0
		})
		if first >= 0 && !marked {
			inferred = append(inferred, m.tracks[first])
		}
	}
	return inferred
}

// addTrack adds the description of one track.
//
// Parameters:
//   - t: the track.
//   - isDefault: true if a player must show the track if the user selects nothing.
func (m *muxer) addTrack(t *outputTrack, isDefault bool) (err error) {
	e := &m.trackList.data
	e.fixedMaster(0xAE, func() {
		e.uint(0xD7, t.number)
		e.uid(0x73C5, t.uid)
		e.uint(0x9C, 0) // No block contains several frames.
		if title, found := t.Metadata.Get("title"); found {
			e.text(0x536E, title)
		}
		language, _ := t.Metadata.Get("language")
		if language == "" {
			language = "und"
		}
		e.text(0x22B59C, language)
		if !isDefault {
			e.uint(0x88, 0)
		}
		e.flag(0x55AA, t.Disposition&avformat.DispositionForced != 0)

		name, kind := m.trackName(t)
		stored := storeWindows
		switch {
		case name != "":
			stored = storeNative
		case m.webM:
			err = errors.New("only VP8 or VP9 or AV1 video and Vorbis or Opus audio and WebVTT subtitles are supported for WebM")
			return
		case t.ID == avcodec.RawVideo && t.Tag == 0 && !m.allowRawVideo:
			err = errors.New("raw RGB is not supported natively in Matroska; use AVI or NUT, or enable allow_raw_vfw to store it in VFW mode")
			return
		}
		if !m.webM {
			addUses(e, t.Disposition)
		}
		if name != "" {
			e.text(idCodecID, name)
		}
		switch t.Type {
		case avcodec.Video:
			stored, err = m.addVideo(t, stored)
		case avcodec.Audio:
			err = m.addAudio(t, stored)
		case avcodec.Subtitle:
			if stored != storeNative {
				err = fmt.Errorf("subtitle codec %s is not supported", t.ID)
				return
			}
			e.flag(0x55AD, !m.webM && t.Disposition&avformat.DispositionDescriptions != 0)
			e.uint(idTrackType, kind)
		default:
			err = errors.New("only audio, video, and subtitles are supported for Matroska")
		}
		if err != nil {
			return
		}
		m.addAdditions(t)
		if !m.webM || t.ID != avcodec.WebVTT {
			err = m.addConfiguration(t, stored)
		}
	})
	return err
}

// trackName returns the name of the codec of a track and the type of a subtitle track. The name is empty if the format has
// no name for the codec.
//
// Parameters:
//   - t: the track.
func (m *muxer) trackName(t *outputTrack) (name string, kind uint64) {
	if m.webM {
		if t.ID == avcodec.WebVTT {
			switch {
			case t.Disposition&avformat.DispositionCaptions != 0:
				return "D_WEBVTT/CAPTIONS", trackSubtitle
			case t.Disposition&avformat.DispositionDescriptions != 0:
				return "D_WEBVTT/DESCRIPTIONS", trackMetadata
			case t.Disposition&avformat.DispositionMetadata != 0:
				return "D_WEBVTT/METADATA", trackMetadata
			}
			return "D_WEBVTT/SUBTITLES", trackSubtitle
		}
		if !slices.Contains(webMCodecs, t.ID) {
			return "", 0
		}
	}
	// Matroska has a name for JPEG 2000, but old demuxers do not know it. Raw video needs a code for the pixel format.
	if t.ID == "jpeg2000" || t.ID == avcodec.RawVideo && t.Tag == 0 {
		return "", trackSubtitle
	}
	if i := slices.IndexFunc(codecNames, func(c codecName) bool { return c.id == t.ID }); i >= 0 {
		name = codecNames[i].name
	}
	return name, trackSubtitle
}

// addUses adds the flags that tell the purpose of a track.
//
// Parameters:
//   - e: the elements of the track.
//   - d: the disposition of the track.
func addUses(e *elements, d avformat.Disposition) {
	e.flag(0x55AF, d&avformat.DispositionComment != 0)
	e.flag(0x55AB, d&avformat.DispositionHearingImpaired != 0)
	e.flag(0x55AC, d&avformat.DispositionVisualImpaired != 0)
	switch d & (avformat.DispositionOriginal | avformat.DispositionDub) {
	case avformat.DispositionOriginal:
		e.uint(0x55AE, 1)
	case avformat.DispositionDub:
		e.uint(0x55AE, 0)
	}
}

// addUsualDuration adds the duration that most packets have.
//
// Parameters:
//   - t: the track.
//   - duration: the duration in seconds.
func (m *muxer) addUsualDuration(t *outputTrack, duration avutil.Rational) {
	numerator, denominator := int64(duration.Num), int64(duration.Den)
	m.trackList.data.uint(0x23E383, uint64(second*numerator/denominator))
	t.shortDuration = 1000 * numerator / denominator
	t.longDuration = t.shortDuration
	if 1000*numerator%denominator != 0 {
		t.longDuration++
	}
}

// addAudio adds the properties of an audio track.
//
// Parameters:
//   - t: the track.
//   - stored: how the file contains the codec.
func (m *muxer) addAudio(t *outputTrack, stored storage) error {
	e := &m.trackList.data
	rate := avutil.Rational{Num: 1, Den: t.SampleRate}
	if t.InitialPadding != 0 {
		if t.InitialPadding < 0 {
			return errors.New("initial padding is invalid")
		}
		e.uint(0x56AA, uint64(avutil.RescaleTime(int64(t.InitialPadding), rate, nanoseconds)))
		t.delay = avutil.RescaleTime(int64(t.InitialPadding), rate, t.TimeBase)
		t.SetLowestTime(-t.delay)
	}
	sampleRate, outputRate := t.SampleRate, 0
	switch t.ID {
	case avcodec.Opus:
		e.uint(0x56BB, 80_000_000) // The time to decode before a new position.
	case "aac":
		var err error
		if sampleRate, outputRate, err = m.rates(t.Extradata, t.SampleRate); err != nil {
			return err
		}
	}
	e.uint(idTrackType, trackAudio)
	samples := t.SamplesIn(0)
	if samples == 0 {
		samples = int64(t.FrameSize)
	}
	if samples != 0 {
		m.addUsualDuration(t, avutil.Rational{Num: int(samples), Den: t.SampleRate})
	}
	if stored != storeNative {
		e.text(idCodecID, "A_MS/ACM")
	}
	e.master(0xE1, func() {
		e.uint(0x9F, uint64(t.Layout.Channels))
		t.ratePosition = len(*e) + 1 // The size of this element, which is not here yet, has one byte.
		e.float(idSampleRate, float64(sampleRate))
		if outputRate != 0 {
			e.float(idOutputRate, float64(outputRate))
		}
		if bits := sampleBits(&t.Parameters); bits != 0 {
			e.uint(0x6264, uint64(bits))
		}
	})
	return nil
}

// sampleBits returns the number of bits in a sample, or zero if it is not known.
//
// Parameters:
//   - p: the format of the stream.
func sampleBits(p *avcodec.Parameters) int {
	bits := p.ID.BitsPerSample()
	if bits == 0 && p.ID != "adpcm_g726" {
		if bits = p.BitsPerRawSample; bits == 0 {
			bits = p.SampleFormat.Size() * 8
		}
	}
	if bits == 0 {
		bits = p.BitsPerCodedSample
	}
	return bits
}

// rates returns the sample rate of AAC and the sample rate of its extension. The second number is zero if there is no
// extension.
//
// Parameters:
//   - configuration: the configuration of the codec. If it is empty, the first packet can have it.
//   - rate: the sample rate of the stream.
func (m *muxer) rates(configuration []byte, rate int) (sampleRate, outputRate int, err error) {
	c, err := mpeg4audio.Parse(configuration, true)
	if err == nil {
		return c.SampleRate, c.ExtensionRate, nil
	}
	if len(configuration) > 0 || !m.seekable {
		return 0, 0, fmt.Errorf("the AAC extradata does not give the sample rate: %w", err)
	}
	return rate, rate, nil // The second element reserves space for the final value.
}

// addAdditions adds the types of the additional data in the blocks. It also reserves space for types that the muxer finds
// later.
//
// Parameters:
//   - t: the track.
func (m *muxer) addAdditions(t *outputTrack) {
	e := &m.trackList.data
	if m.seekable {
		t.additionsPosition = len(*e)
		e.uint(idMaxAddition, 0)
		if t.Type == avcodec.Video {
			e.void(mappingSize)
		}
	}
	vision, hasVision := avcodec.UnpackSideData[avcodec.DolbyVision](t.SideData.Get(avcodec.SideDolbyVision))
	if !hasVision {
		return
	}
	// add adds a type of data that has a configuration.
	add := func(name string, kind uint64, data []byte) {
		e.master(idMapping, func() {
			e.text(idMappingName, name)
			e.uint(idMappingType, kind)
			e.binary(idMappingData, data)
		})
	}
	if vision.Profile <= 10 {
		kind := uint64(additionDolbyVision)
		if vision.Profile > 7 {
			kind = additionDolbyVisionNew
		}
		add("Dolby Vision configuration", kind, isom.AppendDolbyVision(nil, vision))
	}
	if t.SideData.Has(avcodec.SideHEVCConfiguration) {
		add("HEVC enhancement-layer configuration", additionHEVC, t.SideData.Get(avcodec.SideHEVCConfiguration))
		t.maxAddition = max(t.maxAddition, additionOpaque)
	}
}

// mappingSize is the size of the element for messages of the type ITU-T T.35.
const mappingSize = 3 + 4 + 4

// completeTracks writes the types of the additional data that the blocks have.
func (m *muxer) completeTracks() {
	for _, t := range m.tracks {
		if t.maxAddition == 0 {
			continue
		}
		m.trackList.data.replace(t.additionsPosition, func(e *elements) {
			e.uint(idMaxAddition, t.maxAddition)
			if t.maxAddition == additionT35 {
				e.master(idMapping, func() {
					e.uint(idMappingType, additionT35)
					e.uint(0x41F0, additionT35)
				})
			}
		})
	}
}

// addConfiguration adds the configuration of the codec.
//
// Parameters:
//   - t: the track.
//   - stored: how the file contains the codec.
func (m *muxer) addConfiguration(t *outputTrack, stored storage) error {
	var data []byte
	var err error
	reserved := 0
	switch {
	case stored == storeNative:
		data, reserved, err = m.nativeConfiguration(&t.Parameters, t.Extradata)
	case t.Type == avcodec.Audio:
		data, err = waveConfiguration(&t.Parameters, m.out.Warn)
	case stored == storeQuickTime:
		data = quickTimeConfiguration(&t.Parameters)
	default:
		data, err = m.bitmapConfiguration(&t.Parameters)
	}
	if err != nil {
		return err
	}
	t.privatePosition, t.privateSize = len(m.trackList.data), len(data)+reserved
	addPrivate(&m.trackList.data, data, t.privateSize)
	return nil
}

// addPrivate adds the element with the configuration of a codec and an empty element after it, if they are necessary.
//
// Parameters:
//   - e: the elements.
//   - data: the configuration.
//   - size: the space for the configuration.
func addPrivate(e *elements, data []byte, size int) {
	if size == 0 {
		return
	}
	end := len(*e) + 2 + lengthSize(size) + size
	if len(data) > 0 {
		bytes := lengthSize(len(data))
		if len(*e)+2+bytes+len(data)+1 == end {
			bytes++ // An empty element with one byte is not possible.
		}
		e.id(idCodecPrivate)
		e.number(uint64(len(data)), bytes)
		*e = append(*e, data...)
	}
	if left := end - len(*e); left > 0 {
		e.void(left)
	}
}

// nativeConfiguration makes the configuration of a codec that has a name in Matroska. The second result is the number of
// bytes to reserve if the first packet can have the configuration.
//
// Parameters:
//   - p: the format of the stream.
//   - extradata: the extradata.
func (m *muxer) nativeConfiguration(p *avcodec.Parameters, extradata []byte) (data []byte, reserved int, err error) {
	switch p.ID {
	case avcodec.Vorbis, avcodec.Theora:
		first := 42
		if p.ID == avcodec.Vorbis {
			first = 30
		}
		headers, err := xiph.Split(extradata, first)
		return xiph.Join(headers), 0, err
	case avcodec.AV1:
		if len(extradata) == 0 {
			return nil, 493, nil // This is sufficient for each reasonable sequence header.
		}
		data, err = isom.AppendAV1(nil, extradata, true)
	case avcodec.FLAC:
		data, err = m.flacConfiguration(p, extradata)
	case "wavpack":
		if len(extradata) == 2 {
			return extradata, 0, nil
		}
		return []byte{0x10, 0x04}, 0, nil // The last version of the format.
	case "h264":
		data, err = isom.AppendAVC(nil, extradata)
	case "hevc":
		data, err = isom.AppendHEVC(nil, extradata, false)
	case "vvc":
		data, err = isom.AppendVVC(nil, extradata, false)
	case "alac":
		if len(extradata) < 36 {
			return nil, 0, fmt.Errorf("ALAC needs a QuickTime atom with 36 bytes: %w", avutil.ErrInvalidData)
		}
		return extradata[12:], 0, nil
	case "aac":
		if len(extradata) == 0 {
			return nil, 320, nil
		}
		return extradata, 0, nil
	case "arib_caption":
		switch p.Profile {
		case avcodec.KnownGrade(0): // Profile A.
			return []byte{0x30, 0x00, 0x08}, 0, nil
		case avcodec.KnownGrade(1): // Profile C.
			return []byte{0x87, 0x00, 0x12}, 0, nil
		}
		return nil, 0, fmt.Errorf("the profile of the ARIB captions is not known: %w", avutil.ErrInvalidData)
	case "prores":
		if avformat.CodecFor(isom.VideoTags, p.Tag) == p.ID {
			return binary.LittleEndian.AppendUint32(nil, p.Tag), 0, nil
		}
		return extradata, 0, nil
	case "tta":
	default:
		return extradata, 0, nil
	}
	return data, 0, err
}

// flacConfiguration makes the configuration of FLAC: the start of a FLAC file. It includes the layout of the channels in the
// metadata if the layout is not usual.
//
// Parameters:
//   - p: the format of the stream.
//   - extradata: the extradata.
func (m *muxer) flacConfiguration(p *avcodec.Parameters, extradata []byte) ([]byte, error) {
	info := flac.FindStreamInfo(extradata)
	if info == nil {
		return nil, fmt.Errorf("the FLAC extradata is not correct: %w", avutil.ErrInvalidData)
	}
	const last = 0x80                                                                      // The flag of the last block.
	unusual := p.Layout.Mask != 0 && p.Layout.Mask>>18 == 0 && !flac.UsualLayout(p.Layout) // 18 loudspeakers are possible.
	kind := byte(last)
	if unusual {
		kind = 0
	}
	data := append([]byte(flac.Marker), kind, 0, 0, flac.StreamInfoSize)
	data = append(data, info...)
	if unusual {
		vendor := "Lavf"
		if !m.out.BitExact {
			vendor = m.out.Vendor()
		}
		var tags avutil.Dict
		tags.Set("WAVEFORMATEXTENSIBLE_CHANNEL_MASK", fmt.Sprintf("0x%x", p.Layout.Mask))
		comments := vorbiscomment.Append(nil, &tags, vendor)
		data = binary.BigEndian.AppendUint32(data, (last|4)<<24|uint32(len(comments)))
		data = append(data, comments...)
	}
	return data, nil
}

// waveConfiguration makes the header that an audio codec has in WAV files.
//
// Parameters:
//   - p: the format of the stream. The function sets the code of the codec if it is not known.
//   - warn: it gets messages about problems.
func waveConfiguration(p *avcodec.Parameters, warn func(string)) ([]byte, error) {
	tag, found := avformat.TagTables{riff.AudioTags}.Tag(p.ID)
	if !found {
		return nil, fmt.Errorf("no wav codec tag found for codec %s", p.ID)
	}
	if p.Tag == 0 {
		p.Tag = tag
	}
	w := avformat.NewMemoryWriter()
	err := riff.WriteWaveHeader(w, p, riff.WaveOptions{Extended: true, Warn: warn})
	return w.Contents(), err
}

// quickTimeConfiguration makes the description that a video codec has in MOV files.
//
// Parameters:
//   - p: the format of the stream. The function sets the code of the codec if it is not known.
func quickTimeConfiguration(p *avcodec.Parameters) []byte {
	if p.Tag == 0 {
		p.Tag, _ = avformat.TagTables{isom.VideoTags}.Tag(p.ID)
	}
	// complete tells if the extradata is already a description.
	complete := len(p.Extradata) >= 8 &&
		avformat.CodecFor(isom.VideoTags, binary.LittleEndian.Uint32(p.Extradata[4:])) == p.ID
	if complete || avformat.CodecFor(isom.VideoTags, p.Tag) != p.ID {
		return p.Extradata
	}
	const size = 0x5A
	data := binary.BigEndian.AppendUint32(nil, uint32(size+len(p.Extradata)))
	data = binary.LittleEndian.AppendUint32(data, p.Tag)
	return append(append(data, make([]byte, size-8)...), p.Extradata...)
}

// bitmapConfiguration makes the header that a video codec has in AVI files.
//
// Parameters:
//   - p: the format of the stream. The function sets the code of the codec if it is not known.
func (m *muxer) bitmapConfiguration(p *avcodec.Parameters) ([]byte, error) {
	tag, found := avformat.TagTables{riff.VideoTags}.Tag(p.ID)
	if !found {
		m.out.Warn(fmt.Sprintf("codec %s is not supported by this format", p.ID))
	}
	if p.Tag == 0 {
		p.Tag = tag
	}
	if p.Tag == 0 && p.ID != avcodec.RawVideo {
		return nil, fmt.Errorf("no bmp codec tag found for codec %s", p.ID)
	}
	w := avformat.NewMemoryWriter()
	riff.WriteBitmapHeader(w, p, riff.BitmapOptions{Flipped: m.flippedRGB})
	return w.Contents(), nil
}

// readNewExtradata uses the extradata in a packet if the stream did not have extradata before, or if the encoder completes
// the extradata at the end.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (m *muxer) readNewExtradata(t *outputTrack, p *avcodec.Packet) error {
	data := p.SideData.Get(avcodec.SideNewExtradata)
	useful := len(data) > 0 && m.trackList.data != nil
	switch t.ID {
	case "aac":
		if !useful {
			if len(t.Extradata) == 0 && t.sampleRate == 0 {
				return errors.New("the AAC stream has no extradata, thus its sample rate is not known")
			}
			return nil
		}
		rate, outputRate, err := m.rates(data, t.sampleRate)
		if err != nil {
			return err
		}
		if t.sampleRate = rate; outputRate == 0 {
			outputRate = rate // The file already has the element.
		}
		if err := m.replaceConfiguration(t, data, 0); err != nil {
			return err
		}
		m.trackList.data.replace(t.ratePosition, func(e *elements) {
			e.float(idSampleRate, float64(rate))
			e.float(idOutputRate, float64(outputRate))
		})
	case avcodec.FLAC:
		if !useful {
			return nil
		}
		if len(data) != len(t.Extradata) {
			return fmt.Errorf("the size of the new FLAC extradata is not correct: %w", avutil.ErrInvalidData)
		}
		return m.replaceConfiguration(t, data, 0)
	case avcodec.AV1:
		if len(t.Extradata) > 0 {
			return nil
		}
		if !useful {
			return fmt.Errorf("the AV1 stream has no extradata: %w", avutil.ErrInvalidData)
		}
		return m.replaceConfiguration(t, data, 4) // The first 4 bytes are useful without the sequence header.
	}
	return nil
}

// replaceConfiguration writes a new configuration in the space for it.
//
// Parameters:
//   - t: the track.
//   - extradata: the new extradata.
//   - short: the number of bytes to write if the space is not sufficient, or zero if this is an error.
func (m *muxer) replaceConfiguration(t *outputTrack, extradata []byte, short int) error {
	data, _, err := m.nativeConfiguration(&t.Parameters, extradata)
	if err != nil {
		return err
	}
	if len(data) > t.privateSize {
		if short == 0 {
			return errors.New("the space for the new configuration of the codec is not sufficient")
		}
		data = data[:short]
	}
	m.trackList.data.replace(t.privatePosition, func(e *elements) { addPrivate(e, data, t.privateSize) })
	if len(t.Extradata) == 0 {
		t.Extradata = slices.Clone(extradata)
	}
	return nil
}
