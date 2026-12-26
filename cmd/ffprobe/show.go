// The information about files, streams, packets and frames
// Copyright (c) 2007-2010 Stefano Sabatini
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

// Ported to Go from fftools/ffprobe.c in FFmpeg 9.1.

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/h264"
	"github.com/avsuite-go/ffmpeg/avcodec/hevc"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4video"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/textformat"
)

// integerOrMissing writes a number, or "N/A" if it is zero.
//
// Parameters:
//   - w: the output.
//   - key: the name of the field.
//   - value: the number.
func integerOrMissing(w *textformat.Writer, key string, value int64) {
	w.StringOr(key, fmt.Sprint(value), value != 0, "N/A")
}

// showSide writes a side of the video for a subtitle, or "N/A" if it is zero.
//
// Parameters:
//   - w: the output.
//   - key: the name of the field.
//   - value: the number of pixels.
func showSide(w *textformat.Writer, key string, value int) {
	if value != 0 {
		w.Integer(key, int64(value))
	} else {
		w.Missing(key, "N/A")
	}
}

// bitRate writes a number of bits in one second, or "N/A" if it is zero.
//
// Parameters:
//   - w: the output.
//   - key: the name of the field.
//   - value: the number.
func bitRate(w *textformat.Writer, key string, value int64) {
	if value > 0 {
		w.Quantity(key, value, "bit/s")
	} else {
		w.Missing(key, "N/A")
	}
}

// property writes a color property.
//
// Parameters:
//   - w: the output.
//   - key: the name of the field.
//   - value: the property. Zero shows that it is not known.
//   - missing: the text for zero.
func property[T interface {
	~int
	fmt.Stringer
}](w *textformat.Writer, key string, value T, missing string) {
	w.StringOr(key, value.String(), value != 0, missing)
}

// showTags writes metadata.
//
// Parameters:
//   - w: the output.
//   - section: the name of the section.
//   - tags: the metadata.
func showTags(w *textformat.Writer, section string, tags *avutil.Dict) error {
	if tags.Len() == 0 {
		return nil
	}
	w.Begin(section)
	defer w.End()
	for key, value := range tags.All() {
		if err := w.Text(key, value); err != nil {
			return err
		}
	}
	return nil
}

// showPixelFormat writes the pixel format. In the bit-exact mode, the name does not contain the byte order.
//
// Parameters:
//   - w: the output.
//   - f: the pixel format.
func (p *probe) showPixelFormat(w *textformat.Writer, f avutil.PixelFormat) {
	name := f.String()
	if f != avutil.PixelNone && p.bitExact {
		for _, order := range [][2]string{{"le", "be"}, {"be", "le"}} {
			if base, found := strings.CutSuffix(name, order[0]); found {
				if _, err := avutil.ParsePixelFormat(base + order[1]); err == nil {
					name = base
					break
				}
			}
		}
	}
	w.StringOr("pix_fmt", name, f != avutil.PixelNone, "unknown")
}

// showLayout writes the number of channels and the channel layout.
//
// Parameters:
//   - w: the output.
//   - l: the layout.
func showLayout(w *textformat.Writer, l avutil.ChannelLayout) {
	w.StringOr("channel_layout", l.String(), l.Known(), "unknown")
}

// showPacket writes the section for a packet.
//
// Parameters:
//   - w: the output.
//   - packet: the packet.
func (p *probe) showPacket(w *textformat.Writer, packet *avcodec.Packet) {
	s := p.in.Streams[packet.Stream]
	w.Begin("packet")
	defer w.End()
	w.StringOr("codec_type", s.Type.String(), s.Type != avcodec.Unknown, "unknown")
	w.Integer("stream_index", int64(packet.Stream))
	w.Timestamp("pts", packet.PTS)
	w.Time("pts_time", packet.PTS, s.TimeBase)
	w.Timestamp("dts", packet.DTS)
	w.Time("dts_time", packet.DTS, s.TimeBase)
	w.Duration("duration", "duration_time", packet.Duration, s.TimeBase)
	w.Quantity("size", int64(len(packet.Data)), textformat.Byte)
	w.StringOr("pos", fmt.Sprint(packet.Position), packet.Position >= 0, "N/A")
	flags := []byte("___")
	if packet.Key {
		flags[0] = 'K'
	}
	if packet.Discard {
		flags[1] = 'D'
	}
	if packet.Corrupt {
		flags[2] = 'C'
	}
	w.String("flags", string(flags))
	if p.showData {
		w.Data("data", packet.Data)
	}
	w.DataHash("data_hash", packet.Data)
	list := packet.AllSideData()
	p.showPacketTags(w, list)
	p.showSideData(w, "packet", &s.Parameters, list)
}

// showFrame writes the section for a frame.
//
// Parameters:
//   - w: the output.
//   - frame: the frame.
//   - packet: the packet that contains the frame, or nil if the decoder kept the frame until the end of the stream.
//   - index: the number of the stream.
func (p *probe) showFrame(w *textformat.Writer, frame *avutil.Frame, packet *avcodec.Packet, index int) {
	s := p.in.Streams[index]
	if frame.Subtitle != nil {
		showSubtitle(w, frame)
		return
	}
	pts, dts, source := frame.PTS, int64(avutil.NoTimestamp), frame.Source
	if source != nil {
		pts = source.PTS
	}
	if packet != nil {
		if source == nil {
			source = packet.Source()
		}
		dts = packet.DTS
		if dts != avutil.NoTimestamp {
			dts += frame.Removed
		}
	}
	w.Begin("frame")
	defer w.End()
	defer func() {
		if p.selection.section("frame_tags") {
			_ = showTags(w, "frame_tags", &frame.Metadata) // As in FFmpeg, an incorrect text does not stop the program.
		}
		p.showFrameData(w, s, frame.SideData)
	}()
	w.StringOr("media_type", s.Type.String(), s.Type != avcodec.Unknown, "unknown")
	w.Integer("stream_index", int64(index))
	w.Bool("key_frame", frame.Key)
	for _, t := range []struct {
		name string
		time int64
	}{{"pts", pts}, {"pkt_dts", dts}, {"best_effort_timestamp", frame.PTS}} {
		w.Timestamp(t.name, t.time)
		w.Time(t.name+"_time", t.time, s.TimeBase)
	}
	w.Duration("duration", "duration_time", frame.Duration, s.TimeBase)
	if source != nil {
		w.StringOr("pkt_pos", fmt.Sprint(source.Position), source.Position >= 0, "N/A")
		w.Quantity("pkt_size", int64(source.Size), textformat.Byte)
	} else {
		w.Missing("pkt_pos", "N/A")
		w.Missing("pkt_size", "N/A")
	}
	if s.Type == avcodec.Audio {
		w.StringOr("sample_fmt", frame.SampleFormat.String(), frame.SampleFormat != avutil.SampleNone, "unknown")
		w.Integer("nb_samples", int64(frame.Samples))
		w.Integer("channels", int64(frame.Layout.Channels))
		showLayout(w, frame.Layout)
		return
	}
	w.Integer("width", int64(frame.Width))
	w.Integer("height", int64(frame.Height))
	w.Integer("crop_top", int64(frame.Crop.Top))
	w.Integer("crop_bottom", int64(frame.Crop.Bottom))
	w.Integer("crop_left", int64(frame.Crop.Left))
	w.Integer("crop_right", int64(frame.Crop.Right))
	p.showPixelFormat(w, frame.PixelFormat)
	aspect := s.Aspect
	if aspect.Num == 0 {
		aspect = frame.SampleAspect
	}
	showAspect(w, "sample_aspect_ratio", aspect)
	w.String("pict_type", frame.Picture.String())
	w.Bool("interlaced_frame", frame.Interlaced)
	w.Bool("top_field_first", frame.TopFieldFirst)
	w.Bool("lossless", false)
	w.Integer("repeat_pict", int64(frame.ExtraFields))
	property(w, "color_range", frame.Color.Range, "unknown")
	property(w, "color_space", frame.Color.Space, "unknown")
	property(w, "color_primaries", frame.Color.Primaries, "unknown")
	property(w, "color_transfer", frame.Color.Transfer, "unknown")
	property(w, "chroma_location", frame.Color.Location, "unspecified")
	property(w, "alpha_mode", frame.Color.Alpha, "unspecified")
}

// showSubtitle writes the section for a subtitle.
//
// Parameters:
//   - w: the output.
//   - frame: the frame with the subtitle.
func showSubtitle(w *textformat.Writer, frame *avutil.Frame) {
	s := frame.Subtitle
	w.Begin("subtitle")
	defer w.End()
	w.String("media_type", avcodec.Subtitle.String())
	w.Timestamp("pts", frame.PTS)
	w.Time("pts_time", frame.PTS, avutil.Microseconds)
	format := int64(0)
	if slices.ContainsFunc(s.Regions, func(r avutil.SubtitleRegion) bool { return r.Pixels == nil }) {
		format = 1 // Text
	}
	w.Integer("format", format)
	w.Integer("start_display_time", int64(s.Start))
	w.Integer("end_display_time", int64(s.End))
	w.Integer("num_rects", int64(len(s.Regions)))
}

// showAspect writes an aspect ratio, or "N/A" if it is not known.
//
// Parameters:
//   - w: the output.
//   - key: the name of the field.
//   - aspect: the ratio.
func showAspect(w *textformat.Writer, key string, aspect avutil.Rational) {
	if aspect.Num > 0 && aspect.Den > 0 {
		aspect, _ = avutil.Reduce(int64(aspect.Num), int64(aspect.Den), 1<<31-1)
		w.Rational(key, aspect, ":")
	} else {
		w.Missing(key, "N/A")
	}
}

// showStream writes the section for a stream.
//
// Parameters:
//   - w: the output.
//   - index: the number of the stream.
//   - section: the name of the section, which depends on the place of the stream in the output.
func (p *probe) showStream(w *textformat.Writer, index int, section string) error {
	s := p.streams[index]
	w.Begin(section)
	defer w.End()
	w.Integer("index", int64(index))
	w.StringOr("codec_name", string(s.ID), s.ID.Info().ID != avcodec.None, "unknown")
	if !p.bitExact {
		longName := s.ID.Info().LongName
		w.StringOr("codec_long_name", longName, longName != "", "unknown")
	}
	if name := s.ID.ProfileName(s.Profile); name != "" && !p.bitExact {
		w.String("profile", name)
	} else {
		w.StringOr("profile", strconv.Itoa(s.Profile.Or(0)), s.Profile.Known(), "unknown")
	}
	if s.Level.Known() {
		w.Integer("level", int64(s.Level.Or(0)))
	} else {
		w.OptionalInteger("level", -99)
	}
	w.StringOr("codec_type", s.Type.String(), s.Type != avcodec.Unknown, "unknown")
	w.String("codec_tag_string", tagText(s.Tag))
	w.String("codec_tag", fmt.Sprintf("0x%04x", s.Tag))
	if name := isom.CodecString(&s.Parameters, s.AverageRate); name != "" {
		w.String("mime_codec_string", name)
	}
	switch s.Type {
	case avcodec.Video:
		p.showVideo(w, s)
	case avcodec.Audio:
		w.StringOr("sample_fmt", s.SampleFormat.String(), s.SampleFormat != avutil.SampleNone, "unknown")
		w.Quantity("sample_rate", int64(s.SampleRate), "Hz")
		w.Integer("channels", int64(s.Layout.Channels))
		showLayout(w, s.Layout)
		w.Integer("bits_per_sample", int64(s.ID.BitsPerSample()))
		w.Integer("initial_padding", int64(s.InitialPadding))
		w.Integer("seek_preroll", int64(s.SeekPreroll))
	case avcodec.Subtitle:
		showSide(w, "width", s.Width)
		showSide(w, "height", s.Height)
	}
	if e, found := avcodec.DecoderAs[avcodec.Exporter](s.decoder); found && p.private {
		for _, v := range e.Exported() {
			w.String(v.Name, v.Value)
		}
	}
	if p.private {
		for _, v := range p.in.Exported() {
			w.String(v.Name, v.Value)
		}
	}
	w.StringOr("id", fmt.Sprintf("0x%x", uint32(s.Code)), p.in.Format.ShowCodes, "N/A")
	rate, average := s.BaseRate, s.AverageRate
	rate.Den, average.Den = max(rate.Den, 0), max(average.Den, 0)
	w.Rational("r_frame_rate", rate, "/")
	w.Rational("avg_frame_rate", average, "/")
	w.Rational("time_base", s.TimeBase, "/")
	w.Timestamp("start_pts", s.Start)
	w.Time("start_time", s.Start, s.TimeBase)
	w.Timestamp("duration_ts", s.Duration)
	w.Time("duration", s.Duration, s.TimeBase)
	usual, most := s.bitRates()
	bitRate(w, "bit_rate", usual)
	bitRate(w, "max_bit_rate", most)
	integerOrMissing(w, "bits_per_raw_sample", int64(s.rawBits()))
	integerOrMissing(w, "nb_frames", s.Frames)
	integerOrMissing(w, "nb_read_frames", s.frames)
	integerOrMissing(w, "nb_read_packets", s.packets)
	if p.showData {
		w.Data("extradata", s.Extradata)
	}
	if len(s.Extradata) > 0 {
		w.Integer("extradata_size", int64(len(s.Extradata)))
		w.DataHash("extradata_hash", s.Extradata)
	}
	if p.anyStream("_disposition") {
		showDispositions(w, section+"_disposition", s.Disposition)
	}
	if p.anyStream("_tags") {
		if err := showTags(w, section+"_tags", &s.Metadata); err != nil {
			return err
		}
	}
	p.showSideData(w, section, &s.Parameters, s.SideData)
	return nil
}

// anyStream tells if the program must show a part of the streams. The selection for one place of the streams in the output
// applies to all places, as in FFmpeg.
//
// Parameters:
//   - part: the end of the name of the section.
func (p *probe) anyStream(part string) bool {
	return p.selection.section("stream"+part) || p.selection.section("program_stream"+part) ||
		p.selection.section("stream_group_stream"+part)
}

// showDispositions writes the purposes of a stream or a group.
//
// Parameters:
//   - w: the output.
//   - section: the name of the section.
//   - value: the purposes.
func showDispositions(w *textformat.Writer, section string, value avformat.Disposition) {
	w.Begin(section)
	defer w.End()
	for _, d := range avformat.DispositionNames {
		w.Bool(d.Name, value&d.Value != 0)
	}
}

// showVideo writes the fields that only video streams have.
//
// Parameters:
//   - w: the output.
//   - s: the stream.
func (p *probe) showVideo(w *textformat.Writer, s *stream) {
	width, height := int64(s.Width), int64(s.Height)
	w.Integer("width", width)
	w.Integer("height", height)
	if s.hasDecoder() {
		codedWidth, codedHeight := width, height
		switch s.ID {
		case avcodec.MPEG1Video, avcodec.MPEG2Video:
			codedWidth, codedHeight = 0, 0 // The decoder does not trust the size in the container.
		case avcodec.HEVC:
			if p := hevc.ReadProperties(s.Extradata); p.CodedWidth > 0 {
				codedWidth, codedHeight = int64(p.CodedWidth), int64(p.CodedHeight)
			}
		}
		if finder, is := avcodec.DecoderAs[avcodec.SizeFinder](s.decoder); is {
			if width, height := finder.CodedSize(); width > 0 {
				codedWidth, codedHeight = int64(width), int64(height)
			}
		}
		w.Integer("coded_width", codedWidth)
		w.Integer("coded_height", codedHeight)
		if p.analyze {
			w.Integer("closed_captions", 0)
			w.Integer("film_grain", 0)
		}
	}
	w.Integer("has_b_frames", int64(s.VideoDelay))
	aspect := s.GuessAspect()
	showAspect(w, "sample_aspect_ratio", aspect)
	display := avutil.Rational{}
	if aspect.Num > 0 {
		display, _ = avutil.Reduce(width*int64(aspect.Num), height*int64(aspect.Den), 1<<20)
	}
	showAspect(w, "display_aspect_ratio", display)
	p.showPixelFormat(w, s.PixelFormat)
	property(w, "color_range", s.Color.Range, "unknown")
	property(w, "color_space", s.Color.Space, "unknown")
	property(w, "color_transfer", s.Color.Transfer, "unknown")
	property(w, "color_primaries", s.Color.Primaries, "unknown")
	property(w, "chroma_location", s.Color.Location, "unspecified")
	w.StringOr("field_order", s.FieldOrder.String(), s.FieldOrder != avcodec.FieldUnknown, "unknown")
	if s.hasDecoder() && p.readFrames {
		w.Integer("refs", 1)
	}
	switch s.ID {
	case avcodec.H264:
		sizeBytes := new(h264.ParameterSets).AddExtradata(s.Extradata)
		w.String("is_avc", strconv.FormatBool(sizeBytes > 0))
		w.String("nal_length_size", strconv.Itoa(sizeBytes))
	case avcodec.MPEG4:
		var h mpeg4video.Headers
		if len(s.Extradata) > 0 {
			parameters := s.Parameters
			_ = h.Read(&parameters, s.Extradata, true) // The values are false for incorrect data.
		}
		w.String("quarter_sample", strconv.FormatBool(h.QuarterSample))
		w.String("divx_packed", strconv.FormatBool(h.Packed))
	case avcodec.HEVC:
		p := hevc.ReadProperties(s.Extradata)
		w.String("view_ids_available", joinNumbers(p.Views))
		w.String("view_pos_available", joinNumbers(p.Positions))
	}
}

// joinNumbers returns a list of numbers with commas between them.
//
// Parameters:
//   - numbers: the numbers.
func joinNumbers[T int | uint32](numbers []T) string {
	var out strings.Builder
	for i, n := range numbers {
		if i > 0 {
			out.WriteByte(',')
		}
		fmt.Fprint(&out, n)
	}
	return out.String()
}

// tagText returns the characters of a codec tag. A character that is not a letter, a digit or a usual sign becomes a
// number in brackets.
//
// Parameters:
//   - tag: the tag.
func tagText(tag uint32) string {
	var out strings.Builder
	for i := range 4 {
		c := rune(tag >> (8 * i) & 0xFF)
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c != 0 && strings.ContainsRune(". -_", c):
			out.WriteRune(c)
		default:
			fmt.Fprintf(&out, "[%d]", c)
		}
	}
	return out.String()
}

// showFormat writes the section for the file.
//
// Parameters:
//   - w: the output.
func (p *probe) showFormat(w *textformat.Writer) error {
	in := p.in
	w.Begin("format")
	defer w.End()
	name := in.Address
	if p.shownInput != nil {
		name = *p.shownInput
	}
	if err := w.Text("filename", name); err != nil {
		return err
	}
	w.Integer("nb_streams", int64(len(in.Streams)))
	w.Integer("nb_programs", int64(len(in.Programs)))
	w.Integer("nb_stream_groups", int64(len(in.Groups)))
	w.String("format_name", in.Format.Name)
	if !p.bitExact {
		w.StringOr("format_long_name", in.Format.LongName, in.Format.LongName != "", "unknown")
	}
	w.Time("start_time", in.Start, avutil.Microseconds)
	duration := in.Duration()
	if duration == 0 {
		duration = avutil.NoTimestamp
	}
	w.Time("duration", duration, avutil.Microseconds)
	if !in.HasFile() {
		w.Missing("size", "N/A")
	} else {
		w.Quantity("size", in.Size(), textformat.Byte)
	}
	bitRate(w, "bit_rate", in.BitRate())
	w.Integer("probe_score", int64(in.Score))
	if p.selection.section("format_tags") {
		return showTags(w, "format_tags", &in.Metadata)
	}
	return nil
}

// tagError returns the number of an FFmpeg error whose name has four characters.
//
// Parameters:
//   - name: the characters.
func tagError(name string) int64 {
	return -(int64(name[0]) | int64(name[1])<<8 | int64(name[2])<<16 | int64(name[3])<<24)
}

// showError writes the section for an error, with the number and the text of FFmpeg.
//
// Parameters:
//   - w: the output.
//   - err: the error.
func showError(w *textformat.Writer, err error) {
	code, text := tagError("UNKN"), "Unknown error occurred"
	var system syscall.Errno
	switch {
	case errors.As(err, &system):
		code, text = -int64(system), system.Error()
		text = strings.ToUpper(text[:1]) + text[1:]
	case errors.Is(err, fs.ErrNotExist):
		code, text = -int64(syscall.ENOENT), "No such file or directory"
	case errors.Is(err, avutil.ErrInvalidData):
		code, text = tagError("INDA"), "Invalid data found when processing input"
	case errors.Is(err, avutil.ErrUnsupported):
		code, text = tagError("PAWE"), "Not yet implemented in FFmpeg, patches welcome"
	}
	w.Begin("error")
	w.Integer("code", code)
	w.String("string", text)
	w.End()
}
