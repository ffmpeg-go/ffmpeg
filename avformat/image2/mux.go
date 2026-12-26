// The muxers for pictures
// Copyright (c) 2000-2002 Fabrice Bellard, 2004 Michael Niedermayer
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

// Ported to Go from libavformat/img2enc.c in FFmpeg 9.1.

package image2

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	d := avformat.MuxerDescriptor{
		VideoCodec: avcodec.MJPEG, NameCodec: codecForName, NoTimestamps: true, NoDimensions: true, New: newMuxer,
		Descriptor: avformat.Descriptor{Options: []string{
			"update", "start_number", "strftime", "frame_pts", "atomic_writing", "protocol_opts", "update_filemtime",
		}},
	}
	pipe := d
	pipe.Name, pipe.LongName = "image2pipe", "piped image2 sequence"
	avformat.RegisterMuxer(&pipe)
	d.Name, d.LongName, d.NoFile, d.Sequence = "image2", "image2 sequence", true, true
	d.Extensions = strings.Split("bmp,dpx,exr,jls,jpeg,jpg,jxs,jxl,ljpg,pam,pbm,pcx,pfm,pgm,pgmyuv,phm,"+
		"png,ppm,sgi,tga,tif,tiff,jp2,j2c,j2k,xwd,sun,ras,rs,im1,im8,"+
		"im24,sunras,vbn,xbm,xface,pix,y,avif,qoi,hdr,wbmp", ",")
	avformat.RegisterMuxer(&d)
}

// containers gives the muxer for each codec whose packets are not complete files.
var containers = map[avcodec.ID]string{"gif": "gif", "fits": "fits", "av1": "avif"}

// muxer writes each packet to its own file, or all packets to one file.
type muxer struct {
	out       *avformat.Output
	container string // The muxer for each file, or empty if a packet is a complete file.
	planes    *avutil.PixelDescriptor

	first, number int // The numbers of the first and the next file.
	update        bool
	useClock      bool // The address has the date and the time.
	useTime       bool // The number in the address is the time of the packet.
	rename        bool // Write each file with a different name first.

	created    time.Time
	setChanged bool // Set the time of the last change of each file.
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{
		out: out, first: options.Int("start_number", 1, 0, math.MaxInt32), update: options.Bool("update", false),
		useClock: options.Bool("strftime", false), useTime: options.Bool("frame_pts", false),
		rename: options.Bool("atomic_writing", false), setChanged: options.Bool("update_filemtime", false),
	}
	if options.String("protocol_opts", "") != "" {
		return nil, errors.New("the option protocol_opts is not available")
	}
	m.number = m.first
	s := out.Streams[0]
	m.container = containers[s.ID]
	if s.ID == avcodec.RawVideo && strings.EqualFold(path.Ext(out.Address), ".y") && len(out.Streams) == 1 && s.PixelFormat != avutil.PixelNone {
		if d := s.PixelFormat.Descriptor(); d.Flags&avutil.PixelPlanar != 0 && d.Components >= 3 {
			m.planes = d
		}
	}
	if m.setChanged {
		m.readCreationTime()
	}
	return m, nil
}

// readCreationTime finds the time for the first file in the metadata.
func (m *muxer) readCreationTime() {
	if protocol, _, found := strings.Cut(m.out.Address, ":"); found && protocol != "file" && len(protocol) > 1 {
		m.out.Warn("update_filemtime is only supported for local files, it will be ignored")
		m.setChanged = false
		return
	}
	text, _ := m.out.Metadata.Get("creation_time")
	var err error
	if m.created, err = avutil.ParseDate(text); err != nil {
		m.out.Warn("No valid creation_time metadata found, update_filemtime will be ignored")
		m.setChanged = false
	}
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error { return nil }

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error { return nil }

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	defer func() { m.number++ }()
	if !m.out.Format.NoFile {
		return m.writeContents(m.out.Writer, p)
	}
	name, err := m.name(p)
	if err != nil {
		return err
	}
	if m.planes == nil {
		return m.writeFile(name, p, func(w *avformat.Writer) error { return m.writeContents(w, p) })
	}
	parts, err := m.splitPlanes(p)
	if err != nil {
		return err
	}
	for i, part := range parts {
		plane := name
		if i > 0 {
			plane = name[:len(name)-1] + "UVA"[i-1:i]
		}
		err := m.writeFile(plane, p, func(w *avformat.Writer) error {
			w.Write(part)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// name returns the address of the file for a packet.
//
// Parameters:
//   - p: the packet.
func (m *muxer) name(p *avcodec.Packet) (string, error) {
	address := m.out.Address
	switch {
	case m.update:
		return address, nil
	case m.useClock:
		return avutil.FormatClock(address, time.Now()), nil
	case m.useTime:
		name, err := avformat.RepeatedAddress(address, p.PTS)
		if err != nil {
			return "", fmt.Errorf("cannot write filename by pts of the frames: %w", err)
		}
		return name, nil
	}
	name, err := avformat.RepeatedAddress(address, int64(m.number))
	if err == nil {
		return name, nil
	}
	if m.number != m.first {
		return "", errors.New("cannot write more than one file with the same name; use the option -update or a sequence pattern")
	}
	m.out.Warn(fmt.Sprintf("The specified filename '%s' does not contain an image sequence pattern or a pattern is invalid.", address))
	m.out.Warn("Use a pattern such as %03d for an image sequence or use the -update option (with -frames:v 1 if needed) to write a single image.")
	return address, nil
}

// writeFile makes a file.
//
// Parameters:
//   - name: the address of the file.
//   - p: the packet, which gives the time.
//   - write: writes the contents.
func (m *muxer) writeFile(name string, p *avcodec.Packet, write func(w *avformat.Writer) error) error {
	target := name
	if m.rename {
		target += ".tmp"
	}
	resource, err := avformat.OpenResource(target, true)
	if err != nil {
		return fmt.Errorf("could not open file: %w", err)
	}
	w := avformat.NewWriter(resource)
	if err := errors.Join(write(w), w.Close()); err != nil {
		return err
	}
	local := strings.TrimPrefix(name, "file:")
	if m.rename {
		if err := os.Rename(strings.TrimPrefix(target, "file:"), local); err != nil {
			return err
		}
	}
	if m.setChanged {
		changed := m.created
		if p.PTS != avutil.NoTimestamp {
			offset := avutil.RescaleTime(p.PTS, m.out.Streams[p.Stream].TimeBase, avutil.Microseconds)
			changed = changed.Add(time.Duration(offset) * time.Microsecond)
		}
		if os.Chtimes(local, changed, changed) != nil {
			m.out.Warn("Failed to set file modification time for " + name)
		}
	}
	return nil
}

// writeContents writes the data of a packet, with a container if the codec needs it.
//
// Parameters:
//   - w: the file.
//   - p: the packet.
func (m *muxer) writeContents(w *avformat.Writer, p *avcodec.Packet) error {
	if m.container == "" {
		w.Write(p.Data)
		return nil
	}
	format, err := avformat.MuxerByName(m.container)
	if err != nil {
		return err
	}
	source := m.out.Streams[p.Stream]
	out := avformat.NewOutput(nil, format)
	out.Writer, out.Address, out.Warn = w, m.out.Address, m.out.Warn
	s := out.AddStream(source.Parameters, source.TimeBase)
	if err := out.WriteHeader(nil); err != nil {
		return err
	}
	packet := *p
	packet.Stream = 0
	packet.Rescale(source.TimeBase, s.TimeBase)
	return errors.Join(out.WritePacket(&packet), out.Finish())
}

// splitPlanes divides a raw picture into its planes.
//
// Parameters:
//   - p: the packet.
func (m *muxer) splitPlanes(p *avcodec.Packet) ([][]byte, error) {
	s, d := m.out.Streams[p.Stream], m.planes
	luma := s.Width * s.Height
	chroma := -(-s.Width >> d.ChromaShiftX) * -(-s.Height >> d.ChromaShiftY)
	if d.Component[0].Depth >= 9 {
		luma, chroma = 2*luma, 2*chroma
	}
	sizes := []int{luma, chroma, chroma}
	if d.Components > 3 {
		sizes = append(sizes, luma)
	}
	var parts [][]byte
	rest := p.Data
	for _, size := range sizes {
		if size <= 0 || size > len(rest) {
			return nil, errors.New("the packet does not contain all planes")
		}
		parts = append(parts, rest[:size])
		rest = rest[size:]
	}
	return parts, nil
}
