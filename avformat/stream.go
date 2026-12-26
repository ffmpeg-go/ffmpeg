// Streams, chapters and programs of a media file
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

// Ported to Go from libavformat/avformat.c, libavformat/avformat.h and libavformat/internal.h in FFmpeg 9.1.

package avformat

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Disposition is a set of properties that tell a player how to use a stream.
type Disposition int

// These are the values of [Disposition]. They can be combined.
const (
	DispositionDefault         Disposition = 1 << 0
	DispositionDub             Disposition = 1 << 1
	DispositionOriginal        Disposition = 1 << 2
	DispositionComment         Disposition = 1 << 3
	DispositionLyrics          Disposition = 1 << 4
	DispositionKaraoke         Disposition = 1 << 5
	DispositionForced          Disposition = 1 << 6
	DispositionHearingImpaired Disposition = 1 << 7
	DispositionVisualImpaired  Disposition = 1 << 8
	DispositionCleanEffects    Disposition = 1 << 9
	DispositionAttachedPicture Disposition = 1 << 10 // The stream is one picture, such as the cover of an album.
	DispositionTimedThumbnails Disposition = 1 << 11
	DispositionNonDiegetic     Disposition = 1 << 12
	DispositionCaptions        Disposition = 1 << 16
	DispositionDescriptions    Disposition = 1 << 17
	DispositionMetadata        Disposition = 1 << 18
	DispositionDependent       Disposition = 1 << 19 // A different stream is necessary to decode this one.
	DispositionStillImage      Disposition = 1 << 20
	DispositionMultilayer      Disposition = 1 << 21
)

// DispositionName connects a disposition with its name in FFmpeg.
type DispositionName struct {
	Name  string
	Value Disposition
}

// DispositionNames lists all dispositions in the order of FFmpeg.
var DispositionNames = []DispositionName{
	{"default", DispositionDefault},
	{"dub", DispositionDub},
	{"original", DispositionOriginal},
	{"comment", DispositionComment},
	{"lyrics", DispositionLyrics},
	{"karaoke", DispositionKaraoke},
	{"forced", DispositionForced},
	{"hearing_impaired", DispositionHearingImpaired},
	{"visual_impaired", DispositionVisualImpaired},
	{"clean_effects", DispositionCleanEffects},
	{"attached_pic", DispositionAttachedPicture},
	{"timed_thumbnails", DispositionTimedThumbnails},
	{"non_diegetic", DispositionNonDiegetic},
	{"captions", DispositionCaptions},
	{"descriptions", DispositionDescriptions},
	{"metadata", DispositionMetadata},
	{"dependent", DispositionDependent},
	{"still_image", DispositionStillImage},
	{"multilayer", DispositionMultilayer},
}

// ParseDisposition reads a set of dispositions, such as "default+forced". A sign before the first name changes the
// present set.
//
// Parameters:
//   - text: the text.
//   - present: the present set.
func ParseDisposition(text string, present Disposition) (Disposition, error) {
	names := map[string]Disposition{}
	for _, n := range DispositionNames {
		names[n.Name] = n.Value
	}
	o := avutil.NewOptions(map[string]string{"disposition": text})
	set := avutil.Flags(o, "disposition", present, names)
	return set, o.Err()
}

// ParseDiscard reads a value of [avcodec.Discard], such as "nokey".
//
// Parameters:
//   - text: the text.
func ParseDiscard(text string) (avcodec.Discard, error) {
	o := avutil.NewOptions(map[string]string{"discard": text})
	value := avutil.Choice(o, "discard", avcodec.DiscardDefault, map[string]avcodec.Discard{
		"none": avcodec.DiscardNone, "default": avcodec.DiscardDefault, "noref": avcodec.DiscardUnreferenced, "bidir": avcodec.DiscardBidirectional,
		"nointra": avcodec.DiscardNonIntra, "nokey": avcodec.DiscardNonKey, "all": avcodec.DiscardAll,
	})
	return value, o.Err()
}

// ParseMode tells what to do with the packets of a stream after the demuxer read them.
type ParseMode int

// These are the values of [ParseMode].
const (
	ParseNone       ParseMode = iota
	ParseFull                 // A packet of the demuxer can contain a part of a frame or several frames.
	ParseHeaders              // Each packet is one frame, but its header has more information.
	ParseTimestamps           // As ParseFull, and also calculate the times of frames that do not start a packet.
	ParseOnce                 // As ParseFull, but only for the first frame.
	ParseRaw                  // As ParseFull, but the format has no times.
)

// Stream is one stream in a file.
type Stream struct {
	avcodec.Parameters

	Index int // The position in the list of streams.
	Code  int // The number that the file gives to the stream, such as the identifier of a track.

	TimeBase avutil.Rational // The unit of the times in the packets.
	Start    int64           // The time of the first packet, or avutil.NoTimestamp if it is not known.
	Duration int64           // In the time base, or avutil.NoTimestamp if it is not known.
	Frames   int64           // The number of frames that the file gives. Zero if it is not known.

	Metadata    avutil.Dict
	Disposition Disposition
	Discard     avcodec.Discard

	// MetadataUpdated tells that the metadata changed while the program read the file. The program can clear it.
	MetadataUpdated bool

	// Aspect is the width of a pixel divided by its height. It has priority over the value in the parameters, which comes
	// from the codec. Zero if the file does not give it.
	Aspect avutil.Rational

	AverageRate avutil.Rational // The mean frame rate, or zero.
	BaseRate    avutil.Rational // The lowest frame rate that can represent all times. It is only a guess, or zero.

	// Picture is the contents of a stream with [DispositionAttachedPicture]. It is nil for other streams.
	Picture *avcodec.Packet

	// WrapBits is the number of bits of the times in the file. The times start at zero again after the largest value.
	WrapBits int

	Parsing ParseMode

	Entries Index // The known positions in the file.

	read  readState
	write writeState
}

// SetTimeBase sets the unit of the times. It simplifies the fraction.
//
// Parameters:
//   - wrapBits: the number of bits of the times in the file.
//   - num, den: the unit in seconds. An incorrect value has no effect.
func (s *Stream) SetTimeBase(wrapBits int, num, den int64) {
	base, _ := avutil.Reduce(num, den, 1<<31-1)
	if base.Num <= 0 || base.Den <= 0 {
		return
	}
	s.TimeBase, s.WrapBits = base, wrapBits
}

// HasPackets tells if the demuxer found packets of the stream. The packets can be too short for the parser to make a frame.
func (s *Stream) HasPackets() bool { return s.read.hasPackets }

// Attached tells if the stream is only one picture.
func (s *Stream) Attached() bool { return s.Disposition&DispositionAttachedPicture != 0 }

// GuessAspect returns the shape of a pixel: the value of the file, or the value of the codec. It is zero if it is not known.
func (s *Stream) GuessAspect() avutil.Rational {
	for _, aspect := range []avutil.Rational{s.Aspect, s.SampleAspect} {
		if aspect.Num > 0 && aspect.Den > 0 {
			aspect, _ = avutil.Reduce(int64(aspect.Num), int64(aspect.Den), math.MaxInt32)
			return aspect
		}
	}
	return avutil.Rational{Num: 0, Den: 1}
}

// GuessFrameRate returns the most probable frame rate. It is zero if it is not known.
func (s *Stream) GuessFrameRate() avutil.Rational {
	rate, average, codec := s.BaseRate, s.AverageRate, s.FrameRate
	if average.Num > 0 && average.Den > 0 && rate.Num > 0 && rate.Den > 0 && average.Float() < 70 && rate.Float() > 210 {
		rate = average
	}
	if !s.ID.Has(avcodec.Fields) || codec.Num <= 0 || codec.Den <= 0 {
		return rate
	}
	if rate.Num == 0 || codec.Float() < float64(rate.Float()*0.7) && math.Abs(1-average.Mul(rate.Inverse()).Float()) > 0.1 {
		return codec
	}
	return rate
}

// Chapter is a part of a file that has a title.
type Chapter struct {
	Code       int64 // The number that identifies the chapter.
	TimeBase   avutil.Rational
	Start, End int64 // The end is avutil.NoTimestamp if it is not known.
	Metadata   avutil.Dict
}

// Program is a set of streams that belong together, such as one channel in a television signal.
type Program struct {
	Code       int
	Number     int
	PMTPID     int
	PCRPID     int
	PMTVersion int
	Discard    avcodec.Discard
	Streams    []int // The positions of the streams.
	Metadata   avutil.Dict

	Start, End int64 // In microseconds, or avutil.NoTimestamp.

	wrap wrapState
}

// Contents is the part that [Input] and [Output] have in common.
type Contents struct {
	Streams  []*Stream
	Chapters []*Chapter
	Programs []*Program
	Groups   []*StreamGroup
	Metadata avutil.Dict
}

// AddProgram returns the program with a number. It adds the program if it does not exist.
//
// Parameters:
//   - code: the number.
func (c *Contents) AddProgram(code int) *Program {
	for _, p := range c.Programs {
		if p.Code == code {
			return p
		}
	}
	p := &Program{
		Code: code, PMTVersion: -1, Discard: avcodec.DiscardNone, Start: avutil.NoTimestamp, End: avutil.NoTimestamp,
		wrap: wrapState{reference: avutil.NoTimestamp},
	}
	c.Programs = append(c.Programs, p)
	return p
}

// AddToProgram adds a stream to a program.
//
// Parameters:
//   - code: the number of the program. The function does nothing if there is no such program.
//   - stream: the position of the stream.
func (c *Contents) AddToProgram(code, stream int) {
	for _, p := range c.Programs {
		if p.Code == code {
			if !slices.Contains(p.Streams, stream) {
				p.Streams = append(p.Streams, stream)
			}
			return
		}
	}
}

// ProgramsWith returns the programs that contain a stream.
//
// Parameters:
//   - stream: the position of the stream.
func (c *Contents) ProgramsWith(stream int) (found []*Program) {
	for _, p := range c.Programs {
		if slices.Contains(p.Streams, stream) {
			found = append(found, p)
		}
	}
	return found
}

// AddChapter adds a chapter, or replaces the chapter with the same number.
//
// Parameters:
//   - code: the number.
//   - base: the unit of the times.
//   - start, end: the limits. The end can be avutil.NoTimestamp.
//   - title: the title, or an empty text.
//
// The result is nil if the end is before the start.
func (c *Contents) AddChapter(code int64, base avutil.Rational, start, end int64, title string) *Chapter {
	if end != avutil.NoTimestamp && start > end {
		return nil
	}
	i := slices.IndexFunc(c.Chapters, func(chapter *Chapter) bool { return chapter.Code == code })
	if i < 0 {
		i = len(c.Chapters)
		c.Chapters = append(c.Chapters, &Chapter{Code: code})
	}
	chapter := c.Chapters[i]
	chapter.TimeBase, chapter.Start, chapter.End = base, start, end
	if title != "" {
		chapter.Metadata.Set("title", title)
	}
	return chapter
}

// newStream makes a stream without information.
//
// Parameters:
//   - parameters: the format of the stream.
//   - timeBase: the unit of its times.
func newStream(parameters avcodec.Parameters, timeBase avutil.Rational) *Stream {
	return &Stream{
		Parameters: parameters, TimeBase: timeBase, WrapBits: 64, Start: avutil.NoTimestamp, Duration: avutil.NoTimestamp,
		read: newReadState(), write: newWriteState(),
	}
}

// BestStream returns the most important stream of a type, or nil if there is none.
//
// Parameters:
//   - kind: the type.
//   - index: permits only the stream with this index. A negative value permits all streams.
func (c *Contents) BestStream(kind avcodec.MediaType, index int) (best *Stream) {
	// rank gives the values that select the stream. The first value is the most important.
	rank := func(s *Stream) []int64 {
		usual, normal := int64(0), int64(1)
		if s.Disposition&DispositionDefault != 0 {
			usual = 1
		}
		if s.Disposition&(DispositionHearingImpaired|DispositionVisualImpaired) != 0 {
			normal = 0
		}
		count := int64(s.read.infoPackets)
		return []int64{usual + normal, min(count, 5), s.BitRate, count}
	}
	for _, s := range c.Streams {
		switch {
		case s.Type != kind, index >= 0 && s.Index != index:
		case s.ID.Has(avcodec.Enhancement):
		case kind == avcodec.Audio && (s.Layout.Channels == 0 || s.SampleRate == 0):
		case best == nil || slices.Compare(rank(s), rank(best)) > 0:
			best = s
		}
	}
	return best
}
