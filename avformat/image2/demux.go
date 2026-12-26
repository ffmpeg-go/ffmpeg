// The demuxers for pictures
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

// Ported to Go from libavformat/img2dec.c in FFmpeg 9.1.

// Package image2 reads and writes pictures: one file for each picture, or many pictures in one file.
package image2

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the ways to use the address of the input.
const (
	patternGlob     = 1 // The address has characters such as "*", and the shell rules apply.
	patternSequence = 2 // The address has a number, such as "%03d".
	patternNone     = 3 // The address is the name of one file.
	patternAny      = 4 // The demuxer selects a sequence or one file.
)

var (
	patternNames = map[string]int{"glob": patternGlob, "sequence": patternSequence, "none": patternNone}
	clockNames   = map[string]int{"none": clockRate, "sec": clockSeconds, "ns": clockNanoseconds}
)

// These are the sources of the times.
const (
	clockRate        = 0 // The frame rate.
	clockSeconds     = 1 // The time of the last change of each file.
	clockNanoseconds = 2
)

// commonOptions lists the options of all demuxers in this package.
var commonOptions = []string{"framerate", "pixel_format", "video_size", "loop"}

// register adds all demuxers.
func register() {
	sequenceOptions := append([]string{
		"pattern_type", "start_number", "start_number_range", "ts_from_file", "export_path_metadata",
	}, commonOptions...)
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "image2", LongName: "image2 sequence", Options: sequenceOptions},
		NoFile:     true, ProbeName: probeName, ProbeFile: probeFile, Open: openSequence,
	})
	pipeOptions := append([]string{"frame_size"}, commonOptions...)
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "image2pipe", LongName: "piped image2 sequence", Options: pipeOptions},
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			return openPipe(in, options, "")
		},
	})
	for _, f := range formats {
		d := &avformat.DemuxerDescriptor{
			Descriptor: avformat.Descriptor{Name: f.name, LongName: f.longName, Options: sequenceOptions}, ProbeFile: f.probe,
			Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
				return openPipe(in, options, f.codec)
			},
		}
		if strings.HasSuffix(f.name, "_pipe") {
			d.Options, d.GenericIndex = pipeOptions, true
		}
		avformat.RegisterDemuxer(d)
	}
}

// probeName implements the function ProbeName of the descriptor.
//
// Parameters:
//   - address: the address of the input.
func probeName(address string) int {
	switch _, err := avformat.NumberedAddress(address, 1); {
	case codecForName(address) == "":
		return 0
	case err == nil:
		return avformat.ProbeScoreMax
	case strings.ContainsAny(address, "*?{"):
		return avformat.ProbeScoreExtension + 2 // A little more than the formats of one picture.
	}
	return 0
}

// probeFile implements the function ProbeFile of the descriptor.
//
// Parameters:
//   - name: the name of the file.
//   - start: the start of the file.
func probeFile(name string, start []byte) int {
	score := probeName(name)
	switch {
	case score > 0 || len(start) == 0 || codecForName(name) == "":
		return score
	case avformat.HasExtension(name, "raw", "gif"):
		return 5
	}
	return avformat.ProbeScoreExtension
}

// findCodec examines the start of a file.
//
// Parameters:
//   - name: the name of the file.
//   - start: the start of the file.
//   - first: true to use the first format that agrees, or false to use the best one. Then there is no result if two are equal.
func findCodec(name string, start []byte, first bool) avcodec.ID {
	id, best := avcodec.ID(""), 0
	for _, f := range formats {
		score := f.probe(name, start)
		switch {
		case score > best:
			if id, best = f.codec, score; first {
				return id
			}
		case score == best:
			id = ""
		}
	}
	return id
}

// pictures has the parts that all demuxers have in common.
type pictures struct {
	in     *avformat.Input
	stream *avformat.Stream
	loop   bool
}

// open adds the stream.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
//   - id: the codec, or empty if the contents or the name of the file give it.
//   - clock: the source of the times.
func (d *pictures) open(in *avformat.Input, options *avutil.Options, id avcodec.ID, clock int) error {
	type size struct{ width, height int }
	image := avutil.Option(options, "video_size", size{}, func(s string) (i size, err error) {
		i.width, i.height, err = avutil.ParseImageSize(s)
		return i, err
	})
	rate := avutil.Option(options, "framerate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate)
	format := avutil.Option(options, "pixel_format", avutil.PixelNone, avutil.ParsePixelFormat)
	d.in, d.loop = in, options.Bool("loop", false)
	if err := options.Err(); err != nil {
		return err
	}

	in.NoHeader = true
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, PixelFormat: format}, avutil.Rational{Num: 1, Den: 90000})
	d.stream = s
	if image.width != 0 && image.height != 0 {
		s.Width, s.Height = image.width, image.height
	}
	switch clock {
	case clockRate:
		s.SetTimeBase(64, int64(rate.Den), int64(rate.Num))
		s.AverageRate, s.BaseRate = rate, rate
	case clockSeconds:
		s.SetTimeBase(64, 1, 1)
	case clockNanoseconds:
		s.SetTimeBase(64, 1, 1e9)
	}
	if s.ID = id; id != "" {
		return nil
	}
	if in.HasFile() {
		const enough = 2048
		s.ID = findCodec(in.Address, in.Reader.Peek(enough), true)
	}
	if s.ID == "" {
		s.ID = codecForName(in.Address)
	}
	switch s.ID {
	case "ljpeg":
		s.ID = avcodec.MJPEG
	case aliasPix: // The formats of BRender and Alias/Wavefront have the same extension.
		s.ID = ""
	}
	return nil
}

// pipe reads pictures that are one after the other in one file.
type pipe struct {
	pictures
	frameSize int // The size of a picture, or zero if it is not known.
}

// openPipe makes a demuxer for many pictures in one file.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
//   - id: the codec, or empty if the contents or the name of the file give it.
func openPipe(in *avformat.Input, options *avutil.Options, id avcodec.ID) (avformat.Demuxer, error) {
	d := &pipe{frameSize: options.Int("frame_size", 0, 0, math.MaxInt32)}
	if err := d.open(in, options, id, clockRate); err != nil {
		return nil, err
	}
	d.stream.Parsing = avformat.ParseFull
	return d, nil
}

// ReadPacket implements [avformat.Demuxer]. If there is no parser for the codec, the file is one picture.
func (d *pipe) ReadPacket(p *avcodec.Packet) error {
	const partSize = 4096
	r := d.in.Reader
	if r.EOF() && d.loop {
		r.SeekTo(0)
	}
	if r.EOF() {
		return io.EOF
	}
	size := int64(partSize)
	switch {
	case d.frameSize > 0:
		size = int64(d.frameSize)
	case !d.stream.HasParser():
		size = r.Size()
	}
	if size < 0 || size > math.MaxInt32 {
		return avutil.ErrInvalidData
	}
	err := r.ReadPacket(p, int(size))
	if err == io.EOF && d.loop && r.SeekTo(0) == nil {
		err = r.ReadPacket(p, int(size))
	}
	p.Key, p.Corrupt = true, false
	return err
}

// sequence reads one picture from each file.
type sequence struct {
	pictures
	pattern     int
	names       []string // The files, if the pattern is patternGlob.
	first, last int      // The numbers of the first and the last file.
	number      int      // The number of the next file.
	time        int64
	clock       int
	planes      bool // The three planes of a picture are in different files.
	exportName  bool // Each packet has the name of its file.
}

// openSequence makes a demuxer for one picture in each file.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openSequence(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &sequence{
		pattern: options.NamedInt("pattern_type", patternAny, 0, math.MaxInt32, patternNames), first: 1, last: 1,
		clock:      options.NamedInt("ts_from_file", clockRate, 0, 2, clockNames),
		exportName: options.Bool("export_path_metadata", false),
	}
	start := options.Int("start_number", 0, math.MinInt32, math.MaxInt32)
	count := options.Int("start_number_range", 5, 1, math.MaxInt32)
	if err := d.open(in, options, "", d.clock); err != nil {
		return nil, err
	}
	extension := strings.TrimPrefix(path.Ext(in.Address), ".")
	d.planes = strings.EqualFold(extension, "y")
	if d.pattern == patternAny {
		if d.pattern = patternSequence; in.HasFile() {
			d.pattern = patternNone
		}
	}
	switch d.pattern {
	case patternSequence:
		if !d.findRange(start, count) {
			if !in.HasFile() && !exists(in.Address) {
				return nil, fmt.Errorf("could find no file or sequence with path '%s' and index in the range %d-%d: %w",
					in.Address, start, start+count-1, os.ErrNotExist)
			}
			d.pattern = patternNone
		}
	case patternGlob:
		d.names = expand(in.Address)
		d.first, d.last = 0, len(d.names)-1
	case patternNone:
	default:
		return nil, fmt.Errorf("unknown value '%d' for pattern_type option", d.pattern)
	}
	d.number = d.first
	if d.clock == clockRate {
		d.stream.Start, d.stream.Duration = 0, int64(d.last-d.first)+1
	}
	return d, nil
}

// exists tells if the program can open an address.
//
// Parameters:
//   - address: the address.
func exists(address string) bool {
	r, err := avformat.OpenResource(address, false)
	if err != nil {
		return false
	}
	r.Close()
	return true
}

// findRange finds the numbers of the first and the last file.
//
// Parameters:
//   - start: the lowest possible number of the first file.
//   - count: the number of values to try for the first file.
func (d *sequence) findRange(start, count int) bool {
	has := func(number int) bool {
		address, err := avformat.NumberedAddress(d.in.Address, int64(number))
		return err == nil && exists(address)
	}
	first := start
	for ; !has(first); first++ {
		if first >= start+count-1 {
			return false
		}
	}
	// Double the step while there is a file. Then start again from the last file.
	last := first
	for {
		found := 0
		for step := 1; has(last + step); step *= 2 {
			if found = step; step >= 1<<30 {
				return false
			}
		}
		if found == 0 {
			break
		}
		last += found
	}
	d.first, d.last = first, last
	return true
}

// name returns the address of the next file.
func (d *sequence) name() (string, error) {
	switch d.pattern {
	case patternNone:
		return d.in.Address, nil
	case patternGlob:
		return d.names[d.number], nil
	}
	return avformat.NumberedAddress(d.in.Address, int64(d.number))
}

// ReadPacket implements [avformat.Demuxer].
func (d *sequence) ReadPacket(p *avcodec.Packet) error {
	if d.loop && d.number > d.last {
		d.number = d.first
	}
	if d.number > d.last {
		return io.EOF
	}
	name, err := d.name()
	if err != nil {
		return err
	}
	data, err := d.load(name)
	if err != nil {
		return err
	}
	p.SetBuffer(nil, data)
	p.Key = true
	switch d.clock {
	case clockRate:
		p.PTS = d.time
	default:
		info, err := os.Stat(name)
		if err != nil {
			return err
		}
		if p.PTS = info.ModTime().Unix(); d.clock == clockNanoseconds {
			p.PTS = info.ModTime().UnixNano()
		}
		d.stream.AddEntry(avformat.IndexEntry{Position: int64(d.number), Time: p.PTS, Key: true})
	}
	if d.exportName {
		var tags avutil.Dict
		tags.Set("lavf.image2dec.source_path", name)
		tags.Set("lavf.image2dec.source_basename", path.Base(name))
		p.SideData.Set(avcodec.SideStrings, avcodec.PackStrings(&tags))
	}
	d.number++
	d.time++
	return nil
}

// load returns the contents of the files of one picture. It also finds the codec if it is not known.
//
// Parameters:
//   - name: the address of the file, or of the file with the first plane.
func (d *sequence) load(name string) ([]byte, error) {
	planes := []string{name}
	if d.planes {
		start := name[:len(name)-1]
		planes = append(planes, start+"U", start+"V")
	}
	var data []byte
	for i, name := range planes {
		r := d.in.Reader
		if !d.in.HasFile() || name != d.in.Address || d.loop || d.planes {
			resource, err := avformat.OpenResource(name, false)
			if err != nil && i > 0 {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("could not open file: %w", err)
			}
			defer resource.Close()
			r = avformat.NewReader(resource)
		}
		size := r.Size()
		if size < 0 || size > math.MaxInt32-int64(len(data)) {
			return nil, avutil.ErrInvalidData
		}
		if i == 0 {
			if d.stream.ID == "" {
				const enough = 2048
				d.stream.ID = findCodec(name, r.Peek(enough), false)
				d.stream.Changed()
			}
			if d.stream.ID == avcodec.RawVideo && d.stream.Width == 0 {
				d.guessSize(int(size))
			}
		}
		part, err := r.Bytes(size)
		if len(part) == 0 && (i == 0 || size > 0) {
			return nil, errors.Join(err, io.EOF)
		}
		data = append(data, part...)
	}
	return data, nil
}

// guessSize finds the dimensions of a picture that has no header.
//
// Parameters:
//   - count: the number of pixels.
func (d *sequence) guessSize(count int) {
	for _, s := range [][2]int{
		{640, 480}, {720, 480}, {720, 576}, {352, 288}, {352, 240}, {160, 128}, {512, 384}, {640, 352}, {640, 240},
	} {
		if s[0]*s[1] == count {
			d.stream.Width, d.stream.Height = s[0], s[1]
			d.stream.Changed()
			return
		}
	}
}

// Seek implements [avformat.Seeker].
func (d *sequence) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	outside := errors.New("the time is not in the sequence")
	if d.clock != clockRate {
		i := s.Entries.Search(time, flags)
		if i < 0 {
			return outside
		}
		d.number = int(s.Entries[i].Position)
		return nil
	}
	count := int64(d.last-d.first) + 1
	if time < 0 || !d.loop && time >= count {
		return outside
	}
	d.number, d.time = int(time%count)+d.first, time
	return nil
}
