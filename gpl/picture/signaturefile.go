// files with the MPEG-7 video signature
// Copyright (c) 2017 Gerion Entrup
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_signature.c in FFmpeg 9.1.

package picture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// textDigits returns the text of some numbers in a signature file.
//
// Parameters:
//   - values: the numbers.
func textDigits(values []uint8) string {
	var text strings.Builder
	for i, v := range values {
		if i > 0 {
			text.WriteString("  ")
		}
		fmt.Fprint(&text, v)
	}
	return text.String() + " "
}

// writeText writes the signature as an XML file.
//
// Parameters:
//   - name: the name of the file.
func (s *signedStream) writeText(name string) error {
	var text bytes.Buffer
	add := func(format string, values ...any) { fmt.Fprintf(&text, format+"\n", values...) }
	last := len(s.frames) - 1
	add(`<?xml version='1.0' encoding='ASCII' ?>
<Mpeg7 xmlns="urn:mpeg:mpeg7:schema:2001" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:schemaLocation="urn:mpeg:mpeg7:schema:2001 schema/Mpeg7-2001.xsd">
  <DescriptionUnit xsi:type="DescriptorCollectionType">
    <Descriptor xsi:type="VideoSignatureType">
      <VideoSignatureRegion>
        <VideoSignatureSpatialRegion>
          <Pixel>0 0 </Pixel>
          <Pixel>%d %d </Pixel>
        </VideoSignatureSpatialRegion>
        <StartFrameOfSpatialRegion>0</StartFrameOfSpatialRegion>
        <MediaTimeUnit>%d</MediaTimeUnit>
        <MediaTimeOfSpatialRegion>
          <StartMediaTimeOfSpatialRegion>0</StartMediaTimeOfSpatialRegion>
          <EndMediaTimeOfSpatialRegion>%d</EndMediaTimeOfSpatialRegion>
        </MediaTimeOfSpatialRegion>`, s.width-1, s.height-1, s.timeBase.Den/s.timeBase.Num, uint64(s.frames[last].pts))
	for _, segment := range s.segments {
		add(`        <VSVideoSegment>
          <StartFrameOfSegment>%d</StartFrameOfSegment>
          <EndFrameOfSegment>%d</EndFrameOfSegment>
          <MediaTimeOfSegment>
            <StartMediaTimeOfSegment>%d</StartMediaTimeOfSegment>
            <EndMediaTimeOfSegment>%d</EndMediaTimeOfSegment>
          </MediaTimeOfSegment>`, segment.first, segment.last, uint64(s.frames[segment.first].pts), uint64(s.frames[segment.last].pts))
		for _, set := range segment.sets {
			var bits [setSize]uint8
			for i := range bits {
				bits[i] = set[i/8] >> (7 - i%8) & 1
			}
			add("          <BagOfWords>%s</BagOfWords>", textDigits(bits[:]))
		}
		add("        </VSVideoSegment>")
	}
	for _, frame := range s.frames {
		var elements [signatureElements]uint8
		for i := range elements {
			elements[i] = frame.elements[i/signatureDigits] / signaturePowers[i%signatureDigits] % 3
		}
		add(`        <VideoFrame>
          <MediaTimeOfFrame>%d</MediaTimeOfFrame>
          <FrameConfidence>%d</FrameConfidence>
          <Word>%s</Word>
          <FrameSignature>%s</FrameSignature>
        </VideoFrame>`, uint64(frame.pts), frame.confidence, textDigits(frame.words[:]), textDigits(elements[:]))
	}
	add(`      </VideoSignatureRegion>
    </Descriptor>
  </DescriptionUnit>
</Mpeg7>`)
	return os.WriteFile(name, text.Bytes(), 0o666)
}

// setSize is the number of bits in a set of words.
const setSize = 243

// writeBinary writes the signature as a binary file.
//
// Parameters:
//   - name: the name of the file.
func (s *signedStream) writeBinary(name string) error {
	const frameSize = 1 + 4 + 1 + signatureWords + signatureElements/signatureDigits
	const segmentSize = 17 + (signatureWords*setSize+7)/8
	w := bitio.NewWriter(make([]byte, 128+len(s.segments)*segmentSize+len(s.frames)*frameSize))
	number := func(v int64) { w.Bits(32, uint32(v)) } // The file has only the low 32 bits of the times.
	number(1)                                         // The number of regions.
	w.Flag(true)                                      // The region has a position.
	number(0)
	w.Bits(16, uint32(uint16(s.width-1)))
	w.Bits(16, uint32(uint16(s.height-1)))
	number(0) // The first frame.
	number(int64(len(s.frames)))
	w.Bits(16, uint32(uint16(s.timeBase.Den/s.timeBase.Num)))
	w.Flag(true) // The region has a time.
	number(0)
	number(s.frames[len(s.frames)-1].pts)
	number(int64(len(s.segments)))
	for _, segment := range s.segments {
		number(int64(segment.first))
		number(int64(segment.last))
		w.Flag(true) // The segment has a time.
		number(s.frames[segment.first].pts)
		number(s.frames[segment.last].pts)
		for _, set := range segment.sets {
			for _, v := range set[:setSize/8] {
				w.Bits(8, uint32(v))
			}
			w.Bits(setSize%8, uint32(set[setSize/8]>>(8-setSize%8)))
		}
	}
	w.Flag(false) // The frames are not compressed.
	for _, frame := range s.frames {
		w.Flag(true) // The frame has a time.
		number(frame.pts)
		w.Bits(8, uint32(frame.confidence))
		w.Bits64(40, uint64(binary.BigEndian.Uint32(frame.words[:]))<<8|uint64(frame.words[4]))
		for _, v := range frame.elements {
			w.Bits(8, uint32(v))
		}
	}
	return os.WriteFile(name, w.Bytes(), 0o666)
}
