// Sample descriptions of video in MP4 files for the output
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

// Ported to Go from libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// uncompressedFormats lists the formats of raw video that have a different version of the sample description.
var uncompressedFormats = []avutil.PixelFormat{
	avutil.PixelFormatUYVY422, avutil.PixelFormatYUYV422, avutil.PixelFormatVYU444, avutil.PixelFormatUYVA,
	avutil.PixelFormatV30XLE,
}

// videoDescription writes the sample description of a video track.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) videoDescription(b *boxes, t *outputTrack) (err error) {
	f := t.format
	isRaw := f.ID == avcodec.RawVideo
	uncompressed := isRaw && slices.Contains(uncompressedFormats, f.PixelFormat) || f.ID == "v210"
	name := tagText(t.tag)
	if m.encryption != nil {
		name = "encv"
	}
	b.box(name, func() {
		b.zeros(6)
		b.u16(1) // The index of the data reference.
		if uncompressed {
			b.halves(2, 0) // The version and the revision.
		} else {
			b.halves(0, 0)
		}
		switch {
		case t.mode != modeMOV:
			b.zeros(12)
		case isRaw || uncompressed:
			b.text("FFMP")
			b.numbers(0, 0x400) // The quality in time and in space.
		default:
			b.text("FFMP")
			b.numbers(0x200, 0x200)
		}
		b.halves(uint16(f.Width), uint16(t.height))
		b.numbers(72<<16, 72<<16, 0) // The resolution in dots for each inch, and the size of the data.
		b.u16(1)                     // The number of frames in a sample.
		compressor := t.compressor()
		b.byte(byte(len(compressor)))
		var padded [31]byte
		copy(padded[:], compressor)
		b.bytes(padded[:])
		if err = t.colorTable(b); err != nil {
			return
		}
		m.videoConfiguration(b, t)
		if f.ID != avcodec.H264 && f.ID != "mpeg4" && f.ID != "dnxhd" && f.FieldOrder != avcodec.FieldUnknown {
			b.box("fiel", func() { b.u16([...]uint16{0, 0x0100, 0x0201, 0x0206, 0x0209, 0x020E}[f.FieldOrder]) })
		}
		m.colorBoxes(b, t)
		m.viewBoxes(b, t)
		if t.mode == modeMP4 {
			m.enhancementBoxes(b, t)
		}
		if f.SampleAspect.Num != 0 && f.SampleAspect.Den != 0 {
			aspect, _ := avutil.Reduce(int64(f.SampleAspect.Num), int64(f.SampleAspect.Den), math.MaxInt32)
			b.box("pasp", func() { b.numbers(uint32(aspect.Num), uint32(aspect.Den)) })
		}
		if err = t.cropBox(b, uncompressed); err != nil {
			return
		}
		if m.encryption != nil {
			m.encryption.writeScheme(b, t.tag)
		}
		if m.writeRates {
			t.rateBox(b)
		}
		if f.ID == "dnxhd" {
			b.u32(0) // Avid needs this end of the list.
		}
		if t.mode == modeAVIF {
			b.fullBox("ccst", 0, 0, func() {
				const intraPossible, anyReferences = 1 << 6, 15 << 2
				b.u32((intraPossible | anyReferences) << 24)
			})
			if t == m.alphaTrack() {
				t.alphaBox(b, "auxi")
			}
		}
	})
	return err
}

// alphaBox writes the box that tells that the picture is the alpha channel of a different picture.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - name: the name of the box.
func (*outputTrack) alphaBox(b *boxes, name string) {
	b.fullBox(name, 0, 0, func() { b.textZ("urn:mpeg:mpegB:cicp:systems:auxiliary:alpha") })
}

// compressor returns the name of the encoder for a sample description.
func (t *outputTrack) compressor() string {
	const longest = 31
	if encoder, ok := t.stream.Metadata.Get("encoder"); ok && t.mode&(modeAVIF|modeMOV|modeMP4) != 0 {
		return encoder[:min(len(encoder), longest)]
	}
	f := t.format
	size := [2]int{f.Width, f.Height}
	if f.ID != "mpeg2video" || !slices.Contains([][2]int{{1280, 720}, {1440, 1080}, {1920, 1080}}, size) {
		return ""
	}
	family, scan, fields := "EX", 'p', 1
	if f.PixelFormat == avutil.PixelFormatYUV422P {
		family = "HD422"
	} else if f.Width == 1440 {
		family = "HD"
	}
	if t.interlaced() {
		scan, fields = 'i', 2
	}
	return fmt.Sprintf("XDCAM %s %d%c%d", family, f.Height, scan, t.frameRate()*fields)
}

// colorTable writes the number of bits of a pixel, and the palette if there is one.
//
// Parameters:
//   - b: the function adds the fields to this buffer.
func (t *outputTrack) colorTable(b *boxes) error {
	f := t.format
	bits := 24
	if t.mode == modeMOV && f.ID != "v210" && f.BitsPerCodedSample != 0 {
		bits = f.BitsPerCodedSample
		if f.PixelFormat == avutil.PixelFormatGRAY8 {
			bits |= 0x20
		}
	}
	b.u16(uint16(bits))
	if t.mode != modeMOV || f.PixelFormat != avutil.PixelFormatPAL8 {
		b.u16(0xFFFF)
		return nil
	}
	if f.BitsPerCodedSample < 0 || f.BitsPerCodedSample > 8 {
		return fmt.Errorf("the palette cannot have %d bits", f.BitsPerCodedSample)
	}
	b.u16(0)
	b.u32(0)
	size := 1 << f.BitsPerCodedSample
	b.halves(0x8000, uint16(size-1))
	for _, color := range t.palette[:size] {
		b.u16(0)
		for shift := 16; shift >= 0; shift -= 8 {
			b.u16(uint16(color>>shift&0xFF) * 0x101)
		}
	}
	return nil
}

// videoConfiguration writes the box with the configuration of the codec. If the configuration is not correct, the box is
// empty.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) videoConfiguration(b *boxes, t *outputTrack) {
	data := t.extradata()
	// record writes a box with a configuration record.
	record := func(name string, contents []byte, _ error) { b.simpleBox(name, contents) }
	if t.tag == tagMP4V {
		t.streamBox(b)
		return
	}
	switch t.format.ID {
	case "h263":
		b.box("d263", func() {
			b.text("FFMP")
			b.bytes([]byte{0, 10, 0}) // The version of the decoder, the level and the profile.
		})
	case "avui", "svq3":
		b.bytes(data)
		b.u32(0)
	case "dnxhd":
		m.avidBoxes(b, t)
	case avcodec.HEVC:
		contents, err := isom.AppendHEVC(nil, data, t.tag == tagHVC1)
		record("hvcC", contents, err)
		if t.stream.Disposition&avformat.DispositionMultilayer != 0 {
			if contents, err = isom.AppendLayeredHEVC(nil, data, t.tag == tagHVC1); err == nil {
				b.simpleBox("lhvC", contents)
			} else {
				m.warn("Not writing 'lhvC' atom for multilayer stream.")
			}
		}
	case "vvc":
		contents, err := isom.AppendVVC(make([]byte, 4), data, t.tag == avformat.MakeTag("vvc1"))
		record("vvcC", contents, err)
	case avcodec.H264:
		if isAVCIntra(t.tag) {
			if len(data) > 0 {
				b.simpleBox("glbl", data)
			}
			break
		}
		contents, err := isom.AppendAVC(nil, data)
		record("avcC", contents, err)
		if t.mode == modeIPod {
			// This identifier is necessary for the newest firmware of an iPod.
			b.box("uuid", func() { b.numbers(0x6B6840F2, 0x5F244FC5, 0xBA39A51B, 0xCF0323F3, 0) })
		}
	case "evc":
		contents, err := isom.AppendEVC(nil, data, t.tag == avformat.MakeTag("evc1"))
		record("evcC", contents, err)
	case "lcevc":
		contents, err := isom.AppendLCEVC(nil, data)
		record("lvcC", contents, err)
	case "apv":
		record("apvC", t.apv.AppendTo(make([]byte, 4)), nil)
	case avcodec.VP9:
		contents, err := isom.AppendVP9(nil, t.format, data)
		record("vpcC", contents, err)
	case avcodec.AV1:
		contents, err := isom.AppendAV1(nil, data, t.mode != modeAVIF)
		record("av1C", contents, err)
	case "vp6f", "vp6a":
		// The extradata has only the cropping, and the usual fields for the size contain it.
	case "r10k":
		if t.format.Tag == avformat.MakeTag("R10k") {
			version := byte(1)
			if len(data) >= 12 && string(data[4:8]) == "DpxE" {
				version = data[11]
			}
			b.box("DpxE", func() { b.u32(uint32(version)) })
		}
	case "avs3":
		b.box("av3c", func() { t.writeAVS3(b) })
	case "vc1":
		if len(data) > 0 {
			m.windowsMediaBox(b, t)
		}
	default:
		if len(data) > 0 {
			b.simpleBox("glbl", data)
		}
	}
}

// writeAVS3 writes the configuration of AVS3.
//
// Parameters:
//   - b: the function adds the configuration to this buffer.
func (t *outputTrack) writeAVS3(b *boxes) {
	data := t.extradata()
	switch {
	case len(data) < 4:
	case data[0] == 1:
		b.bytes(data) // This is already a configuration record.
	default:
		b.byte(1)
		b.u16(uint16(len(data)))
		b.bytes(data)
		b.byte(0xFC) // The stream does not use a library picture.
	}
}

// windowsMediaBox writes the configuration of VC-1.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) windowsMediaBox(b *boxes, t *outputTrack) {
	info := t.windowsMedia
	if t.start == avutil.NoTimestamp {
		info.sequences, info.entries = true, true // The packets can have headers.
		m.warn("moov atom written before any packets, unable to write correct dvc1 atom. " +
			"Set the delay_moov flag to fix this.")
	}
	level, isInterlaced, found := uint32(0), false, false
	data := t.extradata()
	for position, kind := range nal.StartCodes(data) {
		const sequenceHeader, advanced = 0x0F, 3
		if kind != sequenceHeader || position+4 >= len(data) {
			continue
		}
		r := bitio.NewReader(nal.Payload(data[position+4:], 0))
		if r.Bits(2) != advanced {
			return
		}
		found, level = true, r.Bits(3)
		r.Skip(36) // The chroma format, the rates, a flag, the size and a flag.
		isInterlaced = r.Flag()
	}
	if !found {
		return
	}
	w := bitio.NewWriter(nil)
	w.Bits(4, 12) // The advanced profile.
	w.Bits(3, level)
	w.Bits(1, 0)
	w.Bits(3, level)
	w.Bits(7, 0)
	for _, flag := range []bool{!isInterlaced, !info.sequences, !info.entries, !info.slices} {
		w.Flag(flag)
	}
	w.Bits(2, 0)
	rate := uint32(math.MaxUint32)
	if average := t.stream.AverageRate; average.Num > 0 && average.Den > 0 {
		rate = uint32(average.Num / average.Den)
	}
	w.Bits(32, rate)
	b.box("dvc1", func() {
		b.bytes(w.Bytes())
		b.bytes(data)
	})
}

// avidBoxes writes the configuration of DNxHD, for Avid programs. The extradata contains the first frame.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
//   - t: the track.
func (m *muxer) avidBoxes(b *boxes, t *outputTrack) {
	data := t.extradata()
	if len(data) <= 0x29 || !isDNxHD(data) {
		m.warn("Could not locate DNxHD bit stream, vos_data too small")
		return
	}
	compression := binary.BigEndian.Uint32(data[0x28:])
	b.box("ACLR", func() {
		b.text("ACLR0001")
		if t.format.Color.Range == avutil.RangeFull {
			b.numbers(2, 0)
		} else {
			b.numbers(1, 0)
		}
	})
	if t.tag == avformat.MakeTag("AVdh") {
		var color byte
		if len(data) > 0x2C {
			color = data[0x2C]
		}
		b.box("ADHR", func() {
			b.text("0001")
			// These are the chroma subsampling, the bit depth, the color model, the gamut and the alpha channel.
			b.numbers(compression, uint32(color>>5&3), uint32(data[0x21]>>5&3))
			b.halves(uint16(color&1), uint16(color>>1&3), uint16(data[7]&1), uint16(data[7]>>2&1))
		})
		return
	}
	f := t.format
	fields, scan, height := uint32(1), uint32(1), f.Height
	video := uint32(6) // The code of the picture format.
	if f.Height == 1080 {
		video = 5
	}
	if data[5]&2 != 0 {
		fields, scan, height, video = 2, 2, f.Height/2, 4
	}
	width := f.Width
	if f.SampleAspect.Num > 0 && f.SampleAspect.Den > 0 {
		width = width * f.SampleAspect.Num / f.SampleAspect.Den
	}
	b.box("APRG", func() {
		b.text("APRG0001")
		b.numbers(scan, 0)
	})
	b.box("ARES", func() {
		b.text("ARES0001")
		b.numbers(compression, uint32(width), uint32(height), fields, 0, video)
		b.zeros(80)
	})
}

// isDNxHD tells if data starts with the header of a DNxHD frame.
//
// Parameters:
//   - data: the data. It must have a minimum of 5 bytes.
func isDNxHD(data []byte) bool {
	offset := binary.BigEndian.Uint32(data)
	switch data[4] {
	case 1, 2:
		return offset == 0x280
	case 3:
		return offset >= 0x280 && offset <= 0x2170 && offset%4 == 0
	}
	return false
}

// scaled converts a rational number in side data to an integer.
//
// Parameters:
//   - v: the number.
//   - scale: the function multiplies the number by this value.
func scaled(v avcodec.SideRational, scale int64) uint32 {
	return uint32(avutil.Rescale(int64(v.Num), scale, int64(v.Den), avutil.RoundNearest))
}

// colorBoxes writes the boxes with the color properties.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
//   - t: the track.
func (m *muxer) colorBoxes(b *boxes, t *outputTrack) {
	if m.has(writeGamma) {
		m.gammaBox(b, t)
	}
	if t.mode&(modeMOV|modeMP4|modeAVIF) == 0 {
		if m.has(writeColor) {
			m.warn("Not writing 'colr' atom. Format is not MOV or MP4 or AVIF.")
		}
		return
	}
	const unspecified = 2
	c := &t.format.Color
	primaries, transfer, space := avutil.ColorCode(c.Primaries), avutil.ColorCode(c.Transfer), avutil.ColorCode(c.Space)
	hasColor := primaries != unspecified && transfer != unspecified && space != unspecified
	profile := t.format.SideData.Get(avcodec.SideICCProfile)
	if hasColor || m.has(writeColor) || profile != nil {
		if hasColor && !m.has(preferProfile) {
			profile = nil
		}
		t.colorBox(b, profile)
	}
	if t.mode == modeAVIF {
		return
	}
	if light, ok := avcodec.UnpackSideData[avcodec.ContentLight](t.format.SideData.Get(avcodec.SideContentLightLevel)); ok {
		b.box("clli", func() { b.halves(uint16(light.Max), uint16(light.MaxAverage)) })
	}
	t.displayBoxes(b)
}

// colorBox writes the box with the color space.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - profile: a color profile, or nil to write the numbers of the color space.
func (t *outputTrack) colorBox(b *boxes, profile []byte) {
	c := &t.format.Color
	codes := func() {
		b.halves(uint16(avutil.ColorCode(c.Primaries)), uint16(avutil.ColorCode(c.Transfer)), uint16(avutil.ColorCode(c.Space)))
	}
	b.box("colr", func() {
		switch {
		case profile != nil:
			b.text("prof")
			b.bytes(profile)
		case t.mode == modeMOV:
			b.text("nclc")
			codes()
		default:
			b.text("nclx")
			codes()
			if c.Range == avutil.RangeFull {
				b.byte(0x80)
			} else {
				b.byte(0)
			}
		}
	})
}

// displayBoxes writes the boxes with the properties of the display of the producer.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
func (t *outputTrack) displayBoxes(b *boxes) {
	const chromaScale, lightScale = 50000, 10000
	side := &t.format.SideData
	d, ok := avcodec.UnpackSideData[avcodec.MasteringDisplay](side.Get(avcodec.SideMasteringDisplay))
	if ok && d.HasPrimaries != 0 && d.HasLuminance != 0 {
		b.box("mdcv", func() {
			for _, point := range [][2]avcodec.SideRational{d.Primaries[1], d.Primaries[2], d.Primaries[0], d.WhitePoint} {
				b.halves(uint16(scaled(point[0], chromaScale)), uint16(scaled(point[1], chromaScale)))
			}
			b.numbers(scaled(d.MaxLuminance, lightScale), scaled(d.MinLuminance, lightScale))
		})
	}
	a, ok := avcodec.UnpackSideData[avcodec.AmbientViewing](side.Get(avcodec.SideAmbientViewing))
	if ok && a.Illuminance.Num != 0 {
		b.box("amve", func() {
			b.u32(scaled(a.Illuminance, lightScale))
			b.halves(uint16(scaled(a.X, chromaScale)), uint16(scaled(a.Y, chromaScale)))
		})
	}
}

// gammaBox writes the exponent for the light of the pixels.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - t: the track.
func (m *muxer) gammaBox(b *boxes, t *outputTrack) {
	gamma := m.gamma
	if gamma <= 0 {
		gamma = t.format.Color.Transfer.DisplayGamma()
	}
	switch {
	case t.mode != modeMOV:
		m.warn("Not writing 'gama' atom. Format is not MOV.")
	case gamma <= 1e-6:
		m.warn("gamma value unknown, unable to write gama atom")
	default:
		b.box("gama", func() { b.u32(uint32(math.RoundToEven(gamma * (1 << 16)))) })
	}
}

// viewBoxes writes the boxes with the position of the video on a sphere and with the views for the two eyes.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
//   - t: the track.
func (m *muxer) viewBoxes(b *boxes, t *outputTrack) {
	if t.mode != modeMOV && t.mode != modeMP4 {
		return
	}
	stereo, hasStereo := avcodec.UnpackSideData[avcodec.Stereo3D](t.format.SideData.Get(avcodec.SideStereo3D))
	sphere, hasSphere := avcodec.UnpackSideData[avcodec.Spherical](t.format.SideData.Get(avcodec.SideSpherical))
	unofficial := m.out.Strict <= avutil.ComplianceUnofficial
	if t.mode == modeMP4 {
		if hasStereo && !unofficial {
			m.warn("Writing supported 'st3d' metadata requires -strict unofficial.")
		}
		if hasSphere && !unofficial {
			m.warn("Writing supported 'sv3d' metadata requires -strict unofficial.")
		}
		if !unofficial {
			return
		}
		if hasStereo {
			m.stereoBox(b, &stereo)
		}
		if hasSphere {
			m.sphereBox(b, &sphere)
		}
	}
	m.appleViewBox(b, stereo, hasStereo, sphere, hasSphere)
	if hasStereo && stereo.FieldOfView.Num != 0 {
		b.box("hfov", func() { b.u32(scaled(stereo.FieldOfView, 1000)) })
	}
}

// stereoBox writes the box for the views of the specification from Google.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - stereo: the views.
func (m *muxer) stereoBox(b *boxes, stereo *avcodec.Stereo3D) {
	mode := map[avcodec.StereoType]byte{avcodec.Stereo2D: 0, avcodec.StereoTopBottom: 1, avcodec.StereoSideBySide: 2}
	number, ok := mode[stereo.Type]
	switch {
	case stereo.Flags != 0:
		m.warn("Unsupported stereo_3d flags %x. st3d not written.", stereo.Flags)
	case !ok:
		m.warn("Unsupported stereo_3d type %s. st3d not written.", stereo.Type)
	default:
		b.fullBox("st3d", 0, 0, func() { b.byte(number) })
	}
}

// sphereBox writes the box for the position on a sphere of the specification from Google.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - sphere: the position.
func (m *muxer) sphereBox(b *boxes, sphere *avcodec.Spherical) {
	switch sphere.Projection {
	case avcodec.ProjectionEquirectangular, avcodec.ProjectionEquirectangularTile, avcodec.ProjectionCubeMap:
	default:
		m.warn("Unsupported projection %d. sv3d not written.", sphere.Projection)
		return
	}
	b.box("sv3d", func() {
		name := m.out.Vendor()
		if m.out.BitExact {
			name = "Lavf"
		}
		b.fullBox("svhd", 0, 0, func() { b.textZ(name) })
		b.box("proj", func() {
			b.fullBox("prhd", 0, 0, func() { b.numbers(uint32(sphere.Yaw), uint32(sphere.Pitch), uint32(sphere.Roll)) })
			if sphere.Projection == avcodec.ProjectionCubeMap {
				b.fullBox("cbmp", 0, 0, func() { b.numbers(0, sphere.Padding) })
			} else {
				b.fullBox("equi", 0, 0, func() { b.numbers(sphere.Top, sphere.Bottom, sphere.Left, sphere.Right) })
			}
		})
	})
}

// appleProjections gives the codes of Apple for the projections.
var appleProjections = map[avcodec.Projection]string{
	avcodec.ProjectionRectilinear: "rect", avcodec.ProjectionEquirectangular: "equi",
	avcodec.ProjectionHalfEquirectangular: "hequ", avcodec.ProjectionFisheye: "fish",
}

// appleViewBox writes the box for the views and the position on a sphere of the specification from Apple.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - stereo, hasStereo: the views, and true if they are known.
//   - sphere, hasSphere: the position, and true if it is known.
func (m *muxer) appleViewBox(b *boxes, stereo avcodec.Stereo3D, hasStereo bool, sphere avcodec.Spherical, hasSphere bool) {
	projection, ok := appleProjections[sphere.Projection]
	if hasSphere && !ok {
		m.warn("Unsupported projection %d. proj not written.", sphere.Projection)
		hasSphere = false
	}
	const inverse = 1
	if hasStereo && (stereo.Type == avcodec.Stereo2D || stereo.Flags&inverse == 0 && stereo.View == avcodec.ViewUnspecified &&
		stereo.PrimaryEye == avcodec.EyeNone && stereo.Baseline == 0 && stereo.DisparityAdjustment.Num == 0) {
		m.warn("Unsupported stereo 3d metadata. eyes not written.")
		hasStereo = false
	}
	if !hasSphere && !hasStereo {
		return
	}
	b.box("vexu", func() {
		if hasSphere {
			b.box("proj", func() { b.fullBox("prji", 0, 0, func() { b.text(projection) }) })
		}
		if hasStereo {
			b.eyesBox(&stereo)
		}
	})
}

// eyesBox writes the box for the views of the specification from Apple.
//
// Parameters:
//   - stereo: the views.
func (b *boxes) eyesBox(stereo *avcodec.Stereo3D) {
	b.box("eyes", func() {
		views := map[avcodec.StereoView]byte{avcodec.ViewLeft: 1, avcodec.ViewRight: 2, avcodec.ViewPacked: 3}[stereo.View]
		b.fullBox("stri", 0, 0, func() { b.byte(views | byte(stereo.Flags&1)<<3) })
		if stereo.PrimaryEye != avcodec.EyeNone {
			b.fullBox("hero", 0, 0, func() { b.byte(byte(stereo.PrimaryEye)) })
		}
		if stereo.Baseline != 0 {
			b.box("cams", func() { b.fullBox("blin", 0, 0, func() { b.u32(stereo.Baseline) }) })
		}
		if stereo.DisparityAdjustment.Num != 0 {
			b.box("cmfy", func() { b.fullBox("dadj", 0, 0, func() { b.u32(scaled(stereo.DisparityAdjustment, 10000)) }) })
		}
	})
}

// enhancementBoxes writes the boxes with the configuration of Dolby Vision.
//
// Parameters:
//   - b: the function adds the boxes to this buffer.
//   - t: the track.
func (m *muxer) enhancementBoxes(b *boxes, t *outputTrack) {
	unofficial := m.out.Strict <= avutil.ComplianceUnofficial
	if v, ok := avcodec.UnpackSideData[avcodec.DolbyVision](t.format.SideData.Get(avcodec.SideDolbyVision)); ok {
		if unofficial {
			b.simpleBox(isom.DolbyVisionBox(v.Profile), isom.AppendDolbyVision(nil, v))
		} else {
			m.warn("Not writing 'dvcC'/'dvvC' box. Requires -strict unofficial.")
		}
	}
	if data := t.format.SideData.Get(avcodec.SideHEVCConfiguration); data != nil {
		if unofficial {
			b.simpleBox("hvcE", data)
		} else {
			m.warn("Not writing 'hvcE' box. Requires -strict unofficial.")
		}
	}
}

// cropBox writes the part of the picture that a player must show.
//
// Parameters:
//   - b: the function adds the box to this buffer.
//   - always: true to write the box also if the full picture is visible.
func (t *outputTrack) cropBox(b *boxes, always bool) error {
	crop, ok := avcodec.UnpackSideData[struct{ Top, Bottom, Left, Right uint32 }](
		t.format.SideData.Get(avcodec.SideFrameCropping))
	if ok {
		always = crop.Top|crop.Bottom|crop.Left|crop.Right != 0
		if uint64(crop.Left)+uint64(crop.Right) >= uint64(t.format.Width) ||
			uint64(crop.Top)+uint64(crop.Bottom) >= uint64(t.height) {
			return fmt.Errorf("invalid cropping dimensions in stream side data: %w", avutil.ErrInvalidData)
		}
	}
	if !always {
		return nil
	}
	// half writes the half of a difference.
	half := func(first, second uint32) {
		if v := int32(first - second); v%2 == 0 {
			b.numbers(uint32(v/2), 1)
		} else {
			b.numbers(uint32(v), 2)
		}
	}
	b.box("clap", func() {
		b.numbers(uint32(t.format.Width)-crop.Left-crop.Right, 1, uint32(t.height)-crop.Top-crop.Bottom, 1)
		// This is the distance between the centers of the two rectangles.
		half(crop.Left, crop.Right)
		half(crop.Top, crop.Bottom)
	})
	return nil
}
