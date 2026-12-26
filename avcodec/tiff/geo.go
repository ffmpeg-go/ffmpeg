// This file reads the tags of GeoTIFF files, which give the position of a picture on the earth.
// Copyright (c) 2006 Konstantin Shishkov
// case TIFF_COPYRIGHT:
// ADD_METADATA(count, "copyright", NULL);
// Copyright (c) 2011 Thomas Kuehnel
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

// Ported to Go from libavcodec/tiff.c and libavcodec/tiff_data.h in FFmpeg 9.1.

package tiff

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the tags of GeoTIFF files. The key directory refers to the values in the two other tags.
const (
	tagKeyDirectory  = 0x87AF
	tagDoubleValues  = 0x87B0
	tagTextValues    = 0x87B1
	valueUndefined   = 0
	valueUserDefined = 32767
)

// geoKey is an entry of the key directory.
type geoKey struct {
	key, count, offset int
	location           int // The tag that contains the value. Zero if the directory contains it.
	value              string
	hasValue           bool
}

//go:embed geonames.txt
var geoText string

// geoNames returns the names of the keys and of their values. The first index is the number of a key. For the names of the keys, it
// is the tag of the value with a negative sign, or zero.
var geoNames = sync.OnceValue(func() map[int]map[int]string {
	all := map[int]map[int]string{}
	var current map[int]string
	for line := range strings.Lines(geoText) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		if title, isTitle := strings.CutPrefix(line, "["); isTitle {
			current = map[int]string{}
			for key := range strings.FieldsSeq(strings.TrimSuffix(title, "]")) {
				switch key {
				case "SHORT":
					all[0] = current
				case "DOUBLE":
					all[-tagDoubleValues] = current
				case "STRING":
					all[-tagTextValues] = current
				default:
					number, _ := strconv.Atoi(key)
					all[number] = current
				}
			}
			continue
		}
		number, name, _ := strings.Cut(line, " ")
		value, _ := strconv.Atoi(number)
		current[value] = name
	}
	return all
})

// readKeys reads the key directory.
//
// Parameters:
//   - t: the tag.
func (d *directory) readKeys(t *tag) error {
	if d.addMetadata(t, 1, "GeoTIFF_Version", "") != nil || d.addMetadata(t, 2, "GeoTIFF_Key_Revision", ".") != nil {
		return nil
	}
	count := int(d.short())
	if t.count >= 4 {
		count = min(count, t.count/4-1)
	}
	if count == 0 || d.data.Left() < 8*count {
		return avutil.ErrInvalidData
	}
	d.keys = make([]geoKey, count)
	for i := range d.keys {
		k := &d.keys[i]
		k.key, k.location, k.count, k.offset = int(d.short()), int(d.short()), int(d.short()), int(d.short())
		if k.location == 0 {
			k.value, k.hasValue = geoValue(k.key, k.offset), true
		}
	}
	return nil
}

// geoValue returns the name of a value in the key directory.
//
// Parameters:
//   - key: the number of the key.
//   - value: the value.
func geoValue(key, value int) string {
	switch value {
	case valueUndefined:
		return "undefined"
	case valueUserDefined:
		return "User-Defined"
	}
	if name, found := geoNames()[key][value]; found && key > 0 {
		return name
	}
	return fmt.Sprintf("Unknown-%d", value)
}

// readDoubles gives floating-point numbers to the keys that refer to them.
//
// Parameters:
//   - t: the tag with the numbers.
func (d *directory) readDoubles(t *tag) error {
	if d.data.Left() < 8*t.count {
		return avutil.ErrInvalidData
	}
	numbers := make([]string, t.count)
	for i := range numbers {
		numbers[i] = avutil.Format("%.15g", d.double())
	}
	for i := range d.keys {
		if k := &d.keys[i]; k.location == tagDoubleValues && k.count > 0 && k.offset+k.count <= t.count && !k.hasValue {
			k.value, k.hasValue = strings.Join(numbers[k.offset:k.offset+k.count], ", "), true
		}
	}
	return nil
}

// readTexts gives texts to the keys that refer to them.
//
// Parameters:
//   - t: the tag with the texts. Each text ends with one more character, which is usually "|".
func (d *directory) readTexts(t *tag) error {
	start := d.data.Position()
	for i := range d.keys {
		k := &d.keys[i]
		if k.location != tagTextValues || k.count == 0 || k.offset+k.count > t.count {
			continue
		}
		d.data.Seek(start + k.offset)
		if d.data.Left() < k.count || k.hasValue {
			return avutil.ErrInvalidData
		}
		k.value, k.hasValue = cText(d.data.Next(k.count)[:k.count-1]), true
	}
	return nil
}

// addKeys adds the values of all keys to the metadata.
func (d *directory) addKeys() {
	for _, k := range d.keys {
		name, found := geoNames()[-k.location][k.key]
		switch {
		case !found:
		case k.hasValue:
			d.metadata.Set(name, k.value)
		default: // The value is not in the file. As in FFmpeg, this removes the value of the same key before it.
			d.metadata.Delete(name)
		}
	}
}
