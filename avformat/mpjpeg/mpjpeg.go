// The demuxer and the muxer for MIME multipart JPEG
// Copyright (c) 2000-2003 Fabrice Bellard, 2015 Luca Barbato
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

// Ported to Go from libavformat/mpjpegdec.c and mpjpeg.c in FFmpeg 9.1.

// Package mpjpeg reads and writes JPEG pictures as the parts of a MIME message. Many network cameras send their video in
// this format.
package mpjpeg

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	anyBoundary = "--" // The start of each line between two parts.
	longestLine = 127
)

func init() {
	d := avformat.Descriptor{Name: "mpjpeg", LongName: "MIME multipart JPEG", Extensions: []string{"mjpg"}}
	muxer := avformat.MuxerDescriptor{
		Descriptor: d, VideoCodec: avcodec.MJPEG, OnlyUsualCodecs: true, NoTimestamps: true, New: newMuxer,
	}
	muxer.Options = []string{"boundary_tag"}
	avformat.RegisterMuxer(&muxer)
	d.Options = []string{"strict_mime_boundary"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, NoTimestamps: true, Probe: probe, Open: open})
}

// readLine reads a line without the spaces at its end.
//
// Parameters:
//   - r: the reader.
//   - most: the largest number of bytes in the result.
func readLine(r *avformat.Reader, most int) (string, error) {
	line := r.Line(most)
	if r.EOF() {
		if err := r.Err(); err != nil {
			return "", err
		}
		return "", io.EOF
	}
	return strings.TrimRight(line, " \f\n\r\t\v"), nil
}

// readHeader reads the header of a part.
//
// Parameters:
//   - r: the reader.
//   - boundary: the start of the first line.
//   - warn: gets a message about an incorrect size.
//
// The result is the size of the picture, or a number that is not larger than zero if the header does not have it.
func readHeader(r *avformat.Reader, boundary string, warn func(string)) (int, error) {
	line, err := readLine(r, longestLine)
	for err == nil && line == "" {
		line, err = readLine(r, longestLine)
	}
	if err != nil {
		return 0, err
	}
	if !strings.HasPrefix(line, boundary) {
		return 0, fmt.Errorf("Expected boundary '%s' not found, instead found a line of %d bytes: %w",
			boundary, len(line), avutil.ErrInvalidData)
	}
	size, isJPEG := -1, false
	for !r.EOF() {
		if line, err = readLine(r, longestLine); err == io.EOF || err == nil && line == "" {
			break
		}
		if err != nil {
			return 0, err
		}
		name, value, found := strings.Cut(line, ":")
		if !found {
			if strings.TrimSpace(line) != "" {
				return 0, avutil.ErrInvalidData
			}
			break
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimRight(name, " \t\f\v\r\n")) {
		case "content-type":
			if !strings.EqualFold(value, "image/jpeg") {
				return 0, fmt.Errorf("Unexpected %s : %s: %w", name, value, avutil.ErrInvalidData)
			}
			isJPEG = true
		case "content-length":
			if size = parseSize(value); size < 0 {
				warn("Invalid Content-Length value : " + value)
			}
		}
	}
	if !isJPEG {
		return 0, avutil.ErrInvalidData
	}
	return size, nil
}

// parseSize reads the number at the start of a text. The result is negative if it is too large.
//
// Parameters:
//   - s: the text.
func parseSize(s string) int {
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || end == 0 && (s[0] == '-' || s[0] == '+')) {
		end++
	}
	n, err := strconv.ParseInt(s[:end], 10, 64)
	if err != nil && end > 1 || n > math.MaxInt32 {
		return -1
	}
	return int(int32(n))
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if !bytes.HasPrefix(start, []byte(anyBoundary)) {
		return 0
	}
	if _, err := readHeader(avformat.NewMemoryReader(start), anyBoundary, func(string) {}); err != nil {
		return 0
	}
	return avformat.ProbeScoreMax
}

// demuxer reads one picture in each packet.
type demuxer struct {
	in       *avformat.Input
	boundary string
	end      []byte // The bytes after a picture.
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	const longestBoundary = 72
	// The boundary from the type of an HTTP message is not available. Then FFmpeg also uses all boundaries.
	options.Bool("strict_mime_boundary", false)
	if err := options.Err(); err != nil {
		return nil, err
	}
	r := in.Reader
	start, line := r.Tell(), ""
	for line == "" {
		var err error
		if line, err = readLine(r, longestBoundary); err != nil {
			return nil, err
		}
	}
	if !strings.HasPrefix(line, anyBoundary) {
		return nil, avutil.ErrInvalidData
	}
	in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.MJPEG}, avutil.Rational{Num: 1, Den: 25}).SetTimeBase(60, 1, 25)
	return &demuxer{in, anyBoundary, []byte("\r\n" + anyBoundary)}, r.SeekTo(start)
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	size, err := readHeader(r, d.boundary, d.in.Warn)
	if err != nil {
		return err
	}
	if size > 0 {
		return r.ReadPacket(p, size)
	}

	// The picture continues to the next boundary or to the end of the file.
	const block = 2048
	p.Position = r.Tell()
	for {
		start := len(p.Data)
		if err := r.AppendPacket(p, block); err != nil {
			if err == io.EOF && len(p.Data) > 0 {
				return nil
			}
			return err
		}
		added := p.Data[start:]
		// The end of the block can contain the start of a boundary. Then the next block starts there.
		left := len(d.end) - 1
		at := bytes.Index(added, d.end)
		if at >= 0 {
			left = len(added) - at
		} else if len(added) < len(d.end) {
			left = len(added) - 1
		}
		if err := r.Skip(-int64(left)); err != nil {
			return err
		}
		if p.Data = p.Data[:len(p.Data)-left]; at >= 0 {
			return nil
		}
	}
}

// muxer writes a header before each picture.
type muxer struct {
	avformat.RawMuxer
	boundary string
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	return &muxer{avformat.RawMuxer{Out: out}, options.String("boundary_tag", "ffmpeg")}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	m.Out.Writer.WriteString("--" + m.boundary + "\r\n")
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	w := m.Out.Writer
	w.WriteString(fmt.Sprintf("Content-type: image/jpeg\r\nContent-length: %d\r\n\r\n", len(p.Data)))
	w.Write(p.Data)
	w.WriteString("\r\n--" + m.boundary + "\r\n")
	return nil
}
