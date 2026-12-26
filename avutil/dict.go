// copyright (c) 2009 Michael Niedermayer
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

// Ported to Go from libavutil/dict.c and libavformat/metadata.c in FFmpeg 9.1.

package avutil

import (
	"iter"
	"slices"
	"strings"
)

// Dict is a list of metadata tags. A key can occur more than one time, and its case is not important.
// The zero value is an empty list.
type Dict struct{ entries []tag }

// tag is one entry of a [Dict].
type tag struct{ key, value string }

// index returns the position of the first entry with a key, or -1.
func (d *Dict) index(key string) int {
	return slices.IndexFunc(d.entries, func(t tag) bool { return strings.EqualFold(t.key, key) })
}

// Len returns the number of entries.
func (d *Dict) Len() int { return len(d.entries) }

// Get returns the first value of a key. The second result is false if the key is not there.
func (d *Dict) Get(key string) (string, bool) {
	if i := d.index(key); i >= 0 {
		return d.entries[i].value, true
	}
	return "", false
}

// GetExact is [Dict.Get], but the case of the key is important.
func (d *Dict) GetExact(key string) (string, bool) {
	for _, t := range d.entries {
		if t.key == key {
			return t.value, true
		}
	}
	return "", false
}

// Set gives a key a new value. The entry moves to the end, and the last entry fills its position.
// FFmpeg uses the same order, and the order selects between two tags that become the same tag.
func (d *Dict) Set(key, value string) {
	d.Delete(key)
	d.entries = append(d.entries, tag{key, value})
}

// Delete removes the first entry with a key.
func (d *Dict) Delete(key string) {
	if i := d.index(key); i >= 0 {
		last := len(d.entries) - 1
		d.entries[i] = d.entries[last]
		d.entries = d.entries[:last]
	}
}

// All returns the keys and values in order.
func (d *Dict) All() iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		for _, t := range d.entries {
			if !yield(t.key, t.value) {
				return
			}
		}
	}
}

// Merge adds the tags of another list. It does not change keys that are already there.
//
// Parameters:
//   - other: the list to add.
func (d *Dict) Merge(other *Dict) {
	for key, value := range other.All() {
		if d.index(key) < 0 {
			d.Set(key, value)
		}
	}
}

// TagName connects the name of a tag in one file format with its general name.
type TagName struct{ Native, Generic string }

// AddAll adds the entries of another dictionary and keeps all entries of this one. Thus two entries can have the same key, but
// not also the same value.
//
// Parameters:
//   - other: the source of the entries.
func (d *Dict) AddAll(other *Dict) {
	for _, t := range other.entries {
		d.entries = addTag(d.entries, t)
	}
}

// addTag adds an entry to a list that does not contain it.
//
// Parameters:
//   - entries: the list.
//   - t: the entry.
func addTag(entries []tag, t tag) []tag {
	if slices.ContainsFunc(entries, func(e tag) bool { return strings.EqualFold(e.key, t.key) && e.value == t.value }) {
		return entries
	}
	return append(entries, t)
}

// ToGeneric changes the keys from the names of a file format to the general names.
//
// Parameters:
//   - names: the table of the file format.
func (d *Dict) ToGeneric(names []TagName) {
	d.rename(names, func(n TagName) (string, string) { return n.Native, n.Generic })
}

// ToNative changes the keys from the general names to the names of a file format.
//
// Parameters:
//   - names: the table of the file format. The first row with a name has priority.
func (d *Dict) ToNative(names []TagName) {
	d.rename(names, func(n TagName) (string, string) { return n.Generic, n.Native })
}

// rename changes the keys. Two entries can then have the same key, but not also the same value.
//
// Parameters:
//   - names: the table of names.
//   - direction: a function that gives the old and the new name from a row of the table.
func (d *Dict) rename(names []TagName, direction func(TagName) (from, to string)) {
	var renamed []tag
	for _, t := range d.entries {
		for _, n := range names {
			if from, to := direction(n); strings.EqualFold(t.key, from) {
				t.key = to
				break
			}
		}
		renamed = addTag(renamed, t)
	}
	d.entries = renamed
}

// ParseDict reads a list of tags, such as "title=One:artist=Two". Refer to [ParsePairs] for the parameters.
func ParseDict(text, assign, separators string) (d Dict, err error) {
	pairs, err := ParsePairs(text, assign, separators)
	for _, p := range pairs {
		d.Set(p[0], p[1])
	}
	return d, err
}
