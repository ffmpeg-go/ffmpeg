// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/id3v1.c and libavformat/mp3enc.c in FFmpeg 9.1.

package id3

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// oldSize is the number of bytes in an ID3v1 tag, which is at the end of a file.
const oldSize = 128

// Genre returns the name of a genre, or an empty text.
//
// Parameters:
//   - number: the number in an ID3v1 tag.
func Genre(number int) string {
	if number < 0 || number >= len(genres) {
		return ""
	}
	return genres[number]
}

// genres contains the names of the genres by their numbers.
var genres = [192]string{
	"Blues", "Classic Rock", "Country", "Dance", "Disco", "Funk", "Grunge", "Hip-Hop", "Jazz", "Metal", "New Age",
	"Oldies", "Other", "Pop", "R&B", "Rap", "Reggae", "Rock", "Techno", "Industrial", "Alternative", "Ska",
	"Death Metal", "Pranks", "Soundtrack", "Euro-Techno", "Ambient", "Trip-Hop", "Vocal", "Jazz+Funk", "Fusion",
	"Trance", "Classical", "Instrumental", "Acid", "House", "Game", "Sound Clip", "Gospel", "Noise", "AlternRock",
	"Bass", "Soul", "Punk", "Space", "Meditative", "Instrumental Pop", "Instrumental Rock", "Ethnic", "Gothic",
	"Darkwave", "Techno-Industrial", "Electronic", "Pop-Folk", "Eurodance", "Dream", "Southern Rock", "Comedy",
	"Cult", "Gangsta", "Top 40", "Christian Rap", "Pop/Funk", "Jungle", "Native American", "Cabaret", "New Wave",
	"Psychedelic", "Rave", "Showtunes", "Trailer", "Lo-Fi", "Tribal", "Acid Punk", "Acid Jazz", "Polka", "Retro",
	"Musical", "Rock & Roll", "Hard Rock", "Folk", "Folk-Rock", "National Folk", "Swing", "Fast Fusion", "Bebop",
	"Latin", "Revival", "Celtic", "Bluegrass", "Avantgarde", "Gothic Rock", "Progressive Rock", "Psychedelic Rock",
	"Symphonic Rock", "Slow Rock", "Big Band", "Chorus", "Easy Listening", "Acoustic", "Humour", "Speech",
	"Chanson", "Opera", "Chamber Music", "Sonata", "Symphony", "Booty Bass", "Primus", "Porn Groove", "Satire",
	"Slow Jam", "Club", "Tango", "Samba", "Folklore", "Ballad", "Power Ballad", "Rhythmic Soul", "Freestyle",
	"Duet", "Punk Rock", "Drum Solo", "A Cappella", "Euro-House", "Dance Hall", "Goa", "Drum & Bass", "Club-House",
	"Hardcore Techno", "Terror", "Indie", "BritPop", "Negerpunk", "Polsk Punk", "Beat", "Christian Gangsta Rap",
	"Heavy Metal", "Black Metal", "Crossover", "Contemporary Christian", "Christian Rock", "Merengue", "Salsa",
	"Thrash Metal", "Anime", "Jpop", "Synthpop", "Abstract", "Art Rock", "Baroque", "Bhangra", "Big Beat",
	"Breakbeat", "Chillout", "Downtempo", "Dub", "EBM", "Eclectic", "Electro", "Electroclash", "Emo",
	"Experimental", "Garage", "Global", "IDM", "Illbient", "Industro-Goth", "Jam Band", "Krautrock", "Leftfield",
	"Lounge", "Math Rock", "New Romantic", "Nu-Breakz", "Post-Punk", "Post-Rock", "Psytrance", "Shoegaze",
	"Space Rock", "Trop Rock", "World Music", "Neoclassical", "Audiobook", "Audio Theatre", "Neue Deutsche Welle",
	"Podcast", "Indie Rock", "G-Funk", "Dubstep", "Garage Rock", "Psybient",
}

// ReadOld reads the ID3v1 tag at the end of a file into the metadata. The function does nothing if the input is not seekable
// or has no tag.
//
// Parameters:
//   - in: the input. The position of its reader does not change.
func ReadOld(in *avformat.Input) {
	r := in.Reader
	if !r.Seekable() || r.Size() <= oldSize {
		return
	}
	position := r.Tell()
	defer r.SeekTo(position)
	var tag [oldSize]byte
	if r.SeekTo(r.Size()-oldSize) != nil || r.Read(tag[:]) < oldSize || string(tag[:3]) != "TAG" {
		return
	}
	for _, f := range []struct {
		name       string
		start, end int
	}{{"title", 3, 33}, {"artist", 33, 63}, {"album", 63, 93}, {"date", 93, 97}, {"comment", 97, 127}} {
		text, _, _ := bytes.Cut(tag[f.start:f.end], []byte{0})
		if text = bytes.TrimRight(text, " "); len(text) > 0 {
			in.Metadata.Set(f.name, string(text))
		}
	}
	if tag[125] == 0 && tag[126] != 0 {
		in.Metadata.Set("track", strconv.Itoa(int(tag[126])))
	}
	if genre := int(tag[127]); genre < len(genres) {
		in.Metadata.Set("genre", genres[genre])
	}
}

// Old returns the ID3v1 tag for metadata. The result is nil if the metadata has no text for it.
//
// Parameters:
//   - metadata: the metadata with the names of the ID3v2 frames.
func Old(metadata *avutil.Dict) []byte {
	tag := make([]byte, oldSize)
	copy(tag, "TAG")
	used := false
	// put writes the first available text.
	put := func(start, size int, keys ...string) {
		for _, key := range keys {
			if text, ok := metadata.Get(key); ok {
				copy(tag[start:start+size], text)
				used = true
				return
			}
		}
	}
	put(3, 30, "TIT2")
	put(33, 30, "TPE1")
	put(63, 30, "TALB")
	put(93, 4, "TYER", "TDRC", "TDAT")
	put(97, 30, "comment")
	if text, ok := metadata.Get("TRCK"); ok {
		number, _ := number(text)
		tag[125], tag[126] = 0, byte(number)
		used = true
	}
	tag[127] = 0xFF
	if text, ok := metadata.Get("TCON"); ok {
		for i, genre := range genres {
			if strings.EqualFold(text, genre) {
				tag[127], used = byte(i), true
				break
			}
		}
	}
	if !used {
		return nil
	}
	return tag
}

// number reads the number at the start of a text, as scanf does. The second result is false if there is no number.
//
// Parameters:
//   - text: the text.
func number(text string) (int, bool) {
	text = strings.TrimLeft(text, " \t\n\v\f\r")
	end := 0
	for end < len(text) && (text[end] >= '0' && text[end] <= '9' || end == 0 && (text[0] == '-' || text[0] == '+')) {
		end++
	}
	n, err := strconv.Atoi(text[:end])
	return n, err == nil
}
