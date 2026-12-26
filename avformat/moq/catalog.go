// Catalog of Media over QUIC
// Copyright (c) 2026 The ffmpeg-go authors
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

package moq

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// catalogVersion is the version of the specification of the catalog (MSF).
const catalogVersion = "draft-02"

// catalog lists the tracks of a session. The first track of a session contains it as JSON. Refer to section 5 of the specification.
type catalog struct {
	Version  string          `json:"version"`
	Complete bool            `json:"isComplete,omitempty"`
	Tracks   []*catalogTrack `json:"tracks"`
	Headers  []*header       `json:"initDataList,omitempty"`
	Changes  json.RawMessage `json:"deltaUpdate,omitempty"` // It is present if the catalog has only the changes to an earlier catalog.
}

// catalogTrack describes one track.
type catalogTrack struct {
	Name          string  `json:"name"`
	Namespace     string  `json:"namespace,omitempty"`
	Packaging     string  `json:"packaging"`
	PackagingData string  `json:"packagingMetadata,omitempty"`
	Live          bool    `json:"isLive"`
	Role          string  `json:"role,omitempty"`
	RenderGroup   int     `json:"renderGroup,omitempty"`
	HeaderName    string  `json:"initRef,omitempty"`
	Codec         string  `json:"codec,omitempty"`
	FrameRate     float64 `json:"framerate,omitempty"`
	Timescale     int64   `json:"timescale,omitempty"`
	BitRate       int64   `json:"bitrate,omitempty"`
	Width         int     `json:"width,omitempty"`
	Height        int     `json:"height,omitempty"`
	SampleRate    int     `json:"samplerate,omitempty"`
	Channels      string  `json:"channelConfig,omitempty"`
	Language      string  `json:"lang,omitempty"`
}

// header is the extradata of a track, or tells where it is.
type header struct {
	ID   string `json:"id"`
	Type string `json:"type"` // "inline", "track-property" or "object-property".
	Data string `json:"data"`
}

// inlineHeader is the type of a [header] that contains the extradata.
const inlineHeader = "inline"

// parseCatalog reads a catalog.
//
// Parameters:
//   - text: the text of the catalog.
func parseCatalog(text []byte) (*catalog, error) {
	c := new(catalog)
	if err := json.Unmarshal(text, c); err != nil {
		return nil, fmt.Errorf("MoQ: the catalog is not correct: %w", err)
	}
	if c.Version != catalogVersion {
		return nil, fmt.Errorf("MoQ: the version %q of the catalog is not supported; the program supports %q", c.Version, catalogVersion)
	}
	if c.Changes != nil {
		return nil, errors.New("MoQ: the first catalog has only changes")
	}
	return c, nil
}

// fullName returns the full name of a track.
//
// Parameters:
//   - own: the namespace of the catalog. It applies if the track has no namespace.
func (t *catalogTrack) fullName(own []string) trackName {
	if t.Namespace != "" {
		own = strings.Split(t.Namespace, "/")
	}
	return trackName{own, t.Name}
}

// codecName connects a codec with the start of its name in the catalog.
type codecName struct {
	name string
	id   avcodec.ID
}

// codecNames lists the codecs that a track can have. The names are from RFC 6381 and from the codec registry of WebCodecs.
var codecNames = []codecName{
	{"avc3", avcodec.H264}, {"avc1", avcodec.H264}, {"hev1", avcodec.HEVC}, {"hvc1", avcodec.HEVC}, {"av01", avcodec.AV1},
	{"vp09", avcodec.VP9}, {"vp9", avcodec.VP9}, {"vp8", avcodec.VP8}, {"vp08", avcodec.VP8},
	{"opus", avcodec.Opus}, {"flac", avcodec.FLAC}, {"vorbis", avcodec.Vorbis}, {"mp3", avcodec.MP3},
	{"mp4a.40.34", avcodec.MP3}, {"mp4a.6", avcodec.MP3}, {"mp4a.40", avcodec.AAC}, {"mp4a", avcodec.AAC},
	{"ac-3", avcodec.AC3}, {"ec-3", avcodec.EAC3}, {"alaw", avcodec.PCMAlaw}, {"ulaw", avcodec.PCMMulaw},
	{"pcm-u8", avcodec.PCMU8}, {"pcm-s16", avcodec.PCMS16LE}, {"pcm-s24", avcodec.PCMS24LE}, {"pcm-s32", avcodec.PCMS32LE},
	{"pcm-f32", avcodec.PCMF32LE},
}

// codecOf returns the codec for a name in the catalog.
//
// Parameters:
//   - text: the name.
func codecOf(text string) (avcodec.ID, bool) {
	for _, c := range codecNames {
		if strings.HasPrefix(strings.ToLower(text), c.name) {
			return c.id, true
		}
	}
	return "", false
}

// supports tells if a track can have a codec.
//
// Parameters:
//   - id: the codec.
func supports(id avcodec.ID) bool {
	for _, c := range codecNames {
		if c.id == id {
			return true
		}
	}
	return false
}

// nameOf returns the name of a codec for the catalog.
//
// Parameters:
//   - s: the stream. The parameter sets in its extradata have start codes.
func nameOf(s *avformat.Stream) string {
	parameters := s.Parameters
	if s.ID == avcodec.HEVC {
		parameters.Tag = avformat.MakeTag("hvc1") // Without it, there is no name.
	}
	name := isom.CodecString(&parameters, s.AverageRate)
	// The packets contain the parameter sets. These names tell this to the player.
	for from, to := range map[string]string{"avc1": "avc3", "hvc1": "hev1"} {
		if rest, found := strings.CutPrefix(name, from); found {
			name = to + rest
		}
	}
	if name != "" && s.ID != avcodec.MP3 {
		return name
	}
	for _, c := range codecNames {
		if c.id == s.ID && !strings.HasPrefix(c.name, "mp4a") {
			return c.name
		}
	}
	return ""
}

// describe makes the description of a stream.
//
// Parameters:
//   - s: the stream.
//   - live: false if the stream is complete before the start.
func describe(s *avformat.Stream, live bool) *catalogTrack {
	// The specification needs a bit rate. These are high estimates if it is not known.
	const videoEstimate, audioEstimate = 50_000_000, 1_000_000
	t := &catalogTrack{
		Name: strconv.Itoa(s.Index), Packaging: "loc", Live: live, RenderGroup: 1, Codec: nameOf(s), BitRate: s.BitRate, Timescale: int64(s.TimeBase.Den),
	}
	if language, found := s.Metadata.Get("language"); found && language != "und" {
		t.Language = language
	}
	if s.Type == avcodec.Video {
		t.Role, t.Width, t.Height = "video", s.Width, s.Height
		if t.FrameRate = s.AverageRate.Float(); s.AverageRate.Num <= 0 || s.AverageRate.Den <= 0 {
			t.FrameRate = 25
		}
		if t.BitRate <= 0 {
			t.BitRate = videoEstimate
		}
		return t
	}
	t.Role, t.SampleRate, t.Channels = "audio", s.SampleRate, strconv.Itoa(s.Layout.Channels)
	if t.BitRate <= 0 {
		t.BitRate = audioEstimate
	}
	return t
}

// addHeader adds the extradata of a track to the catalog.
//
// Parameters:
//   - t: the track.
//   - data: the extradata. If it is empty, the function does nothing.
func (c *catalog) addHeader(t *catalogTrack, data []byte) {
	if len(data) == 0 {
		return
	}
	t.HeaderName = "header" + t.Name
	c.Headers = append(c.Headers, &header{t.HeaderName, inlineHeader, base64.StdEncoding.EncodeToString(data)})
}

// headerOf returns the extradata of a track, or nil.
//
// Parameters:
//   - t: the track.
//   - p: the properties of the track.
func (c *catalog) headerOf(t *catalogTrack, p properties) ([]byte, error) {
	for _, h := range c.Headers {
		if h.ID == t.HeaderName && h.Type == inlineHeader {
			data, err := base64.StdEncoding.DecodeString(h.Data)
			if err != nil {
				return nil, fmt.Errorf("MoQ: the header of the track %q is not correct: %w", t.Name, err)
			}
			return data, nil
		}
	}
	return configOf(p), nil
}

// parameters returns the format of a track.
//
// Parameters:
//   - id: the codec.
//   - extradata: the extradata, or nil.
func (t *catalogTrack) parameters(id avcodec.ID, extradata []byte) (avcodec.Parameters, error) {
	p := avcodec.Parameters{Type: id.Info().Type, ID: id, BitRate: t.BitRate, Extradata: extradata}
	if p.Type == avcodec.Video {
		p.Width, p.Height = t.Width, t.Height
		return p, nil
	}
	channels, _ := strconv.Atoi(t.Channels)
	p.SampleRate = t.SampleRate
	if channels > 0 {
		p.Layout = avutil.DefaultLayout(channels)
	}
	switch id {
	case avcodec.AAC:
		if len(extradata) == 0 {
			p.Extradata = audioConfig(t.Codec, t.SampleRate, channels)
		}
		return p, isom.ReadAudioConfig(&p)
	case avcodec.FLAC:
		// In WebCodecs, the header of the file is before the information about the stream.
		const fileHeader, blockHeader = "fLaC", 4
		if text := string(extradata); strings.HasPrefix(text, fileHeader) && len(text) > len(fileHeader)+blockHeader {
			p.Extradata = extradata[len(fileHeader)+blockHeader:]
		}
	}
	return p, nil
}

// audioConfig makes the extradata of AAC. Refer to ISO/IEC 14496-3, section 1.6.2.1.
//
// Parameters:
//   - codec: the name in the catalog. It ends with the type of AAC, such as "mp4a.40.2".
//   - rate: the sample rate.
//   - channels: the number of channels.
func audioConfig(codec string, rate, channels int) []byte {
	const lowComplexity, otherRate, mostObjects = 2, 15, 31
	kind, err := strconv.Atoi(codec[strings.LastIndexByte(codec, '.')+1:])
	if err != nil || kind <= 0 || kind >= mostObjects {
		kind = lowComplexity
	}
	w := bitio.NewWriter(nil)
	w.Bits(5, uint32(kind))
	if index := slices.Index(mpeg4audio.SampleRates[:], rate); index >= 0 {
		w.Bits(4, uint32(index))
	} else {
		w.Bits(4, otherRate)
		w.Bits(24, uint32(rate))
	}
	w.Bits(4, uint32(mpeg4audio.ChannelConfig(channels)))
	w.Bits(3, 0)
	return w.Bytes()
}
