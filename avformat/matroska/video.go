// The video tracks of Matroska files
// Copyright (c) 2003-2008 The FFmpeg project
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

// Ported to Go from libavformat/matroskadec.c in FFmpeg 9.1.

package matroska

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// checkVideo examines the size of the pictures and calculates missing values.
//
// Parameters:
//   - t: the track.
func (d *demuxer) checkVideo(t *track) error {
	v := &t.Video
	if t.DefaultDuration == 0 && v.FrameRate > 0 {
		if duration := 1e9 / v.FrameRate; duration < math.MaxUint64 {
			t.DefaultDuration = uint64(duration)
		} else {
			d.in.Warn(fmt.Sprintf("Invalid frame rate %e. Cannot calculate default duration.", v.FrameRate))
		}
	}
	// A track without a size is permitted. Then the parts to remove must be zero.
	extra := uint64(0)
	if v.Width == 0 && v.Height == 0 {
		extra = 1
	}
	strict := d.in.Strict >= avutil.ComplianceStrict
	if strict && (v.Width == 0 || v.Height == 0) ||
		v.CropLeft >= math.MaxInt32-v.CropRight || v.CropTop >= math.MaxInt32-v.CropBottom ||
		v.CropLeft+v.CropRight >= v.Width+extra || v.CropTop+v.CropBottom >= v.Height+extra {
		return fmt.Errorf("invalid coded dimensions %dx%d [%d, %d, %d, %d]: %w",
			v.Width, v.Height, v.CropLeft, v.CropRight, v.CropTop, v.CropBottom, avutil.ErrInvalidData)
	}
	t.croppedWidth, t.croppedHeight = v.Width-v.CropLeft-v.CropRight, v.Height-v.CropTop-v.CropBottom
	if v.DisplayUnit == displayPixels {
		if v.DisplayWidth == math.MaxUint64 {
			v.DisplayWidth = t.croppedWidth
		}
		if v.DisplayHeight == math.MaxUint64 {
			v.DisplayHeight = t.croppedHeight
		}
	}
	return nil
}

// readVideoCodec sets the parameters of a video track that depend on the codec.
//
// Parameters:
//   - t: the track.
//
// The result is the number of bytes before the extradata in the private data.
func (d *demuxer) readVideoCodec(t *track) (headerSize int) {
	s, private, order := t.stream, t.Private.Data, binary.LittleEndian
	switch {
	case *t.CodecID == "V_MS/VFW/FOURCC" && len(private) >= 40:
		// The private data is a BITMAPINFOHEADER structure. The file adds a byte if its size is odd.
		if size := order.Uint32(private); size&1 != 0 && int64(size) == int64(len(private)-1) {
			t.Private.Data = private[:size]
		}
		t.decodeTime = true
		s.BitsPerCodedSample = int(order.Uint16(private[14:]))
		s.Tag = order.Uint32(private[16:])
		s.ID = avformat.TagTables{riff.VideoTags, isom.VideoTags}.Codec(s.Tag)
		return 40
	case *t.CodecID == "V_QUICKTIME" && len(private) >= 21:
		tags := avformat.TagTables{isom.VideoTags}
		s.Tag, s.ID = t.quickTimeCodec(tags)
		private = t.Private.Data
		if s.ID == avcodec.None && string(private[4:8]) == "SMI " {
			s.Tag = avformat.MakeTag("SVQ3")
			s.ID = tags.Codec(s.Tag)
		}
		if s.ID == avcodec.None {
			d.in.Warn(fmt.Sprintf("the codec with the code %q is unknown", order.AppendUint32(nil, s.Tag)))
		}
		if len(private) >= 86 {
			s.BitsPerCodedSample = int(binary.BigEndian.Uint16(private[82:]))
			if t.palette = isom.ReadPalette(avformat.NewMemoryReader(private), s.ID); t.palette != nil {
				s.BitsPerCodedSample &= 0x1F // The other bits tell that the video has no colors.
			}
		}
		return 0
	}
	switch s.ID {
	case "rv10", "rv20", "rv30", "rv40":
		return 26
	case avcodec.ProRes:
		if len(private) == 4 {
			s.Tag = order.Uint32(private)
		}
	case avcodec.VP9:
		t.Private.Data = nil // The decoder does not need it.
	}
	return 0
}

// readVideo sets the parameters of a video track.
//
// Parameters:
//   - t: the track.
//
// The result is the number of bytes before the extradata in the private data.
func (d *demuxer) readVideo(t *track) (headerSize int, err error) {
	s, v := t.stream, &t.Video
	if len(v.ColorSpace.Data) == 4 {
		s.Tag = binary.LittleEndian.Uint32(v.ColorSpace.Data)
	}
	headerSize = d.readVideoCodec(t)
	s.Type, s.Width, s.Height = avcodec.Video, int(int32(v.Width)), int(int32(v.Height))
	switch v.Interlaced {
	case interlaced:
		s.FieldOrder = d.fieldOrder(v.FieldOrder)
	case progressive:
		s.FieldOrder = avcodec.FieldProgressive
	}
	t.setAspect()
	if t.croppedWidth != v.Width || t.croppedHeight != v.Height {
		var data []byte
		for _, side := range []uint64{v.CropTop, v.CropBottom, v.CropLeft, v.CropRight} {
			data = binary.LittleEndian.AppendUint32(data, uint32(side))
		}
		s.SideData.Set(avcodec.SideFrameCropping, data)
	}
	if s.ID != avcodec.HEVC {
		s.Parsing = avformat.ParseHeaders
	}
	if t.DefaultDuration != 0 {
		divisor := uint64(1)
		if t.DefaultDuration > math.MaxInt64 {
			divisor = 2
		}
		s.AverageRate, _ = avutil.Reduce(int64(1_000_000_000/divisor), int64(t.DefaultDuration/divisor), 30000)
		if num, den := int64(s.AverageRate.Num), int64(s.AverageRate.Den); num < 1000*den && num > 5*den {
			s.BaseRate = s.AverageRate
		}
	}
	d.readStereo(t)
	t.readColor()
	return headerSize, d.readProjection(t)
}

// fieldOrder converts the order of the fields.
//
// Parameters:
//   - order: the number in the file.
func (d *demuxer) fieldOrder(order uint64) avcodec.FieldOrder {
	// Some versions of the muxer in FFmpeg used the last two values for the opposite order.
	topBottom, bottomTop := avcodec.FieldTopBottom, avcodec.FieldBottomTop
	var minor, micro int
	if n, _ := fmt.Sscanf(text(d.file.Info.Program), "Lavf57.%d.%d", &minor, &micro); n == 2 && minor >= 36 && minor <= 51 && micro >= 100 {
		topBottom, bottomTop = bottomTop, topBottom
	}
	switch order {
	case 0:
		return avcodec.FieldProgressive
	case 1:
		return avcodec.FieldTopTop
	case 6:
		return avcodec.FieldBottomBottom
	case 9:
		return topBottom
	case 14:
		return bottomTop
	}
	return avcodec.FieldUnknown
}

// setAspect calculates the shape of a pixel from the display size.
func (t *track) setAspect() {
	v := &t.Video
	if v.DisplayUnit >= displayUnknown || v.DisplayWidth == 0 || v.DisplayHeight == 0 ||
		v.DisplayWidth == math.MaxUint64 || v.DisplayHeight == math.MaxUint64 {
		return
	}
	horizontal, vertical := uint64(1), uint64(1)
	if v.StereoMode < uint64(len(stereoModes)) {
		if mode := &stereoModes[v.StereoMode]; mode.halfWidth {
			horizontal = 2
		} else if mode.halfHeight {
			vertical = 2
		}
	}
	// The products must not be too large.
	if t.croppedHeight < math.MaxInt64/v.DisplayWidth/horizontal && t.croppedWidth < math.MaxInt64/v.DisplayHeight/vertical {
		t.stream.Aspect, _ = avutil.Reduce(int64(t.croppedHeight*v.DisplayWidth*horizontal), int64(t.croppedWidth*v.DisplayHeight*vertical), math.MaxInt32)
	}
}

// readStereo reads the description of a stereoscopic video.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readStereo(t *track) {
	s, v := t.stream, &t.Video
	known := v.StereoMode < uint64(len(stereoModes))
	if known && v.StereoMode != 0 {
		s.Metadata.Set("stereo_mode", stereoModes[v.StereoMode].name)
	}
	if v.AlphaMode != 0 {
		s.Metadata.Set("alpha_mode", "1")
	}
	// If the track is a combination of other tracks, mark these tracks.
	for _, p := range t.Operation.Combine.Planes {
		if p.Type >= uint64(len(planeNames)) {
			continue
		}
		for i := range d.file.Tracks.Entries {
			if other := &d.file.Tracks.Entries[i]; other.UID == p.UID && other.stream != nil {
				other.stream.Metadata.Set("stereo_mode", fmt.Sprintf("%s_%d", planeNames[p.Type], s.Index))
				break
			}
		}
	}
	if known && !stereoModes[v.StereoMode].unsupported {
		mode := &stereoModes[v.StereoMode]
		stereo := avcodec.NewStereo3D(mode.layout)
		if mode.inverted {
			stereo.Flags = 1
		}
		s.SideData.Set(avcodec.SideStereo3D, avcodec.PackSideData(stereo))
	}
}

// These values of the color properties are reserved.
const (
	reservedMatrix = 3
	reservedColor  = 3
)

// readColor reads the color properties of a video track.
func (t *track) readColor() {
	if len(t.Video.Color) == 0 {
		return
	}
	s, c := t.stream, &t.Video.Color[0]
	if c.Matrix != reservedMatrix {
		s.Color.Space = avutil.FromColorCode[avutil.ColorSpace](int(int32(c.Matrix)))
	}
	if c.Primaries != reservedColor && c.Primaries != 0 {
		s.Color.Primaries = avutil.FromColorCode[avutil.ColorPrimaries](int(int32(c.Primaries)))
	}
	if c.Transfer != reservedColor && c.Transfer != 0 {
		s.Color.Transfer = avutil.FromColorCode[avutil.ColorTransfer](int(int32(c.Transfer)))
	}
	if c.Range != 0 && c.Range <= uint64(avutil.RangeFull) {
		s.Color.Range = avutil.ColorRange(c.Range)
	}
	// The value 1 is the left or the top, and the value 2 is the center.
	if h, v := c.SitingHorizontal, c.SitingVertical; h >= 1 && h <= 2 && v >= 1 && v <= 2 {
		s.Color.Location = [2][2]avutil.ChromaLocation{
			{avutil.ChromaTopleft, avutil.ChromaTop}, {avutil.ChromaLeft, avutil.ChromaCenter},
		}[v-1][h-1]
	}
	if c.MaxContent != 0 && c.MaxAverage != 0 {
		light := avcodec.ContentLight{Max: uint32(c.MaxContent), MaxAverage: uint32(c.MaxAverage)}
		s.SideData.Set(avcodec.SideContentLightLevel, avcodec.PackSideData(light))
	}

	number := func(v float64) avcodec.SideRational {
		return avcodec.NewSideRational(avutil.FromFloat(v, math.MaxInt32))
	}
	m := &c.Mastering
	display := avcodec.NewMasteringDisplay()
	if m.RedX > 0 && m.RedY > 0 && m.GreenX > 0 && m.GreenY > 0 && m.BlueX > 0 && m.BlueY > 0 && m.WhiteX > 0 && m.WhiteY > 0 {
		display.HasPrimaries = 1
		display.Primaries = [3][2]avcodec.SideRational{
			{number(m.RedX), number(m.RedY)}, {number(m.GreenX), number(m.GreenY)}, {number(m.BlueX), number(m.BlueY)},
		}
		display.WhitePoint = [2]avcodec.SideRational{number(m.WhiteX), number(m.WhiteY)}
	}
	if low := m.MinLuminance; low.Count > 0 && low.Value >= 0 && m.MaxLuminance > low.Value {
		display.HasLuminance = 1
		display.MinLuminance, display.MaxLuminance = number(low.Value), number(m.MaxLuminance)
	}
	if display.HasPrimaries != 0 || display.HasLuminance != 0 {
		s.SideData.Set(avcodec.SideMasteringDisplay, avcodec.PackSideData(display))
	}
}

// readProjection reads the description of a spherical or rotated video.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readProjection(t *track) error {
	p := &t.Video.Projection
	private, order := p.Private.Data, binary.BigEndian
	if len(private) > 0 && private[0] != 0 {
		d.in.Warn("Unknown spherical metadata")
		return nil
	}
	fixed := func(degrees float64) int32 { return int32(degrees * (1 << 16)) }
	sphere := avcodec.Spherical{Yaw: fixed(p.Yaw), Pitch: fixed(p.Pitch), Roll: fixed(p.Roll)}
	switch p.Type {
	case projectionRectangular:
		d.readRotation(t)
		return nil
	case projectionEquirectangular:
		if len(private) != 0 && len(private) != 20 {
			return fmt.Errorf("unknown spherical metadata: %w", avutil.ErrInvalidData)
		}
		if len(private) == 20 {
			sphere.Top, sphere.Bottom = order.Uint32(private[4:]), order.Uint32(private[8:])
			sphere.Left, sphere.Right = order.Uint32(private[12:]), order.Uint32(private[16:])
			if sphere.Bottom >= math.MaxUint32-sphere.Top || sphere.Right >= math.MaxUint32-sphere.Left {
				return fmt.Errorf("invalid bounding rectangle coordinates: %w", avutil.ErrInvalidData)
			}
		}
		if sphere.Left|sphere.Top|sphere.Right|sphere.Bottom != 0 {
			sphere.Projection = avcodec.ProjectionEquirectangularTile
		}
	case projectionCubeMap:
		if len(private) != 12 {
			return fmt.Errorf("the properties of a cube map are missing: %w", avutil.ErrInvalidData)
		}
		if layout := order.Uint32(private[4:]); layout != 0 {
			d.in.Warn(fmt.Sprintf("Unknown spherical cubemap layout %d", layout))
			return nil
		}
		sphere.Projection, sphere.Padding = avcodec.ProjectionCubeMap, order.Uint32(private[8:])
	default:
		d.in.Warn(fmt.Sprintf("Unknown spherical metadata type %d", p.Type))
		return nil
	}
	t.stream.SideData.Set(avcodec.SideSpherical, avcodec.PackSideData(sphere))
	return nil
}

// readRotation makes the display matrix for a video that is not spherical.
//
// Parameters:
//   - t: the track.
func (d *demuxer) readRotation(t *track) {
	p := &t.Video.Projection
	if p.Pitch == 0 && p.Yaw == 0 && p.Roll == 0 {
		return
	}
	if p.Pitch != 0 || p.Yaw != 0 && p.Yaw != 180 && p.Yaw != -180 || math.IsNaN(p.Roll) {
		d.in.Warn(fmt.Sprintf("Ignoring non-2D rectangular projection in stream %d (yaw %f, pitch %f, roll %f)", t.stream.Index, p.Yaw, p.Pitch, p.Roll))
		return
	}
	// The angle in the file is counterclockwise. A half turn around the vertical axis is a mirror image, and it occurs
	// before the rotation. Thus it changes the direction of the rotation.
	mirror, angle := p.Yaw != 0, -p.Roll
	if mirror {
		angle = p.Roll
	}
	matrix := avcodec.NewRotation(angle)
	matrix.Flip(mirror, false)
	t.stream.SideData.Set(avcodec.SideDisplayMatrix, avcodec.PackSideData(matrix))
}
