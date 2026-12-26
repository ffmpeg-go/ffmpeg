// The demuxer and the muxer for YUV4MPEG files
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

// Ported to Go from libavformat/yuv4mpegdec.c and libavformat/yuv4mpegenc.c in FFmpeg 9.1.

// Package yuv4mpeg reads and writes YUV4MPEG files. They contain raw video with a short text header.
package yuv4mpeg

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	d := avformat.Descriptor{Name: "yuv4mpegpipe", LongName: "YUV4MPEG pipe", Extensions: []string{"y4m"}}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, Open: open})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: avcodec.RawVideo, OneStreamPerType: true, New: newMuxer,
	})
}

const (
	fileStart  = "YUV4MPEG2"
	frameStart = "FRAME"
)

// colorSpace connects the name of a pixel format in the header with its name in FFmpeg.
type colorSpace struct {
	name     string
	format   string
	location avutil.ChromaLocation
}

// colorSpaces lists the names of the usual field. The program uses the first name that agrees with the start of the field.
var colorSpaces = []colorSpace{
	{"420jpeg", "yuv420p", avutil.ChromaCenter}, {"420mpeg2", "yuv420p", avutil.ChromaLeft}, {"420paldv", "yuv420p", avutil.ChromaTopleft},
	{"420p16", "yuv420p16", 0}, {"422p16", "yuv422p16", 0}, {"444p16", "yuv444p16", 0},
	{"420p14", "yuv420p14", 0}, {"422p14", "yuv422p14", 0}, {"444p14", "yuv444p14", 0},
	{"420p12", "yuv420p12", 0}, {"422p12", "yuv422p12", 0}, {"444p12", "yuv444p12", 0},
	{"420p10", "yuv420p10", 0}, {"422p10", "yuv422p10", 0}, {"444p10", "yuv444p10", 0},
	{"420p9", "yuv420p9", 0}, {"422p9", "yuv422p9", 0}, {"444p9", "yuv444p9", 0},
	{"420", "yuv420p", avutil.ChromaCenter}, {"411", "yuv411p", 0}, {"422", "yuv422p", 0},
	{"444alpha", "yuva444p", 0}, {"444", "yuv444p", 0},
	{"mono16", "gray16", 0}, {"mono12", "gray12", 0}, {"mono10", "gray10", 0}, {"mono9", "gray9", 0}, {"mono", "gray", 0},
}

// oldColorSpaces lists the names of the field YSCSS, which old programs use.
var oldColorSpaces = []colorSpace{
	{"420JPEG", "yuv420p", 0}, {"420MPEG2", "yuv420p", 0}, {"420PALDV", "yuv420p", 0},
	{"420P9", "yuv420p9", 0}, {"422P9", "yuv422p9", 0}, {"444P9", "yuv444p9", 0},
	{"420P10", "yuv420p10", 0}, {"444P10", "yuv444p10", 0},
	{"420P12", "yuv420p12", 0}, {"422P12", "yuv422p12", 0}, {"444P12", "yuv444p12", 0},
	{"420P14", "yuv420p14", 0}, {"422P14", "yuv422p14", 0}, {"444P14", "yuv444p14", 0},
	{"420P16", "yuv420p16", 0}, {"422P16", "yuv422p16", 0}, {"444P16", "yuv444p16", 0},
	{"411", "yuv411p", 0}, {"422", "yuv422p", 0}, {"444", "yuv444p", 0},
}

// find returns the color space of a field, or nil.
//
// Parameters:
//   - list: the names.
//   - field: the field.
func find(list []colorSpace, field string) *colorSpace {
	for i := range list {
		if strings.HasPrefix(field, list[i].name) {
			return &list[i]
		}
	}
	return nil
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if strings.HasPrefix(string(start[:min(len(start), len(fileStart))]), fileStart) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// demuxer reads files.
type demuxer struct {
	in    *avformat.Input
	start int64 // The position of the first frame.
	size  int   // The number of bytes of a frame, without its header.
}

// readLine reads the text to the end of the line. The result is false if the line is too long.
//
// Parameters:
//   - r: the reader.
//   - most: the largest number of bytes.
func readLine(r *avformat.Reader, most int) (string, bool) {
	line := make([]byte, 0, most)
	for range most {
		b := r.Byte()
		if b == '\n' {
			return string(line), true
		}
		line = append(line, b)
	}
	return string(line), false
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	line, complete := readLine(in.Reader, 128)
	if !complete {
		return nil, errors.New("header too large")
	}
	if !strings.HasPrefix(line, fileStart) {
		return nil, errors.New("invalid magic number for yuv4mpeg")
	}
	h := header{Parameters: avcodec.Parameters{Type: avcodec.Video, ID: avcodec.RawVideo, Width: -1, Height: -1}}
	if err := h.read(line[min(len(line), len(fileStart)+1):]); err != nil {
		return nil, err
	}
	if h.Width == -1 || h.Height == -1 {
		return nil, fmt.Errorf("the header has no picture size: %w", avutil.ErrInvalidData)
	}
	var err error
	if h.PixelFormat, err = avutil.ParsePixelFormat(cmp.Or(h.format, h.oldFormat, "yuv420p")); err != nil {
		return nil, err
	}
	d := &demuxer{in: in, start: in.Reader.Tell()}
	if d.size, err = avutil.ImageSize(h.PixelFormat, h.Width, h.Height); err != nil {
		return nil, err
	}
	if h.rate.Num <= 0 || h.rate.Den <= 0 {
		h.rate = avutil.Rational{Num: 25, Den: 1}
	}
	if h.aspect == (avutil.Rational{}) {
		h.aspect.Den = 1
	}
	rate, _ := avutil.Reduce(int64(h.rate.Num), int64(h.rate.Den), 1<<31-1)
	s := in.AddStream(h.Parameters, rate.Inverse())
	s.AverageRate, s.Aspect = rate, h.aspect
	s.Duration = (in.Reader.Size() - d.start) / d.frameSize()
	return d, nil
}

// header is the contents of the header.
type header struct {
	avcodec.Parameters
	format, oldFormat string // The names of the pixel format from the two fields, or empty.
	rate, aspect      avutil.Rational
}

// read reads the fields of the header.
//
// Parameters:
//   - text: the fields, with spaces between them.
func (h *header) read(text string) error {
	for text != "" {
		kind := text[0]
		text = text[1:]
		field, _, _ := strings.Cut(text, " ")
		used := len(field)
		switch kind {
		case ' ':
			continue
		case 'W', 'H':
			target := &h.Width
			if kind == 'H' {
				target = &h.Height
			}
			*target, used = 0, 0
			cscan.Scan(text, "%d%n", target, &used)
		case 'C':
			c := find(colorSpaces, field)
			if c == nil {
				return fmt.Errorf("the stream contains an unknown pixel format: %w", avutil.ErrInvalidData)
			}
			h.format, h.Color.Location = c.format, cmp.Or(c.location, h.Color.Location)
		case 'I':
			order, found := map[string]avcodec.FieldOrder{
				"?": avcodec.FieldUnknown, "p": avcodec.FieldProgressive, "t": avcodec.FieldTopTop, "b": avcodec.FieldBottomBottom,
			}[text[:min(len(text), 1)]]
			if strings.HasPrefix(text, "m") {
				return errors.New("the stream contains mixed interlaced and non-interlaced frames")
			}
			if !found {
				return errors.New("the header has an invalid field order")
			}
			h.FieldOrder, used = order, 1
		case 'F':
			cscan.Scan(field, "%d:%d", &h.rate.Num, &h.rate.Den)
		case 'A':
			cscan.Scan(field, "%d:%d", &h.aspect.Num, &h.aspect.Den)
		case 'X':
			h.readExtension(field)
		default:
			used = 0
		}
		// As in FFmpeg, ignore the byte after a field.
		text = text[min(len(text), used+1):]
	}
	return nil
}

// readExtension reads a field with a name.
//
// Parameters:
//   - field: the field.
func (h *header) readExtension(field string) {
	if name, found := strings.CutPrefix(field, "YSCSS="); found {
		if c := find(oldColorSpaces, name); c != nil {
			h.oldFormat = c.format
		}
	} else if name, found := strings.CutPrefix(field, "COLORRANGE="); found {
		if strings.HasPrefix(name, "FULL") {
			h.Color.Range = avutil.RangeFull
		} else if strings.HasPrefix(name, "LIMITED") {
			h.Color.Range = avutil.RangeLimited
		}
	}
}

// frameSize returns the number of bytes of a frame with a usual header.
func (d *demuxer) frameSize() int64 { return int64(d.size) + int64(len(frameStart)) + 1 }

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	at := r.Tell()
	line, complete := readLine(r, 80)
	switch {
	case r.EOF():
		return cmp.Or(r.Err(), io.EOF)
	case !complete, !strings.HasPrefix(line, frameStart):
		return fmt.Errorf("a frame has no header: %w", avutil.ErrInvalidData)
	}
	if err := r.ReadPacket(p, d.size); err != nil {
		return err
	}
	if len(p.Data) < d.size {
		p.Release()
		return io.EOF
	}
	p.PTS, p.Duration = (at-d.start)/d.frameSize(), 1
	return nil
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(_ *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if flags&avformat.SeekBackward != 0 {
		time = max(0, time-1)
	}
	if time < 0 || time > (1<<62)/d.frameSize() {
		return fmt.Errorf("frame %d is not in the file", time)
	}
	return d.in.Reader.SeekTo(time*d.frameSize() + d.start)
}

// muxer writes files.
type muxer struct {
	avformat.RawMuxer
	colors string // The fields for the pixel format and the range.
}

// officialFormats lists the formats that the tools for this file format know. The first element is the name for the header.
var officialFormats = map[string]string{
	"yuv411p": "411", "gray": "mono", "yuv420p": "420jpeg", "yuv422p": "422", "yuv444p": "444",
	"yuvj420p": "420jpeg", "yuvj422p": "422", "yuvj444p": "444",
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	s := out.Streams[0]
	if s.ID != avcodec.RawVideo {
		return nil, fmt.Errorf("the codec %s is not supported: %w", s.ID, avutil.ErrInvalidData)
	}
	format := strings.TrimSuffix(s.PixelFormat.String(), "le")
	name, official := officialFormats[format]
	switch {
	case format == "yuv411p":
		out.Warn("generating rarely used 4:1:1 YUV stream, some mjpegtools might not work")
	case format == "yuv420p" && s.Color.Location == avutil.ChromaTopleft:
		name = "420paldv"
	case format == "yuv420p" && s.Color.Location == avutil.ChromaLeft:
		name = "420mpeg2"
	case !official:
		for _, c := range colorSpaces {
			if c.format == format {
				name = c.name
			}
		}
		if name == "" {
			return nil, fmt.Errorf("the format cannot contain the pixel format %s; select a different one with -pix_fmt", format)
		}
		if out.Strict >= avutil.ComplianceNormal {
			return nil, fmt.Errorf("'%s' is not an official yuv4mpegpipe pixel format. Use '-strict -1' to encode to this pixel format", format)
		}
		out.Warn("generating non standard YUV stream. Mjpegtools will not work")
	}
	m := &muxer{RawMuxer: avformat.RawMuxer{Out: out}, colors: " C" + name}
	if !strings.HasPrefix(name, "mono") {
		m.colors += " XYSCSS=" + strings.TrimSuffix(strings.ToUpper(name), "ALPHA")
	}
	switch {
	case s.Color.Range == avutil.RangeFull, strings.HasPrefix(format, "yuvj"):
		m.colors += " XCOLORRANGE=FULL"
	case s.Color.Range == avutil.RangeLimited:
		m.colors += " XCOLORRANGE=LIMITED"
	}
	return m, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	s := m.Out.Streams[0]
	rate, _ := avutil.Reduce(int64(s.TimeBase.Den), int64(s.TimeBase.Num), 1<<31-1)
	aspect := s.Aspect
	if aspect.Num == 0 && aspect.Den == 1 {
		aspect.Den = 0 // This means that the aspect is not known.
	}
	order := "p"
	switch s.FieldOrder {
	case avcodec.FieldTopTop, avcodec.FieldTopBottom:
		order = "t"
	case avcodec.FieldBottomBottom, avcodec.FieldBottomTop:
		order = "b"
	}
	m.Out.Writer.Write(fmt.Appendf(nil, "%s W%d H%d F%d:%d I%s A%d:%d%s\n",
		fileStart, s.Width, s.Height, rate.Num, rate.Den, order, aspect.Num, aspect.Den, m.colors))
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	m.Out.Writer.Write([]byte(frameStart + "\n"))
	return m.RawMuxer.WritePacket(p)
}
