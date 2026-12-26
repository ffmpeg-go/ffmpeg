// Text output with sections and fields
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

// Ported to Go from fftools/textformat/avtextformat.c in FFmpeg 9.1.

// Package textformat writes structured information as text, for example as JSON or XML. The information has sections,
// and each section contains fields and other sections. The command ffprobe uses it.
package textformat

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/hash"
)

// Flags gives the properties of a section.
type Flags int

const (
	Wrapper         Flags = 1 << iota // The section contains only other sections.
	Array                             // The section contains elements of the same type.
	VariableFields                    // The names of the fields are not constant. The section must have an element name.
	HasType                           // The section has a type, which is different for each element.
	NumberingByType                   // Each type of section in this array has its own numbers.
)

// Section describes a type of section.
type Section struct {
	Name     string
	Unique   string // The name that no other section has.
	Element  string // The name of one element, or empty if this is the same as Name.
	Flags    Flags
	Children []string // The unique names of the sections that this section can contain.
}

// elementName returns the name of one element.
func (s *Section) elementName() string {
	if s.Element != "" {
		return s.Element
	}
	return s.Name
}

// isGroup tells if the section has no fields of its own.
func (s *Section) isGroup() bool { return s.Flags&(Wrapper|Array) != 0 }

// Optional tells when to write the fields that have no value.
type Optional int

const (
	OptionalAuto  Optional = iota // Only if the format is for persons, not for programs.
	OptionalNever                 // As in FFmpeg, this removes all fields.
	OptionalAlways
)

// Options controls the values. The zero value writes them without units.
type Options struct {
	Optional     Optional
	Unit         bool // Write the unit of a value.
	Prefix       bool // Use the prefixes K, M, G, T and P.
	BinaryPrefix bool // Use the prefixes Ki, Mi, Gi, Ti and Pi for bytes.
	Sexagesimal  bool // Write times as hours, minutes and seconds.
	Base64       bool // Write data as base64 text, and not as hexadecimal numbers.
	Hash         *hash.Hash

	// Selected tells if a field must be in the output. If it is nil, all fields are.
	Selected func(section *Section, key string) bool
}

// formatter writes one text format. Its functions get the section from the writer.
type formatter interface {
	// features returns the properties of the format.
	features() features

	// header writes the start of a section. The type is empty if the section has none.
	header(kind string)

	// footer writes the end of a section.
	footer()

	// field writes a field. The value is a number if number is true.
	field(key, value string, number bool)
}

// features gives the properties of a format.
type features struct {
	optional bool // The format can show fields without a value.
	mixed    bool // An array can have elements of different types.
	xml      bool // The text must not have control characters.
}

// level is a section that is not complete.
type level struct {
	*Section
	items       int              // The number of complete fields and sections.
	itemsByType map[*Section]int // The number of complete sections of each type.
	prefix      string           // The text before the names of the fields. The formatter sets it.
}

// Writer writes sections and fields. It keeps the first error of the output.
type Writer struct {
	Options
	out         io.Writer
	sections    map[string]*Section // The keys are the unique names.
	formatter   formatter
	features    features
	levels      []level
	validation  validation
	replacement string
	err         error
}

// validation tells what to do with text that is not correct UTF-8.
type validation int

const (
	validationReplace validation = iota
	validationFail
	validationIgnore
)

// New makes a writer.
//
// Parameters:
//   - out: the output.
//   - format: the name of the format with its options, such as "json" or "csv=nk=0:p=0".
//   - sections: all types of sections.
//   - options: refer to [Options].
func New(out io.Writer, format string, sections []Section, options Options) (*Writer, error) {
	name, arguments, _ := strings.Cut(format, "=")
	newFormatter, found := formatters[name]
	if !found {
		return nil, fmt.Errorf("Unknown output format with name '%s'", name)
	}
	values, err := parseArguments(arguments)
	if err != nil {
		return nil, err
	}
	o := avutil.NewOptions(values)
	w := &Writer{Options: options, out: out, sections: map[string]*Section{}}
	for i := range sections {
		w.sections[sections[i].Unique] = &sections[i]
	}
	modes := map[string]validation{"fail": validationFail, "replace": validationReplace, "ignore": validationIgnore}
	w.validation = avutil.Choice(o, "sv", avutil.Choice(o, "string_validation", validationReplace, modes), modes)
	w.replacement = o.String("svr", o.String("string_validation_replacement", "\uFFFD"))
	if w.formatter, err = newFormatter(w, o); err == nil {
		err = o.Err()
	}
	if err != nil {
		return nil, err
	}
	w.features = w.formatter.features()
	return w, nil
}

// parseArguments reads options of the form "name=value:name=value".
//
// Parameters:
//   - text: the text.
func parseArguments(text string) (map[string]string, error) {
	values := map[string]string{}
	for rest := text; rest != ""; rest = strings.TrimPrefix(rest, ":") {
		var name, value string
		if name, rest = avutil.NextToken(rest, "="); name == "" || !strings.HasPrefix(rest, "=") {
			return nil, fmt.Errorf("Failed to parse option string '%s' provided to textformat context", text)
		}
		value, rest = avutil.NextToken(rest[1:], ":")
		values[name] = value
	}
	return values, nil
}

// flag reads an option of a formatter that has a long and a short name.
//
// Parameters:
//   - o: the options.
//   - name, short: the names.
//   - value: the default value.
func flag(o *avutil.Options, name, short string, value bool) bool {
	return o.Bool(short, o.Bool(name, value))
}

// MixedArrays tells if an array can have elements of different types.
func (w *Writer) MixedArrays() bool { return w.features.mixed }

// Err returns the first error of the output.
func (w *Writer) Err() error { return w.err }

// write sends text to the output.
//
// Parameters:
//   - parts: the text.
func (w *Writer) write(parts ...string) {
	for _, s := range parts {
		if w.err != nil {
			return
		}
		_, w.err = io.WriteString(w.out, s)
	}
}

// section returns the present section.
func (w *Writer) section() *level { return &w.levels[len(w.levels)-1] }

// parent returns the section that contains the present section, or nil.
func (w *Writer) parent() *level {
	if len(w.levels) < 2 {
		return nil
	}
	return &w.levels[len(w.levels)-2]
}

// number returns the number of the present section in its parent, which is an array.
func (w *Writer) number() int {
	parent := w.parent()
	if parent.Flags&NumberingByType != 0 {
		return parent.itemsByType[w.section().Section]
	}
	return parent.items
}

// Begin starts a section.
//
// Parameters:
//   - name: the unique name of the section.
func (w *Writer) Begin(name string) { w.BeginType(name, "") }

// BeginType starts a section that has a type.
//
// Parameters:
//   - name: the unique name of the section.
//   - kind: the type.
func (w *Writer) BeginType(name, kind string) {
	w.levels = append(w.levels, level{Section: w.sections[name], itemsByType: map[*Section]int{}})
	w.formatter.header(kind)
}

// End completes the present section.
func (w *Writer) End() {
	if parent := w.parent(); parent != nil {
		parent.items++
		parent.itemsByType[w.section().Section]++
	}
	w.formatter.footer()
	w.levels = w.levels[:len(w.levels)-1]
}

// selected tells if the output must have a field.
//
// Parameters:
//   - key: the name of the field.
//   - optional: true if the field has no value.
func (w *Writer) selected(key string, optional bool) bool {
	if w.Optional == OptionalNever || w.Optional == OptionalAuto && optional && !w.features.optional {
		return false
	}
	return w.Selected == nil || w.Selected(w.section().Section, key)
}

// field writes a field if the user selected it.
//
// Parameters:
//   - key, value: the field.
//   - number: true if the value is a number.
//   - optional: true if the field has no value. The text then shows this.
func (w *Writer) field(key, value string, number, optional bool) {
	if w.selected(key, optional) {
		w.formatter.field(key, value, number)
		w.section().items++
	}
}

// Integer writes a number.
//
// Parameters:
//   - key: the name of the field.
//   - value: the number.
func (w *Writer) Integer(key string, value int64) {
	w.field(key, strconv.FormatInt(value, 10), true, false)
}

// OptionalInteger writes a number that shows that the value is not known.
//
// Parameters:
//   - key: the name of the field.
//   - value: the number.
func (w *Writer) OptionalInteger(key string, value int64) {
	w.field(key, strconv.FormatInt(value, 10), true, true)
}

// Bool writes 1 for true and 0 for false.
//
// Parameters:
//   - key: the name of the field.
//   - value: the value.
func (w *Writer) Bool(key string, value bool) {
	number := int64(0)
	if value {
		number = 1
	}
	w.Integer(key, number)
}

// String writes a text.
//
// Parameters:
//   - key: the name of the field.
//   - value: the text.
func (w *Writer) String(key, value string) { w.field(key, value, false, false) }

// Missing writes a text that shows that the value is not known.
//
// Parameters:
//   - key: the name of the field.
//   - value: the text, such as "N/A".
func (w *Writer) Missing(key, value string) { w.field(key, value, false, true) }

// StringOr writes a text, or shows that the value is not known.
//
// Parameters:
//   - key: the name of the field.
//   - value: the text.
//   - known: false if the value is not known.
//   - missing: the text if the value is not known.
func (w *Writer) StringOr(key, value string, known bool, missing string) {
	if known {
		w.String(key, value)
	} else {
		w.Missing(key, missing)
	}
}

// Text writes a field whose name and value come from a file. It examines the characters.
//
// Parameters:
//   - key, value: the field.
func (w *Writer) Text(key, value string) error {
	if !w.selected(key, false) {
		return nil
	}
	for _, s := range []*string{&key, &value} {
		var err error
		if *s, err = w.validate(*s); err != nil {
			return fmt.Errorf("Invalid key=value string combination %s=%s in section %s: %w", key, value, w.section().Name, err)
		}
	}
	w.formatter.field(key, value, false)
	w.section().items++
	return nil
}

// validate finds text that is not correct UTF-8.
//
// Parameters:
//   - text: the text.
func (w *Writer) validate(text string) (string, error) {
	text, _, _ = strings.Cut(text, "\x00") // The text of FFmpeg ends at the first zero.
	var out strings.Builder
	for rest := text; rest != ""; {
		size, valid := nextCharacter(rest, w.features.xml)
		switch {
		case valid || w.validation == validationIgnore:
			out.WriteString(rest[:size])
		case w.validation == validationFail:
			return "", fmt.Errorf("Invalid UTF-8 sequence found in string '%s'", text)
		default:
			out.WriteString(w.replacement)
		}
		rest = rest[size:]
	}
	return out.String(), nil
}

// nextCharacter returns the size of the first character of a text. The size of incorrect characters is the same as in
// FFmpeg, so that the output has the same number of replacements.
//
// Parameters:
//   - text: the text, which must not be empty.
//   - xml: true if control characters are not valid.
func nextCharacter(text string, xml bool) (size int, valid bool) {
	first := text[0]
	if first&0xC0 == 0x80 || first >= 0xFE {
		return 1, false
	}
	tail := 0
	for bit := byte(0x40); first&0x80 != 0 && first&bit != 0; bit >>= 1 {
		tail++
	}
	code := uint64(first)
	if tail > 0 {
		code &= 0x3F >> tail
	}
	for i := 1; i <= tail; i++ {
		if i >= len(text) || text[i]&0xC0 != 0x80 {
			return 1, false
		}
		code = code<<6 | uint64(text[i]&0x3F)
	}
	smallest := [...]uint64{0, 0x80, 0x800, 0x10000, 0x200000, 0x4000000}[tail]
	control := code < 0x20 && code != '\t' && code != '\n' && code != '\r'
	surrogate := code >= 0xD800 && code <= 0xDFFF
	valid = code >= smallest && code <= 0x10FFFF && !surrogate && code != 0xFFFE && code != 0xFFFF && !(xml && control)
	return tail + 1, valid
}

// Rational writes two numbers.
//
// Parameters:
//   - key: the name of the field.
//   - value: the numbers.
//   - separator: the text between the numbers.
func (w *Writer) Rational(key string, value avutil.Rational, separator string) {
	w.String(key, fmt.Sprintf("%d%s%d", value.Num, separator, value.Den))
}

// Timestamp writes a time in the unit of a stream.
//
// Parameters:
//   - key: the name of the field.
//   - ts: the time. It can be avutil.NoTimestamp.
func (w *Writer) Timestamp(key string, ts int64) {
	if ts == avutil.NoTimestamp {
		w.Missing(key, "N/A")
	} else {
		w.Integer(key, ts)
	}
}

// Time writes a time in seconds.
//
// Parameters:
//   - key: the name of the field.
//   - ts: the time. It can be avutil.NoTimestamp.
//   - base: the unit of the time.
func (w *Writer) Time(key string, ts int64, base avutil.Rational) {
	if ts == avutil.NoTimestamp {
		w.Missing(key, "N/A")
		return
	}
	seconds := float64(base.Float() * float64(ts))
	if w.Sexagesimal {
		minutes := int(seconds) / 60
		w.String(key, fmt.Sprintf("%d:%02d:%09.6f", minutes/60, minutes%60, seconds-float64(minutes*60)))
	} else {
		w.String(key, w.quantity(seconds, false, false, "s"))
	}
}

// Duration writes the time between two events, in the unit of a stream and in seconds. Zero shows that it is not known.
//
// Parameters:
//   - key, timeKey: the names of the two fields.
//   - duration: the time.
//   - base: the unit of the time.
func (w *Writer) Duration(key, timeKey string, duration int64, base avutil.Rational) {
	if duration == 0 {
		duration = avutil.NoTimestamp
	}
	w.Timestamp(key, duration)
	w.Time(timeKey, duration, base)
}

// Quantity writes a number with a unit.
//
// Parameters:
//   - key: the name of the field.
//   - value: the number.
//   - unit: the unit.
func (w *Writer) Quantity(key string, value int64, unit string) {
	w.String(key, w.quantity(float64(value), true, unit == Byte, unit))
}

// Decibel writes a factor in decibels.
//
// Parameters:
//   - key: the name of the field.
//   - factor: the factor.
func (w *Writer) Decibel(key string, factor float64) {
	value := 20 * math.Log10(factor)
	text := strconv.FormatFloat(value, 'f', 1, 64)
	if math.IsInf(value, 0) {
		text = strings.TrimPrefix(strings.ToLower(text), "+")
	}
	w.String(key, text)
}

// Byte is the unit of a quantity of data.
const Byte = "byte"

// prefixes contains the prefixes for the powers of 1000. The binary prefixes have one more letter.
var prefixes = [...]string{"", "K", "M", "G", "T", "P"}

// quantity makes the text for a number with a unit.
//
// Parameters:
//   - value: the number.
//   - integer: true if the number is an integer.
//   - bytes: true if the unit is the byte.
//   - unit: the unit.
func (w *Writer) quantity(value float64, integer, bytes bool, unit string) string {
	prefix := ""
	if w.Prefix && value > 1 {
		if bytes && w.BinaryPrefix {
			index := min(max(int(math.Log2(value)/10), 0), len(prefixes)-1)
			value /= math.Ldexp(1, 10*index)
			if prefix = prefixes[index]; prefix != "" {
				prefix += "i"
			}
		} else {
			index := min(max(int(math.Log10(value)/3), 0), len(prefixes)-1)
			value /= math.Pow10(3 * index)
			prefix = prefixes[index]
		}
	}
	text := strconv.FormatFloat(value, 'f', 6, 64)
	if integer && value == math.Trunc(value) {
		text = strconv.FormatInt(int64(value), 10)
	}
	if !w.Unit {
		unit = ""
	}
	if prefix+unit != "" {
		text += " " + prefix + unit
	}
	return text
}

// Data writes bytes in lines with their hexadecimal values or as base64 text.
//
// Parameters:
//   - key: the name of the field.
//   - data: the bytes.
func (w *Writer) Data(key string, data []byte) {
	var out strings.Builder
	out.WriteString("\n")
	size := 16
	if w.Base64 {
		size = 60
	}
	for offset := 0; offset < len(data); offset += size {
		line := data[offset:min(offset+size, len(data))]
		if w.Base64 {
			out.WriteString(base64.StdEncoding.EncodeToString(line) + "\n")
			continue
		}
		var values strings.Builder
		text := make([]byte, len(line))
		for i, b := range line {
			fmt.Fprintf(&values, "%02x", b)
			if i&1 != 0 {
				values.WriteByte(' ')
			}
			if text[i] = '.'; b >= 32 && b < 127 {
				text[i] = b
			}
		}
		fmt.Fprintf(&out, "%08x: %-41s%s\n", offset, values.String(), text)
	}
	w.String(key, out.String())
}

// DataHash writes the hash value of some bytes. It does nothing if the options have no hash function.
//
// Parameters:
//   - key: the name of the field.
//   - data: the bytes.
func (w *Writer) DataHash(key string, data []byte) {
	if w.Hash != nil {
		w.String(key, w.Hash.Name+":"+w.Hash.Of(data))
	}
}

// oneCharacter returns an error if a text does not have exactly one character.
//
// Parameters:
//   - separator: the text.
func oneCharacter(separator string) error {
	if len(separator) != 1 {
		return errors.New("Item separator '" + separator + "' specified, but must contain a single character")
	}
	return nil
}
