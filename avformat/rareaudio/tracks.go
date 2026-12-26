// Audio files with more than one track
// Copyright (C) 2020 Zane van Iperen (zane@zanevaniperen.com)
// Copyright (C) 2021 Zane van Iperen (zane@zanevaniperen.com)
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavformat/pp_bnk.c, libavformat/scd.c and libavformat/lafdec.c in FFmpeg 9.1.

package rareaudio

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "pp_bnk", LongName: "Pro Pinball Series Soundbank"},
		Probe:      func(start []byte) int { return probePinball(start) }, Open: openPinball,
	})
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "scd", LongName: "Square Enix SCD"},
		Probe:      markProbe("SEDBSSCF"), Open: openSquare,
	})
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "laf", LongName: "LAF (Limitless Audio Format)", Extensions: []string{"laf"}},
		GenericIndex: true, Probe: markProbe("LIMITLESSHEAD"), Open: openLimitless,
	})
}

// markProbe returns a function that examines the text at the start of a file.
//
// Parameters:
//   - mark: the correct text.
func markProbe(mark string) func(start []byte) int {
	return func(start []byte) int {
		if audiofile.Head(start).Has(0, mark) {
			return avformat.ProbeScoreMax
		}
		return 0
	}
}

// audioTrack is a track with its data in one part of the file.
type audioTrack struct {
	position   int64
	size, done uint32
}

// trackList reads files that contain the tracks one after the other. The demuxer reads a small packet from each track in turn, because the
// program must not keep too many packets. The formats embed this type.
type trackList struct {
	in      *avformat.Input
	tracks  []audioTrack
	current int
}

const trackPacket = 4096 // The largest size of a packet.

// read reads a packet from the current track. The result is [io.EOF] if the track has no more data.
//
// Parameters:
//   - p: the packet.
//   - size: the number of bytes.
func (l *trackList) read(p *avcodec.Packet, size uint32) error {
	t := &l.tracks[l.current]
	if err := l.in.Reader.SeekTo(t.position + int64(t.done)); err != nil {
		return err
	}
	err := l.in.Reader.ReadPacket(p, int(size))
	if errors.Is(err, io.EOF) {
		t.size = t.done // Do not try this track again.
		p.PTS, p.DTS, p.Position = avutil.NoTimestamp, avutil.NoTimestamp, -1
		return io.EOF
	} else if err != nil {
		return err
	}
	t.done += uint32(len(p.Data))
	p.Corrupt, p.Stream = false, l.current
	return nil
}

// rewind goes to the start of some tracks. The formats do not permit other times.
//
// Parameters:
//   - time: the time.
//   - tracks: the tracks.
func (l *trackList) rewind(time int64, tracks []audioTrack) error {
	if time != 0 {
		return errors.New("the demuxer can only go to the start")
	}
	for i := range tracks {
		tracks[i].done = 0
	}
	return nil
}

// pinball reads the sounds of the Pro Pinball games. If the file contains music, its two tracks are the two channels.
type pinball struct {
	trackList
	music bool
}

func probePinball(start audiofile.Head) int {
	rate, count, flags := start.Number(little, 4), start.Number(little, 12), start.Number(little, 16)
	usual := rate == 5512 || rate == 11025 || rate == 22050 || rate == 44100
	if usual && count != 0 && count <= math.MaxInt32 && start.Number(little, 28) == rate && flags <= 3 {
		return avformat.ProbeScoreMax/4 + 1
	}
	return 0
}

func openPinball(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	const headerSize, musicFlag = 20, 2
	invalid := fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	header, err := in.Reader.Bytes(headerSize)
	if err != nil {
		return nil, invalid
	}
	h := audiofile.Head(header)
	rate, count := h.Number(little, 4), int64(h.Number(little, 12))
	if count == 0 || count > math.MaxInt32 || rate == 0 || rate > math.MaxInt32 {
		return nil, invalid
	}
	if h.Number(little, 8) != 1 {
		return nil, fmt.Errorf("the header has an unknown value: %w", avutil.ErrUnsupported)
	}
	d := &pinball{trackList: trackList{in: in}}
	for i := range count {
		header, err := in.Reader.Bytes(headerSize)
		if err != nil {
			in.Warn(fmt.Sprintf("the file ends after %d of %d tracks", i, count))
			break
		}
		t := audiofile.Head(header)
		if t.Number(little, 8) != rate {
			return nil, invalid
		}
		if t.Number(little, 12) != 1 || t.Number(little, 16) != 1 {
			return nil, fmt.Errorf("the header of a track has an unknown value: %w", avutil.ErrUnsupported)
		}
		size := t.Number(little, 4)
		d.tracks = append(d.tracks, audioTrack{position: in.Reader.Tell(), size: size})
		if err := in.Reader.Skip(int64(size)); errors.Is(err, io.EOF) {
			in.Warn(fmt.Sprintf("the data of track %d is not complete", i))
			break
		} else if err != nil {
			return nil, err
		}
	}
	if len(d.tracks) == 0 {
		return nil, invalid
	}
	streams, channels := d.tracks, 1
	if h.Number(little, 16)&musicFlag != 0 && len(d.tracks) == 2 && d.tracks[0].size == d.tracks[1].size {
		d.music, streams, channels = true, d.tracks[:1], 2
	}
	for _, t := range streams {
		format := avcodec.Parameters{
			Type: avcodec.Audio, ID: "adpcm_ima_cunning", SampleFormat: avutil.SampleS16Planar, Layout: avutil.DefaultLayout(channels),
			SampleRate: int(rate), BitsPerCodedSample: 4, BlockAlign: 1, BitRate: int64(rate) * 4 * int64(channels),
		}
		s := in.AddStream(format, avutil.Rational{Num: 1, Den: int(rate)})
		s.Start, s.Duration = 0, int64(t.size*2)
	}
	return d, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *pinball) ReadPacket(p *avcodec.Packet) error {
	var left []byte // The first channel of the music.
	for range d.tracks {
		d.current %= len(d.tracks)
		t := d.tracks[d.current]
		if t.done == t.size {
			d.current++
			continue
		}
		size := min(t.size-t.done, trackPacket)
		err := d.read(p, size)
		if err == io.EOF && !d.music {
			d.current++
			continue
		} else if err != nil {
			return err
		}
		if d.music {
			if len(p.Data) != int(size) {
				return io.EOF // The packet must have the two channels.
			}
			if d.current == 0 {
				left = bytes.Clone(p.Data) // The subsequent packet uses the same memory.
				d.current++
				continue
			}
			p.SetBuffer(nil, append(append(make([]byte, 0, 2*size), left...), p.Data...))
			p.Position, p.Stream = -1, 0
			p.Duration = int64(size) * 2
		} else {
			p.Duration = int64(len(p.Data)) * 2
		}
		d.current++
		return nil
	}
	return io.EOF
}

// Seek implements [avformat.Seeker].
func (d *pinball) Seek(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	if d.music {
		return d.rewind(time, d.tracks)
	}
	return d.rewind(time, d.tracks[s.Index:s.Index+1])
}

// square reads the sounds of the games from Square Enix.
type square struct{ trackList }

// These are the types of the data in the files of Square Enix.
const (
	squarePCM = 0
	squareMP3 = 7
)

func openSquare(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	const headerSize, tablesSize, version = 20, 28, 3
	invalid := fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	r := in.Reader
	header, err := r.Bytes(headerSize)
	if err != nil || string(header[:8]) != "SEDBSSCF" {
		return nil, invalid
	}
	h := audiofile.Head(header)
	if v := h.Number(big, 8); v != version {
		return nil, fmt.Errorf("the version %d: %w", v, avutil.ErrUnsupported)
	}
	size := int64(h.Half(big, 14))
	if size < headerSize {
		return nil, invalid
	}
	if err := r.Skip(size - headerSize); err != nil {
		return nil, err
	}
	content, err := r.Bytes(tablesSize)
	if err != nil {
		return nil, invalid
	}
	// The file has three tables. Only the function of the second table is known: it has the positions of the tracks.
	var tables [3]audiofile.Head
	for i := range tables {
		t := audiofile.Head(content)
		if tables[i], err = readPart(r, int64(t.Number(big, 8+4*i)), int(t.Half(big, 2*i))*4); err != nil {
			return nil, err
		}
	}
	d := &square{trackList{in: in}}
	for i := range int(audiofile.Head(content).Half(big, 2)) {
		if options.Compliance() > avutil.ComplianceExperimental {
			return nil, errors.New("this format is experimental. Use the option \"-strict experimental\" to read it")
		}
		if err := d.readTrack(tables[1].Number(big, 4*i)); err != nil {
			return nil, err
		}
	}
	if len(d.tracks) != 0 {
		err = r.SeekTo(d.tracks[0].position)
	}
	return d, err
}

// readPart reads a part of the file. The result is shorter if the file ends in the part.
//
// Parameters:
//   - r: the reader.
//   - position: the position of the part.
//   - size: the number of bytes.
func readPart(r *avformat.Reader, position int64, size int) (audiofile.Head, error) {
	if err := r.SeekTo(position); err != nil {
		return nil, err
	}
	data := make([]byte, size)
	n := r.Read(data)
	if n == 0 && size > 0 {
		return nil, io.EOF
	}
	return data[:n], nil
}

// readTrack reads the header of a track and adds a stream.
//
// Parameters:
//   - position: the position of the header.
func (d *square) readTrack(position uint32) error {
	const headerSize = 32
	h, err := readPart(d.in.Reader, int64(position), headerSize)
	if err != nil {
		return err
	}
	channels, rate, kind := h.Number(big, 4), int(h.Number(big, 8)), h.Number(big, 12)
	loopStart, loopEnd := h.Number(big, 16), h.Number(big, 20)
	if channels == 0 || channels > 8 || rate >= 192000 || loopStart > loopEnd {
		return fmt.Errorf("the header of a track is not correct: %w", avutil.ErrInvalidData)
	}
	start := position + headerSize + h.Number(big, 24)
	d.tracks = append(d.tracks, audioTrack{position: int64(start), size: h.Number(big, 0)})
	format := avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.None, SampleRate: rate, Layout: avutil.ChannelLayout{Channels: int(channels)}}
	parsing := avformat.ParseNone
	switch kind {
	case squarePCM:
		format.ID, format.BitsPerCodedSample, format.BlockAlign = "pcm_s16be", 16, 2*int(channels)
	case squareMP3:
		format.SampleRate++ // The files have the value 47999 for 48000 Hz.
		format.ID, parsing = "mp3", avformat.ParseRaw
	default:
		d.in.Warn(fmt.Sprintf("the type %d of the data is not known", kind))
	}
	s := d.in.AddStream(format, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, 1, int64(format.SampleRate))
	s.Start, s.Parsing = 0, parsing
	for _, v := range []struct {
		name  string
		value uint32
	}{{"start", start}, {"loop_start", loopStart}, {"loop_end", loopEnd}} {
		s.Metadata.Set(v.name, strconv.FormatUint(uint64(v.value), 10))
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer]. The file ends when the track that is next has no more data.
func (d *square) ReadPacket(p *avcodec.Packet) error {
	if len(d.tracks) == 0 {
		return io.EOF
	}
	d.current %= len(d.tracks)
	t := d.tracks[d.current]
	if t.done >= t.size {
		return io.EOF
	}
	format := d.in.Streams[d.current].Parameters
	size, isPCM := min(t.size-t.done, trackPacket), format.ID == "pcm_s16be"
	if isPCM {
		size = uint32(format.BlockAlign)
	}
	if err := d.read(p, size); err != nil {
		return err
	}
	if isPCM {
		p.PTS, p.Duration = int64(t.done)/int64(format.BlockAlign), 1
	}
	d.current++
	return nil
}

// Seek implements [avformat.Seeker].
func (d *square) Seek(_ *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	return d.rewind(time, d.tracks)
}

// limitless reads files with a large number of audio objects. A block has one second of sound. It contains only the objects that are not
// silent, and a list of bits shows these objects.
type limitless struct {
	in     *avformat.Input
	width  int    // The number of bytes in a sample.
	data   []byte // The samples of the block.
	stored []bool // Tells for each object if the block contains it.
	count  int    // The number of objects in the block.
	next   int    // The next object.
	column int    // The position of the next object in the block.
}

// openLimitless reads the header with the position of each object.
//
// Parameters:
//   - in: the input.
func openLimitless(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	const mostObjects = 4096
	invalid := fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	r := in.Reader
	r.Skip(9)
	if r.Tag() != "HEAD" {
		return nil, invalid
	}
	quality, mode, count := r.Byte(), r.Byte(), r.Uint32(little)
	if quality > 3 || mode > 1 || count == 0 || count > mostObjects {
		return nil, invalid
	}
	layouts := make([]avutil.ChannelLayout, count)
	for i := range layouts {
		vertical, horizontal := math.Float32frombits(r.Uint32(little)), math.Float32frombits(r.Uint32(little))
		layouts[i] = objectLayout(vertical, horizontal, r.Byte() != 0)
	}
	rate, duration := int64(r.Uint32(little)), int64(r.Uint64(little)/uint64(count))
	if r.EOF() {
		return nil, invalid
	}
	kind := []struct {
		id    avcodec.ID
		width int
	}{{"pcm_u8", 1}, {"pcm_s16le", 2}, {"pcm_f32le", 4}, {"pcm_s24le", 3}}[quality]
	if size := int64(kind.width) * int64(count) * rate; size == 0 || size >= math.MaxInt32 {
		return nil, fmt.Errorf("a block has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	for _, layout := range layouts {
		format := avcodec.Parameters{Type: avcodec.Audio, ID: kind.id, Layout: layout, SampleRate: int(rate)}
		in.AddStream(format, avutil.Rational{Num: 1, Den: int(rate)}).Duration = duration
	}
	return &limitless{in: in, width: kind.width, stored: make([]bool, count)}, nil
}

// objectLayout returns the channel for the position of an object.
//
// Parameters:
//   - vertical, horizontal: the angles in degrees.
//   - low: true if the object has only low frequencies.
func objectLayout(vertical, horizontal float32, low bool) avutil.ChannelLayout {
	const lowFrequency, frontLeft, frontRight, sideLeft, sideRight = 1 << 3, 1 << 0, 1 << 1, 1 << 9, 1 << 10
	if low {
		return avutil.LayoutFromMask(lowFrequency)
	}
	masks := map[float32]uint64{-30: frontLeft, 30: frontRight, -110: sideLeft, 110: sideRight}
	if mask := masks[horizontal]; mask != 0 && vertical == 0 {
		return avutil.LayoutFromMask(mask)
	}
	return avutil.Mono
}

// ReadPacket implements [avformat.Demuxer].
func (d *limitless) ReadPacket(p *avcodec.Packet) error {
	position := d.in.Reader.Tell()
	for {
		if d.in.Reader.EOF() {
			return io.EOF
		}
		if d.next >= len(d.stored) {
			if err := d.readBlock(); err != nil {
				return err
			}
		}
		for d.next < len(d.stored) && !d.stored[d.next] {
			d.next++
		}
		if d.next < len(d.stored) {
			break
		}
	}
	// The samples of the objects alternate.
	samples := make([]byte, 0, d.in.Streams[0].SampleRate*d.width)
	for at := d.column * d.width; len(samples) < cap(samples); at += d.count * d.width {
		samples = append(samples, d.data[at:at+d.width]...)
	}
	p.SetBuffer(nil, samples)
	p.Position, p.Stream = position, d.next
	d.next++
	d.column++
	return nil
}

// readBlock reads the list of the objects and the samples.
func (d *limitless) readBlock() error {
	flags, err := d.in.Reader.Bytes(int64(len(d.stored)+7) / 8)
	if err != nil {
		return fmt.Errorf("the list of objects is not complete: %w", avutil.ErrInvalidData)
	}
	d.next, d.column, d.count = 0, 0, 0
	for i := range d.stored {
		if d.stored[i] = flags[i/8]>>(i%8)&1 != 0; d.stored[i] {
			d.count++
		}
	}
	if d.count == 0 {
		return fmt.Errorf("a block has no objects: %w", avutil.ErrInvalidData)
	}
	size := d.count * d.in.Streams[0].SampleRate * d.width
	d.data = slices.Grow(d.data, max(size-len(d.data), 0))[:max(size, len(d.data))]
	if d.in.Reader.Read(d.data[:size]) < size {
		return fmt.Errorf("a block is not complete: %w", avutil.ErrInvalidData)
	}
	return nil
}

// Seek implements [avformat.Seeker]. It only prepares the demuxer. The program then finds the time with the index.
func (d *limitless) Seek(*avformat.Stream, int64, avformat.SeekFlags) error {
	d.next, d.column, d.count = 0, 0, 0
	return errors.New("the format has no method to find a time")
}
