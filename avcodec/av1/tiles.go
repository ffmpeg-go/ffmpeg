// Position of the tiles in an AV1 packet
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

// Ported to Go from libavformat/movenccenc.c in FFmpeg 9.1.

package av1

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TileFinder finds the tiles in the packets of a stream. The encryption of a file changes only the tiles.
type TileFinder struct {
	stream
	header *RawFrameHeader // The last frame header.
}

// NewTileFinder makes a TileFinder.
func NewTileFinder() *TileFinder {
	return &TileFinder{stream: newStream(TemporalDelimiter, SequenceHeader, FrameHeader, TileGroup, Frame)}
}

// Find divides the units that a file must have into parts.
//
// Parameters:
//   - data: the packet.
//   - add: gets each part: the bytes before a tile, and the tile. The tile is empty for a unit without tiles.
func (f *TileFinder) Find(data []byte, add func(before, tile []byte)) error {
	units, err := f.Read(data, false)
	if err != nil {
		return err
	}
	if f.syntax.sequence == nil {
		return fmt.Errorf("there is no AV1 sequence header: %w", avutil.ErrInvalidData)
	}
	for _, u := range units {
		o, _ := u.Content.(*OBU)
		switch UnitType(u.Type) {
		case FrameHeader:
			f.header = o.FrameHeader
			add(u.Data, nil)
		case SequenceHeader, Metadata:
			add(u.Data, nil)
		case Frame:
			f.header = o.FrameHeader
			err = f.findTiles(u.Data, o.TileGroup, add)
		case TileGroup:
			err = f.findTiles(u.Data, o.TileGroup, add)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// findTiles divides a unit with tiles. The size of each tile is before it, but the last tile has no size.
//
// Parameters:
//   - unit: the unit.
//   - group: its header.
//   - add: refer to [TileFinder.Find].
func (f *TileFinder) findTiles(unit []byte, group *RawTileGroup, add func(before, tile []byte)) error {
	if f.header == nil {
		return fmt.Errorf("there is no AV1 frame header before the tiles: %w", avutil.ErrInvalidData)
	}
	sizeBytes := f.header.TileSizeBytesMinus1 + 1
	start := len(unit) - len(group.Tiles)
	for range group.TgEnd - group.TgStart {
		if len(unit)-start < sizeBytes {
			return fmt.Errorf("an AV1 tile has no size: %w", avutil.ErrInvalidData)
		}
		size := 1
		for i, b := range unit[start:][:sizeBytes] {
			size += int(b) << (8 * i)
		}
		if start += sizeBytes; len(unit)-start < size {
			return fmt.Errorf("an AV1 tile is too large: %w", avutil.ErrInvalidData)
		}
		add(unit[:start], unit[start:][:size])
		unit, start = unit[start+size:], 0
	}
	add(unit[:start], unit[start:])
	return nil
}
