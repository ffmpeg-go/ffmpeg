// The demuxer for animated WebP files
// Copyright (c) 2020 Pexeso Inc., 2026 Ramiro Polla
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

// Ported to Go from libavformat/webp_anim_dec.c in FFmpeg 9.1.

// Package webp reads animated WebP files, and writes WebP files with one picture or with an animation.
package webp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little = binary.LittleEndian

// These are the names of the parts of a file.
const (
	chunkFile       = "RIFF"
	formWebP        = "WEBP"
	chunkHeader     = "VP8X"
	chunkProfile    = "ICCP"
	chunkAnimation  = "ANIM"
	chunkFrame      = "ANMF"
	chunkExif       = "EXIF"
	chunkXMP        = "XMP "
	headerSize      = 10 // The size of the contents of the part VP8X.
	frameHeaderSize = 16
)

// These bits tell which parts are in a file.
const (
	flagAnimation = 0x02
	flagXMP       = 0x04
	flagExif      = 0x08
	flagAlpha     = 0x10
	flagProfile   = 0x20
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "webp_anim", LongName: "Animated WebP", Options: []string{
			"min_delay", "max_webp_delay", "default_delay", "ignore_loop", "usebgcolor",
		}},
		GenericIndex: true, Probe: probe, Open: open,
	})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "webp", LongName: "WebP", Extensions: []string{"webp"}, Options: []string{"loop"}},
		VideoCodec: "webp", OnlyUsualCodecs: true, OneStreamPerType: true, VariableRate: true, New: newMuxer,
	})
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) > 20 && string(start[:4]) == chunkFile && string(start[8:16]) == formWebP+chunkHeader &&
		little.Uint32(start[16:]) == headerSize && start[20]&flagAnimation != 0 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// demuxer reads one frame in each packet.
type demuxer struct {
	in         *avformat.Input
	stream     *avformat.Stream
	flags      byte
	found      map[string]bool // The parts that can be in the file only once.
	shortest   uint32          // A frame with a shorter duration gets usualDelay.
	longest    uint32
	usualDelay uint32
	ignoreLoop bool
	useColor   bool
	plays      int // The number of repetitions, or zero for no limit.
	played     int
	frames     int
	firstFrame int64
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	const minute, largest = 60_000, 1<<24 - 1
	d := &demuxer{
		in: in, found: map[string]bool{},
		shortest: uint32(options.Int("min_delay", 10, 0, minute)), longest: uint32(options.Int("max_webp_delay", largest, 0, largest)),
		usualDelay: uint32(options.Int("default_delay", 100, 0, minute)),
		ignoreLoop: options.Bool("ignore_loop", true), useColor: options.Bool("usebgcolor", false),
	}
	if err := options.Err(); err != nil {
		return nil, err
	}
	header, err := in.Reader.Bytes(30)
	if err != nil || probe(header) == 0 {
		return nil, avutil.ErrInvalidData
	}
	d.flags = header[20]
	// size reads a number with 3 bytes. The file contains the size of the picture minus one.
	size := func(b []byte) int { return int(little.Uint16(b)) | int(b[2])<<16 + 1 }
	d.stream = in.AddStream(avcodec.Parameters{
		Type: avcodec.Video, ID: "webp_anim", PixelFormat: avutil.PixelFormatARGB, Width: size(header[24:]), Height: size(header[27:]),
	}, avutil.Rational{Num: 1, Den: 1000})
	d.stream.Start = 0
	for {
		offset := in.Reader.Tell()
		name, size, err := d.nextChunk()
		if err != nil {
			return nil, avutil.ErrInvalidData
		}
		if name != chunkFrame {
			if err := d.readChunk(name, size); err != nil {
				return nil, err
			}
			continue
		}
		if !d.found[chunkAnimation] {
			if err := d.report("ANMF chunk present, but no previous ANIM chunk found"); err != nil {
				return nil, err
			}
			d.plays = 1
		} else if !d.ignoreLoop && d.plays != 1 && in.Reader.Size() < 0 {
			in.Warn("Could not ensure seekback, will not loop")
			d.plays = 1
		}
		d.firstFrame = offset
		return d, in.Reader.Skip(-8)
	}
}

// report gives a message about an incorrect file. The result is an error if the user wants to stop at the first error.
//
// Parameters:
//   - text: the message.
func (d *demuxer) report(text string) error {
	if d.in.Detection&avformat.DetectExplode != 0 {
		return fmt.Errorf("%s: %w", text, avutil.ErrInvalidData)
	}
	d.in.Warn(text)
	return nil
}

// nextChunk reads the name and the size of the next part. The size includes the padding.
func (d *demuxer) nextChunk() (name string, size int64, err error) {
	r := d.in.Reader
	name = r.Tag()
	n := r.Uint32(little)
	if n == 1<<32-1 {
		return "", 0, avutil.ErrInvalidData
	}
	if r.EOF() {
		return "", 0, io.EOF
	}
	return name, int64(n + n&1), nil
}

// readChunk reads a part that is not a frame.
//
// Parameters:
//   - name: the name.
//   - size: the size.
func (d *demuxer) readChunk(name string, size int64) error {
	r := d.in.Reader
	labels := map[string]struct {
		text, bit string
		flag      byte
	}{
		chunkProfile: {"ICCP", "ICC Profile", flagProfile}, chunkAnimation: {"ANIM", "", flagAnimation},
		chunkExif: {"EXIF", "EXIF", flagExif}, chunkXMP: {"XMP", "XMP", flagXMP},
	}
	label, known := labels[name]
	// The frames come after the ICC profile and before the other information.
	if isAfter := d.firstFrame != 0; !known || isAfter != (name == chunkExif || name == chunkXMP) {
		d.in.Warn("Skipping chunk: " + name)
		return r.Skip(size)
	}
	if d.found[name] {
		if err := d.report("Extra " + label.text + " chunk found"); err != nil {
			return err
		}
		return r.Skip(size)
	}
	if d.flags&label.flag == 0 {
		err := d.report(fmt.Sprintf("%s chunk present, but %s bit not set in the VP8X header", label.text, label.bit))
		if err != nil {
			return err
		}
	}
	d.found[name] = true
	if name == chunkAnimation && size != 6 {
		return avutil.ErrInvalidData
	}
	contents, err := r.Bytes(size)
	if err != nil {
		return err
	}
	switch name {
	case chunkProfile:
		d.stream.SideData.Set(avcodec.SideICCProfile, contents)
	case chunkExif:
		d.stream.SideData.Set(avcodec.SideEXIF, contents)
	case chunkXMP:
		text, _, _ := bytes.Cut(contents, []byte{0})
		d.in.Metadata.Set("xmp", string(text))
	case chunkAnimation:
		if d.plays = int(little.Uint16(contents[4:])); d.useColor {
			d.stream.Extradata = contents[:4:4]
		}
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	for {
		name, size, err := d.nextChunk()
		if err == io.EOF && !d.ignoreLoop {
			if d.plays != 0 {
				d.played++
			}
			if d.plays == 0 || d.played < d.plays {
				d.frames = 0
				if err := r.SeekTo(d.firstFrame); err != nil {
					return err
				}
				continue
			}
		}
		if err != nil {
			return err
		}
		if name != chunkFrame {
			if err := d.readChunk(name, size); err != nil {
				return err
			}
			continue
		}
		if size < frameHeaderSize {
			return avutil.ErrInvalidData
		}
		if err := r.ReadPacket(p, int(size)); err != nil {
			return err
		}
		p.Key = d.frames == 0
		d.frames++
		var header [frameHeaderSize]byte
		copy(header[:], p.Data)
		delay := little.Uint32(header[12:]) & 0xFFFFFF
		if delay <= d.shortest {
			delay = d.usualDelay
		}
		p.Duration = int64(min(delay, d.longest))
		return nil
	}
}
