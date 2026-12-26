// Commands of digital captions (CEA-708)
// Copyright (c) 2017 Videolabs, VideoLAN and VLC authors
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

// Ported to Go from modules/codec/cea708.c in VLC 4.0 (development version).

package captions

import "time"

// These are the control codes with an effect on the text.
const (
	codeEndOfText    = 0x03
	codeBackspace    = 0x08
	codeFormFeed     = 0x0C
	codeNewLine      = 0x0D
	codeNewLineTurn  = 0x0E // A new line in a window with vertical text.
	codeExtended     = 0x10
	codeWide         = 0x18
	codeClearWindows = 0x88
	codeShowWindows  = 0x89
	codeHideWindows  = 0x8A
	codeTurnWindows  = 0x8B
	codeDropWindows  = 0x8C
	codeDelay        = 0x8D
	codeEndDelay     = 0x8E
	codeReset        = 0x8F
	codePenShape     = 0x90
	codePenColor     = 0x91
	codePenPosition  = 0x92
	codeWindowStyle  = 0x97
	codeDefineWindow = 0x98 // This code and the 7 codes after it define a window.
)

const (
	// maximumWaiting is the size of the buffer of a decoder. A full buffer ends a delay.
	maximumWaiting = 128
	// byteDuration is the time between two bytes of a service. It keeps the changes in one block in their order.
	byteDuration = time.Second / 9600
)

// service does the commands of one service, and thus keeps the contents of the windows.
type service struct {
	windows     [windowCount]window
	current     *window
	input       []byte // The data that wait for more bytes, or for the end of a delay.
	now         time.Duration
	resume      time.Duration // The end of the delay.
	delayed     bool
	gridColumns int    // The number of columns on the grid of the screen.
	changed     bool   // The visible text is different from the text at the last call of show.
	show        func() // The function that gets the screen after a change.
}

// newService makes a service without windows.
//
// Parameters:
//   - show: refer to [service].
func newService(show func()) *service {
	s := &service{show: show, gridColumns: gridColumns, input: make([]byte, 0, 2*maximumWaiting)}
	s.reset()
	return s
}

// reset removes all windows.
func (s *service) reset() {
	for i := range s.windows {
		s.windows[i] = newWindow()
	}
	s.current, s.delayed = &s.windows[0], false
}

// push adds data.
//
// Parameters:
//   - now: the time of the data.
//   - data: the data.
func (s *service) push(now time.Duration, data []byte) {
	if s.delayed && now >= s.resume {
		s.now = s.resume
		s.finishDelay()
	}
	s.now = now
	s.input = append(s.input, data...)
	if len(s.input) >= maximumWaiting {
		s.delayed = false
	}
	s.run()
}

// finishDelay does the commands that waited for the end of a delay.
func (s *service) finishDelay() {
	s.delayed = false
	s.run()
}

// run does all commands that are complete.
func (s *service) run() {
	used := 0
	for used < len(s.input) && !s.delayed {
		size := commandSize(s.input[used:])
		if size > len(s.input)-used {
			break
		}
		s.do(s.input[used : used+size])
		used += size
		s.now += byteDuration * time.Duration(size)
	}
	s.input = append(s.input[:0], s.input[used:]...)
}

// commandSize returns the size of the first command, with its code. If the size is not known yet, it is larger than the data.
//
// Parameters:
//   - data: the data. It must not be empty.
func commandSize(data []byte) int {
	switch code := data[0]; {
	case code == codeExtended:
		if len(data) < 2 {
			return 2
		}
		switch extended := data[1]; {
		case extended < 0x20:
			return 2 + int(extended>>3)
		case extended >= 0x80 && extended < 0xA0:
			return 6 + int(extended>>3&1)
		}
		return 2
	case code == codeWide:
		return 3
	case code >= codeClearWindows && code <= codeDelay:
		return 2
	case code == codePenShape, code == codePenPosition:
		return 3
	case code == codePenColor:
		return 4
	case code == codeWindowStyle:
		return 5
	case code >= codeDefineWindow && code < codeDefineWindow+windowCount:
		return 7
	}
	return 1
}

// flush shows the text that is not on the screen yet.
func (s *service) flush() {
	if s.changed {
		s.changed = false
		s.show()
	}
}

// do does one command.
//
// Parameters:
//   - command: the code and its arguments.
func (s *service) do(command []byte) {
	code, arguments := command[0], command[1:]
	switch {
	case code == codeExtended:
		if c := arguments[0]; c >= 0x20 && c < 0x80 || c >= 0xA0 {
			s.write(extendedCharacter(c))
		}
	case code == codeWide:
		c := rune(arguments[0])<<8 | rune(arguments[1])
		s.write(max(c, ' '))
	case code < 0x20:
		s.control(code)
	case code == 0x7F:
		s.write('♪')
	case code == ' ':
		s.write(' ')
		s.flush()
	case code < 0x80, code >= 0xA0:
		s.write(rune(code))
	default:
		s.flush() // The text before a command is visible before the command has an effect.
		s.command(code, arguments)
		s.flush()
	}
}

// write puts a character in the current window.
//
// Parameters:
//   - c: the character.
func (s *service) write(c rune) {
	if s.current.defined {
		s.current.write(c)
		s.changed = s.changed || s.current.visible
	}
}

// extendedCharacters contains the characters from 0x20 to 0x7F in the second table.
var extendedCharacters = map[byte]rune{
	0x20: ' ', 0x21: '\u00A0', 0x25: '…', 0x2A: 'Š', 0x2C: 'Œ', 0x30: '█', 0x31: '‘', 0x32: '’', 0x33: '“', 0x34: '”', 0x35: '•',
	0x39: '™', 0x3A: 'š', 0x3C: 'œ', 0x3D: '℠', 0x3F: 'Ÿ', 0x76: '⅛', 0x77: '⅜', 0x78: '⅝', 0x79: '⅞', 0x7A: '│', 0x7B: '┐',
	0x7C: '└', 0x7D: '─', 0x7E: '┘', 0x7F: '┌',
	0xA0: '🅲', // The symbol for closed captions.
}

// extendedCharacter returns the character for an extended code.
//
// Parameters:
//   - code: the code.
func extendedCharacter(code byte) rune {
	if c, ok := extendedCharacters[code]; ok {
		return c
	}
	return '?'
}

// control does a command that has an effect on the position in the current window.
//
// Parameters:
//   - code: the code.
func (s *service) control(code byte) {
	w := s.current
	if code == codeEndOfText {
		s.flush()
	}
	if !w.defined {
		return
	}
	isVertical := w.style.print >= topToBottom
	switch {
	case code == codeBackspace:
		w.backward()
	case code == codeFormFeed:
		s.flush()
		w.clear()
		w.row, w.column = 0, 0
		s.changed = w.visible
	case code == codeNewLine && !isVertical, code == codeNewLineTurn && isVertical:
		s.flush()
		w.newLine()
		s.changed = w.visible // The next word shows the new position. Without this delay, the old lines alone are a screen.
	}
}

// command does a command for windows or for the pen.
//
// Parameters:
//   - code: the code.
//   - arguments: the arguments.
func (s *service) command(code byte, arguments []byte) {
	w := s.current
	switch {
	case code < codeClearWindows:
		if selected := &s.windows[code&7]; selected.defined {
			s.current = selected
		}
	case code <= codeDropWindows:
		for i := range s.windows {
			if arguments[0]>>i&1 != 0 && s.windows[i].defined {
				s.changeWindow(&s.windows[i], code)
			}
		}
	case code == codeDelay:
		s.delayed, s.resume = true, s.now+time.Duration(arguments[0])*(time.Second/10)
	case code == codeReset:
		s.reset()
		s.changed = true
	case code >= codeDefineWindow:
		s.define(&s.windows[code-codeDefineWindow], arguments)
	case !w.defined:
	case code == codePenShape:
		w.pen.size, w.pen.font = penSize(arguments[0]&3), arguments[1]&7
		w.pen.italic, w.pen.underline = arguments[1]&0x80 != 0, arguments[1]&0x40 != 0
	case code == codePenColor:
		w.pen.foreground, w.pen.background = readInk(arguments[0]), readInk(arguments[1])
	case code == codePenPosition:
		w.row, w.column = int(arguments[0]&15)%maximumRows, int(arguments[1]&63)%maximumColumns
	case code == codeWindowStyle:
		w.style = windowStyle{print: direction(arguments[2] >> 4 & 3), scroll: direction(arguments[2] >> 2 & 3)}
	}
}

// readInk reads a color.
//
// Parameters:
//   - value: the opacity in the two highest bits, and the color.
func readInk(value byte) ink { return ink{color: value & 63, opacity: opacity(value >> 6)} }

// changeWindow clears, shows, hides or removes a window.
//
// Parameters:
//   - w: the window.
//   - code: the code of the command.
func (s *service) changeWindow(w *window, code byte) {
	wasVisible := w.visible
	switch code {
	case codeClearWindows:
		w.clear()
	case codeShowWindows:
		w.visible = true
	case codeHideWindows:
		w.visible = false
	case codeTurnWindows:
		w.visible = !w.visible
	case codeDropWindows:
		*w = newWindow()
	}
	s.changed = s.changed || wasVisible || w.visible
}

// define makes a window, or changes its properties, and selects it.
//
// Parameters:
//   - w: the window.
//   - arguments: the arguments of the command.
func (s *service) define(w *window, arguments []byte) {
	s.current = w
	s.changed = w.defined && w.visible // The position can be different.
	w.defined, w.visible = true, arguments[0]&0x20 != 0
	s.changed = s.changed || w.visible
	w.relative, w.y, w.x = arguments[1]&0x80 != 0, arguments[1]&0x7F, arguments[2]
	w.anchor = arguments[3] >> 4
	w.rows = min(int(arguments[3]&15)+1, maximumRows)
	w.columns = min(int(arguments[4]&63)+1, maximumColumns)
	if style := arguments[5] >> 3 & 7; style > 0 {
		w.style = windowStyles[style-1]
	}
	if style := arguments[5] & 7; style > 0 {
		w.pen = penStyles[style-1]
	}
}
