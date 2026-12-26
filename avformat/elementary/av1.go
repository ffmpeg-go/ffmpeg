// Demuxers for AV1 without a container
// Copyright (c) 2019 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavformat/av1dec.c in FFmpeg 9.1.

package elementary

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	for _, d := range []avformat.DemuxerDescriptor{
		{
			Descriptor: avformat.Descriptor{Name: "av1", LongName: "AV1 Annex B"}, Probe: probeAnnexB,
			Open: openUnits(avcodec.AV1, "av1_frame_merge", func(r *avformat.Reader) unitReader { return &annexB{reader: r} }),
		},
		{
			Descriptor: avformat.Descriptor{Name: "obu", LongName: "AV1 low overhead OBU"}, Probe: probeOBU, NoByteSeek: true,
			Open: openUnits(avcodec.AV1, "av1_frame_merge", func(r *avformat.Reader) unitReader { return lowOverhead{r} }),
		},
	} {
		d.Extensions, d.Options = []string{"obu"}, []string{"framerate"}
		d.GenericIndex, d.NoTimestamps = true, true
		avformat.RegisterDemuxer(&d)
	}
}

// readSize reads the size of a part of a file with sizes, and checks it.
//
// Parameters:
//   - r: the reader.
//   - limit: the number of bytes that remain in the larger part.
//
// The results are the size and the number of bytes that it uses. The error is io.EOF if there are no more bytes.
func readSize(r *avformat.Reader, limit int64) (size int64, used int64, err error) {
	bad := fmt.Errorf("the size of an AV1 unit is not correct: %w", avutil.ErrInvalidData)
	for shift := 0; ; shift += 7 {
		b := r.Byte()
		if r.EOF() {
			if err := r.Err(); err != nil {
				return 0, 0, err
			}
			if used == 0 {
				return 0, 0, io.EOF
			}
			return 0, 0, bad
		}
		used++
		size |= int64(b&0x7F) << shift
		if size > math.MaxUint32 || used == 8 && b&0x80 != 0 {
			return 0, 0, bad
		}
		if b&0x80 == 0 {
			break
		}
	}
	if size+used > limit {
		return 0, 0, bad
	}
	return size, used, nil
}

// annexB reads a file in which a size is before each temporal unit, before each frame unit, and before each unit.
type annexB struct {
	reader          *avformat.Reader
	position        int64 // The start of the temporal unit.
	temporal, frame int64 // The number of bytes that remain in the temporal unit and in the frame unit.
}

// readUnit implements [unitReader].
func (a *annexB) readUnit(p *avcodec.Packet) error {
	if a.temporal == 0 {
		start := a.reader.Tell()
		size, _, err := readSize(a.reader, math.MaxInt64)
		if err != nil {
			return err
		}
		a.position, a.temporal = start, size
	}
	if a.frame == 0 {
		size, used, err := readSize(a.reader, a.temporal)
		if err != nil {
			return unexpected(err)
		}
		a.frame, a.temporal = size, a.temporal-used
	}
	size, used, err := readSize(a.reader, a.frame)
	if err != nil {
		return unexpected(err)
	}
	if err := a.reader.ReadPacket(p, int(size)); err != nil {
		return unexpected(err)
	}
	if p.Corrupt {
		return unexpected(io.EOF)
	}
	p.Position = a.position
	a.frame, a.temporal = a.frame-size-used, a.temporal-size-used
	return nil
}

// reset implements [unitReader].
func (a *annexB) reset() { a.frame, a.temporal = 0, 0 }

// lowOverhead reads a file that contains only units. The header of each unit has its size.
type lowOverhead struct{ reader *avformat.Reader }

// readUnit implements [unitReader].
func (l lowOverhead) readUnit(p *avcodec.Packet) error {
	header := l.reader.Peek(maxUnitHeader)
	if len(header) == 0 {
		if err := l.reader.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	_, start, size, ok := readSizedHeader(header)
	if !ok {
		return fmt.Errorf("the header of an AV1 unit is not correct: %w", avutil.ErrInvalidData)
	}
	if err := l.reader.ReadPacket(p, start+size); err != nil {
		return err
	}
	if p.Corrupt {
		return unexpected(io.EOF)
	}
	return nil
}

// reset implements [unitReader].
func (lowOverhead) reset() {}

// maxUnitHeader is the largest number of bytes in the header of a unit, with its size.
const maxUnitHeader = 2 + 8

// readSizedHeader reads the header of a unit that has a size. The data can end before the end of the unit.
//
// Parameters:
//   - data: the start of the unit.
//
// The results are the type, the number of bytes in the header, and the number of bytes after it.
func readSizedHeader(data []byte) (kind av1.UnitType, start, size int, ok bool) {
	r := bitio.NewReader(data[:min(len(data), maxUnitHeader)])
	forbidden := r.Flag()
	kind = av1.UnitType(r.Bits(4))
	extended, sized := r.Flag(), r.Flag()
	r.Skip(1)
	if extended {
		r.Skip(8)
	}
	length := r.LEB128()
	start = r.Position() / 8
	if forbidden || !sized || r.Left() < 0 || length+int64(start) > math.MaxInt32 {
		return 0, 0, 0, false
	}
	return kind, start, int(length), true
}

// scoreUnits calculates the probability of an AV1 file from the types of its units.
type scoreUnits struct{ hasSequence bool }

// next adds a unit. If the result known is false, the next unit is necessary.
//
// Parameters:
//   - kind: the type of the unit.
func (s *scoreUnits) next(kind av1.UnitType) (score int, known bool) {
	switch kind {
	case av1.SequenceHeader:
		s.hasSequence = true
		return 0, false
	case av1.Metadata, av1.Padding:
		return 0, false
	case av1.Frame, av1.FrameHeader:
		if s.hasSequence {
			return avformat.ProbeScoreExtension + 1, true
		}
	}
	return 0, true
}

// probeOBU examines the start of a file that contains only units. The first unit must be a temporal delimiter.
//
// Parameters:
//   - data: the start of the file.
func probeOBU(data []byte) int {
	kind, start, size, ok := readSizedHeader(data)
	if !ok || kind != av1.TemporalDelimiter || size != 0 {
		return 0
	}
	var units scoreUnits
	for {
		data = data[min(start+size, len(data)):]
		if kind, start, size, ok = readSizedHeader(data); !ok || size == 0 {
			return 0
		}
		if score, known := units.next(kind); known {
			return score
		}
	}
}

// probeAnnexB examines the start of a file with sizes. The first unit must be a temporal delimiter.
//
// Parameters:
//   - data: the start of the file.
func probeAnnexB(data []byte) int {
	// takeSize reads a size and removes it from the data. The size is negative if it is not correct.
	takeSize := func(limit int64) (size, used int64) {
		number, n := binary.Uvarint(data)
		if n <= 0 || n > 8 || number > math.MaxUint32 || int64(number)+int64(n) > limit {
			return -1, 0
		}
		data = data[n:]
		return int64(number), int64(n)
	}
	temporal, _ := takeSize(math.MaxInt64)
	if temporal < 0 {
		return 0
	}
	frame, _ := takeSize(temporal)
	var units scoreUnits
	for isFirst := true; frame > 0; isFirst = false {
		size, used := takeSize(frame)
		if size < 0 || size >= int64(len(data)) {
			return 0
		}
		u, err := av1.ReadUnit(data[:size])
		if err != nil {
			return 0
		}
		data, frame = data[size:], frame-size-used
		if isFirst {
			if u.Type != av1.TemporalDelimiter || len(u.Payload) > 0 {
				return 0
			}
			continue
		}
		if score, known := units.next(u.Type); known {
			return score
		}
	}
	return 0
}
