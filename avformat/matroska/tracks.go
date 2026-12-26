// The tracks of Matroska files
// Copyright (c) 2003-2008 The FFmpeg project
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

// Ported to Go from libavformat/matroskadec.c in FFmpeg 9.1.

package matroska

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/flac"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avformat/rm"
	"github.com/avsuite-go/ffmpeg/avformat/vorbiscomment"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// nanoseconds is the unit of the durations in the description of a track.
var nanoseconds = avutil.Rational{Num: 1, Den: 1_000_000_000}

// trackState is the part of a track that is not in the file.
type trackState struct {
	stream *avformat.Stream // It is nil if the program does not support the track.

	delay      int64 // The delay of the codec in the time base of the stream.
	end        int64 // The end of the last block.
	decodeTime bool  // The times in the file are decoding times.
	decoder    *blockDecoder
	real       *realAudio
	palette    *isom.Palette // The palette for the next packet, or nil.
	wavPack    uint16        // The version of the format WavPack.

	croppedWidth, croppedHeight uint64
}

// errSkipTrack is the error for a track that the program ignores.
var errSkipTrack = fmt.Errorf("the track is not correct: %w", avutil.ErrInvalidData)

// text returns the contents of a text element. It is empty if the element is absent.
//
// Parameters:
//   - s: the element.
func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// setText sets a value of the metadata if the element is present.
//
// Parameters:
//   - tags: the metadata.
//   - key: the key.
//   - value: the element.
func setText(tags *avutil.Dict, key string, value *string) {
	if value != nil {
		tags.Set(key, *value)
	}
}

// addTracks makes the streams from the tracks.
func (d *demuxer) addTracks() error {
	for i := range d.file.Tracks.Entries {
		if err := d.addTrack(&d.file.Tracks.Entries[i]); err != nil {
			return err
		}
	}
	return nil
}

// supported tells if the program supports the type of a track.
//
// Parameters:
//   - t: the track.
func (d *demuxer) supported(t *track) bool {
	if t.CodecID == nil {
		return false
	}
	var letters string // The first letter of the codec.
	switch t.Type {
	case trackVideo:
		letters = "V"
	case trackAudio:
		letters = "A"
	case trackSubtitle, trackMetadata:
		letters = "DS"
	default:
		d.in.Warn(fmt.Sprintf("Unknown or unsupported track type %d", t.Type))
		return false
	}
	if *t.CodecID == "" || !strings.Contains(letters, (*t.CodecID)[:1]) {
		d.in.Warn("Inconsistent track type")
		return false
	}
	return true
}

// addTrack makes the stream for a track.
//
// Parameters:
//   - t: the track.
func (d *demuxer) addTrack(t *track) error {
	if !d.supported(t) {
		return nil
	}
	if rate := t.Audio.SampleRate; !(rate >= 0 && rate <= math.MaxInt32) {
		d.in.Warn(fmt.Sprintf("Invalid sample rate %f, defaulting to 8000 instead.", rate))
		t.Audio.SampleRate = 8000
	}
	switch t.Type {
	case trackVideo:
		if err := d.checkVideo(t); err != nil {
			return err
		}
	case trackAudio:
		if t.Audio.OutputSampleRate == 0 {
			t.Audio.OutputSampleRate = t.Audio.SampleRate
		}
	}
	keyID := d.readEncodings(t)

	if t.TimeScale < 0.01 {
		d.in.Warn(fmt.Sprintf("Track TimestampScale too small %f, assuming 1.0.", t.TimeScale))
		t.TimeScale = 1
	}
	scale := float64(d.file.Info.TimeScale) * t.TimeScale
	if !(scale <= math.MaxUint32) {
		return fmt.Errorf("the time unit of a track is too large: %w", avutil.ErrInvalidData)
	}
	s := d.in.AddStream(avcodec.Parameters{ID: findCodec(*t.CodecID, codecNames)}, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, int64(scale), 1_000_000_000)
	t.stream = s
	t.delay = avutil.RescaleTime(int64(t.CodecDelay), nanoseconds, s.TimeBase)
	s.Disposition |= t.disposition()
	if keyID != "" {
		s.Metadata.Set("enc_key_id", keyID)
	}
	if t.Language != nil && *t.Language != "und" {
		s.Metadata.Set("language", *t.Language)
	}
	setText(&s.Metadata, "title", t.Name)

	kind := t.Type
	if s.ID == avcodec.WebVTT {
		kind = trackSubtitle
	}
	headerSize, err := 0, error(nil) // The number of bytes before the extradata in the private data.
	switch kind {
	case trackAudio:
		headerSize, err = d.readAudio(t)
	case trackVideo:
		headerSize, err = d.readVideo(t)
	case trackSubtitle:
		d.readSubtitles(t)
	}
	if err == errSkipTrack && d.in.Detection&avformat.DetectExplode == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	if s.ID == avcodec.None {
		d.in.Warn(fmt.Sprintf("Unknown/unsupported codec %s.", *t.CodecID))
	}
	if len(s.Extradata) == 0 && len(t.Private.Data) > headerSize {
		s.Extradata = t.Private.Data[headerSize:]
	}
	if s.ID == "wavpack" && len(s.Extradata) >= 2 {
		t.wavPack = binary.LittleEndian.Uint16(s.Extradata)
	}
	return d.readMappings(t)
}

// disposition returns the properties that the elements of a track give.
func (t *track) disposition() (set avformat.Disposition) {
	for _, flag := range []struct {
		value uint64
		flag  avformat.Disposition
	}{
		{t.Default, avformat.DispositionDefault},
		{t.Forced, avformat.DispositionForced},
		{t.Commentary, avformat.DispositionComment},
		{t.HearingImpaired, avformat.DispositionHearingImpaired},
		{t.VisualImpaired, avformat.DispositionVisualImpaired},
	} {
		if flag.value != 0 {
			set |= flag.flag
		}
	}
	if t.Original.Count > 0 {
		if t.Original.Value != 0 {
			set |= avformat.DispositionOriginal
		} else {
			set |= avformat.DispositionDub
		}
	}
	return set
}

// readEncodings finds how to decompress the blocks of a track, and decompresses the private data.
//
// Parameters:
//   - t: the track.
//
// The result is the identifier of the key if the track is encrypted, or an empty text.
func (d *demuxer) readEncodings(t *track) string {
	if len(t.Encodings.List) > 1 {
		d.in.Warn("Multiple combined encodings not supported")
	}
	if len(t.Encodings.List) != 1 {
		return ""
	}
	e := &t.Encodings.List[0]
	if e.Type != 0 {
		if key := e.Encryption.KeyID.Data; len(key) > 0 {
			return base64.StdEncoding.EncodeToString(key)
		}
		d.in.Warn("Unsupported encoding type")
		return ""
	}
	decoder := newBlockDecoder(e.Compression.Algorithm, e.Compression.Settings.Data)
	if decoder == nil {
		d.in.Warn("Unsupported encoding type")
		return ""
	}
	if len(t.Private.Data) > 0 && e.Scope&2 != 0 {
		data, err := decoder.decode(t.Private.Data)
		if err != nil {
			d.in.Warn("Failed to decode codec private data")
		}
		t.Private.Data = data
	}
	if e.Scope&1 != 0 && !decoder.changesNothing() {
		t.decoder = decoder
	}
	return ""
}

// aacSampleRates lists the sample rates in the configuration of AAC.
var aacSampleRates = [16]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// aacRateIndex returns the number of a sample rate in the configuration of AAC.
//
// Parameters:
//   - rate: the sample rate.
func aacRateIndex(rate float64) int {
	for i, r := range aacSampleRates {
		if r == int(rate) {
			return i
		}
	}
	return len(aacSampleRates)
}

// aacConfiguration makes the configuration of AAC for a file that does not contain it.
//
// Parameters:
//   - t: the track.
func aacConfiguration(t *track) []byte {
	profile := 1
	for _, name := range []string{"MAIN", "LC", "SSR"} {
		if strings.Contains(*t.CodecID, name) {
			break
		}
		profile++
	}
	rate := aacRateIndex(t.Audio.SampleRate)
	data := []byte{byte(profile<<3 | rate&0x0E>>1), byte(rate&1<<7) | byte(t.Audio.Channels<<3)}
	if strings.Contains(*t.CodecID, "SBR") {
		data = append(data, 0x56, 0xE5, byte(0x80|aacRateIndex(t.Audio.OutputSampleRate)<<3))
	}
	return data
}

// quickTimeCodec finds the codec in the private data of a track that contains a QuickTime sample description.
//
// Parameters:
//   - t: the track.
//   - tags: the codes of the codecs.
func (t *track) quickTimeCodec(tags avformat.TagTables) (code uint32, id avcodec.ID) {
	data := t.Private.Data
	if tags.Codec(binary.LittleEndian.Uint32(data)) != avcodec.None {
		// Some files do not contain the size, which comes before the code of the codec.
		data = append(binary.BigEndian.AppendUint32(nil, uint32(len(data)+4)), data...)
		t.Private.Data = data
	}
	code = binary.LittleEndian.Uint32(data[4:])
	return code, tags.Codec(code)
}

// pcmDepths contains the codecs for other sizes of the samples.
var pcmDepths = map[avcodec.ID]map[uint64]avcodec.ID{
	"pcm_s16be":      {8: avcodec.PCMU8, 24: "pcm_s24be", 32: "pcm_s32be"},
	avcodec.PCMS16LE: {8: avcodec.PCMU8, 24: avcodec.PCMS24LE, 32: avcodec.PCMS32LE},
	avcodec.PCMF32LE: {64: avcodec.PCMF64LE},
}

// readAudioCodec sets the parameters of an audio track that depend on the codec.
//
// Parameters:
//   - t: the track.
//
// The result is the number of bytes before the extradata in the private data.
func (d *demuxer) readAudioCodec(t *track) (headerSize int, err error) {
	s, private := t.stream, t.Private.Data
	switch {
	case *t.CodecID == "A_MS/ACM" && len(private) >= 14:
		r := avformat.NewMemoryReader(private)
		if s.Parameters, err = riff.ReadWaveHeader(r, int64(len(private)), binary.LittleEndian, d.in.Warn); err != nil {
			return 0, err
		}
		return min(len(private), 18), nil
	case *t.CodecID == "A_QUICKTIME" && len(private) >= 32: // Correct data has 36 bytes.
		tags := avformat.TagTables{isom.AudioTags}
		code, id := t.quickTimeCodec(tags)
		depth := binary.BigEndian.Uint16(t.Private.Data[26:])
		if code == 0 && depth == 8 {
			code = avformat.MakeTag("raw ")
			id = tags.Codec(code)
		} else if code == 0 && depth == 16 {
			code = avformat.MakeTag("twos")
			id = tags.Codec(code)
		}
		if (code == avformat.MakeTag("twos") || code == avformat.MakeTag("sowt")) && depth == 8 {
			id = "pcm_s8"
		}
		s.ID, s.Tag = id, code
		return 0, nil
	}
	if id, found := pcmDepths[s.ID][t.Audio.BitDepth]; found {
		s.ID = id
	}
	switch s.ID {
	case avcodec.AAC:
		if len(private) == 0 {
			s.Extradata = aacConfiguration(t)
		}
	case avcodec.ALAC:
		if len(private) > 0 {
			// The file contains only the contents of the box for ALAC. The decoder also needs its header.
			s.Extradata = binary.BigEndian.AppendUint32(nil, uint32(12+len(private)))
			s.Extradata = append(append(s.Extradata, "alac\x00\x00\x00\x00"...), private...)
		}
	case "tta":
		s.Extradata, err = d.ttaHeader(t)
	case "ra_144":
		t.Audio.OutputSampleRate, t.Audio.Channels = 8000, 1
	case "ra_288", "cook", "atrac3", "sipr":
		if len(private) > 0 {
			headerSize, err = t.readRealAudio()
		}
	case "atrac1":
		if t.Audio.Channels > 8 {
			return 0, fmt.Errorf("a track has too many channels: %w", avutil.ErrInvalidData)
		}
		s.BlockAlign = int(t.Audio.Channels) * 212
	case avcodec.FLAC:
		if len(private) > 0 {
			headerSize = d.readFLAC(t)
		}
	case "wavpack":
		if len(private) < 2 {
			s.Extradata = []byte{0x10, 0x04} // Version 4.10.
		}
	}
	return headerSize, err
}

// ttaHeader makes the header of a TTA file, which the decoder needs.
//
// Parameters:
//   - t: the track.
func (d *demuxer) ttaHeader(t *track) ([]byte, error) {
	a := &t.Audio
	if a.Channels > math.MaxUint16 || a.BitDepth > math.MaxUint16 {
		d.in.Warn(fmt.Sprintf("Too large audio channel number %d or bitdepth %d. Skipping track.", a.Channels, a.BitDepth))
		return nil, errSkipTrack
	}
	if !(a.OutputSampleRate >= 0 && a.OutputSampleRate <= math.MaxInt32) {
		return nil, fmt.Errorf("the sample rate of a track is not correct: %w", avutil.ErrInvalidData)
	}
	order := binary.LittleEndian
	header := append(make([]byte, 0, 22), "TTA1\x01\x00"...)
	header = order.AppendUint16(header, uint16(a.Channels))
	header = order.AppendUint16(header, uint16(a.BitDepth))
	header = order.AppendUint32(header, uint32(a.OutputSampleRate))
	samples := avutil.Rescale(int64(d.file.Info.Duration*float64(d.file.Info.TimeScale)), int64(a.OutputSampleRate), 1e9, avutil.RoundNearest)
	header = order.AppendUint32(header, uint32(samples))
	return header[:cap(header)], nil // The check value is zero.
}

// readFLAC reads the metadata blocks in the private data of a FLAC track.
//
// Parameters:
//   - t: the track.
//
// The result is the number of bytes before the stream information.
func (d *demuxer) readFLAC(t *track) int {
	const infoEnd = 8 + flac.StreamInfoSize
	data := t.Private.Data
	if len(data) < infoEnd || data[4]&0x7F != 0 {
		d.in.Warn("Invalid FLAC private data")
		t.Private.Data = nil
		return 0
	}
	t.Private.Data = data[:infoEnd]
	for data = data[infoEnd:]; len(data) >= 4; {
		kind, size, _ := flac.ParseBlockHeader(data)
		if data = data[4:]; size > len(data) {
			break
		}
		if kind == flac.BlockVorbisComment {
			var tags avutil.Dict
			_, _ = vorbiscomment.Read(&tags, data[:size], vorbiscomment.Chapters(d.in)) // A damaged comment has no effect.
			if value, found := tags.Get("WAVEFORMATEXTENSIBLE_CHANNEL_MASK"); found {
				if mask, err := strconv.ParseUint(value, 0, 64); err != nil || mask == 0 || mask&^0x3FFFF != 0 {
					d.in.Warn("Invalid value of WAVEFORMATEXTENSIBLE_CHANNEL_MASK")
				} else {
					t.stream.Layout = avutil.LayoutFromMask(mask)
				}
			}
		}
		data = data[size:]
	}
	return 8
}

// readAudio sets the parameters of an audio track.
//
// Parameters:
//   - t: the track.
//
// The result is the number of bytes before the extradata in the private data.
func (d *demuxer) readAudio(t *track) (headerSize int, err error) {
	if headerSize, err = d.readAudioCodec(t); err != nil {
		return 0, err
	}
	s := t.stream
	s.Type, s.SampleRate = avcodec.Audio, int(int32(t.Audio.OutputSampleRate))
	if s.Layout.Channels == 0 {
		if t.Audio.Channels > math.MaxInt32 {
			return 0, fmt.Errorf("a track has too many channels: %w", avutil.ErrUnsupported)
		}
		s.Layout.Channels = int(t.Audio.Channels)
	}
	if s.BitsPerCodedSample == 0 {
		s.BitsPerCodedSample = int(int32(t.Audio.BitDepth))
	}
	switch s.ID {
	case avcodec.MP3, avcodec.MLP, avcodec.TrueHD:
		s.Parsing = avformat.ParseFull
	case avcodec.AAC:
	default:
		s.Parsing = avformat.ParseHeaders
	}
	rate := s.SampleRate
	if s.ID == avcodec.Opus {
		rate = 48000
	}
	if t.CodecDelay > 0 {
		s.InitialPadding = samples(int64(t.CodecDelay), rate)
		s.SkipSamples(s.InitialPadding)
	}
	if t.SeekPreroll > 0 {
		s.SeekPreroll = samples(int64(t.SeekPreroll), s.SampleRate)
	}
	return headerSize, nil
}

// samples converts a duration in nanoseconds to a number of samples.
//
// Parameters:
//   - duration: the duration.
//   - rate: the sample rate.
func samples(duration int64, rate int) int {
	if rate <= 0 {
		return 0
	}
	return int(int32(avutil.RescaleTime(duration, nanoseconds, avutil.Rational{Num: 1, Den: rate})))
}

// readSubtitles sets the parameters of a subtitle track.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readSubtitles(t *track) {
	s := t.stream
	s.Type = avcodec.Subtitle
	switch s.ID {
	case "arib_caption":
		if len(t.Private.Data) != 3 {
			break
		}
		// The first number is the component tag, and the second one is the data component identifier.
		tag, component := t.Private.Data[0], binary.BigEndian.Uint16(t.Private.Data[1:])
		switch {
		case component == 0x0008 && tag >= 0x30 && tag <= 0x37:
			s.Profile = avcodec.KnownGrade(0) // Profile A.
		case component == 0x0012 && tag == 0x87:
			s.Profile = avcodec.KnownGrade(1) // Profile C, for mobile devices.
		default:
			d.in.Warn(fmt.Sprintf("Unknown ARIB caption profile utilized: %02x / %04x", tag, component))
		}
		t.Private.Data = nil
	case avcodec.WebVTT:
		switch *t.CodecID {
		case "D_WEBVTT/CAPTIONS":
			s.Disposition |= avformat.DispositionCaptions
		case "D_WEBVTT/DESCRIPTIONS":
			s.Disposition |= avformat.DispositionDescriptions
		case "D_WEBVTT/METADATA":
			s.Disposition |= avformat.DispositionMetadata
		}
	}
	if t.TextDescriptions != 0 {
		s.Disposition |= avformat.DispositionDescriptions
	}
}

// readMappings reads the descriptions of the additional data in the blocks.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readMappings(t *track) error {
	messages := 0
	for i := range t.Mappings {
		if m := &t.Mappings[i]; m.Type == additionT35 {
			if messages > 0 && len(m.Private.Data) < 4 {
				return fmt.Errorf("a description of additional data has no extradata: %w", avutil.ErrInvalidData)
			}
			messages++
		}
	}
	for i := range t.Mappings {
		m := &t.Mappings[i]
		incorrect := false
		switch m.Type {
		case additionDefault, additionOpaque:
			incorrect = m.Value != additionOpaque
		case additionDolbyVision, additionDolbyVisionNew:
			v, err := isom.ParseDolbyVision(m.Private.Data)
			if err != nil {
				return err
			}
			t.stream.SideData.Set(avcodec.SideDolbyVision, avcodec.PackSideData(v))
		case additionHEVC:
			if len(m.Private.Data) < 23 {
				return fmt.Errorf("invalid hvcE size %d: %w", len(m.Private.Data), avutil.ErrInvalidData)
			}
			t.stream.SideData.Set(avcodec.SideHEVCConfiguration, m.Private.Data)
		default:
			incorrect = m.Value < 2
		}
		if incorrect {
			message := fmt.Sprintf("Invalid Block Addition Value 0x%x for Block Addition Mapping Type 0x%x, name %q", m.Value, m.Type, text(m.Name))
			if err := d.deviation(message); err != nil {
				return err
			}
		}
	}
	return nil
}

// deviation reports data that does not agree with the standard. It returns an error if the user wants a strict check.
//
// Parameters:
//   - message: the description of the problem.
func (d *demuxer) deviation(message string) error {
	if d.in.Strict >= avutil.ComplianceStrict {
		return fmt.Errorf("%s: %w", message, avutil.ErrInvalidData)
	}
	d.in.Warn(message)
	return nil
}

// realBitRates contains the bit rate for each flavor of the codec Sipr.
var realBitRates = [4]int64{6504, 8496, 5000, 16000}

// readRealAudio reads the private data of a RealAudio track.
//
// The result is the number of bytes before the extradata in the private data.
func (t *track) readRealAudio() (headerSize int, err error) {
	s, data, order := t.stream, t.Private.Data, binary.BigEndian
	invalid := fmt.Errorf("the description of a RealAudio track is not correct: %w", avutil.ErrInvalidData)
	if len(data) < 46 {
		return 0, invalid
	}
	flavor := int(order.Uint16(data[22:]))
	a := &realAudio{
		codedSize: int(int32(order.Uint32(data[24:]))), rows: int(order.Uint16(data[40:])), rowSize: int(order.Uint16(data[42:])),
		partSize: int(order.Uint16(data[44:])),
	}
	if a.codedSize <= 0 || a.rows == 0 || a.rowSize == 0 {
		return 0, invalid
	}
	switch s.ID {
	case "ra_288":
		if a.rows&1 != 0 || 2*a.rowSize != a.rows*a.codedSize {
			return 0, invalid
		}
		s.BlockAlign = a.codedSize
		t.Private.Data = nil
	case "sipr":
		if flavor >= len(realBitRates) {
			return 0, invalid
		}
		s.BitRate, a.partSize = realBitRates[flavor], rm.SiprPacketSizes[flavor]
		s.BlockAlign, headerSize = a.partSize, 78
	default:
		if a.partSize == 0 || a.rowSize%a.partSize != 0 {
			return 0, invalid
		}
		s.BlockAlign, headerSize = a.partSize, 78
	}
	if a.rows*a.rowSize > math.MaxInt32 || a.rows*a.rowSize < s.BlockAlign {
		return 0, invalid
	}
	a.codec, a.packetSize, a.data = s.ID, s.BlockAlign, make([]byte, a.rows*a.rowSize)
	t.real = a
	return headerSize, nil
}
