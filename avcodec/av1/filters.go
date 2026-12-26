// Bitstream filters for AV1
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

// Ported to Go from libavcodec/bsf/av1_metadata.c, libavcodec/bsf/av1_frame_merge.c and libavcodec/bsf/av1_frame_split.c in
// FFmpeg 9.1.

package av1

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// mostUnits is the largest number of units in a temporal unit. There is no limit in the specification.
const mostUnits = 1 << 16

func init() {
	for _, d := range []avcodec.BitstreamFilterDescriptor{
		{
			Name: "av1_metadata", New: newMetadata, Options: []string{
				"td", "color_primaries", "transfer_characteristics", "matrix_coefficients", "color_range", "chroma_sample_position",
				"tick_rate", "num_ticks_per_picture", "delete_padding",
			},
		},
		{Name: "av1_frame_merge", New: newMerger},
		{Name: "av1_frame_split", New: newSplitter},
	} {
		d.Codecs = []avcodec.ID{avcodec.AV1}
		avcodec.RegisterBitstreamFilter(&d)
	}
}

// metadata changes the sequence headers of a stream. A negative number keeps the value of the stream.
type metadata struct {
	delimiter                   cbs.Element // The change to the temporal delimiters.
	primaries, transfer, matrix int
	fullRange, samplePosition   int
	tickRate                    avutil.Rational
	ticksPerPicture             int
	deletePadding               bool

	warn func(text string)
}

// newMetadata makes the filter av1_metadata.
//
// Parameters:
//   - format, options: refer to [avcodec.BitstreamFilterDescriptor].
func newMetadata(format *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	m := &metadata{
		delimiter: cbs.ElementOption(options, "td"),
		primaries: options.Int("color_primaries", -1, -1, 255),
		transfer:  options.Int("transfer_characteristics", -1, -1, 255),
		matrix:    options.Int("matrix_coefficients", -1, -1, 255),
		fullRange: options.NamedInt("color_range", -1, -1, 1, map[string]int{"tv": 0, "pc": 1}),
		samplePosition: options.NamedInt("chroma_sample_position", -1, -1, 3,
			map[string]int{"unknown": cspUnknown, "vertical": cspVertical, "colocated": cspColocated}),
		tickRate:        avutil.Option(options, "tick_rate", avutil.Rational{}, avutil.ParseRational),
		ticksPerPicture: options.Int("num_ticks_per_picture", -1, -1, math.MaxInt32),
		deletePadding:   options.Bool("delete_padding", false),
		warn:            format.Warn,
	}
	if err := options.Err(); err != nil {
		return nil, err
	}
	return cbs.NewFilter(format, m.update)
}

// update is a [cbs.Update].
func (m *metadata) update(units []cbs.Unit, p *avcodec.Packet) ([]cbs.Unit, error) {
	for _, u := range units {
		if UnitType(u.Type) == SequenceHeader {
			m.updateSequence(u.Content.(*OBU).SequenceHeader)
		}
	}
	isDelimiter := func(u cbs.Unit) bool { return UnitType(u.Type) == TemporalDelimiter }
	switch {
	case len(units) > 0 && isDelimiter(units[0]):
		if m.delimiter == cbs.Remove {
			units = units[1:]
		}
	case p != nil && m.delimiter == cbs.Insert:
		delimiter := &OBU{Header: RawOBUHeader{Type: int(TemporalDelimiter)}}
		units = slices.Insert(units, 0, cbs.Unit{Type: int(TemporalDelimiter), Content: delimiter})
	}
	if m.deletePadding {
		units = slices.DeleteFunc(units, func(u cbs.Unit) bool { return UnitType(u.Type) == Padding })
	}
	return units, nil
}

// updateSequence changes a sequence header.
//
// Parameters:
//   - h: the header.
func (m *metadata) updateSequence(h *RawSequenceHeader) {
	color := &h.ColorConfig
	for _, field := range []struct {
		target *int
		value  int
	}{
		{&color.ColorPrimaries, m.primaries}, {&color.TransferCharacteristics, m.transfer}, {&color.MatrixCoefficients, m.matrix},
	} {
		if field.value >= 0 {
			color.ColorDescriptionPresentFlag = true
			*field.target = field.value
		}
	}
	switch {
	case m.fullRange < 0:
	case color.isSRGB():
		m.warn("Warning: color_range cannot be set on RGB streams encoded in BT.709 sRGB.")
	default:
		color.ColorRange = m.fullRange == 1
	}
	switch {
	case m.samplePosition < 0:
	case color.MonoChrome || !color.SubsamplingX || !color.SubsamplingY:
		m.warn("Warning: chroma_sample_position can only be set for 4:2:0 streams.")
	default:
		color.ChromaSamplePosition = m.samplePosition
	}
	if m.tickRate.Num != 0 {
		h.TimingInfoPresentFlag = true
		h.TimingInfo.TimeScale, h.TimingInfo.NumUnitsInDisplayTick = m.tickRate.Num, m.tickRate.Den
		if m.ticksPerPicture > 0 {
			h.TimingInfo.EqualPictureInterval = true
			h.TimingInfo.NumTicksPerPictureMinus1 = m.ticksPerPicture - 1
		}
	}
}

// merger puts all units of a temporal unit in one packet.
type merger struct {
	input, output stream
	units         []cbs.Unit      // The units of the temporal unit that is not complete.
	packet        *avcodec.Packet // It gives the times and the position to the temporal unit. It is nil if there is none.
}

// newMerger makes the filter av1_frame_merge.
func newMerger(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) {
	return &merger{input: newStream(), output: newStream()}, nil
}

// Filter implements [avcodec.BitstreamFilter].
func (m *merger) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	err := m.filter(p, emit)
	if err != nil {
		m.Flush()
	}
	return err
}

// filter does the work of Filter, but does not discard the data after an error.
//
// Parameters:
//   - p, emit: refer to [avcodec.BitstreamFilter].
func (m *merger) filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil {
		return m.send(emit)
	}
	// The units use the data until the temporal unit is complete.
	units, err := m.input.Read(bytes.Clone(p.Data), false)
	if err != nil {
		return err
	}
	isDelimiter := func(u cbs.Unit) bool { return UnitType(u.Type) == TemporalDelimiter }
	switch {
	case len(units) == 0:
		return fmt.Errorf("the packet has no AV1 units: %w", avutil.ErrInvalidData)
	case len(m.units) == 0 && !isDelimiter(units[0]):
		return fmt.Errorf("the first AV1 unit is not a temporal delimiter: %w", avutil.ErrInvalidData)
	case slices.ContainsFunc(units[1:], isDelimiter):
		return fmt.Errorf("a temporal delimiter is in the middle of a packet: %w", avutil.ErrInvalidData)
	}
	if isDelimiter(units[0]) {
		if err := m.send(emit); err != nil {
			return err
		}
	}
	if len(m.units)+len(units) > mostUnits {
		return fmt.Errorf("the temporal unit has too many AV1 units: %w", avutil.ErrInvalidData)
	}
	for _, u := range units {
		// A unit of a type that the program does not know becomes empty, as in FFmpeg.
		m.units = append(m.units, cbs.Unit{Type: u.Type, Content: u.Content})
	}
	// Usually one packet of a temporal unit has a time. If there is none, the first packet gives the position.
	if m.packet == nil || p.PTS != avutil.NoTimestamp && m.packet.PTS == avutil.NoTimestamp {
		if m.packet != nil {
			m.packet.Release()
		}
		m.packet = p.Take()
	}
	return nil
}

// send emits the temporal unit, if there is one.
//
// Parameters:
//   - emit: gets the packet.
func (m *merger) send(emit func(*avcodec.Packet) error) error {
	if len(m.units) == 0 {
		return nil
	}
	data, err := m.output.Write(m.units)
	if err != nil {
		return err
	}
	p := m.packet
	m.packet, m.units = nil, nil
	defer p.Release()
	p.SetBuffer(nil, data)
	return emit(p)
}

// Flush implements [avcodec.Flusher].
func (m *merger) Flush() {
	if m.packet != nil {
		m.packet.Release()
	}
	m.packet, m.units = nil, nil
}

// splitter makes one packet from each frame of a temporal unit. A packet starts after the last unit of the frame before it.
type splitter struct {
	stream
	warn func(text string)
}

// newSplitter makes the filter av1_frame_split.
//
// Parameters:
//   - format: refer to [avcodec.BitstreamFilterDescriptor].
func newSplitter(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
	s := &splitter{newStream(TemporalDelimiter, SequenceHeader, FrameHeader, TileGroup, Frame), format.Warn}
	if len(format.Extradata) > 0 {
		if _, err := s.Read(format.Extradata, true); err != nil {
			s.warn("Failed to parse extradata.")
		}
	}
	return s, nil
}

// Filter implements [avcodec.BitstreamFilter].
func (s *splitter) Filter(p *avcodec.Packet, emit func(*avcodec.Packet) error) error {
	if p == nil {
		return nil
	}
	units, err := s.Read(p.Data, false)
	if err != nil {
		s.warn("Failed to parse temporal unit.")
		return emit(p)
	}
	frames := 0
	for _, u := range units {
		switch UnitType(u.Type) {
		case Frame, FrameHeader:
			frames++
		case TileList: // The program does not know the frames of such a stream.
			return emit(p)
		}
	}
	if frames <= 1 {
		return emit(p)
	}
	for ; frames > 0; frames-- {
		h, count, err := firstFrame(units)
		if err != nil {
			s.warn(err.Error())
			return emit(p)
		}
		if frames == 1 {
			count = len(units) // The last packet gets all units that remain.
		}
		size := 0
		for _, u := range units[:count] {
			size += len(u.Data)
		}
		if err := s.send(p, size, h, emit); err != nil {
			return err
		}
		units, p.Data = units[count:], p.Data[size:]
	}
	return nil
}

// send emits the start of a packet as a new packet.
//
// Parameters:
//   - p: the packet.
//   - size: the number of bytes.
//   - h: the header of the frame.
//   - emit: gets the new packet.
func (s *splitter) send(p *avcodec.Packet, size int, h *RawFrameHeader, emit func(*avcodec.Packet) error) error {
	part := p.Share()
	defer part.Release()
	part.Data = p.Data[:size]
	if !h.ShowExistingFrame && !h.ShowFrame {
		part.PTS = avutil.NoTimestamp
	}
	return emit(part)
}

// firstFrame finds the end of the first frame.
//
// Parameters:
//   - units: the units of the frame and all units after it.
//
// The results are the header of the frame and the number of its units.
func firstFrame(units []cbs.Unit) (h *RawFrameHeader, count int, err error) {
	for i, u := range units {
		switch o, _ := u.Content.(*OBU); UnitType(u.Type) {
		case Frame, FrameHeader:
			if h != nil {
				return nil, 0, errors.New("a frame starts before the end of the frame before it")
			}
			h = o.FrameHeader
			if UnitType(u.Type) == Frame || h.ShowExistingFrame {
				return h, i + 1, nil
			}
		case TileGroup:
			if h == nil {
				return nil, 0, errors.New("a group of tiles is before the frame header")
			}
			if o.TileGroup.TgEnd == h.TileCols*h.TileRows-1 {
				return h, i + 1, nil
			}
		}
	}
	if h == nil {
		return nil, 0, errors.New("there is no frame header")
	}
	return h, len(units), nil
}
