// MP3 demuxer
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/mp3dec.c and libavformat/demux_utils.c in FFmpeg 9.1.

// Package mp3 contains the demuxer and the muxer for files with MPEG audio.
package mp3

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avformat/replaygain"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
)

const (
	timeUnits    = 14112000   // The number of time units in a second. It is a multiple of all sample rates.
	sameHeader   = 0xFFFE0CCF // The bits of a header that are the same in all frames of a file.
	decoderDelay = 528 + 1    // The number of samples that the decoder adds to the start.
	probeLimit   = 1 << 20    // The largest number of bytes for a probe.
	junkLimit    = 64 << 10   // The largest number of bytes before the first frame.

	maxGapSamples = 1 << 40 // The largest correct number in an iTunSMPB tag.
)

// These constants describe the Xing tag, which is in a frame without audio at the start of the file.
const (
	hasFrames  = 1 << 0
	hasSize    = 1 << 1
	hasTOC     = 1 << 2
	hasQuality = 1 << 3

	tocSize  = 100 // The number of entries in the table of contents.
	xingSize = 156 // The size of the tag if all fields are there.
)

func init() {
	d := avformat.Descriptor{Name: "mp3", LongName: "MP2/3 (MPEG audio layer 2/3)", Extensions: []string{"mp2", "mp3", "m2a", "mpa"},
		Options: []string{"usetoc"}}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: d, ContentTypes: []string{"audio/mpeg"}, Probe: probe, GenericIndex: true, Open: open,
	})
}

// xingOffset returns the number of bytes between the header of a frame and the Xing tag.
//
// Parameters:
//   - h: the header.
func xingOffset(h *mpegaudio.Header) int {
	switch {
	case !h.LowRate && h.Channels == 2:
		return 32
	case h.LowRate && h.Channels == 1:
		return 9
	}
	return 17
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) int {
	b := start
	for len(b) > 4 && b[0] == 0 {
		b = b[1:]
	}
	var firstFrames, mostFrames, mostSize int
	full := false // The frames fill the bytes completely.
	for at := 0; at < len(b)-4; {
		frames, size, end := countFrames(b, at)
		mostFrames, mostSize = max(mostFrames, frames), max(mostSize, size)
		if at == 0 {
			firstFrames, full = frames, end == len(b)
		}
		at = end + 1
	}
	switch {
	case firstFrames >= 7:
		return avformat.ProbeScoreExtension + 2
	case mostFrames > 200 && len(start) < 2*mostSize:
		return avformat.ProbeScoreExtension
	case mostFrames >= 4 && len(start) < 2*mostSize:
		return avformat.ProbeScoreExtension / 2
	case id3.Match(b, "ID3") && 2*id3.Size(b) >= len(start):
		if len(start) < probeLimit {
			return avformat.ProbeScoreExtension / 4
		}
		return avformat.ProbeScoreExtension - 2
	case firstFrames > 1 && full:
		return 5
	case mostFrames >= 1 && len(start) < 10*mostSize:
		return 1
	}
	return 0
}

// countFrames counts the frames that follow each other.
//
// Parameters:
//   - b: the bytes.
//   - at: the position of the first frame.
//
// The results are the number of the frames, their size, and the position after them. If the last frame is not complete, the
// position is the start of this frame.
func countFrames(b []byte, at int) (frames, size, end int) {
	for ; at < len(b)-4; frames++ {
		first := binary.BigEndian.Uint32(b[at:])
		h, err := mpegaudio.ParseHeader(first)
		if err != nil || h.FrameSize == 0 {
			break
		}
		// The data of a frame must not contain many headers.
		available := min(h.FrameSize, len(b)-4-at)
		copies := 0
		for i := at + 4; i < at+available; i++ {
			if b[i] == 0xFF && binary.BigEndian.Uint32(b[i:])&sameHeader == first&sameHeader {
				copies++
			}
		}
		if copies > 2 {
			break
		}
		size += h.FrameSize
		if available < h.FrameSize {
			frames++
			break
		}
		at += h.FrameSize
	}
	return frames, size, at
}

// demuxer reads a file with MPEG audio.
type demuxer struct {
	*raw.Demuxer
	in     *avformat.Input
	stream *avformat.Stream

	useTOC        bool
	hasTOC        bool
	constantRate  bool
	frames        int64 // The number of frames from the header, or zero.
	size          int64 // The number of bytes from the header, or zero.
	frameDuration int64
	start         int64 // The position of the first frame.
}

// open reads the header of a file.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	tag := id3.Read(in, "ID3")
	in.Metadata = tag.Metadata
	stream := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: mpegaudio.MP3}, avutil.Rational{Num: 1, Den: timeUnits})
	stream.Start = 0
	d := &demuxer{Demuxer: raw.New(in, stream, options), in: in, stream: stream, useTOC: options.Bool("usetoc", false)}
	if in.Metadata.Len() == 0 {
		id3.ReadOld(in)
	}
	if err := in.Reader.Skip(int64(d.readTagFrame())); err != nil {
		return nil, err
	}
	replaygain.FromMetadata(&in.Metadata).Export(&stream.Parameters)
	if err := d.skipJunk(); err != nil {
		return nil, err
	}
	d.start = in.Reader.Tell()
	for i := range stream.Entries {
		stream.Entries[i].Position += d.start
	}
	tag.Apply(in)
	return d, nil
}

// readTagFrame reads the first frame if it contains information about the file.
//
// The result is the number of bytes in the frame, or zero if it is a usual frame.
func (d *demuxer) readTagFrame() int {
	r, s := d.in.Reader, d.stream
	data := make([]byte, 4+32+xingSize)
	copy(data, r.Peek(len(data))) // The bytes after the end of the file are zero.
	h, err := mpegaudio.ParseHeader(binary.BigEndian.Uint32(data))
	if err != nil || h.Layer != 3 {
		return 0
	}
	samples := int64(h.Samples())
	sampleTime := avutil.Rational{Num: 1, Den: h.SampleRate}
	d.frameDuration = avutil.RescaleTime(samples, sampleTime, s.TimeBase)

	trim := d.readXing(data, &h)
	if vbri := data[4+32:]; string(vbri[:4]) == "VBRI" && binary.BigEndian.Uint16(vbri[4:]) == 1 {
		d.size, d.frames = int64(binary.BigEndian.Uint32(vbri[10:])), int64(binary.BigEndian.Uint32(vbri[14:]))
	}
	skip := int64(trim.start)
	if skip == 0 {
		skip = d.readITunes(&h)
	} else {
		s.TrimSamples(int(skip), trim.first, trim.last)
	}
	if skip > 0 {
		// The packets keep the samples, thus move the start of the times.
		s.Start = avutil.RescaleTime(skip, sampleTime, s.TimeBase)
	}
	if d.frames == 0 && d.size == 0 {
		return 0
	}
	if d.frames > 0 {
		full := d.frames * samples
		if s.Duration == avutil.NoTimestamp {
			s.Duration = avutil.RescaleTime(full-trim.pads, sampleTime, s.TimeBase)
		}
		if d.size > 0 && !d.constantRate {
			s.BitRate = avutil.Rescale(d.size, int64(8*h.SampleRate), full, avutil.RoundNearest)
		}
	}
	return h.FrameSize
}

// trimming contains the samples that are not a part of the audio.
type trimming struct {
	start       int64 // The number of samples at the start.
	first, last int64 // Refer to [avformat.Stream.TrimSamples].
	pads        int64 // The number of samples that the encoder added.
}

// readXing reads the Xing tag and the additions of LAME.
//
// Parameters:
//   - data: the start of the frame.
//   - h: its header.
func (d *demuxer) readXing(data []byte, h *mpegaudio.Header) (t trimming) {
	at := 4 + xingOffset(h)
	d.constantRate = string(data[at:at+4]) == "Info"
	if !d.constantRate && string(data[at:at+4]) != "Xing" {
		return t
	}
	at += 4
	// next returns the next bytes.
	next := func(n int) []byte {
		at += n
		return data[at-n : at]
	}
	number := func() uint32 { return binary.BigEndian.Uint32(next(4)) }

	flags := number()
	if flags&hasFrames != 0 {
		d.frames = int64(number())
	}
	if flags&hasSize != 0 {
		d.size = int64(number())
	}
	d.checkSize()
	if flags&hasTOC != 0 {
		d.readTOC(next(tocSize), avutil.RescaleTime(d.frames*int64(h.Samples()), avutil.Rational{Num: 1, Den: h.SampleRate}, d.stream.TimeBase))
	}
	if flags&hasQuality != 0 {
		next(4)
	}
	version := string(next(9))
	next(2) // The version of the tag and the method, and the limit of the low-pass filter.
	peak := uint32(avutil.Rescale(int64(number()), 100000, 1<<23, avutil.RoundNearest))
	// gain reads a gain of a type: 1 for the track and 2 for the album.
	gain := func(kind uint16) int32 {
		v := binary.BigEndian.Uint16(next(2))
		if v>>13 != kind {
			return replaygain.Unknown
		}
		value := int32(v&0x1FF) * 10000
		if v&(1<<9) != 0 {
			return -value
		}
		return value
	}
	track, album := gain(1), gain(2)
	next(2) // The flags of the encoder and its bit rate.
	pads := next(3)
	switch version[:4] {
	case "LAME", "Lavf", "Lavc":
		before, after := int64(pads[0])<<4|int64(pads[1]>>4), int64(pads[1]&0xF)<<8|int64(pads[2])
		t.start, t.pads = before+decoderDelay, before+after
		if d.frames > 0 {
			t.last = d.frames * int64(h.Samples())
			t.first = t.last - after + decoderDelay
		}
	}
	next(1 + 1 + 2 + 4 + 2) // Other properties, the gain of the program mp3gain, the preset, the length and the checksum of the music.
	sum := crc.ANSI16Reflected.Update(0, data[:at])
	if uint32(binary.BigEndian.Uint16(next(2))) == sum {
		replaygain.Gain{Track: track, TrackPeak: peak, Album: album}.Export(&d.stream.Parameters)
		version, _, _ = strings.Cut(version, "\x00")
		d.stream.Metadata.Set("encoder", version)
	}
	return t
}

// checkSize compares the size of the file with the size in the header.
func (d *demuxer) checkSize() {
	r := d.in.Reader
	size := uint64(r.Size()) // This is a very large number if the size is not known.
	if start := uint64(r.Tell() + 4); size >= start {
		size -= start
	} else {
		size = 0
	}
	header := uint64(d.size)
	if size == 0 || header == 0 {
		return
	}
	low, high := min(size, header), max(size, header)
	if high-low <= low>>4 {
		return
	}
	if size > header {
		d.frames = 0
		d.in.Warn("invalid concatenated file detected - using bitrate for duration")
	} else {
		d.in.Warn("filesize and duration do not match (growing file?)")
	}
}

// readTOC reads the table of contents. The positions are relative to the first frame.
//
// Parameters:
//   - toc: the table. It gives the position of each percent of the time in units of 1/256 of the size.
//   - duration: the duration of the file.
func (d *demuxer) readTOC(toc []byte, duration int64) {
	if !d.useTOC && d.in.Flags&avformat.FlagFastSeek == 0 || duration <= 0 {
		return
	}
	size := d.size
	if size == 0 {
		if size = d.in.Reader.Size(); size <= 0 {
			d.in.Warn("Cannot determine file size, skipping TOC table.")
			return
		}
	}
	for i, b := range toc {
		d.stream.AddEntry(avformat.IndexEntry{
			Position: avutil.Rescale(int64(b), size, 256, avutil.RoundNearest),
			Time:     avutil.Rescale(int64(i), duration, tocSize, avutil.RoundNearest), Key: true,
		})
	}
	d.hasTOC = true
}

// ParseITunesGaps reads the text of an iTunSMPB tag, which gives the samples that are not a part of the audio.
//
// Parameters:
//   - text: the text. It has numbers with a base of 16.
//
// The results are the number of samples to remove at the start and at the end, and the number of samples between them.
func ParseITunesGaps(text string) (start, end, samples int64, ok bool) {
	fields := strings.Fields(text)
	if len(fields) < 4 {
		return 0, 0, 0, false
	}
	var values [4]int64
	for i := range values {
		field := fields[i]
		if i == len(values)-1 {
			// More text can follow the last number.
			field = field[:len(field)-len(strings.TrimLeft(field, "0123456789abcdefABCDEF"))]
		}
		v, err := strconv.ParseUint(field, 16, 64)
		if err != nil || len(field) > 16 || i > 0 && v > maxGapSamples {
			return 0, 0, 0, false
		}
		values[i] = int64(v)
	}
	return values[1], values[2], values[3], true
}

// readITunes reads the iTunSMPB tag from the metadata.
//
// Parameters:
//   - h: the header of the first frame.
//
// The result is the number of samples to remove at the start.
func (d *demuxer) readITunes(h *mpegaudio.Header) int64 {
	const key = "comment-iTunSMPB"
	text, found := "", false
	for k, v := range d.in.Metadata.All() {
		if len(k) < len(key) || !strings.EqualFold(k[:len(key)], key) {
			continue
		}
		if rest := k[len(key):]; rest == "" || rest[0] == '-' && len(rest) == 4 { // A language can follow the key.
			text, found = v, true
			break
		}
	}
	if !found {
		if text, found = d.in.Metadata.Get("iTunSMPB"); !found {
			return 0
		}
	}
	start, end, samples, ok := ParseITunesGaps(text)
	if !ok || start > 16384 || samples == 0 || d.frames > 0 && start+samples+end != d.frames*int64(h.Samples()) {
		return 0
	}
	// The number at the start includes the delay of the decoder.
	d.stream.TrimSamples(int(start), start+samples, start+samples+end)
	d.stream.Duration = avutil.RescaleTime(samples, avutil.Rational{Num: 1, Den: h.SampleRate}, d.stream.TimeBase)
	return start
}

// frameAt returns the size of the frame at the start of some bytes. It is zero if there is no frame.
//
// Parameters:
//   - b: the bytes. There must be 4 or more.
func frameAt(b []byte) (size int, header uint32) {
	header = binary.BigEndian.Uint32(b)
	h, err := mpegaudio.ParseHeader(header)
	if err != nil {
		return 0, 0
	}
	return h.FrameSize, header
}

// skipJunk goes to the first position with two frames.
func (d *demuxer) skipJunk() error {
	r := d.in.Reader
	for i := range junkLimit {
		b := r.Peek(i + 4) // Do not read more than necessary, because the data can come from a live stream.
		if len(b) < i+4 {
			return fmt.Errorf("failed to find two consecutive MPEG audio frames: %w", avutil.ErrInvalidData)
		}
		size, first := frameAt(b[i:])
		if size == 0 {
			continue
		}
		if b = r.Peek(i + size + 4); len(b) < i+size+4 {
			continue
		}
		if next, second := frameAt(b[i+size:]); next > 0 && first&sameHeader == second&sameHeader {
			return r.Skip(int64(i))
		}
	}
	return nil
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	fast := d.in.Flags&avformat.FlagFastSeek != 0
	size := d.size
	if size == 0 {
		size = max(d.in.Reader.Size()-d.start, 0)
	}
	if d.hasTOC && (d.useTOC || fast && !d.constantRate) {
		d.in.Warn("Using MP3 TOC to seek; may be imprecise.")
		i := s.Entries.Search(time, flags)
		if i < 0 {
			return errors.New("no entry for the time")
		}
		if _, err := d.synchronize(s.Entries[i].Position, flags); err != nil {
			return err
		}
		d.in.SetNextTimes(s, s.Entries[i].Time)
		return nil
	}
	if !fast || s.Duration <= 0 || size <= 0 {
		return errors.New("use the usual method")
	}
	if !d.constantRate {
		d.in.Warn("Using scaling to seek VBR MP3; may be imprecise.")
	}
	time = min(max(time, 0), s.Duration)
	position, err := d.synchronize(avutil.Rescale(time, size, s.Duration, avutil.RoundNearest)+d.start, flags)
	if err != nil {
		return err
	}
	if d.constantRate && d.frames > 0 && d.size > 0 {
		time = d.frameDuration * avutil.Rescale(position-d.start, d.frames, d.size, avutil.RoundNearest)
	}
	d.in.SetNextTimes(s, time)
	return nil
}

// synchronize goes to a frame near a position. Two more frames must follow it.
//
// Parameters:
//   - target: the position.
//   - flags: they select the direction.
//
// The result is the position of the frame.
func (d *demuxer) synchronize(target int64, flags avformat.SeekFlags) (int64, error) {
	const window, valid, none = 4096, 3, math.MaxInt
	r := d.in.Reader
	backward := flags&avformat.SeekBackward != 0
	best, bestScore := target, none
	for i := range int64(window) {
		position := target - i
		if !backward {
			position = target + i - window/4
		}
		if position < 0 {
			continue
		}
		candidate, score, count := int64(-1), none, 0
		for ; count < valid; count++ {
			if err := r.SeekTo(position); err != nil {
				return 0, err
			}
			b := r.Peek(4)
			if len(b) < 4 {
				return 0, fmt.Errorf("could not seek to %d", position)
			}
			size, _ := frameAt(b)
			if size == 0 {
				break
			}
			passed := position >= target
			if backward {
				passed = position <= target
			}
			if distance := max(valid/2-count, count-valid/2); passed && distance < score {
				candidate, score = position, distance
			}
			position += int64(size)
		}
		if count == valid && score < bestScore {
			if best, bestScore = candidate, score; score == 0 {
				break
			}
		}
	}
	return best, r.SeekTo(best)
}
