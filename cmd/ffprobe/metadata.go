// Side data and metadata in the output of ffprobe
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

package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/textformat"
)

// sideDataView writes the side data of packets and streams.
type sideDataView struct {
	*probe
	w      *textformat.Writer
	stream *avcodec.Parameters
	prefix string // The start of the names of the sections, such as "packet".
}

// showSideData writes a list of side data. It writes nothing if the list is empty.
//
// Parameters:
//   - w: the output.
//   - prefix: the start of the names of the sections, such as "packet".
//   - stream: the format of the stream.
//   - list: the side data.
func (p *probe) showSideData(w *textformat.Writer, prefix string, stream *avcodec.Parameters, list avcodec.SideDataList) {
	if len(list) == 0 {
		return
	}
	v := sideDataView{p, w, stream, prefix}
	w.Begin(prefix + "_side_data_list")
	defer w.End()
	for _, s := range list {
		w.BeginType(prefix+"_side_data", s.Type.String())
		w.String("side_data_type", s.Type.String())
		v.show(s)
		w.End()
	}
}

// showFrameData writes the additional information about a frame. It writes nothing if there is none.
//
// Parameters:
//   - w: the output.
//   - s: the stream of the frame.
//   - list: the information.
func (p *probe) showFrameData(w *textformat.Writer, s *avformat.Stream, list avutil.FrameDataList) {
	if len(list) == 0 || !p.selection.section("frame_side_data_list") {
		return
	}
	w.Begin("frame_side_data_list")
	defer w.End()
	v := sideDataView{p, w, &s.Parameters, "frame"}
	for _, data := range list {
		w.BeginType("frame_side_data", data.FrameDataName())
		w.String("side_data_type", data.FrameDataName())
		v.showOfFrame(data, s.AverageRate)
		w.End()
	}
}

// showOfFrame writes the fields for one type of information about a frame. It writes nothing for the types that FFmpeg does
// not show.
//
// Parameters:
//   - data: the information.
//   - rate: the frame rate.
func (v sideDataView) showOfFrame(data avutil.FrameData, rate avutil.Rational) {
	w := v.w
	switch info := data.(type) {
	case avutil.DownmixInfo:
		w.String("preferred_downmix_type", info.Preferred.String())
		w.Decibel("center_mix_level_db", info.Center)
		w.Decibel("center_mix_level_ltrt_db", info.CenterLtRt)
		w.Decibel("surround_mix_level_db", info.Surround)
		w.Decibel("surround_mix_level_ltrt_db", info.SurroundLtRt)
		w.Decibel("lfe_mix_level_db", info.LowFrequency)
	case avcodec.FrameDisplayMatrix:
		v.showMatrix(info.DisplayMatrix)
	case avcodec.FrameActiveFormat:
		w.Integer("active_format", int64(info.Format))
	case avcodec.FrameGroupTimecode:
		w.String("timecode", info.String())
	case avcodec.FrameTimecodes:
		w.Begin("timecodes")
		defer w.End()
		for _, code := range info.Codes[:info.Count] {
			w.Begin("timecode")
			w.String("value", code.Text(rate))
			w.End()
		}
	case avcodec.FrameMasteringDisplay:
		v.showMastering(info.MasteringDisplay)
	case avcodec.FrameContentLight:
		v.showLight(info.ContentLight)
	case avcodec.FrameAmbientViewing:
		v.showAmbient(info.AmbientViewing)
	case avcodec.FrameICCProfile:
		if info.Name != "" {
			w.String("name", info.Name)
		}
		w.Integer("size", int64(len(info.Data)))
	case avcodec.FrameEXIF:
		w.Integer("size", int64(len(info.Data)))
	case avcodec.FrameGainMap:
		v.showGainMap(info.GainMap)
	}
}

// showLight writes the largest luminance.
//
// Parameters:
//   - c: the luminance.
func (v sideDataView) showLight(c avcodec.ContentLight) {
	v.w.Integer("max_content", int64(c.Max))
	v.w.Integer("max_average", int64(c.MaxAverage))
}

// showAmbient writes the light around the display.
//
// Parameters:
//   - a: the light.
func (v sideDataView) showAmbient(a avcodec.AmbientViewing) {
	v.rational("ambient_illuminance", a.Illuminance)
	v.rational("ambient_light_x", a.X)
	v.rational("ambient_light_y", a.Y)
}

// show writes the fields for one type of side data. It writes nothing for the types that FFmpeg does not show.
//
// Parameters:
//   - s: the side data.
func (v sideDataView) show(s avcodec.SideData) {
	w, le, data := v.w, binary.LittleEndian, s.Data
	switch s.Type {
	case avcodec.SideDisplayMatrix:
		showStructure(data, v.showMatrix)
	case avcodec.SideStereo3D:
		showStructure(data, v.showStereo)
	case avcodec.SideSpherical:
		showStructure(data, v.showSpherical)
	case avcodec.SideMasteringDisplay:
		showStructure(data, v.showMastering)
	case avcodec.SideDolbyVision:
		showStructure(data, v.showDolbyVision)
	case avcodec.SideHDR10Plus:
		showStructure(data, v.showHDR10Plus)
	case avcodec.SideContentLightLevel:
		showStructure(data, v.showLight)
	case avcodec.SideAmbientViewing:
		showStructure(data, v.showAmbient)
	case avcodec.SideCPBProperties:
		showStructure(data, func(c avcodec.CodedPicture) {
			w.Integer("max_bitrate", c.MaxRate)
			w.Integer("min_bitrate", c.MinRate)
			w.Integer("avg_bitrate", c.AverageRate)
			w.Integer("buffer_size", c.BufferSize)
			w.Integer("vbv_delay", int64(c.Delay))
		})
	case avcodec.SideSkipSamples:
		if len(data) == 10 {
			w.Integer("skip_samples", int64(le.Uint32(data)))
			w.Integer("discard_padding", int64(le.Uint32(data[4:])))
			w.Integer("skip_reason", int64(data[8]))
			w.Integer("discard_reason", int64(data[9]))
		}
	case avcodec.SideAudioService:
		showStructure(data, func(service int32) { w.Integer("service_type", int64(service)) })
	case avcodec.SideMPEGTSStreamID:
		showStructure(data, func(id uint8) { w.Integer("id", int64(id)) })
	case avcodec.SideActiveFormat:
		showStructure(data, func(format uint8) { w.Integer("active_format", int64(format)) })
	case avcodec.SideWebVTTIdentifier, avcodec.SideWebVTTSettings:
		if v.showData {
			w.Data("data", data)
		}
		w.DataHash("data_hash", data)
	case avcodec.SideFrameCropping:
		if len(data) >= 16 {
			for i, side := range []string{"top", "bottom", "left", "right"} {
				w.Integer("crop_"+side, int64(le.Uint32(data[4*i:])))
			}
		}
	case avcodec.SideGainMap:
		showStructure(data, v.showGainMap)
	case avcodec.SideEXIF:
		w.Integer("size", int64(len(data)))
	case avcodec.SideMatroskaBlockAdditional:
		if len(data) >= 8 {
			w.Integer("block_additional_id", int64(binary.BigEndian.Uint64(data)))
			if v.showData {
				w.Data("block_additional_data", data[8:])
			}
		}
	}
}

// showStructure reads a structure and writes it. It writes nothing if the data is too short.
//
// Parameters:
//   - data: the side data.
//   - show: the function that writes the structure.
func showStructure[T any](data []byte, show func(T)) {
	if value, correct := avcodec.UnpackSideData[T](data); correct {
		show(value)
	}
}

// rational writes a rational number.
//
// Parameters:
//   - key: the name of the field.
//   - value: the number.
func (v sideDataView) rational(key string, value avcodec.SideRational) {
	v.w.Rational(key, value.Rational(), "/")
}

// showMatrix writes a change of the position of the pixels.
//
// Parameters:
//   - m: the matrix.
func (v sideDataView) showMatrix(m avcodec.DisplayMatrix) {
	var text strings.Builder
	text.WriteByte('\n')
	for row := range 3 {
		fmt.Fprintf(&text, "%08x: ", row)
		for _, value := range m[3*row:][:3] {
			fmt.Fprintf(&text, " %11d", value)
		}
		text.WriteByte('\n')
	}
	v.w.String("displaymatrix", text.String())
	rotation := m.Rotation()
	if math.IsNaN(rotation) {
		rotation = 0
	}
	v.w.Integer("rotation", int64(rotation))
}

// showStereo writes the positions of the views for the two eyes.
//
// Parameters:
//   - s: the positions.
func (v sideDataView) showStereo(s avcodec.Stereo3D) {
	v.w.String("type", s.Type.String())
	v.w.Bool("inverted", s.Flags&1 != 0)
	v.w.String("view", s.View.String())
	v.w.String("primary_eye", s.PrimaryEye.String())
	v.w.Integer("baseline", int64(s.Baseline))
	v.rational("horizontal_disparity_adjustment", s.DisparityAdjustment)
	v.rational("horizontal_field_of_view", s.FieldOfView)
}

// showSpherical writes the projection of a sphere.
//
// Parameters:
//   - s: the projection.
func (v sideDataView) showSpherical(s avcodec.Spherical) {
	v.w.String("projection", s.Projection.String())
	switch s.Projection {
	case avcodec.ProjectionCubeMap:
		v.w.Integer("padding", int64(s.Padding))
	case avcodec.ProjectionEquirectangularTile:
		left, top, right, bottom := s.TileBounds(v.stream.Width, v.stream.Height)
		v.w.Integer("bound_left", int64(left))
		v.w.Integer("bound_top", int64(top))
		v.w.Integer("bound_right", int64(right))
		v.w.Integer("bound_bottom", int64(bottom))
	}
	v.w.Integer("yaw", int64(s.Yaw/(1<<16)))
	v.w.Integer("pitch", int64(s.Pitch/(1<<16)))
	v.w.Integer("roll", int64(s.Roll/(1<<16)))
}

// showMastering writes the properties of the display on which the video was made.
//
// Parameters:
//   - m: the properties.
func (v sideDataView) showMastering(m avcodec.MasteringDisplay) {
	if m.HasPrimaries != 0 {
		for i, color := range []string{"red", "green", "blue"} {
			v.rational(color+"_x", m.Primaries[i][0])
			v.rational(color+"_y", m.Primaries[i][1])
		}
		v.rational("white_point_x", m.WhitePoint[0])
		v.rational("white_point_y", m.WhitePoint[1])
	}
	if m.HasLuminance != 0 {
		v.rational("min_luminance", m.MinLuminance)
		v.rational("max_luminance", m.MaxLuminance)
	}
}

// showDolbyVision writes the configuration of Dolby Vision.
//
// Parameters:
//   - d: the configuration.
func (v sideDataView) showDolbyVision(d avcodec.DolbyVision) {
	for _, field := range []struct {
		key   string
		value uint8
	}{
		{"dv_version_major", d.Major}, {"dv_version_minor", d.Minor}, {"dv_profile", d.Profile}, {"dv_level", d.Level},
		{"rpu_present_flag", d.HasRPU}, {"el_present_flag", d.HasEnhancement}, {"bl_present_flag", d.HasBase},
		{"dv_bl_signal_compatibility_id", d.Compatibility},
	} {
		v.w.Integer(field.key, int64(field.value))
	}
	packing := "unknown"
	if names := [...]string{"none", "limited", "reserved", "extended"}; int(d.MetadataPacking) < len(names) {
		packing = names[d.MetadataPacking]
	}
	v.w.String("dv_md_compression", packing)
}

// showPrograms writes the section for the programs.
//
// Parameters:
//   - w: the output.
func (p *probe) showPrograms(w *textformat.Writer) error {
	w.Begin("programs")
	defer w.End()
	for _, program := range p.in.Programs {
		if err := p.showProgram(w, program); err != nil {
			return err
		}
	}
	return nil
}

// showProgram writes the section for one program.
//
// Parameters:
//   - w: the output.
//   - program: the program.
func (p *probe) showProgram(w *textformat.Writer, program *avformat.Program) error {
	w.Begin("program")
	defer w.End()
	w.Integer("program_id", int64(program.Code))
	w.Integer("program_num", int64(program.Number))
	w.Integer("nb_streams", int64(len(program.Streams)))
	w.Integer("pmt_pid", int64(program.PMTPID))
	w.Integer("pcr_pid", int64(program.PCRPID))
	if p.selection.section("program_tags") {
		if err := showTags(w, "program_tags", &program.Metadata); err != nil {
			return err
		}
	}
	w.Begin("program_streams")
	defer w.End()
	for _, index := range program.Streams {
		if p.streams[index].selected {
			if err := p.showStream(w, index, "program_stream"); err != nil {
				return err
			}
		}
	}
	return nil
}

// showChapters writes the section for the chapters.
//
// Parameters:
//   - w: the output.
func (p *probe) showChapters(w *textformat.Writer) error {
	w.Begin("chapters")
	defer w.End()
	for _, c := range p.in.Chapters {
		w.Begin("chapter")
		w.Integer("id", c.Code)
		w.Rational("time_base", c.TimeBase, "/")
		w.Integer("start", c.Start)
		w.Time("start_time", c.Start, c.TimeBase)
		w.Integer("end", c.End)
		w.Time("end_time", c.End, c.TimeBase)
		if p.selection.section("chapter_tags") {
			if err := showTags(w, "chapter_tags", &c.Metadata); err != nil {
				return err
			}
		}
		w.End()
	}
	return nil
}

// showPacketTags writes the metadata that a packet changes.
//
// Parameters:
//   - w: the output.
//   - list: the side data of the packet.
func (p *probe) showPacketTags(w *textformat.Writer, list avcodec.SideDataList) {
	if !p.selection.section("packet_tags") {
		return
	}
	var tags avutil.Dict
	tags, err := avcodec.UnpackStrings(list.Get(avcodec.SideStrings))
	if err == nil {
		_ = showTags(w, "packet_tags", &tags) // As in FFmpeg, an incorrect text does not stop the program.
	}
}
