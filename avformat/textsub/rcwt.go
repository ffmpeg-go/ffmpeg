// RCWT files with closed captions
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

// Ported to Go from libavformat/rcwtdec.c and libavformat/rcwtenc.c in FFmpeg 9.1.

package textsub

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// rawCaptionsHeader is the header of the files that the muxer writes. The bytes are the magic number (3 bytes), the program (2),
// its version (1), the version of the format (2) and three bytes with no function.
const rawCaptionsHeader = "\xCC\xCC\xED\xFF\x00\x60\x00\x01\x00\x00\x00"

const mostRawCaptions = 65535 // The largest number of captions with the same time.

// hasRawCaptionsVersion tells if a header has the only known version of the format.
//
// Parameters:
//   - header: the header.
func hasRawCaptionsVersion(header []byte) bool {
	return len(header) >= len(rawCaptionsHeader) && string(header[6:8]) == rawCaptionsHeader[6:8]
}

func init() {
	d := avformat.Descriptor{Name: "rcwt", LongName: "RCWT (Raw Captions With Time)"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Discontinuous: true, Probe: probeRawCaptions, Open: openRawCaptions})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, SubtitleCodec: captions, OneStreamPerType: true, OnlyUsualCodecs: true, GlobalHeader: true,
		VariableRate: true, EqualTimes: true, New: newRawCaptionsMuxer,
	})
}

// probeRawCaptions is the Probe function for RCWT.
//
// Parameters:
//   - start: the first bytes of the file.
func probeRawCaptions(start []byte) int {
	if len(start) > len(rawCaptionsHeader) && string(start[:3]) == rawCaptionsHeader[:3] && hasRawCaptionsVersion(start) {
		return avformat.ProbeScoreExtension
	}
	return 0
}

// openRawCaptions reads an RCWT file. It has groups of captions that start with their time and their number.
//
// Parameters:
//   - in: the input.
func openRawCaptions(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	if !hasRawCaptionsVersion(in.Reader.Next(len(rawCaptionsHeader))) {
		return nil, fmt.Errorf("rcwt: the header or the version of the format is not correct: %w", avutil.ErrInvalidData)
	}
	addStream(in, captions, milliseconds)
	q := &queue{}
	for !in.Reader.EOF() {
		position := in.Reader.Tell()
		start, count := int64(in.Reader.Uint64(binary.LittleEndian)), int(in.Reader.Uint16(binary.LittleEndian))
		if count == 0 {
			continue
		}
		p := q.add(nil, position, start, 0)
		if err := in.Reader.ReadPacket(p, count*captionSize); err != nil {
			return nil, err
		}
		p.Position = position
	}
	q.complete(in)
	return q, nil
}

// rawCaptionsMuxer writes RCWT files.
type rawCaptionsMuxer struct {
	fileMuxer
	group []byte // The captions with the same time that are not in the file yet.
	time  int64  // The time of these captions.
}

// newRawCaptionsMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
func newRawCaptionsMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	out.Streams[0].TimeBase = milliseconds
	return &rawCaptionsMuxer{fileMuxer: fileMuxer{out}, time: avutil.NoTimestamp}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *rawCaptionsMuxer) WriteHeader() error {
	m.out.Writer.WriteString(rawCaptionsHeader)
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *rawCaptionsMuxer) WritePacket(p *avcodec.Packet) error {
	if len(p.Data) < captionSize {
		return nil
	}
	if p.PTS != m.time {
		m.flush()
		m.time = p.PTS
	}
	if p.PTS == avutil.NoTimestamp {
		m.out.Warn("Ignoring CC packet with no PTS")
		return nil
	}
	for data := p.Data; len(data) >= captionSize; {
		if len(m.group) == mostRawCaptions*captionSize {
			m.out.Warn("Starting new cluster due to size")
			m.flush() // As in FFmpeg, the other captions of the packet lose their time.
		}
		const valid, typeMask, startOfPacket = 4, 3, 3
		if data[0]&valid == 0 && data[0]&typeMask != startOfPacket {
			data = data[1:]
			continue
		}
		m.group = append(m.group, data[:captionSize]...)
		data = data[captionSize:]
	}
	return nil
}

// flush writes the captions of the group to the file.
func (m *rawCaptionsMuxer) flush() {
	if len(m.group) > 0 {
		w := m.out.Writer
		w.Uint64(uint64(m.time))
		w.Uint16(uint16(len(m.group) / captionSize))
		w.Write(m.group)
	}
	m.group, m.time = m.group[:0], avutil.NoTimestamp
}

// WriteTrailer implements [avformat.Muxer].
func (m *rawCaptionsMuxer) WriteTrailer() error {
	m.flush()
	return nil
}
