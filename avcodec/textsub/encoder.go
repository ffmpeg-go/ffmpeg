// Encoders for text subtitles
// Copyright (c) 2010 Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/srtenc.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, name := range []string{"srt", "subrip"} {
		registerEncoder(name, "SubRip subtitle", avcodec.SubRip, withoutHeader[subRipWriter])
	}
	registerEncoder("text", "Raw text subtitle", avcodec.Text, withoutHeader[plainWriter])
	registerEncoder("webvtt", "WebVTT subtitle", avcodec.WebVTT, withoutHeader[webVTTWriter])
}

// newWriter makes the part of an encoder that is different for each codec.
//
// Parameters:
//   - stream: the format of the packets. The function can add a header.
//   - script: the styles.
//   - options: the options of the encoder.
type newWriter func(stream *avcodec.Parameters, script *ass.Script, options *avutil.Options) (writer, error)

// withoutHeader is the function [newWriter] for a codec whose stream has no header. The parameters are those of [newWriter].
func withoutHeader[T any, P interface {
	*T
	writer
}](*avcodec.Parameters, *ass.Script, *avutil.Options) (writer, error) {
	return P(new(T)), nil
}

// registerEncoder adds an encoder.
//
// Parameters:
//   - name, longName: the names of the encoder.
//   - id: the codec.
//   - create: makes the part that is different for each codec.
//   - options: the names of the options.
func registerEncoder(name, longName string, id avcodec.ID, create newWriter, options ...string) {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: name, LongName: longName, ID: id, Type: avcodec.Subtitle, Options: options},
		New: func(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
			if frames.SubtitleHeader == nil {
				return nil, fmt.Errorf("the subtitles have no header with their styles: %w", avutil.ErrInvalidData)
			}
			e := &encoder{Format: ass.NewFormat(frames, id), script: ass.ParseScript(frames.SubtitleHeader)}
			var err error
			if e.writer, err = create(&e.Stream, e.script, options); err != nil {
				return nil, err
			}
			return e, nil
		},
	})
}

// writer writes the text of events in the markup of a codec.
type writer interface {
	ass.Receiver
	// contents returns the memory for the text.
	contents() *[]byte
	// startPacket prepares the writer for the events of a new packet.
	startPacket(f *avutil.Frame)
	// startEvent applies the style of an event.
	startEvent(script *ass.Script, style string)
	// endEvent completes an event.
	endEvent()
	// endPacket completes the packet.
	endPacket() error
}

// encoder is an encoder for text subtitles. It makes one packet from all events of a frame.
type encoder struct {
	ass.Format
	writer writer
	script *ass.Script
}

// Encode implements [avcodec.Encoder].
func (e *encoder) Encode(f *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if f == nil {
		return nil
	}
	buffer := e.writer.contents()
	*buffer = (*buffer)[:0]
	e.writer.startPacket(f)
	for _, r := range f.Subtitle.Regions {
		if r.Pixels != nil {
			return ass.ErrOnlyText
		}
		event := ass.ParseEvent(r.Event)
		e.writer.startEvent(e.script, event.Style)
		ass.Read(event.Text, e.writer)
		e.writer.endEvent()
	}
	if err := e.writer.endPacket(); err != nil {
		return err
	}
	return emit(ass.NewPacket(f, bytes.Clone(*buffer)))
}

// plainWriter writes text without markup. The other writers embed it.
type plainWriter struct {
	ass.Ignorer
	buffer []byte
}

// contents implements [writer].
func (w *plainWriter) contents() *[]byte { return &w.buffer }

// startPacket implements [writer].
func (w *plainWriter) startPacket(*avutil.Frame) {}

// startEvent implements [writer].
func (w *plainWriter) startEvent(*ass.Script, string) {}

// endEvent implements [writer].
func (w *plainWriter) endEvent() {}

// endPacket implements [writer].
func (w *plainWriter) endPacket() error { return nil }

// Text implements [ass.Receiver].
func (w *plainWriter) Text(text string) { w.buffer = append(w.buffer, text...) }

// NewLine implements [ass.Receiver].
func (w *plainWriter) NewLine(bool) { w.buffer = append(w.buffer, '\n') }

// printf adds text to the packet. The parameters are those of [fmt.Appendf].
func (w *plainWriter) printf(format string, values ...any) {
	w.buffer = fmt.Appendf(w.buffer, format, values...)
}

// maxOpenTags is the largest number of tags that a [tagWriter] can close.
const maxOpenTags = 64

// fontTagLetter is the letter for the tag that changes the font. The tag has a longer name in the text.
const fontTagLetter = 'f'

// tagWriter writes text with HTML tags that have one letter. The end of a tag also ends the tags that started after it.
type tagWriter struct {
	plainWriter
	script *ass.Script
	open   []byte // The letters of the open tags.
}

// push adds a tag to the open tags. The function ignores the tag if there are too many.
//
// Parameters:
//   - tag: the letter of the tag.
func (w *tagWriter) push(tag byte) {
	if len(w.open) < maxOpenTags {
		w.open = append(w.open, tag)
	}
}

// start writes a tag.
//
// Parameters:
//   - tag: the letter of the tag.
func (w *tagWriter) start(tag byte) {
	w.push(tag)
	w.buffer = append(w.buffer, '<', tag, '>')
}

// closeTag writes the end of the last tag with a letter. If there is no such tag, the function has no effect.
//
// Parameters:
//   - tag: the letter of the tag.
func (w *tagWriter) closeTag(tag byte) {
	if i := bytes.LastIndexByte(w.open, tag); i >= 0 {
		w.closeFrom(i)
	}
}

// closeFrom writes the ends of the open tags, with the last tag first.
//
// Parameters:
//   - first: the position of the first tag to close.
func (w *tagWriter) closeFrom(first int) {
	for _, tag := range slices.Backward(w.open[first:]) {
		name := string(tag)
		if tag == fontTagLetter {
			name = "font"
		}
		w.printf("</%s>", name)
	}
	w.open = w.open[:first]
}

// startStyle writes the tags for the properties that are on in a style.
//
// Parameters:
//   - s: the style.
func (w *tagWriter) startStyle(s *ass.Style) {
	for _, property := range []struct {
		tag   byte
		value int
	}{{'b', s.Bold}, {'i', s.Italic}, {'u', s.Underline}} {
		if property.value != 0 {
			w.start(property.tag)
		}
	}
}

// Switch implements [ass.Receiver].
func (w *tagWriter) Switch(property byte, state ass.State) {
	if state == ass.On {
		w.start(property)
	} else {
		w.closeTag(property)
	}
}

// End implements [ass.Receiver].
func (w *tagWriter) End() { w.closeFrom(0) }

// subRipWriter writes the markup of SubRip.
type subRipWriter struct {
	tagWriter
	aligned bool // The event has a code for its position. Only the first code has an effect.
}

// startEvent implements [writer].
func (w *subRipWriter) startEvent(script *ass.Script, style string) {
	w.aligned, w.script = false, script
	w.apply(style)
}

// apply writes the tags for the properties of a style that are different from those of the usual style.
//
// Parameters:
//   - name: the name of the style.
func (w *subRipWriter) apply(name string) {
	s := w.script.Style(name)
	if s == nil {
		return
	}
	color := s.Primary & 0xFFFFFF
	if s.Font != ass.DefaultFont || s.FontSize != ass.DefaultFontSize || color != ass.DefaultColor {
		w.Text("<font")
		if s.Font != ass.DefaultFont {
			w.printf(` face="%s"`, s.Font)
		}
		if s.FontSize != ass.DefaultFontSize {
			w.printf(` size="%d"`, s.FontSize)
		}
		if color != ass.DefaultColor {
			w.printf(` color="#%06x"`, swapColor(color))
		}
		w.Text(">")
		w.push(fontTagLetter)
	}
	w.startStyle(s)
	if s.Alignment != ass.DefaultAlignment {
		w.printf(`{\an%d}`, s.Alignment)
		w.aligned = true
	}
}

// swapColor exchanges the red part and the blue part of a color, and removes the transparency.
//
// Parameters:
//   - color: the color.
func swapColor(color uint32) uint32 { return color>>16&0xFF | color&0xFF00 | color&0xFF<<16 }

// font starts a tag for the font, or closes the last one.
//
// Parameters:
//   - isOfStyle: true to close the last tag.
//   - format, value: the parameter of the new tag.
func (w *subRipWriter) font(isOfStyle bool, format string, value any) {
	if isOfStyle {
		w.closeTag(fontTagLetter)
		return
	}
	w.push(fontTagLetter)
	w.printf("<font "+format+">", value)
}

// Color implements [ass.Receiver].
func (w *subRipWriter) Color(color uint32, number int) {
	if number <= 1 {
		w.font(color == ass.NoColor, `color="#%06x"`, swapColor(color))
	}
}

// Font implements [ass.Receiver].
func (w *subRipWriter) Font(name string) { w.font(name == "", `face="%s"`, name) }

// FontSize implements [ass.Receiver].
func (w *subRipWriter) FontSize(size int) { w.font(size < 0, `size="%d"`, size) }

// Alignment implements [ass.Receiver].
func (w *subRipWriter) Alignment(position int) {
	if !w.aligned && position >= 0 {
		w.printf(`{\an%d}`, position)
		w.aligned = true
	}
}

// Reset implements [ass.Receiver].
func (w *subRipWriter) Reset(style string) {
	w.closeFrom(0)
	w.apply(style)
}
