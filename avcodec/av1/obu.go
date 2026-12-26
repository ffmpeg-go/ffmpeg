// Reader and writer of the units of AV1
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

// Ported to Go from libavcodec/cbs_av1.c in FFmpeg 9.1.

package av1

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() { cbs.Register(avcodec.AV1, func() cbs.Codec { return new(syntax) }) }

// frame contains the properties of a frame that the headers of other frames use.
type frame struct {
	frameID, orderHint        int
	upscaledWidth             int // The width before the program makes the encoded frame narrower.
	width, height             int
	renderWidth, renderHeight int
	bitDepth                  int
	loopFilterRefDeltas       [totalRefsPerFrame]int
	loopFilterModeDeltas      [2]int
	featureEnabled            [maxSegments][segLvlMax]bool
	featureValue              [maxSegments][segLvlMax]int
}

// usualDeltas contains the properties for a frame that does not use other frames.
var usualDeltas = frame{loopFilterRefDeltas: [totalRefsPerFrame]int{1, 0, 0, 0, -1, 0, -1, -1}}

// reference is a frame that other frames can use.
type reference struct {
	frame
	valid     bool
	frameType int
}

// inferSize gives a frame header the size of the reference frame.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (r *reference) inferSize(c *cbs.Coder, h *RawFrameHeader) {
	c.Infer("frame_width_minus_1", &h.FrameWidthMinus1, r.upscaledWidth-1)
	c.Infer("frame_height_minus_1", &h.FrameHeightMinus1, r.height-1)
	c.Infer("render_width_minus_1", &h.RenderWidthMinus1, r.renderWidth-1)
	c.Infer("render_height_minus_1", &h.RenderHeightMinus1, r.renderHeight-1)
}

// syntax implements [cbs.Codec]. Its methods describe the syntax of the units. The present frame is a part of it.
type syntax struct {
	frame
	sequence   *RawSequenceHeader
	references [numRefFrames]reference

	temporal, spatial          int // The layers of the unit.
	planes                     int
	codedLossless, allLossless bool

	// hasFrameHeader is true if the present frame has a frame header, and more tiles must follow. The bits of the header are
	// necessary for a redundant header.
	hasFrameHeader  bool
	frameHeader     []byte
	frameHeaderSize int // In bits.

	tileColumns, tileRows int
	nextTile              int
}

// defaults returns the frame that gives the usual values for the segments and the loop filter.
//
// Parameters:
//   - h: the header of the present frame.
func (s *syntax) defaults(h *RawFrameHeader) *frame {
	if h.PrimaryRefFrame == primaryRefNone {
		return &usualDeltas
	}
	return &s.references[h.RefFrameIdx[h.PrimaryRefFrame]].frame
}

// isInPoint tells if the unit is part of an operating point.
//
// Parameters:
//   - point: the layers of the operating point.
func (s *syntax) isInPoint(point int) bool {
	return point>>s.temporal&1 != 0 && point>>(s.spatial+8)&1 != 0
}

// Split implements [cbs.Codec].
func (*syntax) Split(data []byte, header bool) (units []cbs.Unit, err error) {
	const mostUnits = 1 << 16
	if header && len(data) > 0 && data[0]&0x80 != 0 {
		// The header is a configuration record. The units are after its first 4 bytes.
		const recordSize = 4
		if data[0]&0x7F != 1 || len(data) < recordSize {
			return nil, fmt.Errorf("the AV1 configuration record is not correct: %w", avutil.ErrInvalidData)
		}
		data = data[recordSize:]
	}
	for u, err := range Units(data) {
		if err != nil {
			return nil, err
		}
		if len(units) == mostUnits {
			return nil, fmt.Errorf("the packet has too many AV1 units: %w", avutil.ErrInvalidData)
		}
		units = append(units, cbs.Unit{Type: int(u.Type), Data: u.Data})
	}
	return units, nil
}

// Read implements [cbs.Codec].
func (s *syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	o := new(OBU)
	u.Content = o
	s.obuHeader(c, &o.Header)
	size := len(u.Data) - c.Position()/8
	if o.Header.HasSizeField {
		leb128(c, "obu_size", &size)
	}
	end := c.Position() + size*8
	if s.payload(c, o, u.Data) || size == 0 {
		return
	}
	rest := end - c.Position()
	if rest <= 0 {
		c.Fail("the AV1 unit is too short")
	}
	s.trailingBits(c, rest)
}

// payload codes a unit without its header. The result tells if the unit has the data of tiles at its end. Then it has no
// trailing bits.
//
// Parameters:
//   - c: the coder.
//   - o: the elements.
//   - data: the data of the coder, if it reads.
func (s *syntax) payload(c *cbs.Coder, o *OBU, data []byte) (hasTiles bool) {
	switch kind := UnitType(o.Header.Type); kind {
	case SequenceHeader:
		s.sequenceHeaderOBU(c, allocate(&o.SequenceHeader))
		s.sequence = o.SequenceHeader
	case TemporalDelimiter:
		s.temporalDelimiterOBU(c)
	case FrameHeader, RedundantFrameHeader:
		s.frameHeaderOBU(c, allocate(&o.FrameHeader), kind == RedundantFrameHeader, data)
	case Frame, TileGroup:
		if kind == Frame {
			s.frameHeaderOBU(c, allocate(&o.FrameHeader), false, data)
			s.byteAlignment(c)
		}
		if !s.hasFrameHeader && c.Reading() {
			c.Fail("there is no frame header before the tiles")
		}
		if c.Reading() && c.Left() <= 0 {
			c.Fail("the group of tiles is empty")
		}
		group := allocate(&o.TileGroup)
		s.tileGroupOBU(c, group)
		codeTiles(c, &group.Tiles)
		return true
	case TileList:
		list := allocate(&o.TileList)
		s.tileListOBU(c, list)
		codeTiles(c, &list.Tiles)
		return true
	case Metadata:
		s.metadataOBU(c, allocate(&o.Metadata))
	case Padding:
		c.Heading("Padding")
		codePayload(c, "obu_padding_byte", &o.Padding)
	default:
		c.Stop(cbs.ErrSkip)
	}
	return false
}

// codeTiles codes the data of the tiles at the end of a unit.
//
// Parameters:
//   - c: the coder.
//   - tiles: the data. When the coder reads, they use the memory of the unit.
func codeTiles(c *cbs.Coder, tiles *[]byte) {
	if c.Reading() {
		if *tiles = c.Rest(); len(*tiles) == 0 {
			c.Fail("the unit has no tiles")
		}
		return
	}
	c.WriteBytes(*tiles)
}

// Write implements [cbs.Codec]. The unit always has a size field, because a stream without a container needs it.
func (s *syntax) Write(c *cbs.Coder, u *cbs.Unit) {
	o := u.Content.(*OBU)
	o.Header.HasSizeField = true
	s.obuHeader(c, &o.Header)
	header := c.Take()
	hasTiles := s.payload(c, o, nil)
	if !hasTiles && c.Position() > 0 {
		s.trailingBits(c, 8-c.Position()%8)
	}
	payload := c.Take()
	size := len(payload)
	c.WriteBytes(header)
	leb128(c, "obu_size", &size)
	c.WriteBytes(payload)
	u.Data = c.Take()
}

// Join implements [cbs.Codec].
func (*syntax) Join(units []cbs.Unit) ([]byte, error) { return cbs.Concatenate(units), nil }

// Reset implements [cbs.Codec].
func (s *syntax) Reset() { *s = syntax{} }
