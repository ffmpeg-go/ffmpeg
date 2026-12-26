// Apple HTTP Live Streaming demuxer
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2013 Anssi Hannula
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

// Ported to Go from libavformat/hls.c in FFmpeg 9.1.

package hls

import (
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/crypto"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
)

// loader opens the files that a playlist contains.
type loader struct {
	*options
	*fetch.Loader
	keys map[string][]byte
}

// newLoader makes a loader. A playlist can only use files, web servers, and data in the address.
//
// Parameters:
//   - in: the input with the first playlist.
//   - o: the options.
func newLoader(in *avformat.Input, o *options) *loader {
	keep := "0"
	if o.persistent {
		keep = "1"
	}
	limits := map[string]string{"multiple_requests": keep, "seekable": strconv.Itoa(o.seekable)}
	return &loader{o, fetch.New(in, o.extensions, limits, "file", "http", "https", "data"), map[string][]byte{}}
}

// readPlaylist reads a file with a playlist.
//
// Parameters:
//   - address: the address.
//   - isMedia: true if the file must be a media playlist.
func (l *loader) readPlaylist(address string, isMedia bool) (*document, error) {
	file, err := l.Open(address, nil)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return l.parsePlaylist(file, address, file, isMedia)
}

// parsePlaylist reads a playlist from a file that is open.
//
// Parameters:
//   - r: reads the data.
//   - address: the address that the program opened.
//   - file: the file. The server can have a different address for it.
//   - isMedia: true if the file must be a media playlist.
func (l *loader) parsePlaylist(r io.Reader, address string, file avformat.Resource, isMedia bool) (*document, error) {
	text, address, err := fetch.ReadText(r, file, address)
	if err != nil {
		return nil, err
	}
	return parse(string(text), address, isMedia, l.Access.Warn)
}

// key returns the key for a segment.
//
// Parameters:
//   - address: the address of the key.
func (l *loader) key(address string) ([]byte, error) {
	if key, known := l.keys[address]; known {
		return key, nil
	}
	file, err := l.Open(address, nil)
	if err != nil {
		return nil, fmt.Errorf("the key: %w", err)
	}
	defer file.Close()
	key := make([]byte, 16)
	if _, err := io.ReadFull(file, key); err != nil {
		return nil, fmt.Errorf("the key %s: %w", address, err)
	}
	const most = 100 // A live stream can change its key for all time.
	if len(l.keys) > most {
		clear(l.keys)
	}
	l.keys[address] = key
	return key, nil
}

// openPart opens a part of a file and removes its encryption.
//
// Parameters:
//   - s: the part.
//   - end: refer to [fetch.Loader.OpenPart].
func (l *loader) openPart(s *span, end int64) (*fetch.Part, error) {
	var key []byte
	if s.method != unencrypted {
		var err error
		if key, err = l.key(s.protection.address); err != nil {
			return nil, err
		}
	}
	p, err := l.OpenPart(s.place(), end)
	if err != nil || s.method != encryptedFile {
		return p, err
	}
	// The decoder must not get the bytes after the part. Thus the limit is below the encryption.
	plain, err := crypto.NewReader(p, key, s.iv[:])
	if err != nil {
		p.Close()
		return nil, err
	}
	return fetch.NewPart(plain), nil
}

const (
	usualExtensions   = "3gp,aac,avi,ac3,eac3,flac,mkv,m3u8,m4a,m4s,m4v,mpg,mov,mp2,mp3,mp4,mpeg,mpegts,ogg,ogv,oga,ts,vob,vtt,wav,webvtt,cmfv,cmfa,ec3,fmp4"
	segmentExtensions = usualExtensions + ",html"
	streamExtensions  = "ts,m2t,m2ts,mts,mpg,m4s,mpeg,mpegts"
)

// formatExtensions gives more extensions of the segments for some formats. Some servers use the extension of a transport stream
// for all segments.
var formatExtensions = map[string]string{
	"mov,mp4,m4a,3gp,3g2,mj2": streamExtensions + ",cmfv,cmfa",
	"aac":                     streamExtensions + ",cmfv,cmfa",
	"mpegts":                  streamExtensions + ",html",
	"webvtt":                  "vtt,webvtt",
}

// matches compares the extension of an address with a list. The two bits of the result are for the full address and for the
// address without its query.
//
// Parameters:
//   - address: the address.
//   - list: the extensions, with commas between them.
func matches(address, list string) (found int) {
	if fetch.HasExtension(address, list) {
		found = 1
	}
	target := avformat.SplitAddress(address)
	name, _, _ := strings.Cut(target.Path, "?")
	name, _, _ = strings.Cut(name, "#")
	if fetch.HasExtension(path.Base(name), list) {
		found |= 2
	}
	return found
}

// check tells if a segment has a usual extension. This prevents that a playlist sends other files of the user to a server.
//
// Parameters:
//   - address: the address of the segment.
//   - format: the format of the segments, or nil if it is not known yet.
func (l *loader) check(address string, format *avformat.DemuxerDescriptor) error {
	if !l.picky {
		return nil
	}
	permitted := 3
	if l.segmentExtensions != fetch.All {
		permitted = matches(address, l.segmentExtensions)
	}
	if permitted == 0 {
		return fmt.Errorf("the extension of the segment %s is not in the option allowed_segment_extensions: %w", address, avutil.ErrInvalidData)
	}
	if format == nil {
		return nil
	}
	list := strings.Join(append(slices.Clone(format.Extensions), formatExtensions[format.Name]), ",")
	if permitted&matches(address, list) == 0 {
		return fmt.Errorf("the extension of the segment %s is not correct for the format %s, refer to the option extension_picky: %w",
			address, format.Name, avutil.ErrInvalidData)
	}
	return nil
}
