// Text formats with one field in each line, and formats with one section in each line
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

// Ported to Go from fftools/textformat/tf_default.c, tf_compact.c, tf_flat.c, tf_ini.c in FFmpeg 9.1.

package textformat

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// formatters contains the functions that make the formatters. The names are the names of the formats.
var formatters = map[string]func(*Writer, *avutil.Options) (formatter, error){
	"default": newPlain,
	"compact": newCompact("|", "c", false),
	"csv":     newCompact(",", "csv", true),
	"flat":    newFlat,
	"ini":     newINI,
	"json":    newJSON,
	"xml":     newXML,
}

// isAlphanumeric tells if a character is an ASCII letter or a digit.
//
// Parameters:
//   - c: the character.
func isAlphanumeric(c rune) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// plain writes each field on its own line. The start and the end of a section have lines too.
type plain struct {
	*Writer
	noKey, noWrappers bool
}

// newPlain makes the formatter default.
//
// Parameters:
//   - w: the writer.
//   - o: the options.
func newPlain(w *Writer, o *avutil.Options) (formatter, error) {
	return &plain{w, flag(o, "nokey", "nk", false), flag(o, "noprint_wrappers", "nw", false)}, nil
}

// features implements [formatter].
func (*plain) features() features { return features{optional: true} }

// nested tells if the present section is a part of a section with fields.
func (f *plain) nested() bool {
	parent := f.parent()
	return parent != nil && !parent.isGroup()
}

// header implements [formatter].
func (f *plain) header(string) {
	s := f.section()
	if f.nested() {
		s.prefix = f.parent().prefix + strings.ToUpper(s.elementName()) + ":"
	}
	f.mark("[")
}

// footer implements [formatter].
func (f *plain) footer() { f.mark("[/") }

// mark writes the line for the start or the end of a section.
//
// Parameters:
//   - start: the first characters of the line.
func (f *plain) mark(start string) {
	if s := f.section(); !f.noWrappers && !f.nested() && !s.isGroup() {
		f.write(start, strings.ToUpper(s.Name), "]\n")
	}
}

// field implements [formatter].
func (f *plain) field(key, value string, _ bool) {
	if !f.noKey {
		f.write(f.section().prefix, key, "=")
	}
	f.write(value, "\n")
}

// compact writes each section on one line. The sections that are not in an array continue the line of their parent.
type compact struct {
	*Writer
	separator           string
	noKey, printSection bool
	escape              func(string) string
	rows                []*row // The row that contains the fields of each level, or nil.
}

// row is a line that is not complete.
type row struct {
	line   strings.Builder
	fields int
	nested strings.Builder // The lines of the sections in this section.
}

// newCompact returns the function that makes the formatter compact or csv.
//
// Parameters:
//   - separator, escape, noKey: the default values of the options.
func newCompact(separator, escape string, noKey bool) func(*Writer, *avutil.Options) (formatter, error) {
	return func(w *Writer, o *avutil.Options) (formatter, error) {
		f := &compact{Writer: w, separator: o.String("s", o.String("item_sep", separator))}
		f.noKey, f.printSection = flag(o, "nokey", "nk", noKey), flag(o, "print_section", "p", true)
		if err := oneCharacter(f.separator); err != nil {
			return nil, err
		}
		switch mode := o.String("e", o.String("escape", escape)); mode {
		case "none":
			f.escape = func(s string) string { return s }
		case "c":
			f.escape = strings.NewReplacer("\b", `\b`, "\f", `\f`, "\n", `\n`, "\r", `\r`, `\`, `\\`, f.separator, `\`+f.separator).Replace
		case "csv":
			f.escape = f.quote
		default:
			return nil, fmt.Errorf("Unknown escape mode '%s'", mode)
		}
		return f, nil
	}
}

// quote puts a text between quotes if it has special characters. Refer to RFC 4180.
//
// Parameters:
//   - s: the text.
func (f *compact) quote(s string) string {
	if !strings.ContainsAny(s, "\"\n\r"+f.separator) {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// features implements [formatter].
func (*compact) features() features { return features{optional: true} }

// header implements [formatter].
func (f *compact) header(kind string) {
	s, parent := f.section(), f.parent()
	var line *row
	if parent != nil {
		line = f.rows[len(f.rows)-1]
	}
	switch {
	case parent != nil && (s.Flags&HasType != 0 || s.Flags&Array == 0 && !parent.isGroup()):
		s.prefix = parent.prefix + s.elementName()
		if s.Flags&HasType != 0 {
			s.prefix += "/" + strings.Map(func(c rune) rune {
				if isAlphanumeric(c) {
					return c
				}
				return '_'
			}, strings.ToLower(kind))
		}
		s.prefix += ":"
	case !s.isGroup():
		line = &row{}
		if f.printSection {
			line.line.WriteString(s.Name)
		}
	}
	f.rows = append(f.rows, line)
}

// footer implements [formatter].
func (f *compact) footer() {
	last := len(f.rows) - 1
	line := f.rows[last]
	f.rows = f.rows[:last]
	if line == nil || last > 0 && f.rows[last-1] == line {
		return
	}
	text := line.line.String() + "\n" + line.nested.String()
	if last > 0 && f.rows[last-1] != nil {
		f.rows[last-1].nested.WriteString(text)
	} else {
		f.write(text)
	}
}

// field implements [formatter].
func (f *compact) field(key, value string, number bool) {
	if !number {
		value = f.escape(value)
	}
	if !f.noKey {
		value = f.section().prefix + key + "=" + value
	}
	line := f.rows[len(f.rows)-1]
	if line == nil {
		f.write(value)
		return
	}
	if line.fields > 0 || f.printSection {
		line.line.WriteString(f.separator)
	}
	line.fields++
	line.line.WriteString(value)
}

// path is the part that the formats with the full path of each section have in common.
type path struct {
	*Writer
	hierarchical bool // The path contains also the sections that have no fields.
}

// newPath reads the options.
//
// Parameters:
//   - w: the writer.
//   - o: the options.
func newPath(w *Writer, o *avutil.Options) path { return path{w, flag(o, "hierarchical", "h", true)} }

// features implements [formatter].
func (path) features() features { return features{optional: true, mixed: true} }

// footer implements [formatter].
func (path) footer() {}

// parts returns the names in the path that the present section adds.
func (f *path) parts() []string {
	s, parent := f.section(), f.parent()
	if !f.hierarchical && s.isGroup() {
		return nil
	}
	if parent.Flags&Array != 0 {
		return []string{s.Name, fmt.Sprint(f.number())}
	}
	return []string{s.Name}
}

// flat writes the full path of each field, so that a shell can read the output.
type flat struct {
	path
	separator string
}

// newFlat makes the formatter flat.
//
// Parameters:
//   - w: the writer.
//   - o: the options.
func newFlat(w *Writer, o *avutil.Options) (formatter, error) {
	f := &flat{newPath(w, o), o.String("s", o.String("sep_char", "."))}
	return f, oneCharacter(f.separator)
}

// header implements [formatter].
func (f *flat) header(string) {
	if parent := f.parent(); parent != nil {
		s := f.section()
		s.prefix = parent.prefix
		for _, part := range f.parts() {
			s.prefix += part + f.separator
		}
	}
}

// flatEscapes changes the characters that have a special function in a shell.
var flatEscapes = strings.NewReplacer("\n", `\n`, "\r", `\r`, `\`, `\\`, `"`, `\"`, "`", "\\`", "$", `\$`)

// field implements [formatter].
func (f *flat) field(key, value string, number bool) {
	if !number {
		var name strings.Builder
		for _, c := range []byte(key) {
			if !isAlphanumeric(rune(c)) {
				c = '_'
			}
			name.WriteByte(c)
		}
		key, value = name.String(), `"`+flatEscapes.Replace(value)+`"`
	}
	f.write(f.section().prefix, key, "=", value, "\n")
}

// ini writes the format of configuration files.
type ini struct{ path }

// newINI makes the formatter ini.
//
// Parameters:
//   - w: the writer.
//   - o: the options.
func newINI(w *Writer, o *avutil.Options) (formatter, error) { return &ini{newPath(w, o)}, nil }

// header implements [formatter].
func (f *ini) header(string) {
	s, parent := f.section(), f.parent()
	if parent == nil {
		f.write("# ffprobe output\n\n")
		return
	}
	if parent.items > 0 {
		f.write("\n")
	}
	s.prefix = parent.prefix
	for _, part := range f.parts() {
		if s.prefix != "" {
			s.prefix += "."
		}
		s.prefix += part
	}
	if !s.isGroup() {
		f.write("[", s.prefix, "]\n")
	}
}

// field implements [formatter].
func (f *ini) field(key, value string, number bool) {
	if !number {
		key, value = escapeINI(key), escapeINI(value)
	}
	f.write(key, "=", value, "\n")
}

// escapeINI changes the characters that have a special function.
//
// Parameters:
//   - s: the text.
func escapeINI(s string) string {
	var out strings.Builder
	for _, c := range []byte(s) {
		if i := strings.IndexByte("\b\f\n\r\t", c); i >= 0 {
			out.WriteString(`\` + "bfnrt"[i:i+1])
			continue
		}
		if c < 32 {
			fmt.Fprintf(&out, `\x00%02x`, c)
			continue
		}
		if strings.IndexByte(`\#=:`, c) >= 0 {
			out.WriteByte('\\')
		}
		out.WriteByte(c)
	}
	return out.String()
}
