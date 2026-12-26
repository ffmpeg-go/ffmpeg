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
	"context"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avformat/crypto"
	"github.com/ffmpeg-go/ffmpeg/avformat/http"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// loader opens the files that a playlist contains.
type loader struct {
	*options
	access avformat.Access
	shared *http.Shared
	keys   map[string][]byte
}

// newLoader makes a loader.
//
// Parameters:
//   - in: the input with the first playlist.
//   - o: the options.
func newLoader(in *avformat.Input, o *options) *loader {
	l := &loader{options: o, access: in.Access, shared: http.NewShared(in.Reader.Resource()), keys: map[string][]byte{}}
	l.access.Shared = l.shared
	if l.access.Warn = in.Warn; l.access.Context == nil {
		l.access.Context = context.Background()
	}
	keep := "0"
	if o.persistent {
		keep = "1"
	}
	l.access = *l.access.With(avformat.ForReading, map[string]string{"multiple_requests": keep, "seekable": strconv.Itoa(o.seekable)})
	if l.access.Allowed == "" && l.access.Options["protocol_whitelist"] == "" {
		// The playlist has the same limits as an address that the first file contains.
		if p, err := avformat.ProtocolOf(in.Address); err == nil {
			l.access.Allowed = p.Allowed
		}
	}
	return l
}

// open opens a file. A playlist can only use files, web servers, and data in the address.
//
// Parameters:
//   - address: the address.
//   - options: more options for the protocol, or nil.
func (l *loader) open(address string, options map[string]string) (avformat.Resource, error) {
	protocol, err := avformat.ProtocolOf(address)
	if err != nil {
		return nil, err
	}
	switch protocol.Name {
	case "file":
		if l.extensions != all && !hasExtension(address, l.extensions) {
			return nil, fmt.Errorf("the extension of %q is not a common multimedia extension, blocked for security reasons; "+
				"to permit it, change the option allowed_extensions, or set it to ALL", address)
		}
	case "http", "https", "data":
	default:
		return nil, fmt.Errorf("a playlist cannot use the protocol of %q", address)
	}
	access := l.access
	if options != nil {
		access.Options = maps.Clone(access.Options)
		maps.Copy(access.Options, options)
	}
	return access.Open(address)
}

// readPlaylist reads a file with a playlist.
//
// Parameters:
//   - address: the address.
//   - isMedia: true if the file must be a media playlist.
func (l *loader) readPlaylist(address string, isMedia bool) (*document, error) {
	file, err := l.open(address, nil)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return l.parsePlaylist(file, address, file, isMedia)
}

// maxPlaylist is the largest size of a playlist.
const maxPlaylist = 64 << 20

// parsePlaylist reads a playlist from a file that is open.
//
// Parameters:
//   - r: reads the data.
//   - address: the address that the program opened.
//   - file: the file. The server can have a different address for it.
//   - isMedia: true if the file must be a media playlist.
func (l *loader) parsePlaylist(r io.Reader, address string, file avformat.Resource, isMedia bool) (*document, error) {
	text, err := io.ReadAll(io.LimitReader(r, maxPlaylist))
	if err != nil {
		return nil, err
	}
	if located, ok := file.(avformat.LocatedResource); ok {
		address = located.Location()
	}
	return parse(string(text), address, isMedia, l.access.Warn)
}

// key returns the key for a segment.
//
// Parameters:
//   - address: the address of the key.
func (l *loader) key(address string) ([]byte, error) {
	if key, known := l.keys[address]; known {
		return key, nil
	}
	file, err := l.open(address, nil)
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

// part reads a part of a file without its encryption.
type part struct {
	avformat.NotSeekable
	file avformat.Resource
	left int64 // The number of bytes that the program can still read, or -1 to read all.
	end  int64 // The end of the data that the program asked the server for, or -1.
}

// openPart opens a part of a file.
//
// Parameters:
//   - s: the part.
//   - end: the end of the data that the program will need from the same file. It has no effect for a full file.
func (l *loader) openPart(s *span, end int64) (*part, error) {
	var options map[string]string
	if s.size >= 0 {
		options = map[string]string{"offset": strconv.FormatInt(s.offset, 10), "end_offset": strconv.FormatInt(end, 10)}
	} else {
		end = -1
	}
	var key []byte
	if s.method != unencrypted {
		var err error
		if key, err = l.key(s.protection.address); err != nil {
			return nil, err
		}
	}
	file, err := l.open(s.address, options)
	if err != nil {
		return nil, err
	}
	p := &part{file: file, left: s.size, end: end}
	if s.offset > 0 && !isWeb(s.address) {
		if _, err := file.Seek(s.offset, io.SeekStart); err != nil {
			file.Close()
			return nil, err
		}
	}
	if s.method == encryptedFile {
		// The decoder must not get the bytes after the part. Thus the limit is below the encryption.
		plain, err := crypto.NewReader(p, key, s.iv[:])
		if err != nil {
			file.Close()
			return nil, err
		}
		p = &part{file: plain, left: -1, end: -1}
	}
	return p, nil
}

// isWeb tells if a file is on a web server.
//
// Parameters:
//   - address: the address.
func isWeb(address string) bool { return strings.HasPrefix(address, "http") }

// Read implements [avformat.Resource].
func (p *part) Read(b []byte) (int, error) {
	if p.left == 0 {
		return 0, io.EOF
	}
	if p.left > 0 {
		b = b[:min(int64(len(b)), p.left)]
	}
	n, err := p.file.Read(b)
	if p.left > 0 {
		p.left -= int64(n)
	}
	return n, err
}

// Write implements [avformat.Resource].
func (p *part) Write([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Close implements [avformat.Resource].
func (p *part) Close() error { return p.file.Close() }

// all is the value of the options for extensions that permits all files.
const all = "ALL"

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

// hasExtension tells if the name of a file has one of some extensions.
//
// Parameters:
//   - address: the address. The program does not remove the query of the address.
//   - list: the extensions, with commas between them.
func hasExtension(address, list string) bool {
	i := strings.LastIndexByte(address, '.')
	return i >= 0 && slices.ContainsFunc(strings.Split(list, ","), func(e string) bool { return e == all || strings.EqualFold(e, address[i+1:]) })
}

// matches compares the extension of an address with a list. The two bits of the result are for the full address and for the
// address without its query.
//
// Parameters:
//   - address: the address.
//   - list: the extensions, with commas between them.
func matches(address, list string) (found int) {
	if hasExtension(address, list) {
		found = 1
	}
	target := avformat.SplitAddress(address)
	name, _, _ := strings.Cut(target.Path, "?")
	name, _, _ = strings.Cut(name, "#")
	if hasExtension(path.Base(name), list) {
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
	if l.segmentExtensions != all {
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
