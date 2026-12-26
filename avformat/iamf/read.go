// Packets of immersive audio
// Copyright (c) 2023 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavformat/iamf_reader.c in FFmpeg 9.1.

package iamf

import (
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
)

// PacketReader reads the data of the streams after the descriptions.
type PacketReader struct {
	Sequence
	Offset int // The program adds this value to the number of a substream to find the stream.

	gains map[iamf.ParameterKind][]byte // The side data for the next packets.
}

// sideKinds gives the type of the side data for each type of parameter.
var sideKinds = [...]avcodec.SideDataType{
	iamf.ParameterMixGain:   avcodec.SideIAMFMixGain,
	iamf.ParameterDemixing:  avcodec.SideIAMFDemixing,
	iamf.ParameterReconGain: avcodec.SideIAMFReconGain,
}

// ReadPacket reads the units up to the next packet of a stream.
//
// Parameters:
//   - in: the file with the streams.
//   - r: the reader.
//   - limit: the number of bytes that the program can read.
//   - p: the packet that gets the data. It has no stream if there is no packet before the limit.
//
// The first result is true if the function found a packet. The error is [io.EOF] at the end of the file.
func (d *PacketReader) ReadPacket(in *avformat.Input, r *avformat.Reader, limit int, p *avcodec.Packet) (bool, error) {
	for limit > 0 {
		header := r.Peek(min(unitHeaderSize, limit))
		if len(header) == 0 {
			r.Next(1)
			return false, io.EOF
		}
		if len(header) < min(unitHeaderSize, limit) {
			return false, damaged("the file ends in a unit")
		}
		u, err := nextUnit(r, limit)
		if err != nil {
			return false, err
		}
		r.Skip(int64(u.start))
		switch {
		case u.kind.isFrame():
			return true, d.readFrame(in, r, u, p)
		case u.kind == unitParameterBlock:
			err = d.readUnit(r, u.size, d.readBlock)
		case u.kind == unitTemporalDelimiter:
			d.gains = nil
		default:
			err = r.Skip(int64(u.size))
		}
		if err != nil {
			return false, err
		}
		limit -= u.start + u.size
	}
	if limit < 0 {
		return false, damaged("the last unit is too long")
	}
	return false, nil
}

// readFrame reads the data of a stream.
//
// Parameters:
//   - in: the file with the streams.
//   - r: the reader.
//   - u: the header of the unit.
//   - p: the packet that gets the data.
func (d *PacketReader) readFrame(in *avformat.Input, r *avformat.Reader, u unit, p *avcodec.Packet) error {
	code := int(u.kind - unitFirstFrame)
	if u.kind == unitAudioFrame {
		start := r.Tell()
		code = int(int32(r.LEB128()))
		u.size -= int(r.Tell() - start)
	}
	i := slices.IndexFunc(in.Streams, func(s *avformat.Stream) bool { return s.Code == code+d.Offset })
	if i < 0 {
		return damaged("there is no stream with the number %d", code)
	}
	s := in.Streams[i]
	if u.size < 0 {
		return damaged("a unit is too short")
	}
	if err := r.ReadPacket(p, u.size); err != nil {
		return err
	}
	if p.Corrupt {
		return damaged("a packet is not complete")
	}
	if p.SkipStart, p.SkipEnd = u.skip, u.unused; u.skip > 0 || u.unused > 0 {
		p.SideData.Set(avcodec.SideSkipSamples, nil) // AllSideData fills this entry. It must be the first one, as in FFmpeg.
	}
	for kind, side := range sideKinds {
		if data := d.gains[iamf.ParameterKind(kind)]; data != nil {
			p.SideData.Set(side, data)
		}
	}
	p.Discard = p.Discard || s.Discard == avcodec.DiscardAll
	p.Stream = s.Index
	return nil
}

// readBlock reads the values of a parameter.
//
// Parameters:
//   - r: the contents of the unit.
func (d *PacketReader) readBlock(r *avformat.Reader) (err error) {
	id := r.LEB128()
	definition := d.definition(id)
	if definition == nil {
		r.SeekTo(r.Size()) // Ignore the block.
		return nil
	}
	times := durations{definition.Duration, definition.ConstantDuration, uint32(len(definition.Blocks))}
	if !definition.complete {
		var c *config
		if definition.element != nil {
			c = definition.element.config
		}
		if times, err = readDurations(r, c, definition.Rate); err != nil {
			return err
		}
	}
	if int64(times.count) > r.Size() {
		return damaged("the parameter %d has too many blocks", id)
	}
	p := iamf.NewParameter(definition.Kind, int(times.count))
	p.ID, p.Rate, p.Duration, p.ConstantDuration = id, definition.Rate, times.total, times.constant
	used := uint32(0)
	for i := range p.Blocks {
		block := &p.Blocks[i]
		if block.Duration, err = times.blockDuration(r, i, &used, !definition.complete); err != nil {
			return err
		}
		switch v := block.Values.(type) {
		case *iamf.MixGain:
			if !readGain(r, v) {
				r.SeekTo(r.Size())
				return nil
			}
		case *iamf.Demixing:
			v.Mode = uint32(r.Byte() >> 5)
		case *iamf.ReconGain:
			definition.element.readReconGain(r, v)
		}
	}
	if !definition.complete && used != times.total {
		return damaged("the durations of the blocks of the parameter %d are not correct", id)
	}
	if d.gains == nil {
		d.gains = map[iamf.ParameterKind][]byte{}
	}
	d.gains[p.Kind] = p.Pack()
	return nil
}

// readGain reads the gain for a mix. The result is false if the type of the change is not known.
//
// Parameters:
//   - r: the reader.
//   - v: the result.
func readGain(r *avformat.Reader, v *iamf.MixGain) bool {
	if v.Animation = iamf.Animation(r.LEB128()); v.Animation > iamf.AnimationBezier {
		return false
	}
	v.Start = signed88(r)
	if v.Animation >= iamf.AnimationLinear {
		v.End = signed88(r)
	}
	if v.Animation == iamf.AnimationBezier {
		v.Control = signed88(r)
		v.ControlTime = avutil.Rational{Num: int(r.Byte()), Den: 1 << 8}
	}
	return true
}

// The data has a bit for each channel with a gain. These numbers describe the first byte.
const (
	firstGains = 7    // The number of the channels in the first byte.
	moreGains  = 0x80 // There is a second byte for the other channels.
)

// readReconGain reads the gains that correct the errors of the coder.
//
// Parameters:
//   - r: the reader.
//   - gains: the result.
func (e *element) readReconGain(r *avformat.Reader, gains *iamf.ReconGain) {
	for i, layer := range e.Layers {
		if !layer.ReconGain {
			continue
		}
		flags := r.LEB128()
		channels := firstGains
		if flags&moreGains != 0 {
			channels = len(gains[i])
		}
		flags = flags&0x7F | flags&0xFF00>>1
		for j := range channels {
			if flags>>j&1 != 0 {
				gains[i][j] = r.Byte()
			}
		}
	}
}

// noLimit is the limit of a file that contains only immersive audio.
const noLimit = math.MaxInt32
