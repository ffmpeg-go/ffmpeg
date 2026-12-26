// TTML subtitle encoder
// Copyright (c) 2020 24i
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

// Ported to Go from libavcodec/ttmlenc.c in FFmpeg 9.1.

package textsub

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	registerEncoder("ttml", "TTML subtitle", "ttml", newTTMLWriter)
}

const (
	// ttmlSignature is the start of the header of a stream. It shows that the packets are paragraphs and not documents.
	ttmlSignature = "lavc-ttmlenc"
	// ttmlSpaces contains the namespaces of a document.
	ttmlSpaces = `  xmlns="http://www.w3.org/ns/ttml"
  xmlns:ttm="http://www.w3.org/ns/ttml#metadata"
  xmlns:tts="http://www.w3.org/ns/ttml#styling"
  xmlns:ttp="http://www.w3.org/ns/ttml#parameter"
`
	// ttmlRegion is the description of an area of the screen.
	ttmlRegion = `      <region xml:id="%s"
        tts:origin="%d%% %d%%"
        tts:extent="%d%% %d%%"
        tts:displayAlign="%s"
        tts:textAlign="%s"
        tts:fontSize="%dc"
        tts:fontFamily="%s"
        tts:overflow="visible" />
`
)

var (
	xmlText  = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	xmlValue = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
)

// ttmlWriter writes the paragraphs of a TTML document. Each style of the script becomes a region.
type ttmlWriter struct{ plainWriter }

// newTTMLWriter implements [newWriter]. The header has two texts that end with a zero byte: the attributes of the document, and
// the regions.
func newTTMLWriter(stream *avcodec.Parameters, script *ass.Script, _ *avutil.Options) (writer, error) {
	if script.Width <= 0 || script.Height <= 0 {
		return nil, fmt.Errorf("the size of the screen %dx%d is not correct: %w", script.Width, script.Height, avutil.ErrInvalidData)
	}
	header := fmt.Appendf([]byte(ttmlSignature+ttmlSpaces), "  ttp:cellResolution=\"%d %d\"\n\x00", script.Width, script.Height)
	header = append(header, "  <head>\n    <layout>\n"...)
	for i := range script.Styles {
		region, err := ttmlRegionOf(script, &script.Styles[i])
		if err != nil {
			return nil, err
		}
		header = append(header, region...)
	}
	stream.Extradata = append(header, "    </layout>\n  </head>\n\x00"...)
	return &ttmlWriter{}, nil
}

// ttmlRegionOf returns the region for a style.
//
// Parameters:
//   - script: the script. It has the size of the screen.
//   - s: the style.
func ttmlRegionOf(script *ass.Script, s *ass.Style) (string, error) {
	if s.FontSize < 0 || min(s.MarginL, s.MarginR, s.MarginV) < 0 || s.Alignment < 1 || s.Alignment > 9 {
		return "", fmt.Errorf("the style %q has values that TTML does not have: %w", s.Name, avutil.ErrInvalidData)
	}
	// percent converts a part of the screen to percent.
	percent := func(part, whole int) int64 {
		return avutil.Rescale(int64(part), 100, int64(whole), avutil.RoundNearest)
	}
	row, column := (s.Alignment-1)/3, (s.Alignment-1)%3
	top, bottom := 0, script.Height
	switch row {
	case 0:
		bottom -= s.MarginV
	case 2:
		top = s.MarginV
	}
	// The unit of the size of the font is a cell. The document has one cell for each pixel of the script.
	return fmt.Sprintf(ttmlRegion, xmlValue.Replace(s.Name),
		percent(s.MarginL, script.Width), percent(top, script.Height),
		percent(script.Width-s.MarginR, script.Width), percent(bottom, script.Height),
		[...]string{"after", "center", "before"}[row], [...]string{"left", "center", "right"}[column],
		s.FontSize, xmlValue.Replace(s.Font)), nil
}

// startEvent implements [writer].
func (w *ttmlWriter) startEvent(_ *ass.Script, style string) {
	w.printf(`<span region="%s">`, xmlValue.Replace(style))
}

// Text implements [ass.Receiver].
func (w *ttmlWriter) Text(text string) { w.plainWriter.Text(xmlText.Replace(text)) }

// NewLine implements [ass.Receiver].
func (w *ttmlWriter) NewLine(bool) { w.plainWriter.Text("<br/>") }

// endEvent implements [writer].
func (w *ttmlWriter) endEvent() { w.plainWriter.Text("</span>") }
