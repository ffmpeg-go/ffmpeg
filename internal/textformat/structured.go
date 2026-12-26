// The text formats JSON and XML
// Copyright (c) The FFmpeg developers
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

// Ported to Go from fftools/textformat/tf_json.c, tf_xml.c in FFmpeg 9.1.

package textformat

import (
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// indentation is the part that the formats with indented lines have in common.
type indentation struct{ depth int }

// indent returns the spaces at the start of a line. As in FFmpeg, there is always one space or more.
func (i *indentation) indent() string { return strings.Repeat(" ", max(4*i.depth, 1)) }

// json writes one JSON object.
type json struct {
	*Writer
	indentation
	compact bool // Each section with fields has only one line.
}

// newJSON makes the formatter json.
//
// Parameters:
//   - w: the writer.
//   - o: the options.
func newJSON(w *Writer, o *avutil.Options) (formatter, error) {
	return &json{Writer: w, compact: flag(o, "compact", "c", false)}, nil
}

// features implements [formatter].
func (*json) features() features { return features{mixed: true} }

// lineEnd returns the text between a brace and a field.
func (f *json) lineEnd() string {
	if f.compact {
		return " "
	}
	return "\n"
}

// fieldIndent returns the spaces before a field.
func (f *json) fieldIndent() string {
	if f.compact {
		return ""
	}
	return f.indent()
}

// header implements [formatter].
func (f *json) header(string) {
	s, parent := f.section(), f.parent()
	if parent != nil && parent.items > 0 {
		f.write(",\n")
	}
	if s.Flags&Wrapper != 0 {
		f.write("{\n")
		f.depth++
		return
	}
	f.write(f.indent())
	f.depth++
	switch {
	case s.Flags&Array != 0:
		f.write(quoteJSON(s.Name), ": [\n")
	case parent != nil && parent.Flags&Array == 0:
		f.write(quoteJSON(s.Name), ": {", f.lineEnd())
	default:
		f.write("{", f.lineEnd())
		if parent != nil && parent.Flags&NumberingByType != 0 {
			f.write(f.fieldIndent(), `"type": "`, s.Name, `"`)
			s.items++
		}
	}
}

// footer implements [formatter].
func (f *json) footer() {
	f.depth--
	switch {
	case f.parent() == nil:
		f.write("\n}\n")
	case f.section().Flags&Array != 0:
		f.write("\n", f.indent(), "]")
	default:
		f.write(f.lineEnd(), f.fieldIndent(), "}")
	}
}

// field implements [formatter].
func (f *json) field(key, value string, number bool) {
	if !number {
		value = quoteJSON(value)
	}
	if f.section().items > 0 {
		f.write(",", f.lineEnd())
	}
	f.write(f.fieldIndent(), quoteJSON(key), ": ", value)
}

// quoteJSON makes a JSON text.
//
// Parameters:
//   - s: the text.
func quoteJSON(s string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, c := range []byte(s) {
		if i := strings.IndexByte("\"\\\b\f\n\r\t", c); i >= 0 {
			out.WriteByte('\\')
			out.WriteByte(`"\bfnrt`[i])
		} else if c < 32 {
			fmt.Fprintf(&out, `\u00%02x`, c)
		} else {
			out.WriteByte(c)
		}
	}
	out.WriteByte('"')
	return out.String()
}

// xml writes an XML document. The fields of a section are its attributes if their names are constant.
type xml struct {
	*Writer
	indentation
	qualified bool // Write the names with their namespace.
	inTag     bool // The start tag of the present section is not complete.
}

// newXML makes the formatter xml.
//
// Parameters:
//   - w: the writer.
//   - o: the options.
func newXML(w *Writer, o *avutil.Options) (formatter, error) {
	f := &xml{Writer: w, qualified: flag(o, "fully_qualified", "q", false)}
	if flag(o, "xsd_strict", "x", false) {
		f.qualified = true
		if w.Unit || w.Prefix {
			return nil, errors.New("XSD-compliant output selected, but the options -unit and -prefix are not compliant")
		}
	}
	return f, nil
}

// features implements [formatter].
func (*xml) features() features { return features{mixed: true, xml: true} }

// root returns the name of the first element.
func (f *xml) root() string {
	if f.qualified {
		return "ffprobe:ffprobe"
	}
	return "ffprobe"
}

// header implements [formatter].
func (f *xml) header(kind string) {
	s, parent := f.section(), f.parent()
	if parent == nil {
		f.write("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<", f.root())
		if f.qualified {
			f.write(` xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"`,
				` xmlns:ffprobe="http://www.ffmpeg.org/schema/ffprobe"`,
				` xsi:schemaLocation="http://www.ffmpeg.org/schema/ffprobe ffprobe.xsd"`)
		}
		f.write(">\n")
		return
	}
	if f.inTag {
		f.inTag = false
		f.write(">\n")
	}
	if parent.Flags&Wrapper != 0 && parent.items > 0 {
		f.write("\n")
	}
	f.depth++
	f.write(f.indent(), "<", s.Name)
	if s.Flags&(Array|VariableFields) == 0 {
		f.write(" ")
		f.inTag = true
		return
	}
	if s.Flags&HasType != 0 {
		f.write(` type="`, xmlEscapes.Replace(kind), `"`)
	}
	f.write(">\n")
}

// footer implements [formatter].
func (f *xml) footer() {
	switch {
	case f.parent() == nil:
		f.write("</", f.root(), ">\n")
		return
	case f.inTag:
		f.inTag = false
		f.write("/>\n")
	default:
		f.write(f.indent(), "</", f.section().Name, ">\n")
	}
	f.depth--
}

// xmlEscapes changes the characters that have a special function in XML.
var xmlEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// field implements [formatter].
func (f *xml) field(key, value string, _ bool) {
	s := f.section()
	value = xmlEscapes.Replace(value)
	if s.Flags&VariableFields != 0 {
		f.depth++
		f.write(f.indent(), "<", s.Element, ` key="`, xmlEscapes.Replace(key), `" value="`, value, "\"/>\n")
		f.depth--
		return
	}
	if s.items > 0 {
		f.write(" ")
	}
	f.write(key, `="`, value, `"`)
}
