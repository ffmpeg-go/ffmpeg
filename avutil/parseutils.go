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
	"maps"
	"math"
	"math/rand/v2"
	"slices"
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

// rgbNames gives the red, green and blue values of the colors that have a name.
var rgbNames = map[string]uint32{
	"aliceblue":            0xF0F8FF,
	"antiquewhite":         0xFAEBD7,
	"aqua":                 0x00FFFF,
	"aquamarine":           0x7FFFD4,
	"azure":                0xF0FFFF,
	"beige":                0xF5F5DC,
	"bisque":               0xFFE4C4,
	"black":                0x000000,
	"blanchedalmond":       0xFFEBCD,
	"blue":                 0x0000FF,
	"blueviolet":           0x8A2BE2,
	"brown":                0xA52A2A,
	"burlywood":            0xDEB887,
	"cadetblue":            0x5F9EA0,
	"chartreuse":           0x7FFF00,
	"chocolate":            0xD2691E,
	"coral":                0xFF7F50,
	"cornflowerblue":       0x6495ED,
	"cornsilk":             0xFFF8DC,
	"crimson":              0xDC143C,
	"cyan":                 0x00FFFF,
	"darkblue":             0x00008B,
	"darkcyan":             0x008B8B,
	"darkgoldenrod":        0xB8860B,
	"darkgray":             0xA9A9A9,
	"darkgreen":            0x006400,
	"darkkhaki":            0xBDB76B,
	"darkmagenta":          0x8B008B,
	"darkolivegreen":       0x556B2F,
	"darkorange":           0xFF8C00,
	"darkorchid":           0x9932CC,
	"darkred":              0x8B0000,
	"darksalmon":           0xE9967A,
	"darkseagreen":         0x8FBC8F,
	"darkslateblue":        0x483D8B,
	"darkslategray":        0x2F4F4F,
	"darkturquoise":        0x00CED1,
	"darkviolet":           0x9400D3,
	"deeppink":             0xFF1493,
	"deepskyblue":          0x00BFFF,
	"dimgray":              0x696969,
	"dodgerblue":           0x1E90FF,
	"firebrick":            0xB22222,
	"floralwhite":          0xFFFAF0,
	"forestgreen":          0x228B22,
	"fuchsia":              0xFF00FF,
	"gainsboro":            0xDCDCDC,
	"ghostwhite":           0xF8F8FF,
	"gold":                 0xFFD700,
	"goldenrod":            0xDAA520,
	"gray":                 0x808080,
	"green":                0x008000,
	"greenyellow":          0xADFF2F,
	"honeydew":             0xF0FFF0,
	"hotpink":              0xFF69B4,
	"indianred":            0xCD5C5C,
	"indigo":               0x4B0082,
	"ivory":                0xFFFFF0,
	"khaki":                0xF0E68C,
	"lavender":             0xE6E6FA,
	"lavenderblush":        0xFFF0F5,
	"lawngreen":            0x7CFC00,
	"lemonchiffon":         0xFFFACD,
	"lightblue":            0xADD8E6,
	"lightcoral":           0xF08080,
	"lightcyan":            0xE0FFFF,
	"lightgoldenrodyellow": 0xFAFAD2,
	"lightgreen":           0x90EE90,
	"lightgrey":            0xD3D3D3,
	"lightpink":            0xFFB6C1,
	"lightsalmon":          0xFFA07A,
	"lightseagreen":        0x20B2AA,
	"lightskyblue":         0x87CEFA,
	"lightslategray":       0x778899,
	"lightsteelblue":       0xB0C4DE,
	"lightyellow":          0xFFFFE0,
	"lime":                 0x00FF00,
	"limegreen":            0x32CD32,
	"linen":                0xFAF0E6,
	"magenta":              0xFF00FF,
	"maroon":               0x800000,
	"mediumaquamarine":     0x66CDAA,
	"mediumblue":           0x0000CD,
	"mediumorchid":         0xBA55D3,
	"mediumpurple":         0x9370D8,
	"mediumseagreen":       0x3CB371,
	"mediumslateblue":      0x7B68EE,
	"mediumspringgreen":    0x00FA9A,
	"mediumturquoise":      0x48D1CC,
	"mediumvioletred":      0xC71585,
	"midnightblue":         0x191970,
	"mintcream":            0xF5FFFA,
	"mistyrose":            0xFFE4E1,
	"moccasin":             0xFFE4B5,
	"navajowhite":          0xFFDEAD,
	"navy":                 0x000080,
	"oldlace":              0xFDF5E6,
	"olive":                0x808000,
	"olivedrab":            0x6B8E23,
	"orange":               0xFFA500,
	"orangered":            0xFF4500,
	"orchid":               0xDA70D6,
	"palegoldenrod":        0xEEE8AA,
	"palegreen":            0x98FB98,
	"paleturquoise":        0xAFEEEE,
	"palevioletred":        0xD87093,
	"papayawhip":           0xFFEFD5,
	"peachpuff":            0xFFDAB9,
	"peru":                 0xCD853F,
	"pink":                 0xFFC0CB,
	"plum":                 0xDDA0DD,
	"powderblue":           0xB0E0E6,
	"purple":               0x800080,
	"red":                  0xFF0000,
	"rosybrown":            0xBC8F8F,
	"royalblue":            0x4169E1,
	"saddlebrown":          0x8B4513,
	"salmon":               0xFA8072,
	"sandybrown":           0xF4A460,
	"seagreen":             0x2E8B57,
	"seashell":             0xFFF5EE,
	"sienna":               0xA0522D,
	"silver":               0xC0C0C0,
	"skyblue":              0x87CEEB,
	"slateblue":            0x6A5ACD,
	"slategray":            0x708090,
	"snow":                 0xFFFAFA,
	"springgreen":          0x00FF7F,
	"steelblue":            0x4682B4,
	"tan":                  0xD2B48C,
	"teal":                 0x008080,
	"thistle":              0xD8BFD8,
	"tomato":               0xFF6347,
	"turquoise":            0x40E0D0,
	"violet":               0xEE82EE,
	"wheat":                0xF5DEB3,
	"white":                0xFFFFFF,
	"whitesmoke":           0xF5F5F5,
	"yellow":               0xFFFF00,
	"yellowgreen":          0x9ACD32,
}

// ParseColor reads a color, such as "red", "0xFF8000" or "white@0.5".
//
// Parameters:
//   - s: the name, or the hexadecimal values of red, green, blue and optionally alpha. The opacity can follow the
//     character @. It is a number from 0 to 1, or a hexadecimal number from 0x00 to 0xff.
func ParseColor(s string) (rgba [4]uint8, err error) {
	bad := fmt.Errorf("%q is not a color", s)
	name, alpha, hasAlpha := strings.Cut(s, "@")
	digits, isNumber := strings.CutPrefix(name, "#")
	if !isNumber {
		digits, isNumber = strings.CutPrefix(name, "0x")
	}
	value, named := rgbNames[strings.ToLower(name)]
	rgba[3] = 255
	switch {
	case strings.EqualFold(name, "random") || strings.EqualFold(name, "bikeshed"):
		value = rand.Uint32()
		rgba[3] = uint8(value >> 24)
	case named && !isNumber:
	default:
		v, err := strconv.ParseUint(digits, 16, 32)
		if err != nil || len(digits) != 6 && len(digits) != 8 {
			return rgba, bad
		}
		if value = uint32(v); len(digits) == 8 {
			rgba[3] = uint8(v)
			value >>= 8
		}
	}
	rgba[0], rgba[1], rgba[2] = uint8(value>>16), uint8(value>>8), uint8(value)
	if !hasAlpha {
		return rgba, nil
	}
	if digits, ok := strings.CutPrefix(alpha, "0x"); ok {
		v, err := strconv.ParseUint(digits, 16, 8)
		if err != nil {
			return rgba, bad
		}
		rgba[3] = uint8(v)
		return rgba, nil
	}
	v, err := strconv.ParseFloat(alpha, 64)
	if err != nil || !(v >= 0 && v <= 1) {
		return rgba, bad
	}
	rgba[3] = uint8(255 * v)
	return rgba, nil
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

// whitespace has the characters that [NextToken] removes at the two ends of a token.
const whitespace = " \n\t\r"

// NextToken reads a part of a text up to a terminator. A backslash or quotation marks (') make the terminators and
// the spaces a part of the token.
//
// Parameters:
//   - s: the text.
//   - terminators: the characters that end the token.
//
// The rest starts with the terminator.
func NextToken(s, terminators string) (token, rest string) {
	s = strings.TrimLeft(s, whitespace)
	var out []byte
	protected := 0 // The function does not remove spaces before this position.
	for s != "" && !strings.Contains(terminators, s[:1]) {
		c := s[0]
		s = s[1:]
		switch {
		case c == '\\' && s != "":
			out = append(out, s[0])
			s = s[1:]
			protected = len(out)
		case c == '\'':
			text, after, closed := strings.Cut(s, "'")
			out, s = append(out, text...), after
			if closed {
				protected = len(out)
			}
		default:
			out = append(out, c)
		}
	}
	return string(out[:protected]) + strings.TrimRight(string(out[protected:]), whitespace), s
}

// ParseOptionList reads options such as "640:480:flags=bilinear".
//
// Parameters:
//   - text: the options.
//   - unnamed: the names of the first options, for values without a name.
//   - rename: changes each name that the text contains, for example to the full name of an option.
func ParseOptionList(text string, unnamed []string, rename func(string) string) (map[string]string, error) {
	options := map[string]string{}
	for text != "" {
		name, rest, named := cutOptionName(text)
		switch {
		case named:
			unnamed = nil // After this option, all options need a name.
			name = rename(name)
		case len(unnamed) > 0:
			name, rest = unnamed[0], text
			unnamed = unnamed[1:]
		default:
			return nil, fmt.Errorf("there is no option name near %q", text)
		}
		options[name], text = NextToken(rest, ":")
		text = strings.TrimPrefix(text, ":")
	}
	return options, nil
}

// cutOptionName separates the name of an option from the rest of the text.
//
// Parameters:
//   - text: the text.
//
// The result found is false if the text does not start with a name and an equals sign.
func cutOptionName(text string) (name, rest string, found bool) {
	name, rest, found = strings.Cut(text, "=")
	name = strings.Trim(name, whitespace)
	bad := strings.ContainsFunc(name, func(r rune) bool {
		return (r|32 < 'a' || r|32 > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("-_/.", r)
	})
	return name, rest, found && !bad
}

// ParsePairs reads a list of keys and values, such as "a=1:b=2". A key can occur more than one time.
//
// Parameters:
//   - text: the list. It can have quotation marks and backslashes, as in [NextToken].
//   - assign: the characters that can be between a key and its value.
//   - separators: the characters that can be between two pairs.
func ParsePairs(text, assign, separators string) (pairs [][2]string, err error) {
	for text != "" {
		key, rest := NextToken(text, assign)
		if key == "" || rest == "" {
			return nil, fmt.Errorf("a key and a value are necessary at %q", text)
		}
		value, rest := NextToken(rest[1:], separators)
		if value == "" {
			return nil, fmt.Errorf("a value is necessary for %q", key)
		}
		pairs = append(pairs, [2]string{key, value})
		text = rest
		if text != "" {
			text = text[1:]
		}
	}
	return pairs, nil
}

// JoinPairs makes a text that [ParsePairs] can read.
//
// Parameters:
//   - pairs: the keys and the values.
//   - assign: the character between a key and its value.
//   - separator: the character between two pairs.
func JoinPairs(pairs map[string]string, assign, separator string) string {
	escape := func(text string) string {
		var out strings.Builder
		for i := range len(text) {
			if strings.Contains(whitespace+`\'`+assign+separator, text[i:i+1]) {
				out.WriteByte('\\')
			}
			out.WriteByte(text[i])
		}
		return out.String()
	}
	var parts []string
	for _, key := range slices.Sorted(maps.Keys(pairs)) {
		parts = append(parts, escape(key)+assign+escape(pairs[key]))
	}
	return strings.Join(parts, separator)
}
