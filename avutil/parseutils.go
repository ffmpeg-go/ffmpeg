// misc parsing utilities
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

// Ported to Go from libavutil/parseutils.c in FFmpeg 9.1.

package avutil

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// imageSizeNames gives the sizes that have a name.
var imageSizeNames = map[string][2]int{
	"ntsc":      {720, 480},
	"pal":       {720, 576},
	"qntsc":     {352, 240},
	"qpal":      {352, 288},
	"sntsc":     {640, 480},
	"spal":      {768, 576},
	"film":      {352, 240},
	"ntsc-film": {352, 240},
	"sqcif":     {128, 96},
	"qcif":      {176, 144},
	"cif":       {352, 288},
	"4cif":      {704, 576},
	"16cif":     {1408, 1152},
	"qqvga":     {160, 120},
	"qvga":      {320, 240},
	"vga":       {640, 480},
	"svga":      {800, 600},
	"xga":       {1024, 768},
	"uxga":      {1600, 1200},
	"qxga":      {2048, 1536},
	"sxga":      {1280, 1024},
	"qsxga":     {2560, 2048},
	"hsxga":     {5120, 4096},
	"wvga":      {852, 480},
	"wxga":      {1366, 768},
	"wsxga":     {1600, 1024},
	"wuxga":     {1920, 1200},
	"woxga":     {2560, 1600},
	"wqhd":      {2560, 1440},
	"wqsxga":    {3200, 2048},
	"wquxga":    {3840, 2400},
	"whsxga":    {6400, 4096},
	"whuxga":    {7680, 4800},
	"cga":       {320, 200},
	"ega":       {640, 350},
	"hd480":     {852, 480},
	"hd720":     {1280, 720},
	"hd1080":    {1920, 1080},
	"quadhd":    {2560, 1440},
	"2k":        {2048, 1080},
	"2kdci":     {2048, 1080},
	"2kflat":    {1998, 1080},
	"2kscope":   {2048, 858},
	"4k":        {4096, 2160},
	"4kdci":     {4096, 2160},
	"4kflat":    {3996, 2160},
	"4kscope":   {4096, 1716},
	"nhd":       {640, 360},
	"hqvga":     {240, 160},
	"wqvga":     {400, 240},
	"fwqvga":    {432, 240},
	"hvga":      {480, 320},
	"qhd":       {960, 540},
	"uhd2160":   {3840, 2160},
	"uhd4320":   {7680, 4320},
}

// frameRateNames gives the frame rates that have a name.
var frameRateNames = map[string]Rational{
	"ntsc":      {30000, 1001},
	"pal":       {25, 1},
	"qntsc":     {30000, 1001},
	"qpal":      {25, 1},
	"sntsc":     {30000, 1001},
	"spal":      {25, 1},
	"film":      {24, 1},
	"ntsc-film": {24000, 1001},
}

// ParseImageSize reads the size of an image, such as "640x480" or "cif".
//
// Parameters:
//   - s: the text.
func ParseImageSize(s string) (width, height int, err error) {
	if size, ok := imageSizeNames[s]; ok {
		return size[0], size[1], nil
	}
	// One character of any type can be between the two numbers.
	end := len(s) - len(strings.TrimLeft(s, "0123456789"))
	w, errWidth := strconv.ParseInt(s[:end], 10, 32)
	h, errHeight := strconv.ParseInt(s[min(end+1, len(s)):], 10, 32)
	if errWidth != nil || errHeight != nil || w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("%q is not an image size", s)
	}
	return int(w), int(h), nil
}

// ParseFrameRate reads a frame rate, such as "25", "30000/1001" or "ntsc".
//
// Parameters:
//   - s: the text.
func ParseFrameRate(s string) (Rational, error) {
	if rate, ok := frameRateNames[s]; ok {
		return rate, nil
	}
	return ParseRational(s)
}

// ParseDuration reads a time in seconds, or in the form "hours:minutes:seconds" or "minutes:seconds". A number
// of seconds can have the unit "s", "ms" or "us". The result is in microseconds.
//
// Parameters:
//   - s: the text.
func ParseDuration(s string) (int64, error) {
	bad := fmt.Errorf("%q is not a time", s)
	text, negative := strings.CutPrefix(s, "-")
	fields := strings.Split(text, ":")
	last := len(fields) - 1

	unit := int64(1000000) // The number of microseconds in one unit.
	if last == 0 {
		for _, u := range []struct {
			suffix string
			unit   int64
		}{{"us", 1}, {"ms", 1000}, {"s", 1000000}} {
			if number, ok := strings.CutSuffix(text, u.suffix); ok {
				fields[0], unit = number, u.unit
				break
			}
		}
	}
	whole, fraction, _ := strings.Cut(fields[last], ".")
	fields[last] = whole

	var total int64 // In units.
	if len(fields) > 3 {
		return 0, bad
	}
	for i, field := range fields {
		n, err := strconv.ParseUint(field, 10, 63)
		if err != nil || i > 0 && (n > 59 || len(field) > 2) {
			return 0, bad
		}
		if total > (math.MaxInt64-int64(n))/60 {
			return 0, bad
		}
		total = total*60 + int64(n)
	}
	if total > math.MaxInt64/unit-1 {
		return 0, bad
	}
	// FFmpeg uses 6 digits of the fraction and ignores the other digits.
	var part int64
	for i, step := 0, int64(100000); i < len(fraction); i, step = i+1, step/10 {
		digit := fraction[i]
		if digit < '0' || digit > '9' {
			return 0, bad
		}
		part += step * int64(digit-'0')
	}
	microseconds := total*unit + part*unit/1000000
	if negative {
		microseconds = -microseconds
	}
	return microseconds, nil
}
