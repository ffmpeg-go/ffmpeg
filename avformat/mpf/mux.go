// Muxer for JPEG files with a gain map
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

// Ported to Go from libavformat/jpegmpfenc.c in FFmpeg 9.1.

package mpf

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	metadataMark     = "http://ns.adobe.com/xap/1.0/\x00"
	gainMapNamespace = "http://ns.adobe.com/hdr-gain-map/1.0/"

	// container is the metadata of the first picture for programs that do not know the standard for gain maps. The parameter is the
	// size of the gain map.
	container = `<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="Adobe XMP Core 5.1.2">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
    <rdf:Description
     xmlns:Container="http://ns.google.com/photos/1.0/container/"
     xmlns:Item="http://ns.google.com/photos/1.0/container/item/"
     xmlns:hdrgm="` + gainMapNamespace + `"
     hdrgm:Version="1.0">
      <Container:Directory>
        <rdf:Seq>
          <rdf:li rdf:parseType="Resource">
            <Container:Item
             Item:Semantic="Primary"
             Item:Mime="image/jpeg"/>
          </rdf:li>
          <rdf:li rdf:parseType="Resource">
            <Container:Item
             Item:Semantic="GainMap"
             Item:Mime="image/jpeg"
             Item:Length="%d"/>
          </rdf:li>
        </rdf:Seq>
      </Container:Directory>
    </rdf:Description>
  </rdf:RDF>
</x:xmpmeta>`
)

// source is a picture for the output.
type source struct {
	data       []byte
	extensions int    // The position in the data where the muxer can add segments.
	version    []byte // The version numbers of the gain map in the picture.

	hasMetadata bool // The picture has XMP metadata.
	hasGainInfo bool // The metadata describes a gain map.
}

// muxer writes a picture, and one gain map for it. It needs both pictures before it can write the header of the first one.
type muxer struct {
	out     *avformat.Output
	sources []source
}

// newMuxer makes the muxer. A group of streams must tell which stream is the gain map.
//
// Parameters:
//   - out: the output.
//   - options: the private options. There are none.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	if len(out.Streams) < 2 {
		out.Warn("Specified only a single stream (no-op)")
	}
	gainMap := 0
	for _, g := range out.Groups {
		v, ok := g.Parameters.(*avformat.LayeredVideo)
		if !ok || v.Kind != avformat.LayerGainMap {
			return nil, fmt.Errorf("the stream group %d has the unknown type %q", g.Index, g.Parameters.GroupName())
		}
		streams := g.Streams()
		if len(streams) != 2 || len(g.Entries) != 2 || v.Enhancement < 0 || v.Enhancement > 1 {
			return nil, fmt.Errorf("the stream group %d must have a picture and its gain map", g.Index)
		}
		base, gain := streams[1-v.Enhancement], streams[v.Enhancement]
		if base != 0 {
			return nil, fmt.Errorf("the stream 0 must be the picture for the gain map, and not the stream %d", base)
		}
		if gain == 0 || gainMap != 0 {
			return nil, errors.New("the picture can have only one gain map")
		}
		gainMap = gain
	}
	for _, s := range out.Streams {
		if s.Index != 0 && s.Index != gainMap {
			return nil, fmt.Errorf("the stream %d is not in a stream group", s.Index)
		}
	}
	return &muxer{out: out, sources: make([]source, len(out.Streams))}, options.Err()
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error { return nil }

// WritePacket implements [avformat.Muxer]. It keeps the picture until the end.
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s := &m.sources[p.Stream]
	if s.data != nil {
		return fmt.Errorf("the stream %d must have only one picture", p.Stream)
	}
	if !bytes.HasPrefix(p.Data, []byte(jpegStart)) {
		return fmt.Errorf("the data of stream %d is not a JPEG picture: %w", p.Stream, avutil.ErrInvalidData)
	}
	if err := s.examine(p.Data, p.Stream != 0); err != nil {
		return fmt.Errorf("stream %d: %w", p.Stream, err)
	}
	s.data = bytes.Clone(p.Data)
	return nil
}

// examine reads the header of a picture.
//
// Parameters:
//   - data: the picture.
//   - isGainMap: true if the picture must be a gain map.
func (s *source) examine(data []byte, isGainMap bool) error {
	const shortest = 4 // The size of a marker with the size of its segment.
	c := cursor{data, len(jpegStart)}
	position := c.position // The start of the current segment.
	err := walk(c.next, func(marker byte, segment []byte) error {
		// The new segments must be after the first segments of the types 0 and 1.
		if marker != markerAPP0 && marker != markerAPP1 && s.extensions == 0 {
			s.extensions = position
		}
		position = c.position
		switch {
		case marker == markerAPP1 && bytes.HasPrefix(segment, []byte(metadataMark)):
			s.hasMetadata, s.hasGainInfo = true, bytes.Contains(segment, []byte(gainMapNamespace))
		case marker == markerAPP2 && isGainMap && bytes.HasPrefix(segment, []byte(gainMapMark)):
			if s.version != nil {
				return fmt.Errorf("the picture has the data of two gain maps: %w", avutil.ErrInvalidData)
			}
			if s.version = bytes.Clone(segment[len(gainMapMark):]); len(s.version) < versionSize {
				return fmt.Errorf("the data of the gain map is too short: %w", avutil.ErrInvalidData)
			}
			s.version = s.version[:versionSize]
		}
		return nil
	})
	switch {
	case err == nil && s.extensions == 0:
		s.extensions = position
	case err != nil && (err != errIncomplete || len(data)-position >= shortest):
		return err
	}
	switch {
	case isGainMap && s.version == nil:
		return fmt.Errorf("the picture does not have the data of a gain map: %w", avutil.ErrInvalidData)
	case !isGainMap && s.extensions == 0:
		return errIncomplete
	}
	return nil
}

// WriteTrailer implements [avformat.Muxer]. It writes the full file.
func (m *muxer) WriteTrailer() error {
	for i, s := range m.sources {
		if s.data == nil {
			return fmt.Errorf("the stream %d has no picture", i)
		}
	}
	first := m.sources[0]
	w := m.out.Writer
	w.Write(first.data[:first.extensions])
	if len(m.sources) > 1 {
		gain := m.sources[1]
		if gain.hasGainInfo {
			if first.hasMetadata {
				m.out.Warn("the first picture already has XMP metadata; the file does not get the metadata for the gain map")
			} else {
				writeSegment(w, markerAPP1, metadataMark, fmt.Appendf(nil, container, len(gain.data)))
			}
		}
		m.writeIndex()
		writeSegment(w, markerAPP2, gainMapMark, gain.version)
	}
	w.Write(first.data[first.extensions:])
	if len(m.sources) > 1 {
		w.Write(m.sources[1].data)
	}
	return w.Err()
}

// writeSegment writes a segment of the header.
//
// Parameters:
//   - w: the output.
//   - marker: the marker.
//   - mark: the text at the start of the segment.
//   - data: the data after the text.
func writeSegment(w *avformat.Writer, marker byte, mark string, data []byte) {
	w.Byte(markerFill)
	w.Byte(marker)
	w.Big16(uint16(2 + len(mark) + len(data)))
	w.WriteString(mark)
	w.Write(data)
}

// writeIndex writes the index of the 2 pictures.
func (m *muxer) writeIndex() {
	const (
		segmentStart  = 4 // The size of the marker and the size of the segment.
		firstTag      = 8 // The position of the directory.
		entries       = firstTag + 2 + 3*12 + 4
		indexSize     = entries + 2*entrySize
		versionLength = segmentStart + len(gainMapMark) + versionSize
	)
	first, gain := &m.sources[0], &m.sources[1]
	start := m.out.Writer.Tell() // The first picture starts at the position zero.
	base := start + segmentStart + int64(len(indexMark))
	size := base + indexSize + int64(versionLength) + int64(len(first.data)-first.extensions)
	b := append([]byte("MM\x00*"), 0, 0, 0, firstTag, 0, 3)
	tag := func(id uint16, kind, count, value uint32) {
		b = big.AppendUint16(b, id)
		b = big.AppendUint16(b, uint16(kind))
		b = big.AppendUint32(b, count)
		b = big.AppendUint32(b, value)
	}
	const long, undefined = 4, 7
	tag(tagVersion, undefined, 4, big.Uint32([]byte("0100")))
	tag(tagCount, long, 1, 2)
	tag(tagEntries, undefined, 2*entrySize, entries)
	for _, value := range []uint32{
		0,                                                // There is no other directory.
		typePrimary | isParent, uint32(size), 0, 2 << 16, // The gain map is the picture 2.
		typeGainMap | isChild, uint32(len(gain.data)), uint32(size - base), 0,
	} {
		b = big.AppendUint32(b, value)
	}
	if size > math.MaxUint32 {
		m.out.Warn("the first picture is too large for the index")
	}
	writeSegment(m.out.Writer, markerAPP2, indexMark, b)
}
