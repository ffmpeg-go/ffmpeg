// MacCaption files
// Copyright (c) 2017 Paul B Mahol
// Copyright (c) 2020 Paul B Mahol
// Copyright (c) 2025 Jacob Lifshay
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

// Ported to Go from libavformat/mccdec.c and libavformat/mccenc.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/smpte436"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	ancillary      avcodec.ID = "smpte_436m_anc"
	macCaptionMark            = "File Format=MacCaption_MCC V"
	usualLine                 = 9 // The line of the picture for a packet without a line number.
)

// macCaptionRate is a frame rate with its name in the header.
type macCaptionRate struct {
	name string
	rate avutil.Rational
}

// macCaptionRates lists all frame rates that the format can have.
var macCaptionRates = []macCaptionRate{
	{"24", avutil.Rational{Num: 24, Den: 1}}, {"25", avutil.Rational{Num: 25, Den: 1}},
	{"30DF", avutil.Rational{Num: 30000, Den: 1001}}, {"30", avutil.Rational{Num: 30, Den: 1}},
	{"50", avutil.Rational{Num: 50, Den: 1}},
	{"60DF", avutil.Rational{Num: 60000, Den: 1001}}, {"60", avutil.Rational{Num: 60, Den: 1}},
}

const (
	fillers    = "\xFA\x00\x00\xFA\x00\x00\xFA\x00\x00\xFA\x00\x00\xFA\x00\x00\xFA\x00\x00\xFA\x00\x00\xFA\x00\x00\xFA\x00\x00"
	firstAlias = 'G'

	// The programs do not agree about the contents of this alias. Thus the demuxer uses the bytes in the table, as FFmpeg.
	longAlias, longSequence = 'U', "\xE1\x00\x00\x00"
)

// macCaptionAliases gives the bytes for each letter after F, which replaces a sequence that is frequent in captions.
var macCaptionAliases = [...]string{
	fillers[:3], fillers[:6], fillers[:9], fillers[:12], fillers[:15], fillers[:18], fillers[:21], fillers[:24], fillers,
	"\xFB\x80\x80", "\xFC\x80\x80", "\xFD\x80\x80", "\x96\x69", "\x61\x01",
	"\xFC\x80\x80", "\xFC\x80\x80", longSequence, "", "", "\x00",
}

func init() {
	d := avformat.Descriptor{Name: "mcc", LongName: "MacCaption", Extensions: []string{"mcc"}}
	register(d.Name, d.LongName, d.Extensions, probeMacCaption, openMacCaption, "eia608_extract")
	d.Options = []string{"override_time_code_rate", "use_u_alias", "mcc_version", "creation_program", "creation_time"}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{Descriptor: d, SubtitleCodec: captions, GlobalHeader: true, New: newMacCaptionMuxer})
}

// probeMacCaption is the Probe function for MacCaption.
//
// Parameters:
//   - start: the first bytes of the file.
func probeMacCaption(start []byte) int {
	r := newProbeReader(start)
	if r.skipLineBreaks(); startsWith(r, macCaptionMark, false) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// frameClock converts timecodes to times. The timecodes start at zero again after 24 hours, but the times do not.
type frameClock struct {
	*avutil.Timecode
	day  int64 // The number of frames in 24 hours.
	last int64 // The number of the frame in the last timecode.
	now  int64 // The time.
}

// newFrameClock makes a clock that starts at zero.
//
// Parameters:
//   - rate: the number of frames in one second.
func newFrameClock(rate avutil.Rational) (*frameClock, error) {
	timecode, err := avutil.NewTimecode(rate, rate.Den == 1001)
	if err != nil {
		return nil, err
	}
	return &frameClock{Timecode: timecode, day: timecode.Number(24, 0, 0, 0)}, nil
}

// set changes the time.
//
// Parameters:
//   - hours, minutes, seconds, frames: the next timecode.
func (c *frameClock) set(hours, minutes, seconds, frames int64) {
	number := c.Number(hours, minutes, seconds, frames)
	if c.now += number - c.last; number < c.last {
		c.now += c.day
	}
	c.last = number
}

// macCaptionLine is the start of a line with a packet, such as "01:02:03:04.1,11" and a tab.
type macCaptionLine struct {
	hours, minutes, seconds, frames int
	field, line                     int // The number of the field from zero, and the line of the picture.
}

// cutMacCaptionLine reads the start of a line, and returns the text after it.
//
// Parameters:
//   - text: the line.
func cutMacCaptionLine(text string) (l macCaptionLine, rest string, err error) {
	l.line = usualLine
	last := byte(0)
	for _, part := range []struct {
		value *int
		most  int
		ends  string // The characters that can come after the number.
	}{
		{&l.hours, 23, ":"}, {&l.minutes, 59, ":"}, {&l.seconds, 59, ":;"}, {&l.frames, 59, ".\t"}, {&l.field, 1, ",\t"},
		{&l.line, 0xFFFF, "\t"},
	} {
		size, value := 0, 0
		for ; size < len(text) && text[size] >= '0' && text[size] <= '9' && value <= part.most; size++ {
			value = value*10 + int(text[size]-'0')
		}
		if size == 0 || size == len(text) || value > part.most || strings.IndexByte(part.ends, text[size]) < 0 {
			return l, "", fmt.Errorf("mcc: the timecode is not correct: %w", avutil.ErrInvalidData)
		}
		*part.value, last, text = value, text[size], text[size+1:]
		if last == '\t' {
			break
		}
	}
	return l, text, nil
}

// macCaptionBytes converts the text of a line to bytes. Each byte has two hexadecimal digits, but some sequences have a letter.
//
// Parameters:
//   - text: the text.
func macCaptionBytes(text string) []byte {
	data := make([]byte, 0, smpte436.MaxPayload)
	for i := 0; i < len(text); i++ {
		first := hexadecimal(text[i])
		if alias := int(first) - 16; alias >= 0 && alias < len(macCaptionAliases) {
			data = append(data, macCaptionAliases[alias]...)
			continue
		}
		if i++; i == len(text) {
			break
		}
		data = append(data, hexadecimal(text[i])|first<<4)
	}
	return data
}

// macCaptionDemuxer reads MacCaption files.
type macCaptionDemuxer struct {
	queue
	stream  *avformat.Stream
	clock   *frameClock
	extract bool // Get the captions from the ancillary packets.
}

// openMacCaption reads a MacCaption file. Each line has a timecode and an ancillary packet of a video frame.
//
// Parameters:
//   - in: the input.
//   - options: the options of the demuxer.
func openMacCaption(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &macCaptionDemuxer{extract: options.Bool("eia608_extract", true)}
	if d.extract {
		d.stream = addStream(in, captions, milliseconds)
	} else {
		d.stream = in.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: ancillary}, milliseconds)
		d.stream.Metadata.Set("data_type", "vbi_vanc_smpte_436M")
	}
	if err := d.setRate("30"); err != nil {
		return nil, err
	}
	const rateMark = "Time Code Rate="
	r := newTextReader(in.Reader)
	var line []byte
	var lineErr error // As in FFmpeg, only an error in the last line with a timecode is an error of the file.
	for !r.atEnd() {
		position := r.position()
		line, _ = r.line(line, longestLine)
		text := string(line)
		switch {
		case strings.HasPrefix(text, macCaptionMark), strings.HasPrefix(text, "//"):
		case strings.HasPrefix(text, rateMark):
			if lineErr = d.setRate(text[len(rateMark):]); lineErr != nil {
				return nil, lineErr
			}
		case strings.Contains(text, "="): // An attribute, such as the date.
		default:
			if text = strings.TrimLeft(text, " \t\v\f"); text == "" {
				continue
			}
			var l macCaptionLine
			if l, text, lineErr = cutMacCaptionLine(text); lineErr != nil {
				in.Warn(lineErr.Error())
				continue
			}
			if err := d.add(l, macCaptionBytes(text), position); err != nil {
				return nil, err
			}
		}
	}
	d.complete(in)
	return d, lineErr
}

// setRate starts a new clock.
//
// Parameters:
//   - name: the frame rate in the header.
func (d *macCaptionDemuxer) setRate(name string) (err error) {
	for _, r := range macCaptionRates {
		if strings.EqualFold(strings.TrimRight(name, " \t\v\f"), r.name) {
			d.stream.SetTimeBase(64, int64(r.rate.Den), int64(r.rate.Num))
			d.clock, err = newFrameClock(r.rate)
			return err
		}
	}
	return fmt.Errorf("mcc: the time code rate %q is not correct: %w", name, avutil.ErrInvalidData)
}

// add adds an ancillary packet to the queue. All packets of a video frame are in the same packet of the stream.
//
// Parameters:
//   - l: the start of the line.
//   - data: the packet and its checksum. The function ignores a packet that is not correct.
//   - position: the position of the line in the file.
func (d *macCaptionDemuxer) add(l macCaptionLine, data []byte, position int64) error {
	before := d.clock.now
	d.clock.set(int64(l.hours), int64(l.minutes), int64(l.seconds), int64(l.frames))
	continues := before == d.clock.now
	if len(data) < 2 || len(data) > smpte436.MaxPayload {
		return nil
	}
	count := len(data) - 1 // The packets with 8 bits in each sample have no checksum.
	for data = data[:count]; len(data)%4 != 0; {
		data = append(data, 0)
	}
	entry := smpte436.Entry{
		Line: uint16(l.line), Wrapping: smpte436.VANCFrame, Coding: smpte436.Luma8, SampleCount: uint16(count), Payload: data,
	}
	if l.field > 0 {
		entry.Wrapping = smpte436.VANCField2
	}
	if d.extract {
		packet, err := entry.Packet()
		if err != nil {
			return nil
		}
		ok := false
		if data, ok, err = packet.Captions(); err != nil || !ok {
			return nil
		}
	}
	var p *avcodec.Packet
	if continues {
		p = d.extend(nil)
	} else {
		p = d.queue.add(nil, 0, 0, 0)
	}
	if d.extract {
		p.Data = append(p.Data, data...)
	} else {
		var err error
		if p.Data, err = smpte436.Append(p.Data, entry); err != nil {
			return err
		}
	}
	p.Position, p.PTS, p.Duration = position, d.clock.now, 1
	return nil
}

// macCaptionMuxer writes MacCaption files.
type macCaptionMuxer struct {
	fileMuxer
	clock    *frameClock
	version  int
	longPads bool // Use the alias for the byte E1h with three zero bytes.
	program  string
	created  string
}

// newMacCaptionMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
//   - options: the options of the muxer.
func newMacCaptionMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	program := avformat.EncoderName
	if out.BitExact {
		program = "Lavf"
	}
	if len(out.Streams) != 1 {
		return nil, fmt.Errorf("mcc: the file can have only one stream: %w", avutil.ErrInvalidData)
	}
	s := out.Streams[0]
	rate := avutil.Option(options, "override_time_code_rate", s.AverageRate, avutil.ParseFrameRate)
	m := &macCaptionMuxer{
		fileMuxer: fileMuxer{out}, version: options.Int("mcc_version", 2, 1, 2), longPads: options.Bool("use_u_alias", false),
		program: options.String("creation_program", program), created: options.String("creation_time", "now"),
	}
	index := slices.IndexFunc(macCaptionRates, func(r macCaptionRate) bool { return r.rate == rate })
	switch {
	case index < 0:
		return nil, fmt.Errorf("mcc: the frame rate %v is not possible. Use the option override_time_code_rate: %w", rate, avutil.ErrInvalidData)
	case m.version == 1 && macCaptionRates[index].name == "60DF":
		return nil, fmt.Errorf("mcc: version 1 of the format does not have the frame rate 60DF: %w", avutil.ErrInvalidData)
	case strings.Contains(m.program, "\n"):
		return nil, fmt.Errorf("mcc: the option creation_program has more than one line: %w", avutil.ErrInvalidData)
	}
	s.SetTimeBase(64, int64(rate.Den), int64(rate.Num))
	var err error
	if m.clock, err = newFrameClock(rate); err != nil {
		return nil, err
	}
	switch s.ID {
	case ancillary:
	case captions:
		err = out.AddFilter(s, "eia608_to_smpte436m", map[string]string{"cdp_frame_rate": fmt.Sprintf("%d/%d", rate.Num, rate.Den)})
	default:
		err = fmt.Errorf("mcc: codec %s: %w", s.ID, avutil.ErrUnsupported)
	}
	return m, err
}

// macCaptionHeader is the text at the start of all files. The format needs it. The parameters are the version and a frame rate.
const macCaptionHeader = macCaptionMark + `%d.0

///////////////////////////////////////////////////////////////////////////////////
// Computer Prompting and Captioning Company
// Ancillary Data Packet Transfer File
//
// Permission to generate this format is granted provided that
//   1. This ANC Transfer file format is used on an as-is basis and no warranty is given, and
//   2. This entire descriptive information text is included in a generated .mcc file.
//
// General file format:
//   HH:MM:SS:FF(tab)[Hexadecimal ANC data in groups of 2 characters]
//     Hexadecimal data starts with the Ancillary Data Packet DID (Data ID defined in S291M)
//       and concludes with the Check Sum following the User Data Words.
//     Each time code line must contain at most one complete ancillary data packet.
//     To transfer additional ANC Data successive lines may contain identical time code.
//     Time Code Rate=[24, 25, 30, 30DF, 50, 60%s]
//
//   ANC data bytes may be represented by one ASCII character according to the following schema:
//     G  FAh 00h 00h
//     H  2 x (FAh 00h 00h)
//     I  3 x (FAh 00h 00h)
//     J  4 x (FAh 00h 00h)
//     K  5 x (FAh 00h 00h)
//     L  6 x (FAh 00h 00h)
//     M  7 x (FAh 00h 00h)
//     N  8 x (FAh 00h 00h)
//     O  9 x (FAh 00h 00h)
//     P  FBh 80h 80h
//     Q  FCh 80h 80h
//     R  FDh 80h 80h
//     S  96h 69h
//     T  61h 01h
//     U  E1h 00h 00h 00h
//     Z  00h
//
///////////////////////////////////////////////////////////////////////////////////

UUID=0087C4F6-A6B4-5469-8C8E-BBF44950401D
`

// WriteHeader implements [avformat.Muxer].
func (m *macCaptionMuxer) WriteHeader() error {
	created, err := avutil.ParseDate(m.created)
	if err != nil {
		return err
	}
	created = created.Local()
	fast, drop := ", 60DF", ""
	if m.version == 1 {
		fast = ""
	}
	if m.clock.Drop {
		drop = "DF"
	}
	w := m.out.Writer
	w.Printf(macCaptionHeader, m.version, fast)
	w.Printf("Creation Program=%s\nCreation Date=%s\nCreation Time=%s\nTime Code Rate=%d%s\n\n", m.program,
		created.Format("Monday, January 2, 2006"), created.Format("15:04:05"), m.clock.FramesPerSecond(), drop)
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *macCaptionMuxer) WritePacket(p *avcodec.Packet) error {
	if p.PTS == avutil.NoTimestamp {
		m.out.Warn("Insufficient timestamps.")
		return nil
	}
	timecode := strings.ReplaceAll(m.clock.Text(int(p.PTS%m.clock.day)), ";", ":")
	for entry, err := range smpte436.Entries(p.Data) {
		if err != nil {
			return err
		}
		packet, err := entry.Packet()
		if err != nil {
			return err
		}
		place, ok := macCaptionPlace(&entry)
		if !ok || m.version == 1 && place != "" {
			m.out.Warn(fmt.Sprintf("discarding the ANC packet at line %d with the wrapping type %d", entry.Line, entry.Wrapping))
			continue
		}
		data := append([]byte{packet.Type, packet.Subtype, byte(len(packet.Data))}, packet.Data...)
		m.out.Writer.Printf("%s%s\t%s\n", timecode, place, m.text(append(data, packet.Checksum())))
	}
	return nil
}

// macCaptionPlace returns the field and the line of a packet as text. The text is empty for the usual field and line. The result
// ok is false if the format cannot have the packet.
//
// Parameters:
//   - e: the packet.
func macCaptionPlace(e *smpte436.Entry) (place string, ok bool) {
	if e.Wrapping > smpte436.VANCProgressiveFrame {
		return "", false
	}
	field := 0
	if e.Wrapping == smpte436.VANCField2 {
		field = 1
	}
	switch {
	case e.Line != usualLine:
		return fmt.Sprintf(".%d,%d", field, e.Line), true
	case field != 0:
		return fmt.Sprintf(".%d", field), true
	}
	return "", true
}

// text converts bytes to hexadecimal digits and to aliases.
//
// Parameters:
//   - data: the bytes.
func (m *macCaptionMuxer) text(data []byte) []byte {
	const digits = "0123456789ABCDEF"
	text := make([]byte, 0, 2*len(data))
	for len(data) > 0 {
		if alias, size := m.alias(data); size > 0 {
			text, data = append(text, alias), data[size:]
			continue
		}
		text, data = append(text, digits[data[0]>>4], digits[data[0]&15]), data[1:]
	}
	return text
}

// alias returns the letter for the longest sequence at the start of data that has one, and the size of the sequence. The size is
// zero if there is no such sequence.
//
// Parameters:
//   - data: the bytes.
func (m *macCaptionMuxer) alias(data []byte) (letter byte, size int) {
	if bytes.HasPrefix(data, []byte(longSequence)) {
		if m.longPads {
			return longAlias, len(longSequence)
		}
		return 0, 0
	}
	for i, sequence := range macCaptionAliases {
		if len(sequence) > size && bytes.HasPrefix(data, []byte(sequence)) {
			letter, size = firstAlias+byte(i), len(sequence)
		}
	}
	return letter, size
}
