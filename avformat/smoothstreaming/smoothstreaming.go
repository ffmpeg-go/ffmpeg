// The muxer for Smooth Streaming
// Copyright (c) 2012 Martin Storsjo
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

// Ported to Go from libavformat/smoothstreamingenc.c in FFmpeg 9.1.

// Package smoothstreaming writes streams for the web players of Microsoft.
package smoothstreaming

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/mov" // For the contents of the fragments.
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "smoothstreaming", LongName: "Smooth Streaming Muxer",
			Options: append([]string{"lookahead_count"}, publish.FragmentOptions...),
		},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.H264, GlobalHeader: true, NoFile: true, New: newMuxer,
	})
}

// codec describes a codec in the manifest.
type codec struct {
	code string
	tag  int // The code of an audio codec in WAV files.
}

// codecs has the codecs that the players know.
var codecs = map[avcodec.ID]codec{
	avcodec.H264: {code: "H264"}, "vc1": {code: "WVC1"}, avcodec.AAC: {"AACL", 0xFF}, "wmapro": {"WMAP", 0x162},
}

// rendition is one stream with its files.
type rendition struct {
	*avformat.Stream
	inner      *avformat.Output
	file       *fragmentFile
	codec      codec
	configured string // The configuration of the codec as hexadecimal digits.
	hasPackets bool   // The present fragment has packets.
}

// muxer writes the files.
type muxer struct {
	publish.Fragmenter
	out        *avformat.Output
	lookahead  int // The number of fragments for which a fragment knows the time.
	renditions []*rendition
	hasVideo   bool
	complete   int // The number of complete fragments.
}

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, lookahead: options.Int("lookahead_count", 2, 0, math.MaxInt32)}
	if err := m.Fragmenter.Open(out, options, 5_000_000); err != nil {
		return nil, err
	}
	for _, s := range out.Streams {
		r, err := m.open(s)
		if err != nil {
			return nil, err
		}
		m.renditions = append(m.renditions, r)
		m.hasVideo = m.hasVideo || s.Type == avcodec.Video
	}
	if !m.hasVideo && !m.HasShortest() {
		return nil, errors.New("no video stream and no min frag duration set")
	}
	return m, nil
}

// open starts the files of a stream.
//
// Parameters:
//   - s: the stream.
func (m *muxer) open(s *avformat.Stream) (*rendition, error) {
	r := &rendition{Stream: s, file: &fragmentFile{}}
	level := strconv.FormatInt(s.BitRate, 10)
	if s.BitRate == 0 {
		m.out.Warn(fmt.Sprintf("No bit rate set for stream %d", s.Index))
		level = fmt.Sprintf("Tmp_%d", s.Index) // The first fragment gives the bit rate.
	}
	r.file.directory = m.directory(level)
	if err := publish.MakeOneDirectory(r.file.directory); err != nil {
		return nil, err
	}
	format, err := avformat.MuxerByName("ismv")
	if err != nil {
		return nil, err
	}
	r.inner = m.out.Nested(format)
	r.inner.Copy(s).Tag = s.Tag
	r.inner.Writer = avformat.NewWriter(r.file)
	options := map[string]string{"ism_lookahead": strconv.Itoa(m.lookahead), "movflags": "+frag_custom"}
	if err := errors.Join(m.out.StartNested(r.inner, options), r.inner.Writer.Flush()); err != nil {
		return nil, err
	}
	s.TimeBase = r.inner.Streams[0].TimeBase

	known := false
	if r.codec, known = codecs[s.ID]; !known {
		return nil, fmt.Errorf("unsupported %s codec %s: %w", s.Type, s.ID, avutil.ErrUnsupported)
	}
	r.configured = configuration(r.inner.Streams[0])
	return r, nil
}

// directory returns the address of the directory for a stream.
//
// Parameters:
//   - level: the text that identifies the stream.
func (m *muxer) directory(level string) string {
	return m.out.Address + "/QualityLevels(" + level + ")"
}

// configuration returns the configuration of the codec for the manifest.
//
// Parameters:
//   - s: the stream.
func configuration(s *avformat.Stream) string {
	data := s.Extradata
	if len(data) == 0 {
		return "(null)" // As in FFmpeg.
	}
	if s.ID == avcodec.H264 && !nal.HasStartCode(data) {
		data = firstParameterSets(data)
	}
	return hex.EncodeToString(data)
}

// firstParameterSets returns the first parameter set of each type, with start codes, from the H.264 configuration of a MOV file.
// If the configuration is not correct, the function returns it as it is.
//
// Parameters:
//   - data: the configuration.
func firstParameterSets(data []byte) []byte {
	const header, countSize = 6, 1
	if len(data) < 11 || data[0] != 1 {
		return data
	}
	var units []byte
	for rest := data[header:]; ; rest = rest[countSize:] {
		if len(rest) < 2 {
			return data
		}
		size := int(rest[0])<<8 | int(rest[1])
		if rest = rest[2:]; len(rest) < size {
			return data
		}
		isSecond := units != nil
		units = nal.AppendLong(units, rest[:size])
		if rest = rest[size:]; isSecond {
			return units
		}
		if len(rest) < countSize {
			return data
		}
	}
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error { return m.writeManifest(false) }

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	r := m.renditions[p.Stream]
	if m.Begins(p, m.hasVideo, m.complete) && r.hasPackets {
		if err := m.finishFragments(false); err != nil {
			return err
		}
		m.complete++
	}
	r.hasPackets = true
	return avformat.Forward(r.inner, 0, p, r.TimeBase)
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	err := m.finishFragments(true)
	m.Clean(m.manifest(), m.out.Address)
	return err
}

// finishFragments writes the files of the present fragment of all streams, and the manifest.
//
// Parameters:
//   - final: the stream is complete.
func (m *muxer) finishFragments(final bool) error {
	for _, r := range m.renditions {
		if !r.hasPackets {
			continue
		}
		r.hasPackets = false
		if err := m.finishFragment(r); err != nil {
			return err
		}
	}
	for _, r := range m.renditions {
		r.file.fragments = m.Trim(r.file.fragments, m.lookahead, final)
		if final {
			m.Clean(r.file.directory)
		}
	}
	return m.writeManifest(final)
}

// finishFragment writes the files of the present fragment of a stream.
//
// Parameters:
//   - r: the stream.
func (m *muxer) finishFragment(r *rendition) error {
	if err := r.file.begin(r.inner); err != nil {
		return err
	}
	data := r.file.present
	start, duration, headerSize, err := fragmentTimes(data)
	if err != nil {
		return err
	}
	if r.BitRate == 0 {
		time := avutil.RescaleTime(duration, r.TimeBase, avutil.Microseconds)
		if time > 0 {
			r.BitRate = int64(len(data)) * 8 * int64(avutil.Microseconds.Den) / time
		}
		if r.BitRate == 0 {
			return errors.New("the bit rate of the first fragment is zero")
		}
		directory := m.directory(strconv.FormatInt(r.BitRate, 10))
		if err := publish.Rename(r.file.directory, directory); err != nil {
			return err
		}
		r.file.directory = directory
	}
	name := fmt.Sprintf("(%s=%d)", r.Type, uint64(start))
	full, information := r.file.directory+"/Fragments"+name, r.file.directory+"/FragmentInfo"+name
	if err := errors.Join(m.Write(information, false, data[:headerSize]), m.Write(full, true, data)); err != nil {
		return err
	}
	r.file.finish(publish.Fragment{Start: start, Duration: duration, Files: []string{full, information}})
	return nil
}

// manifest returns the address of the manifest.
func (m *muxer) manifest() string { return m.out.Address + "/Manifest" }

// writeManifest writes the manifest.
//
// Parameters:
//   - final: the stream is complete.
func (m *muxer) writeManifest(final bool) error {
	duration := int64(0)
	for _, r := range m.renditions {
		if count := len(r.file.fragments); final && count > 0 {
			last := r.file.fragments[count-1]
			duration = last.Start + last.Duration
		}
	}
	var b bytes.Buffer
	b.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n")
	fmt.Fprintf(&b, "<SmoothStreamingMedia MajorVersion=\"2\" MinorVersion=\"0\" Duration=\"%d\"", uint64(duration))
	if !final {
		fmt.Fprintf(&b, " IsLive=\"true\" LookAheadFragmentCount=\"%d\" DVRWindowLength=\"0\"", m.lookahead)
	}
	b.WriteString(">\n")
	m.addStreams(&b, avcodec.Video, final, func(r *rendition) string {
		return fmt.Sprintf(`MaxWidth="%d" MaxHeight="%d"`, r.Width, r.Height)
	})
	m.addStreams(&b, avcodec.Audio, final, func(r *rendition) string {
		packet := r.BlockAlign
		if packet == 0 {
			packet = 4
		}
		return fmt.Sprintf(`SamplingRate="%d" Channels="%d" BitsPerSample="16" PacketSize="%d" AudioTag="%d"`,
			r.SampleRate, r.Layout.Channels, packet, r.codec.tag)
	})
	b.WriteString("</SmoothStreamingMedia>\n")
	return m.Write(m.manifest(), true, b.Bytes())
}

// addStreams adds all streams of a type to the manifest, and the fragments of the last one.
//
// Parameters:
//   - b: the manifest.
//   - kind: the type.
//   - final: the stream is complete.
//   - describe: returns the attributes that only this type has.
func (m *muxer) addStreams(b *bytes.Buffer, kind avcodec.MediaType, final bool, describe func(r *rendition) string) {
	streams := slices.Clone(m.renditions)
	streams = slices.DeleteFunc(streams, func(r *rendition) bool { return (r.Type == avcodec.Video) != (kind == avcodec.Video) })
	if len(streams) == 0 {
		return
	}
	fragments, chunks := streams[len(streams)-1].file.fragments, 0
	if final {
		chunks = len(fragments)
	}
	if m.Window > 0 {
		chunks = min(chunks, m.Window)
	}
	fmt.Fprintf(b, "<StreamIndex Type=\"%s\" QualityLevels=\"%d\" Chunks=\"%d\" ", kind, len(streams), chunks)
	fmt.Fprintf(b, "Url=\"QualityLevels({bitrate})/Fragments(%s={start time})\">\n", kind)
	for i, r := range streams {
		fmt.Fprintf(b, "<QualityLevel Index=\"%d\" Bitrate=\"%d\" FourCC=\"%s\" %s CodecPrivateData=\"%s\" />\n",
			i, r.BitRate, r.codec.code, describe(r), r.configured)
	}
	m.addFragments(b, fragments, final)
	b.WriteString("</StreamIndex>\n")
}

// addFragments adds the list of the fragments to the manifest.
//
// Parameters:
//   - b: the manifest.
//   - fragments: the fragments.
//   - final: the stream is complete. If not, the list does not have the last fragments, because their data can change.
func (m *muxer) addFragments(b *bytes.Buffer, fragments []publish.Fragment, final bool) {
	if len(fragments) == 0 {
		return
	}
	hasNumbers := final && fragments[0].Number == 0 // The files of the first fragment exist.
	if !final {
		fragments = fragments[:max(len(fragments)-m.lookahead, 0)]
	}
	if m.Window > 0 {
		fragments = fragments[max(len(fragments)-m.Window, 0):]
	}
	for _, f := range fragments {
		if hasNumbers {
			fmt.Fprintf(b, "<c n=\"%d\" d=\"%d\" />\n", f.Number, uint64(f.Duration))
		} else {
			fmt.Fprintf(b, "<c t=\"%d\" d=\"%d\" />\n", uint64(f.Start), uint64(f.Duration))
		}
	}
}
