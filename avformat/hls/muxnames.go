// Names of the files of a playlist
// Copyright (c) 2012, Luca Barbato
// Copyright (c) 2017 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/hlsenc.c in FFmpeg 9.1.

package hls

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/publish"
)

// expand puts a value into a pattern.
//
// Parameters:
//   - pattern: the pattern. The function copies two percent signs without a change.
//   - letter: the letter after the percent sign. A number between them is the smallest width.
//   - value: makes the text from the width.
//
// The second result tells if the pattern has the letter.
func expand(pattern string, letter byte, value func(width int) string) (string, bool) {
	var out strings.Builder
	found := false
	for i := 0; i < len(pattern); i++ {
		if pattern[i] != '%' {
			out.WriteByte(pattern[i])
			continue
		}
		end := i + 1
		for end < len(pattern) && pattern[end] >= '0' && pattern[end] <= '9' {
			end++
		}
		switch {
		case end < len(pattern) && pattern[end] == letter:
			width, _ := strconv.Atoi(pattern[i+1 : end])
			out.WriteString(value(min(width, 1000)))
			found = true
			i = end
		case end == i+1 && end < len(pattern) && pattern[end] == '%':
			out.WriteString("%%")
			i = end
		default:
			out.WriteString(pattern[i:end])
			i = end - 1
		}
	}
	return out.String(), found
}

// expandNumber puts a number into a pattern. The parameters and the results are the same as for [expand].
func expandNumber(pattern string, letter byte, number int64) (string, bool) {
	return expand(pattern, letter, func(width int) string {
		if number < 0 {
			width++
		}
		return fmt.Sprintf("%0*d", width, number)
	})
}

// hasVariant tells if a pattern has a position for the name of a variant.
//
// Parameters:
//   - pattern: the pattern.
func hasVariant(pattern string) bool { return strings.Contains(strings.ToLower(pattern), "%v") }

// checkNames examines the patterns for the names of the files, and finds the address of the master playlist.
func (m *muxer) checkNames() error {
	patterns := []string{m.out.Address}
	for _, pattern := range []string{m.names, m.subtitleName, m.initName} {
		if pattern != "" && !strings.EqualFold(pattern, usualInit) {
			patterns = append(patterns, pattern)
		}
	}
	for _, pattern := range patterns {
		directory, name := publish.Split(pattern)
		inDirectory, inName := hasVariant(directory), hasVariant(name)
		if len(m.feeds) > 1 && !inDirectory && !inName {
			return fmt.Errorf("the output has several variants, thus the name or the directory of %s must have %%v", pattern)
		}
		if inDirectory && inName {
			return fmt.Errorf("the name and the directory of %s cannot both have %%v", pattern)
		}
	}
	if m.masterName == "" {
		return nil
	}
	directory, _ := publish.Split(m.out.Address)
	// If each variant has its own directory, the master playlist is one level higher.
	if parent, last := publish.Split(strings.TrimRight(directory, "/")); hasVariant(last) {
		directory = parent
	}
	m.master = directory + m.masterName
	return nil
}

// variantName puts the name or the number of a variant into a pattern. If the directory changes, the function makes it.
//
// Parameters:
//   - pattern: the pattern.
func (r *feed) variantName(pattern string) (string, error) {
	if !hasVariant(pattern) {
		return pattern, nil
	}
	address, found := expand(pattern, 'v', func(width int) string {
		if r.name == "" {
			return fmt.Sprintf("%0*d", width, r.index)
		}
		return r.name
	})
	if !found {
		return "", fmt.Errorf("the pattern %s for the variants is not correct", pattern)
	}
	if directory, _ := publish.Split(pattern); hasVariant(directory) {
		return address, r.m.MakeDirectory(address)
	}
	return address, nil
}

// withoutExtension removes the last part of an address if it starts with a period.
//
// Parameters:
//   - address: the address.
func withoutExtension(address string) string {
	if at := strings.LastIndexByte(address, '.'); at >= 0 {
		return address[:at]
	}
	return address
}

// selectNames makes the patterns for all files of a variant.
func (r *feed) selectNames() error {
	m := r.m
	var err error
	if r.playlist, err = r.variantName(m.out.Address); err != nil {
		return err
	}
	short := withoutExtension(r.playlist)
	if m.names != "" {
		if r.pattern, err = r.variantName(m.names); err != nil {
			return err
		}
	} else {
		number, extension := "%d", ".ts"
		if m.mp4 {
			extension = ".m4s"
		}
		if m.useDate {
			number = "-%s"
		} else if m.has(singleFile) {
			number = ""
		}
		r.pattern = short + number + extension
	}
	if m.mp4 {
		if err := r.selectInitName(); err != nil {
			return err
		}
	}
	if r.subtitles == 0 {
		return nil
	}
	r.subtitlePattern, r.subtitlePlaylist = short+"%d.vtt", short+"_vtt.m3u8"
	if m.has(singleFile) {
		r.subtitlePattern = short + ".vtt"
	}
	if m.subtitleName != "" {
		r.subtitlePlaylist, err = r.variantName(m.subtitleName)
	}
	return err
}

// selectInitName finds the name of the file with the header of MP4 segments.
func (r *feed) selectInitName() error {
	m := r.m
	if m.has(singleFile) {
		return nil // The header is at the start of the file.
	}
	r.initName = m.initName
	if len(m.feeds) > 1 {
		if hasVariant(r.initName) {
			var err error
			if r.initName, err = r.variantName(r.initName); err != nil {
				return err
			}
		} else {
			short := withoutExtension(r.initName)
			r.initName = fmt.Sprintf("%s_%d%s", short, r.index, r.initName[len(short):])
		}
	}
	if m.useDate {
		r.initName = dated(r.initName)
	}
	directory, _ := publish.Split(r.playlist)
	r.initAddress = directory + r.initName
	return nil
}
