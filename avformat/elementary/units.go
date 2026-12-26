// Demuxers for files that contain units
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

// Ported to Go from libavformat/av1dec.c and libavformat/evcdec.c in FFmpeg 9.1.

package elementary

import (
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// unitReader reads the units of a file.
type unitReader interface {
	// readUnit reads the next unit. The error is io.EOF at the end of the file.
	//
	// Parameters:
	//   - p: gets the unit.
	readUnit(p *avcodec.Packet) error

	// reset forgets the sizes that belong to the old position in the file.
	reset()
}

// unitDemuxer makes one packet from all units of a picture or of a temporal unit.
type unitDemuxer struct {
	unitReader
	merger avcodec.BitstreamFilter
}

// openUnits returns the function that makes a demuxer.
//
// Parameters:
//   - codec: the codec.
//   - filter: the name of the bitstream filter that puts the units together.
//   - newReader: makes the reader of the units.
func openUnits(codec avcodec.ID, filter string, newReader func(r *avformat.Reader) unitReader) func(
	*avformat.Input, *avutil.Options) (avformat.Demuxer, error) {
	return func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
		rate := avutil.Option(options, "framerate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate)
		s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: codec}, avutil.Rational{Num: 1, Den: clock})
		s.AverageRate, s.Parsing = rate, avformat.ParseHeaders
		merger, err := avcodec.NewBitstreamFilter(filter, &avcodec.BitstreamFormat{Parameters: s.Parameters}, nil)
		if err != nil {
			return nil, err
		}
		return &unitDemuxer{newReader(in.Reader), merger}, options.Err()
	}
}

// ReadPacket implements [avformat.Demuxer].
func (d *unitDemuxer) ReadPacket(p *avcodec.Packet) error {
	var result *avcodec.Packet
	emit := func(p *avcodec.Packet) error {
		result = p.Take()
		return nil
	}
	for result == nil {
		unit := &avcodec.Packet{PTS: avutil.NoTimestamp, DTS: avutil.NoTimestamp, Position: -1}
		err := d.readUnit(unit)
		if err != nil && err != io.EOF {
			return err
		}
		if err == io.EOF {
			if filterErr := d.merger.Filter(nil, emit); filterErr != nil {
				return filterErr
			}
			if result == nil {
				return io.EOF
			}
			break
		}
		err = d.merger.Filter(unit, emit)
		unit.Release()
		if err != nil {
			return err
		}
	}
	*p = *result
	return nil
}

// Repositioned implements [avformat.Repositioner].
func (d *unitDemuxer) Repositioned() {
	avcodec.FlushFilter(d.merger)
	d.reset()
}

// unexpected changes io.EOF to an error, because the end of the file is in the middle of a unit.
//
// Parameters:
//   - err: the error.
func unexpected(err error) error {
	if err == io.EOF {
		return fmt.Errorf("a unit is not complete: %w", avutil.ErrInvalidData)
	}
	return err
}
