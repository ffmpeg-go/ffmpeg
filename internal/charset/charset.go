// Conversion of text from old character sets to UTF-8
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

// Package charset converts text from the character sets of television signals and old files to UTF-8.
package charset

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

// charsets gives the conversion for each name.
var charsets = map[string]encoding.Encoding{
	"ISO-8859-1":  charmap.ISO8859_1,
	"LATIN1":      charmap.ISO8859_1, // The HTML standard uses this name for Windows-1252.
	"ISO-8859-2":  charmap.ISO8859_2,
	"ISO-8859-3":  charmap.ISO8859_3,
	"ISO-8859-4":  charmap.ISO8859_4,
	"ISO-8859-5":  charmap.ISO8859_5,
	"ISO-8859-6":  charmap.ISO8859_6,
	"ISO-8859-7":  charmap.ISO8859_7,
	"ISO-8859-8":  charmap.ISO8859_8,
	"ISO-8859-9":  charmap.ISO8859_9,
	"ISO-8859-10": charmap.ISO8859_10,
	"ISO-8859-11": charmap.Windows874, // The characters of Windows-874 include those of ISO 8859-11.
	"ISO-8859-13": charmap.ISO8859_13,
	"ISO-8859-14": charmap.ISO8859_14,
	"ISO-8859-15": charmap.ISO8859_15,
	"UCS-2BE":     unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM),
	"KSC_5601":    korean.EUCKR,
	"GB2312":      simplifiedchinese.GBK,
}

// find returns the conversion for a name, or nil if the name is not known.
//
// Parameters:
//   - name: the name. Refer to [Decode].
func find(name string) encoding.Encoding {
	if c, known := charsets[strings.ToUpper(name)]; known {
		return c
	}
	c, err := htmlindex.Get(name)
	if err != nil {
		return nil
	}
	return c
}

// Known tells if [Decode] can convert a character set.
//
// Parameters:
//   - name: the name of the character set.
func Known(name string) bool {
	return name == "UTF-8" || name == "ASCII" || name == "ISO6937" || find(name) != nil
}

// Decode converts text to UTF-8.
//
// Parameters:
//   - name: the name of the character set, such as "ISO-8859-5". The names from the HTML standard are also correct, such as
//     "cp1251" or "shift_jis".
//   - text: the bytes.
//
// The error tells that the name is not known, or that the bytes are not correct.
func Decode(name string, text []byte) (string, error) {
	var result string
	switch name {
	case "UTF-8":
		result = string(text)
		if !utf8.ValidString(result) {
			return "", incorrect(name)
		}
	case "ASCII":
		result = strings.Map(func(r rune) rune {
			if r >= utf8.RuneSelf {
				return utf8.RuneError
			}
			return r
		}, string(text))
	case "ISO6937":
		result = decodeISO6937(text)
	default:
		c := find(name)
		if c == nil {
			return "", fmt.Errorf("the character set %s is not known", name)
		}
		decoded, err := c.NewDecoder().Bytes(text)
		if err != nil {
			return "", err
		}
		result = string(decoded)
	}
	if strings.ContainsRune(result, utf8.RuneError) {
		return "", incorrect(name)
	}
	return result, nil
}

// incorrect returns the error for bytes that are not a character.
//
// Parameters:
//   - name: the name of the character set.
func incorrect(name string) error {
	return fmt.Errorf("the text is not correct for the character set %s", name)
}

// upperISO6937 contains the characters from 0xA0. The character "\uFFFD" shows a code that is not defined, or a code that
// changes the next character.
var upperISO6937 = []rune("\u00A0¡¢£\uFFFD¥\uFFFD§¤‘“«←↑→↓°±²³×µ¶·÷’”»¼½¾¿" +
	strings.Repeat("\uFFFD", 16) + "—¹®©™♪¬¦\uFFFD\uFFFD\uFFFD\uFFFD⅛⅜⅝⅞ΩÆÐªĦ\uFFFDĲĿŁØŒºÞŦŊŉĸæđðħıĳŀłøœßþŧŋ\u00AD")

// accents contains the characters for each code that changes the next character, from 0xC0. The characters are in pairs: the
// next character and the result.
var accents = [16]string{
	1:  "AÀEÈIÌOÒUÙaàeèiìoòuù",
	2:  " ´AÁCĆEÉIÍLĹNŃOÓRŔSŚUÚYÝZŹaácćeéiílĺnńoórŕsśuúyýzź",
	3:  "AÂCĈEÊGĜHĤIÎJĴOÔSŜUÛWŴYŶaâcĉeêgĝhĥiîjĵoôsŝuûwŵyŷ",
	4:  "AÃIĨNÑOÕUŨaãiĩnñoõuũ",
	5:  " ¯AĀEĒIĪOŌUŪaāeēiīoōuū",
	6:  " ˘AĂGĞUŬaăgğuŭ",
	7:  " ˙CĊEĖGĠIİZŻcċeėgġzż",
	8:  " ¨AÄEËIÏOÖUÜYŸaäeëiïoöuüyÿ",
	10: " ˚AÅUŮaåuů",
	11: " ¸CÇGĢKĶLĻNŅRŖSŞTŢcçgģkķlļnņrŗsştţ",
	13: " ˝OŐUŰoőuű",
	14: " ˛AĄEĘIĮUŲaąeęiįuų",
	15: " ˇCČDĎEĚLĽNŇRŘSŠTŤZŽcčdďeělľnňrřsštťzž",
}

// decodeISO6937 converts the usual character set of European television. The result has utf8.RuneError for incorrect codes.
//
// Parameters:
//   - text: the bytes.
func decodeISO6937(text []byte) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c < 0x80:
			b.WriteByte(c)
		case c < 0xA0:
			b.WriteRune(rune(c)) // The control characters are the same.
		case c>>4 != 0xC:
			b.WriteRune(upperISO6937[c-0xA0])
		default:
			result := utf8.RuneError
			if i++; i < len(text) {
				pairs := []rune(accents[c&15])
				for j := 0; j < len(pairs); j += 2 {
					if pairs[j] == rune(text[i]) {
						result = pairs[j+1]
					}
				}
			}
			b.WriteRune(result)
		}
	}
	return b.String()
}
