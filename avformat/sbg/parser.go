// The parser for SBaGen scripts
// Copyright (c) 2011 Nicolas George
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

// Ported to Go from libavformat/sbgdec.c in FFmpeg 9.1.

package sbg

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	second       = 1_000_000 // All times of a script are in microseconds.
	mostChannels = 16        // The largest number of sounds in a tone set.
)

var (
	errSyntax      = fmt.Errorf("syntax error: %w", avutil.ErrInvalidData)
	errTooLarge    = fmt.Errorf("a time is too large: %w", avutil.ErrInvalidData)
	errUnsupported = errors.New("this part of the format is not supported")
)

// soundKind is the type of a sound.
type soundKind int

const (
	silent soundKind = iota
	sine
	noise
	bell
	mix
	spin
)

// sound is an element of a tone set. The numbers have 16 bits after the binary point.
type sound struct {
	kind    soundKind
	carrier int32 // The frequency.
	beat    int32 // The difference between the frequencies of the two channels.
	volume  int32

	// These are the numbers of the last intervals of the channels, or -1. The next interval continues their phase.
	left, right int
}

// These are the values for the start and the end of a period. A transition uses the bits that both sides have.
const (
	fadeSilence = 0
	fadeSame    = 1
	fadeAdapt   = 3
)

// fade tells how the sound changes at the start and at the end of a period. The field slide is fadeAdapt if the sound changes
// during the full period, and zero if not.
type fade struct{ in, out, slide int }

// timeKind tells how a script gives a time.
type timeKind byte

const (
	relative timeKind = iota // After the previous absolute time.
	fromNow                  // After the start of the program.
	absolute                 // The time of the day.
)

// entry is a line that starts a tone set or a block at a time.
type entry struct {
	kind   timeKind
	time   int64
	name   string // The name of the definition.
	fade   fade
	locked bool // The definition is in use. A second use is a loop.
}

// definition is a tone set or a block.
type definition struct {
	isBlock      bool
	start, count int // The elements in the list of the sounds or in the list of the block entries.
}

// script contains the lines of a file.
type script struct {
	definitions  map[string]definition
	sounds       []sound
	entries      []entry
	blockEntries []entry

	start        int64 // Or avutil.NoTimestamp.
	fadeTime     int64
	duration     int64 // Zero if there is no limit.
	rate         int
	startAtFirst bool
	endAtLast    bool
	hasMix       bool // The script needs an audio file.
}

// parser reads a script. Its methods for the parts of a line return false if the text is a different part.
type parser struct {
	text     string
	position int
	line     int
	kind     timeKind // The type of the last absolute time.
	time     int64    // The last absolute time.
	script   script
}

// parse reads a script.
//
// Parameters:
//   - text: the contents of the file.
func parse(text string) (*script, error) {
	p := &parser{text: text, line: 1}
	p.script = script{definitions: map[string]definition{}, start: avutil.NoTimestamp, rate: 44100, fadeTime: 60 * second}
	if err := p.parse(); err != nil {
		near, _, _ := strings.Cut(p.rest(), "\n")
		const most = 80
		return nil, fmt.Errorf("line %d near %q: %w", p.line, near[:min(len(near), most)], err)
	}
	return &p.script, nil
}

// parse reads the options and then all other lines.
func (p *parser) parse() error {
	p.skipSpace()
	for p.position < len(p.text) {
		found, err := p.options()
		if err != nil {
			return err
		}
		if !found && !p.endLine() {
			break
		}
	}
	for p.position < len(p.text) {
		found, err := p.definition()
		if !found && err == nil {
			found, err = p.entry(false)
		}
		if err != nil {
			return err
		}
		if !found && !p.endLine() {
			return errSyntax
		}
	}
	return nil
}

// rest returns the text after the present position.
func (p *parser) rest() string { return p.text[p.position:] }

// isSpace tells if a character is a space in a line.
//
// Parameters:
//   - c: the character.
func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' }

// isDigit tells if a character is a decimal digit.
//
// Parameters:
//   - c: the character.
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// skip goes to the first character that is not in a set. It returns the characters before it.
//
// Parameters:
//   - accept: tells if a character is in the set.
func (p *parser) skip(accept func(c byte) bool) string {
	start := p.position
	for p.position < len(p.text) && accept(p.text[p.position]) {
		p.position++
	}
	return p.text[start:p.position]
}

// skipSpace ignores spaces. It returns false if there are none.
func (p *parser) skipSpace() bool { return p.skip(isSpace) != "" }

// accept reads a fixed text.
//
// Parameters:
//   - text: the text.
func (p *parser) accept(text string) bool {
	found := strings.HasPrefix(p.rest(), text)
	if found {
		p.position += len(text)
	}
	return found
}

// endLine reads the end of a line, with a comment before it. The end of the file is also the end of a line.
func (p *parser) endLine() bool {
	if strings.HasPrefix(p.rest(), "#") {
		p.skip(func(c byte) bool { return c != '\n' })
	}
	if p.position == len(p.text) {
		return true
	}
	if !p.accept("\n") {
		return false
	}
	p.line++
	p.skipSpace()
	return true
}

// name reads the name of a definition. The result is empty if there is none.
func (p *parser) name() string {
	return p.skip(func(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' || isDigit(c) || c == '_' || c == '-' })
}

// number reads a decimal number.
func (p *parser) number() (value float64, found bool) {
	text := p.rest()
	if text == "" || isSpace(text[0]) || text[0] == '\n' {
		return 0, false
	}
	value, after := eval.ScanFloat(text)
	p.position += len(text) - len(after)
	return value, len(after) < len(text)
}

// clock reads a time of the day, such as 12:34 or 12:34:56.7.
//
// Parameters:
//   - text: the text.
//
// The second result is the number of bytes. It is zero if the text does not start with a time.
func clock(text string) (time int64, size int) {
	if text == "" || !isDigit(text[0]) {
		return 0, 0
	}
	hours, size := cscan.Integer(text, 10)
	if len(text) < size+2 || text[size] != ':' || !isDigit(text[size+1]) {
		return 0, 0
	}
	size++
	minutes, digits := cscan.Integer(text[size:], 10)
	size += digits
	// As in FFmpeg, the hours and the minutes have only 32 bits.
	time = (int64(int32(hours))*3600 + int64(int32(minutes))*60) * second
	if rest := text[size:]; rest != "" && rest[0] == ':' {
		number := strings.TrimLeft(rest[1:], " \t\n\v\f\r")
		seconds, after := eval.ScanFloat(number)
		if len(after) < len(number) {
			size = len(text) - len(after)
		}
		time = avutil.AddSaturated(time, limited(seconds*second))
	}
	return time, size
}

// limited converts a number to an integer. Very large values and values that are not numbers become one of the limits.
//
// Parameters:
//   - v: the number.
func limited(v float64) int64 {
	const most = 1 << 62
	switch {
	case v >= most:
		return most
	case v > -most:
		return int64(v)
	default:
		return -most
	}
}

// options reads a line with options.
func (p *parser) options() (found bool, err error) {
	if !strings.HasPrefix(p.rest(), "-") {
		return false, nil
	}
	isSequence := false // The script is only a tone set, or the name of a usual script.
	for p.accept("-") {
		if rest := p.rest(); rest == "" || rest[0] == '\n' {
			break
		}
		for _, letter := range []byte(p.word()) {
			if letter == 'i' || letter == 'p' {
				isSequence = true
			} else if err := p.option(letter); err != nil {
				return false, err
			}
		}
	}
	if isSequence {
		return false, fmt.Errorf("sequences: %w", errUnsupported)
	}
	if !p.endLine() {
		return false, errSyntax
	}
	return true, nil
}

// word reads the characters before the next space, and the spaces.
func (p *parser) word() string {
	word := p.skip(func(c byte) bool { return c != '\n' && !isSpace(c) })
	p.skipSpace()
	return word
}

// option reads the argument of an option, and keeps the value.
//
// Parameters:
//   - letter: the option.
func (p *parser) option(letter byte) error {
	s := &p.script
	switch letter {
	case 'S':
		s.startAtFirst = true
		return nil
	case 'E':
		s.endAtLast = true
		return nil
	case 'F', 'L', 'T', 'm', 'q', 'r':
	default:
		return fmt.Errorf("the option %q is not known: %w", letter, avutil.ErrInvalidData)
	}
	text := p.rest()
	word := p.word()
	if word == "" {
		return fmt.Errorf("the option %q must have a value: %w", letter, avutil.ErrInvalidData)
	}

	size := len(word) // The number of bytes that the value has.
	switch letter {
	case 'F', 'q':
		value, after := eval.ScanFloat(text)
		size = len(text) - len(after)
		if letter == 'F' {
			s.fadeTime = limited(value * second / 1000)
		} else if size == len(word) && value != 1 {
			return fmt.Errorf("a speed other than 1: %w", errUnsupported)
		}
	case 'L':
		s.duration, size = clock(text)
		if s.duration < 0 {
			return errSyntax
		}
	case 'T':
		s.start, size = clock(text)
	case 'm':
		s.hasMix = true
	case 'r':
		var rate int64
		rate, size = cscan.Integer(text, 10)
		const least = 40
		if s.rate = int(int32(rate)); s.rate < least {
			return fmt.Errorf("the sample rate %d is not correct: %w", s.rate, avutil.ErrInvalidData)
		}
	}
	if size != len(word) {
		return fmt.Errorf("the value of the option %q is not correct: %w", letter, avutil.ErrInvalidData)
	}
	return nil
}

// timestamp reads a time. It can have an absolute part and several relative parts.
func (p *parser) timestamp() (kind timeKind, base, distance int64, found bool, err error) {
	if p.accept("NOW") {
		kind, found = fromNow, true
	} else {
		var size int
		if base, size = clock(p.rest()); size > 0 {
			kind, found = absolute, true
			p.position += size
		}
	}
	for p.accept("+") {
		step, size := clock(p.rest())
		if size == 0 {
			return 0, 0, 0, false, errSyntax
		}
		p.position += size
		if distance, err = add(distance, step); err != nil {
			return 0, 0, 0, false, err
		}
		found = true
	}
	if found && !p.skipSpace() {
		return 0, 0, 0, false, errSyntax
	}
	return kind, base, distance, found, nil
}

// add returns the sum of two times, or an error if it does not fit in 64 bits.
//
// Parameters:
//   - a, b: the times.
func add(a, b int64) (int64, error) {
	if sum := a + b; sum == avutil.AddSaturated(a, b) {
		return sum, nil
	}
	return 0, errTooLarge
}

// fade reads the two characters for the start and the end of a period. If they are not there, the function changes nothing.
//
// Parameters:
//   - f: the result.
func (p *parser) fade(f *fade) error {
	const starts, ends = "<-=", ">-="
	values := [...]int{fadeSilence, fadeSame, fadeAdapt}
	rest := p.rest()
	if rest == "" || strings.IndexByte(starts, rest[0]) < 0 {
		return nil
	}
	if len(rest) < 2 || strings.IndexByte(ends, rest[1]) < 0 {
		return errSyntax
	}
	p.position += 2
	f.in, f.out = values[strings.IndexByte(starts, rest[0])], values[strings.IndexByte(ends, rest[1])]
	return nil
}

// entry reads a line that starts a definition at a time.
//
// Parameters:
//   - inBlock: true if the line is in a block. All its times are relative.
func (p *parser) entry(inBlock bool) (found bool, err error) {
	kind, base, distance, found, err := p.timestamp()
	if !found || err != nil {
		return false, err
	}
	if kind != relative {
		if inBlock {
			return false, errSyntax
		}
		p.kind, p.time = kind, base
	} else if !inBlock && p.kind == relative {
		return false, fmt.Errorf("a relative time without an absolute time before it: %w", avutil.ErrInvalidData)
	}
	e := entry{kind: p.kind, fade: fade{in: fadeSame, out: fadeSame}}
	if e.time, err = add(p.time, distance); err != nil {
		return false, err
	}
	list := &p.script.entries
	if inBlock {
		e.time, list = distance, &p.script.blockEntries
	}
	if err := p.fade(&e.fade); err != nil {
		return false, err
	}
	p.skipSpace()
	if e.name = p.name(); e.name == "" {
		return false, errSyntax
	}
	p.skipSpace()
	if p.accept("->") {
		e.fade.slide = fadeAdapt
		p.skipSpace()
	}
	if !p.endLine() {
		return false, errSyntax
	}
	*list = append(*list, e)
	return true, nil
}

// definition reads the definition of a tone set or of a block.
func (p *parser) definition() (found bool, err error) {
	start := p.position
	name := p.name()
	if name == "" || !p.accept(":") || !p.skipSpace() {
		p.position = start
		return false, nil
	}
	if number, isWave := strings.CutPrefix(name, "wave"); isWave && len(number) == 2 && isDigit(number[0]) && isDigit(number[1]) {
		return false, fmt.Errorf("the definition of a wave: %w", errUnsupported)
	}
	read := p.toneSet
	if p.accept("{") {
		read = p.block
	}
	d, err := read()
	if err != nil {
		return false, err
	}
	// The first definition with a name has priority.
	if _, exists := p.script.definitions[name]; !exists {
		p.script.definitions[name] = d
	}
	return true, nil
}

// block reads the lines of a block.
func (p *parser) block() (definition, error) {
	d := definition{isBlock: true, start: len(p.script.blockEntries)}
	p.skipSpace()
	if !p.endLine() {
		return d, errSyntax
	}
	for {
		found, err := p.entry(true)
		if err != nil {
			return d, err
		}
		if !found {
			break
		}
	}
	if !p.accept("}") {
		return d, errSyntax
	}
	p.skipSpace()
	d.count = len(p.script.blockEntries) - d.start
	if !p.endLine() || d.count == 0 {
		return d, errSyntax
	}
	return d, nil
}

// toneSet reads the sounds of a tone set.
func (p *parser) toneSet() (definition, error) {
	d := definition{start: len(p.script.sounds)}
	for {
		s, found, err := p.sound()
		if err != nil {
			return d, err
		}
		if found {
			p.script.sounds = append(p.script.sounds, s)
		}
		if !found || !p.skipSpace() {
			break
		}
	}
	if d.count = len(p.script.sounds) - d.start; d.count > mostChannels {
		return d, fmt.Errorf("a tone set has %d sounds, and the maximum is %d: %w", d.count, mostChannels, avutil.ErrInvalidData)
	}
	if d.count == 0 || !p.endLine() {
		return d, errSyntax
	}
	return d, nil
}

// sound reads an element of a tone set. Examples are "-", "pink/20", "bell300/10", "200+10/15" and "spin:300+4/20".
func (p *parser) sound() (s sound, found bool, err error) {
	var carrier, beat, volume float64
	complete := true
	switch {
	case p.accept("-"):
		return s, true, nil
	case p.accept("pink"):
		s.kind = noise
	case p.accept("bell"):
		s.kind = bell
		carrier, complete = p.number()
	case p.accept("mix"):
		s.kind = mix
	case p.accept("spin:"):
		s.kind = spin
		if carrier, complete = p.number(); complete {
			beat, complete = p.number()
		}
	default:
		if carrier, found = p.number(); !found {
			return s, false, nil
		}
		s.kind = sine
		beat, _ = p.number() // Zero if it is not there.
	}
	if complete = complete && p.accept("/"); complete {
		volume, complete = p.number()
	}
	if !complete {
		return s, false, errSyntax
	}
	for _, v := range []struct {
		value, unit float64
		result      *int32
	}{{carrier, 1, &s.carrier}, {beat, 1, &s.beat}, {volume, 0.01, &s.volume}} {
		scaled := v.unit * (v.value * (1 << 16))
		if !(scaled >= math.MinInt32 && scaled < math.MaxInt32) {
			return s, false, fmt.Errorf("the number %g is too large: %w", v.value, avutil.ErrInvalidData)
		}
		*v.result = int32(scaled)
	}
	return s, true, nil
}
