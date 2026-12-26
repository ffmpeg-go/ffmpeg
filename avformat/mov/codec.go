// Atoms that describe a codec
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/mov.c and libavformat/isom.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avformat/isom"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// keepAtom returns a handler that appends the full atom to the extradata.
//
// Parameters:
//   - ids: the codecs that need the atom.
func keepAtom(ids ...avcodec.ID) handler {
	return func(d *demuxer, a atom) error {
		t := d.last()
		if t == nil || !slices.Contains(ids, t.stream.ID) {
			return nil
		}
		data, err := d.bytes(a.size)
		if err != nil {
			return err
		}
		s := t.stream
		s.Extradata = binary.BigEndian.AppendUint32(slices.Clip(s.Extradata), uint32(a.size+8))
		s.Extradata = append(append(s.Extradata, a.kind...), data...)
		return nil
	}
}

// readExtradata reads bytes into the extradata of a stream. They replace the previous extradata.
//
// Parameters:
//   - s: the stream.
//   - size: the number of bytes.
func (d *demuxer) readExtradata(s *avformat.Stream, size int64) error {
	data, err := d.bytes(size)
	if err == nil {
		s.Extradata = data
	}
	return err
}

// readGlobal reads the contents of an atom into the extradata.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readGlobal(a atom) error {
	t := d.described()
	if t == nil {
		return nil
	}
	if a.kind == "vvcC" { // The atom starts with a version and flags.
		d.r.Skip(4)
		a.size -= 4
	}
	if a.size >= 10 {
		// Old versions of FFmpeg put a full "fiel" atom into this atom.
		start := d.r.Peek(8)
		if len(start) < 8 {
			return damaged("the extradata is not complete")
		}
		if string(start[4:]) == "fiel" && int64(binary.BigEndian.Uint32(start)) == a.size {
			return d.readAtoms(a)
		}
	}
	s := t.stream
	if len(s.Extradata) > 1 {
		d.warn("ignoring multiple glbl")
		return nil
	}
	if err := d.readExtradata(s, a.size); err != nil {
		return err
	}
	if a.kind == "hvcC" && tagText(s.Tag) == "dvh1" { // This code of Dolby Vision is also in use for DV.
		s.ID = avcodec.HEVC
	}
	return nil
}

// readAvidResolution reads the "ARES" atom of Avid programs.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readAvidResolution(a atom) error {
	if t := d.last(); t != nil {
		r, s := d.r, t.stream
		switch tag := tagText(s.Tag); {
		case tag == "AVin" && s.ID == avcodec.H264 && a.size > 11:
			r.Skip(10)
			if id := r.Big16(); id == 0xD4D || id == 0xD4E {
				s.Width = 1440 // The parameter sets of AVC-Intra 50 need this width.
			}
			return nil
		case (tag == "AVd1" || tag == "AVj2" || tag == "AVdn") && a.size >= 24:
			r.Skip(12)
			num, den := int(int32(r.Big32())), int(int32(r.Big32()))
			if num <= 0 || den <= 0 {
				return nil
			}
			switch r.Big32() {
			case 2: // The atom has the shape of a field.
				if den < 1<<30-1 {
					s.SetDisplayAspect(avutil.Rational{Num: num, Den: den * 2})
				}
			case 1:
				s.SetDisplayAspect(avutil.Rational{Num: num, Den: den})
			}
			return nil
		}
	}
	return keepAtom("avui", "dnxhd")(d, a)
}

// readAvidRange reads the "ACLR" atom of Avid programs, which gives the range of the colors.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readAvidRange(a atom) error {
	t := d.last()
	if t == nil || t.stream.ID == avcodec.H264 {
		return nil
	}
	if a.size != 16 {
		d.warn("aclr not decoded - unexpected size %d", a.size)
		return nil
	}
	s := t.stream
	start := len(s.Extradata)
	if err := keepAtom(s.ID)(d, a); err != nil {
		return err
	}
	switch value := s.Extradata[start+19]; value {
	case 1:
		s.Color.Range = avutil.RangeLimited
	case 2:
		s.Color.Range = avutil.RangeFull
	default:
		d.warn("ignored unknown aclr value (%d)", value)
	}
	return nil
}

// readTarga reads the atom of the Targa format Y216, which also contains the size of the picture.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readTarga(a atom) error {
	if err := keepAtom("targa_y216")(d, a); err != nil {
		return err
	}
	if t := d.last(); t != nil && len(t.stream.Extradata) >= 40 {
		s := t.stream
		s.Height = int(binary.BigEndian.Uint16(s.Extradata[36:]))
		s.Width = int(binary.BigEndian.Uint16(s.Extradata[38:]))
	}
	return nil
}

// readBitmapInfo reads the extradata after a BITMAPINFOHEADER structure.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readBitmapInfo(a atom) error {
	const header = 40
	t := d.last()
	if t == nil || a.size <= header {
		return nil
	}
	d.r.Skip(header)
	return d.readExtradata(t.stream, a.size-header)
}

// readVC1 reads the configuration of VC-1.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readVC1(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 7 || a.size >= 1<<28 {
		return damaged("the size of the VC-1 configuration is not correct")
	}
	if d.r.Byte()&0xF0 != 0xC0 { // Only the advanced profile has extradata.
		return nil
	}
	d.r.Skip(6)
	return d.readExtradata(t.stream, a.size-7)
}

// readVPX reads the configuration of VP8 and VP9.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readVPX(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 5 {
		return damaged("the VP9 configuration is empty")
	}
	if version, _ := d.readVersion(); version != 1 {
		d.warn("Unsupported VP Codec Configuration box version %d", version)
		return nil
	}
	r := d.r
	r.Skip(2)
	full := r.Byte()&1 != 0
	primaries, transfer, matrix := r.Byte(), r.Byte(), r.Byte()
	if r.Big16() != 0 {
		return damaged("the VP9 configuration contains data that is not known")
	}
	t.setColor(int(primaries), int(transfer), int(matrix))
	t.setRange(full)
	return nil
}

// readStreamDescriptor reads the descriptor of MPEG-4 with the configuration of the decoder.
func (d *demuxer) readStreamDescriptor(atom) error {
	t := d.described()
	if t == nil {
		return nil
	}
	r := d.r
	r.Skip(4)
	if kind, _ := isom.ReadDescriptor(r); kind == isom.StreamDescriptor {
		isom.ReadStreamHeader(r)
	} else {
		r.Skip(2)
	}
	if kind, _ := isom.ReadDescriptor(r); kind == isom.DecoderConfig {
		return isom.ReadDecoderConfig(r, &t.stream.Parameters)
	}
	return nil
}

// readDolbyVision reads the configuration of Dolby Vision.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readDolbyVision(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	data, err := d.bytes(min(a.size, isom.DolbyVisionSize))
	if err != nil {
		return err
	}
	vision, err := isom.ParseDolbyVision(data)
	if err != nil {
		return err
	}
	t.stream.SideData.Set(avcodec.SideDolbyVision, avcodec.PackSideData(vision))
	return nil
}

// readEnhancementConfig reads the configuration of the enhancement layer of Dolby Vision.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readEnhancementConfig(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 23 {
		return damaged("the configuration of the enhancement layer is too short")
	}
	data, err := d.bytes(a.size)
	if err == nil {
		t.stream.SideData.Set(avcodec.SideHEVCConfiguration, data)
	}
	return err
}

// readLayeredConfig reads the parameter sets of HEVC with more than one layer. They become a part of the usual configuration.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readLayeredConfig(a atom) error {
	t := d.last()
	if t == nil || len(t.stream.Extradata) == 0 {
		return nil
	}
	const arrays = 22 // The position of the number of arrays in the usual configuration.
	s := t.stream
	if a.size < 6 || len(s.Extradata) <= arrays {
		return damaged("the configuration of layered HEVC is too short")
	}
	data, err := d.bytes(a.size)
	if err != nil {
		d.warn("lhvC atom truncated")
		return nil
	}
	s.Extradata = append(slices.Clip(s.Extradata), data[6:]...)
	s.Extradata[arrays] += data[5]
	s.Disposition |= avformat.DispositionMultilayer
	return nil
}
