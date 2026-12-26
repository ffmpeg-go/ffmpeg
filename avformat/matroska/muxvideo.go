// Video properties for the Matroska muxer
// Copyright (c) 2007 David Conrad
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

// Ported to Go from libavformat/matroskaenc.c in FFmpeg 9.1.

package matroska

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// addVideo adds the properties of a video track. The result is the storage that the codec really uses.
//
// Parameters:
//   - t: the track.
//   - stored: how the file contains the codec.
func (m *muxer) addVideo(t *outputTrack, stored storage) (storage, error) {
	m.hasVideo = true
	e := &m.trackList.data
	e.uint(idTrackType, trackVideo)
	for _, rate := range []avutil.Rational{t.AverageRate, t.BaseRate} {
		if rate.Num > 0 && rate.Den > 0 {
			m.addUsualDuration(t, rate.Inverse())
			break
		}
	}
	if stored != storeNative {
		_, inQuickTime := avformat.TagTables{isom.VideoTags}.Tag(t.ID)
		_, inWindows := avformat.TagTables{riff.VideoTags}.Tag(t.ID)
		preferred := slices.Contains([]avcodec.ID{"svq1", "svq3", "cinepak"}, t.ID)
		if inQuickTime && (!inWindows && t.ID != avcodec.RawVideo || preferred) {
			stored = storeQuickTime
			e.text(idCodecID, "V_QUICKTIME")
		} else {
			e.text(idCodecID, "V_MS/VFW/FOURCC")
			t.writeDTS, m.out.AvoidByPTS = true, false
		}
	}
	var err error
	e.master(0xE0, func() { err = m.addPicture(t) })
	return stored, err
}

// addPicture adds the format of the pictures.
//
// Parameters:
//   - t: the track.
func (m *muxer) addPicture(t *outputTrack) error {
	e := &m.trackList.data
	e.uint(0xB0, uint64(t.Width))
	e.uint(0xBA, uint64(t.Height))
	m.addFieldOrder(t.FieldOrder)
	stereo, err := m.addStereoMode(t)
	if err != nil {
		return err
	}
	e.flag(0x53C0, m.hasAlphaBlocks(t))
	width, height, err := addCropping(e, t)
	if err != nil {
		return err
	}
	if err := m.addDisplaySize(t, stereo, width, height); err != nil {
		return err
	}
	if t.ID == avcodec.RawVideo {
		e.binary(0x2EB524, binary.LittleEndian.AppendUint32(nil, t.Tag))
	}
	e.optional(0x55B0, func() { addColor(e, &t.Parameters) })
	e.optional(0x7670, func() { m.addProjection(t) })
	return nil
}

// addFieldOrder adds the order of the fields of interlaced video.
//
// Parameters:
//   - order: the order.
func (m *muxer) addFieldOrder(order avcodec.FieldOrder) {
	e := &m.trackList.data
	number, isInterlaced := map[avcodec.FieldOrder]uint64{
		avcodec.FieldTopTop: 1, avcodec.FieldBottomBottom: 6, avcodec.FieldTopBottom: 9, avcodec.FieldBottomTop: 14,
	}[order]
	switch {
	case order == avcodec.FieldProgressive:
		e.uint(0x9A, progressive)
	case isInterlaced:
		e.uint(0x9A, interlaced)
		if !m.webM {
			e.uint(0x9D, number)
		}
	}
}

// addStereoMode adds the position of the views of stereoscopic video. The metadata has priority over the side data.
//
// Parameters:
//   - t: the track.
func (m *muxer) addStereoMode(t *outputTrack) (stereoMode, error) {
	mode := -1
	text, found := t.Metadata.Get("stereo_mode")
	if !found {
		text, found = m.out.Metadata.Get("stereo_mode")
	}
	if found {
		if mode = slices.IndexFunc(stereoModes, func(s stereoMode) bool { return s.name == text }); mode < 0 {
			number, _ := strconv.ParseInt(text, 0, 64) // A text that is not a number selects the mode 0.
			if mode = int(number); number < 0 || number >= int64(len(stereoModes)) {
				return stereoMode{}, errors.New("the specified stereo mode is not valid")
			}
		}
	} else {
		data, correct := avcodec.UnpackSideData[avcodec.Stereo3D](t.SideData.Get(avcodec.SideStereo3D))
		if correct {
			mode = slices.IndexFunc(stereoModes, func(s stereoMode) bool {
				return !s.unsupported && s.layout == data.Type && s.inverted == (data.Flags&1 != 0)
			})
		}
		if mode < 0 {
			return stereoMode{}, nil
		}
	}
	// FFmpeg permits all modes before the last mode of WebM.
	if m.webM && !slices.ContainsFunc(stereoModes[mode:], func(s stereoMode) bool { return s.webM }) {
		return stereoMode{}, errors.New("the specified stereo mode is not valid for WebM")
	}
	m.trackList.data.uint(0x53B8, uint64(mode))
	return stereoModes[mode], nil
}

// hasAlphaBlocks tells if the additional data of the blocks contains the alpha plane.
//
// Parameters:
//   - t: the track.
func (m *muxer) hasAlphaBlocks(t *outputTrack) bool {
	if t.ID != avcodec.VP8 && t.ID != avcodec.VP9 {
		return false
	}
	if d := t.PixelFormat.Descriptor(); d != nil && d.Flags&avutil.PixelAlpha != 0 {
		return true
	}
	text, found := t.Metadata.Get("alpha_mode")
	if !found {
		text, _ = m.out.Metadata.Get("alpha_mode")
	}
	number, _ := strconv.ParseInt(text, 0, 64)
	return number != 0
}

// addCropping adds the parts of the picture that are not visible. The result is the size of the visible part.
//
// Parameters:
//   - e: the elements of the video.
//   - t: the track.
func addCropping(e *elements, t *outputTrack) (width, height int, err error) {
	data := t.SideData.Get(avcodec.SideFrameCropping)
	if len(data) != 16 {
		return t.Width, t.Height, nil
	}
	side := func(i int) int { return int(binary.LittleEndian.Uint32(data[4*i:])) }
	top, bottom, left, right := side(0), side(1), side(2), side(3)
	if left+right >= t.Width || top+bottom >= t.Height {
		return 0, 0, errors.New("invalid cropping dimensions in stream side data")
	}
	for _, part := range []struct {
		id   uint32
		size int
	}{{0x54AA, bottom}, {0x54BB, top}, {0x54CC, left}, {0x54DD, right}} {
		if part.size != 0 {
			e.uint(part.id, uint64(part.size))
		}
	}
	return t.Width - left - right, t.Height - top - bottom, nil
}

// displayRatio is the unit of a display size that only gives the shape of the picture.
const displayRatio = 3

// addDisplaySize adds the size or the shape of the picture on the screen.
//
// Parameters:
//   - t: the track.
//   - stereo: the position of the views.
//   - width, height: the size of the visible part of the picture.
func (m *muxer) addDisplaySize(t *outputTrack, stereo stereoMode, width, height int) error {
	e := &m.trackList.data
	add := func(width, height int) {
		e.uint(0x54B0, uint64(width))
		e.uint(0x54BA, uint64(height))
	}
	half := stereo.halfWidth || stereo.halfHeight
	// view returns the size of the picture for one eye.
	view := func(width, height int) (int, int) {
		if stereo.halfWidth {
			width /= 2
		}
		if stereo.halfHeight {
			height /= 2
		}
		return width, height
	}
	if t.Aspect.Num == 0 {
		if half {
			add(view(width, height))
		} else if !m.webM {
			e.uint(0x54B2, displayUnknown)
		}
		return nil
	}
	aspect := t.Aspect
	shown := avutil.Rescale(int64(width), int64(aspect.Num), int64(aspect.Den), avutil.RoundNearest)
	if shown > math.MaxInt32 {
		return errors.New("overflow in display width")
	}
	switch {
	case shown == int64(width) && !half:
	case m.webM || half:
		add(view(int(shown), height))
	default:
		ratio, _ := avutil.Reduce(int64(width)*int64(aspect.Num), int64(height)*int64(aspect.Den), 1024*1024)
		add(ratio.Num, ratio.Den)
		e.uint(0x54B2, displayRatio)
	}
	return nil
}

// These are the first numbers after the known colors in FFmpeg.
const (
	primariesEnd = 23
	transferEnd  = 19
	spaceEnd     = 18
)

// addColor adds the colors.
//
// Parameters:
//   - e: the elements of the video.
//   - p: the format of the stream.
func addColor(e *elements, p *avcodec.Parameters) {
	c := &p.Color
	if c.Transfer != avutil.TransferUnspecified && c.Transfer < transferEnd {
		e.uint(0x55BA, uint64(avutil.ColorCode(c.Transfer)))
	}
	if c.Space != avutil.SpaceUnspecified && c.Space < spaceEnd {
		e.uint(0x55B1, uint64(avutil.ColorCode(c.Space)))
	}
	if c.Primaries != avutil.PrimariesUnspecified && c.Primaries < primariesEnd {
		e.uint(0x55BB, uint64(avutil.ColorCode(c.Primaries)))
	}
	if c.Range != avutil.RangeUnknown {
		e.uint(0x55B9, uint64(c.Range))
	}
	if position, known := chromaPositions[c.Location]; known {
		e.uint(0x55B7, position.horizontal)
		e.uint(0x55B8, position.vertical)
	}
	if light, correct := avcodec.UnpackSideData[avcodec.ContentLight](p.SideData.Get(avcodec.SideContentLightLevel)); correct {
		e.uint(0x55BC, uint64(light.Max))
		e.uint(0x55BD, uint64(light.MaxAverage))
	}
	display, correct := avcodec.UnpackSideData[avcodec.MasteringDisplay](p.SideData.Get(avcodec.SideMasteringDisplay))
	if !correct {
		return
	}
	e.optional(0x55D0, func() {
		if display.HasPrimaries != 0 {
			points := append(display.Primaries[:], display.WhitePoint)
			for i, point := range points {
				e.float(uint32(0x55D1+2*i), point[0].Rational().Float())
				e.float(uint32(0x55D2+2*i), point[1].Rational().Float())
			}
		}
		if display.HasLuminance != 0 {
			e.float(0x55D9, display.MaxLuminance.Rational().Float())
			e.float(0x55DA, display.MinLuminance.Rational().Float())
		}
	})
}

// chromaPosition is the position of a chroma sample: 1 at the left or at the top, and 2 between two luma samples.
type chromaPosition struct{ horizontal, vertical uint64 }

// chromaPositions gives the numbers in the file for each location.
var chromaPositions = map[avutil.ChromaLocation]chromaPosition{
	avutil.ChromaLeft: {1, 2}, avutil.ChromaCenter: {2, 2}, avutil.ChromaTopleft: {1, 1}, avutil.ChromaTop: {2, 1},
}

// addProjection adds the projection of spherical video, or the rotation of usual video.
//
// Parameters:
//   - t: the track.
func (m *muxer) addProjection(t *outputTrack) {
	yaw, pitch, roll, spherical := m.addSphere(t)
	if !spherical {
		yaw, roll = m.rotation(t)
	}
	for i, angle := range []float64{yaw, pitch, roll} {
		if angle != 0 {
			m.trackList.data.float(uint32(0x7673+i), angle)
		}
	}
}

// addSphere adds the projection of spherical video. The last result is false if the video is not spherical.
//
// Parameters:
//   - t: the track.
func (m *muxer) addSphere(t *outputTrack) (yaw, pitch, roll float64, spherical bool) {
	sphere, correct := avcodec.UnpackSideData[avcodec.Spherical](t.SideData.Get(avcodec.SideSpherical))
	if !correct {
		return 0, 0, 0, false
	}
	kind, numbers := projectionEquirectangular, []uint32{0, 0, 0, 0, 0} // The first number is the version.
	switch sphere.Projection {
	case avcodec.ProjectionEquirectangular:
	case avcodec.ProjectionEquirectangularTile:
		numbers = []uint32{0, sphere.Top, sphere.Bottom, sphere.Left, sphere.Right}
	case avcodec.ProjectionCubeMap:
		kind, numbers = projectionCubeMap, []uint32{0, 0, sphere.Padding}
	default:
		m.out.Warn("Unknown projection type")
		return 0, 0, 0, false
	}
	var data []byte
	for _, number := range numbers {
		data = binary.BigEndian.AppendUint32(data, number)
	}
	m.trackList.data.uint(0x7671, uint64(kind))
	m.trackList.data.binary(0x7672, data)
	degrees := func(angle int32) float64 { return float64(angle) / (1 << 16) }
	return degrees(sphere.Yaw), degrees(sphere.Pitch), degrees(sphere.Roll), true
}

// rotation returns the angles for the display matrix of a track. The angle yaw is 180 if the picture is a mirror image. The
// function ignores the scale and the position, and it ignores a matrix that does more than a rotation.
//
// Parameters:
//   - t: the track.
func (m *muxer) rotation(t *outputTrack) (yaw, roll float64) {
	matrix, correct := avcodec.UnpackSideData[avcodec.DisplayMatrix](t.SideData.Get(avcodec.SideDisplayMatrix))
	if !correct {
		return 0, 0
	}
	a, b, c, d := int64(matrix[0]), int64(matrix[1]), int64(matrix[3]), int64(matrix[4])
	usual, mirror := a == d && -b == c, -a == d && b == c
	switch {
	case matrix[2] != 0 || matrix[5] != 0 || a == 0 && b == 0 || !usual && !mirror:
		m.out.Warn("Ignoring display matrix indicating non-orthogonal transformation.")
		return 0, 0
	case !usual:
		yaw = 180
	}
	return yaw, 180 / math.Pi * math.Atan2(float64(c), float64(d))
}

// mimeType returns the MIME type of an attachment, or an empty text if it is not known.
//
// Parameters:
//   - s: the stream.
func mimeType(s *avformat.Stream) string {
	if text, found := s.Metadata.Get("mimetype"); found {
		return text
	}
	if info := s.ID.Info(); info != nil && len(info.MIMETypes) > 0 {
		return info.MIMETypes[0]
	}
	if s.ID == "text" {
		return "text/plain"
	}
	return ""
}

// writeAttachments writes the attachments, such as fonts. A WebM file cannot have them.
func (m *muxer) writeAttachments() error {
	if m.attachments == 0 || m.webM {
		return nil
	}
	data := m.newSection(nil)
	for _, t := range m.tracks {
		if t.Type != avcodec.Attachment {
			continue
		}
		name, found := t.Metadata.Get("filename")
		if !found {
			return fmt.Errorf("attachment stream %d has no filename tag", t.Index)
		}
		data.master(0x61A7, func() {
			if title, found := t.Metadata.Get("title"); found {
				data.text(0x467E, title)
			}
			data.text(0x466E, name)
			data.text(0x4660, mimeType(t.Stream))
			data.binary(0x465C, t.Extradata)
			data.uid(0x46AE, t.uid)
		})
	}
	m.writeListed(idAttachments, data, 0)
	return nil
}
