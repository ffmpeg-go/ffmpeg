// The muxer for HTTP Dynamic Streaming
// Copyright (c) 2013 Martin Storsjo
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

// Ported to Go from libavformat/hdsenc.c in FFmpeg 9.1.

// Package hds writes streams for HTTP Dynamic Streaming, the format of the Flash Player.
package hds

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/flv" // For the contents of the fragments.
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "hds", LongName: "HDS Muxer", Options: publish.FragmentOptions},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.H264, GlobalHeader: true, NoFile: true, New: newMuxer,
	})
}

// timescale is the number of time units in one second. The FLV format always has it.
const timescale = 1000

// rendition is a part of the output that has its own files. It has at most one video stream and one audio stream.
type rendition struct {
	name               string // The start of the addresses of its files.
	inner              *avformat.Output
	first              int // The position of its first stream in the output.
	bitRate            int64
	hasVideo, hasAudio bool

	metadata       []byte   // The contents of the first script tag.
	configurations [][]byte // The tags with the configurations of the codecs. Each fragment starts with them.

	fragments   []publish.Fragment
	complete    int   // The number of complete fragments, with the deleted ones.
	hasPackets  bool  // The present fragment has packets.
	start, last int64 // The time of the present fragment and of the last packet.
	fileStart   int64 // The time for the configurations in the present fragment.
}

// muxer writes the files.
type muxer struct {
	publish.Fragmenter
	out        *avformat.Output
	renditions []*rendition
}

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out}
	if err := m.Fragmenter.Open(out, options, 10_000_000); err != nil {
		return nil, err
	}
	for _, s := range out.Streams {
		if err := m.addStream(s); err != nil {
			return nil, err
		}
	}
	for _, r := range m.renditions {
		if err := out.StartNested(r.inner, map[string]string{}); err != nil {
			return nil, err
		}
		for i, own := range r.inner.Streams {
			out.Streams[r.first+i].TimeBase = own.TimeBase
		}
		if err := r.readHeader(r.inner.Writer.Contents()); err != nil {
			return nil, err
		}
		r.inner.Writer.Reset()
		if !r.hasVideo && !m.HasShortest() {
			out.Warn("No video stream in " + r.name + " and no min frag duration set")
		}
	}
	return m, nil
}

// addStream adds a stream to the last rendition. If that has such a stream, the function starts a new rendition.
//
// Parameters:
//   - s: the stream.
func (m *muxer) addStream(s *avformat.Stream) error {
	if s.BitRate == 0 {
		return fmt.Errorf("no bit rate set for stream %d", s.Index)
	}
	if s.Type != avcodec.Video && s.Type != avcodec.Audio {
		return fmt.Errorf("unsupported stream type in stream %d", s.Index)
	}
	isVideo, count := s.Type == avcodec.Video, len(m.renditions)
	if count == 0 || isVideo && m.renditions[count-1].hasVideo || !isVideo && m.renditions[count-1].hasAudio {
		format, err := avformat.MuxerByName("flv")
		if err != nil {
			return err
		}
		m.renditions = append(m.renditions, &rendition{
			name: fmt.Sprintf("%s/stream%d", m.out.Address, count), inner: m.out.Nested(format), first: s.Index,
		})
		count++
	}
	r := m.renditions[count-1]
	r.hasVideo, r.hasAudio = r.hasVideo || isVideo, r.hasAudio || !isVideo
	r.bitRate += s.BitRate
	r.inner.Copy(s).Tag = 0
	return nil
}

// readHeader gets the metadata and the configurations from the start of an FLV file.
//
// Parameters:
//   - data: the start of the file.
func (r *rendition) readHeader(data []byte) error {
	const fileHeader, tagHeader, tagEnd = 13, 11, 4
	const audio, video, script = 8, 9, 18
	incorrect := fmt.Errorf("the header of the FLV data is not correct: %w", avutil.ErrInvalidData)
	if len(data) < fileHeader {
		return incorrect
	}
	for data = data[fileHeader:]; len(data) >= tagHeader+tagEnd; {
		size := int(binary.BigEndian.Uint32(data)&0xFFFFFF) + tagHeader + tagEnd
		if size > len(data) {
			return incorrect
		}
		switch data[0] {
		case audio, video:
			r.configurations = append(r.configurations, slices.Clone(data[:size]))
		case script:
			if r.metadata != nil {
				return incorrect
			}
			r.metadata = slices.Clone(data[tagHeader : size-tagEnd])
		}
		data = data[size:]
	}
	if r.metadata == nil || len(r.configurations) > 2 {
		return incorrect
	}
	return nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	for _, r := range m.renditions {
		if err := m.writeBootstrap(r, false); err != nil {
			return err
		}
	}
	return m.writeManifest(false)
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	index := slices.IndexFunc(m.renditions, func(r *rendition) bool { return p.Stream < r.first+len(r.inner.Streams) })
	r := m.renditions[index]
	if m.Begins(p, r.hasVideo, r.complete) && r.hasPackets {
		if err := m.finishFragment(r, p.DTS, false); err != nil {
			return err
		}
	}
	if !r.hasPackets {
		r.start, r.hasPackets = p.DTS, true
	}
	r.last = p.DTS
	return avformat.Forward(r.inner, p.Stream-r.first, p, m.out.Streams[p.Stream].TimeBase)
}

// finishFragment writes the file of the present fragment and the list of the fragments.
//
// Parameters:
//   - r: the rendition.
//   - end: the time of the subsequent fragment.
//   - final: the stream is complete.
func (m *muxer) finishFragment(r *rendition, end int64, final bool) error {
	if !r.hasPackets {
		return nil
	}
	r.hasPackets = false
	parts := [][]byte{nil}
	for _, tag := range r.configurations {
		// Bytes 4 to 6 are the low bits of the time, and byte 7 is its high bits.
		binary.BigEndian.PutUint32(tag[4:], uint32(r.fileStart)<<8|uint32(r.fileStart>>24)&0x7F)
		parts = append(parts, tag)
	}
	parts = append(parts, r.inner.Writer.Contents())
	parts[0] = box("mdat", parts...)[:8] // Only the header, because the parts follow it in the file.

	r.complete++
	address := fmt.Sprintf("%sSeg1-Frag%d", r.name, r.complete)
	if err := m.Write(address, true, parts...); err != nil {
		return err
	}
	r.inner.Writer.Reset()
	r.fileStart = end
	r.fragments = append(r.fragments, publish.Fragment{
		Number: r.complete, Start: r.start, Duration: max(end-r.start, 1), Files: []string{address},
	})
	r.fragments = m.Trim(r.fragments, 0, final)
	return m.writeBootstrap(r, final)
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	var err error
	files := []string{m.manifest()}
	for _, r := range m.renditions {
		err = errors.Join(err, m.finishFragment(r, r.last, true))
		files = append(files, r.bootstrap())
	}
	err = errors.Join(err, m.writeManifest(true))
	m.Clean(append(files, m.out.Address)...)
	return err
}

// box makes a box. The number of bytes comes first.
//
// Parameters:
//   - kind: the type with 4 characters.
//   - parts: the contents.
func box(kind string, parts ...[]byte) []byte {
	contents := bytes.Join(parts, nil)
	b := binary.BigEndian.AppendUint32(nil, uint32(len(contents)+8))
	return append(append(b, kind...), contents...)
}

// bootstrap returns the address of the list of the fragments.
func (r *rendition) bootstrap() string { return r.name + ".abst" }

// writeBootstrap writes the list of the fragments. A server must send it with the type "binary/octet".
//
// Parameters:
//   - r: the rendition.
//   - final: the stream is complete.
func (m *muxer) writeBootstrap(r *rendition, final bool) error {
	order := binary.BigEndian
	shown := r.fragments
	if m.Window > 0 {
		shown = shown[max(len(shown)-m.Window, 0):]
	}
	live, perSegment, now := byte(0x20), uint32(0xFFFFFFFF), int64(0)
	if count := len(r.fragments); count > 0 {
		now = r.fragments[count-1].Start
	}
	if final {
		live, perSegment, now = 0, uint32(r.complete), r.last
	}

	segments := make([]byte, 4+1)              // The version, the flags, and the number of quality entries.
	segments = order.AppendUint32(segments, 1) // The number of entries.
	segments = order.AppendUint32(segments, 1) // The first segment.
	segments = order.AppendUint32(segments, perSegment)

	runs := order.AppendUint32(make([]byte, 4), timescale)
	runs = order.AppendUint32(append(runs, 0), uint32(len(shown)))
	for _, f := range shown {
		runs = order.AppendUint32(runs, uint32(f.Number))
		runs = order.AppendUint64(runs, uint64(f.Start))
		runs = order.AppendUint32(runs, uint32(f.Duration))
	}

	head := order.AppendUint32(make([]byte, 4), uint32(r.complete)) // The version of the list.
	head = order.AppendUint32(append(head, live), timescale)
	head = order.AppendUint64(head, uint64(now))
	// These fields are zero: the SMPTE time code, the name, the servers, the qualities, the data for DRM, and the metadata.
	head = append(head, make([]byte, 8+5)...)
	const tables = 1
	return m.Write(r.bootstrap(), true, box("abst", head, []byte{tables}, box("asrt", segments), []byte{tables}, box("afrt", runs)))
}

// manifest returns the address of the manifest.
func (m *muxer) manifest() string { return m.out.Address + "/index.f4m" }

// writeManifest writes the manifest.
//
// Parameters:
//   - final: the stream is complete.
func (m *muxer) writeManifest(final bool) error {
	var b bytes.Buffer
	kind := "live"
	if final {
		kind = "recorded"
	}
	b.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<manifest xmlns=\"http://ns.adobe.com/f4m/1.0\">\n")
	address := m.out.Address
	fmt.Fprintf(&b, "\t<id>%s</id>\n", address[strings.LastIndexByte(address, '/')+1:])
	fmt.Fprintf(&b, "\t<streamType>%s</streamType>\n\t<deliveryType>streaming</deliveryType>\n", kind)
	if final {
		fmt.Fprintf(&b, "\t<duration>%f</duration>\n", float64(m.renditions[0].last)*m.out.Streams[0].TimeBase.Float())
	}
	for i, r := range m.renditions {
		fmt.Fprintf(&b, "\t<bootstrapInfo profile=\"named\" url=\"stream%d.abst\" id=\"bootstrap%d\" />\n", i, i)
		fmt.Fprintf(&b, "\t<media bitrate=\"%d\" url=\"stream%d\" bootstrapInfoId=\"bootstrap%d\">\n", r.bitRate/1000, i, i)
		fmt.Fprintf(&b, "\t\t<metadata>%s</metadata>\n\t</media>\n", base64.StdEncoding.EncodeToString(r.metadata))
	}
	b.WriteString("</manifest>\n")
	return m.Write(m.manifest(), true, b.Bytes())
}
