// Icecast protocol
// Copyright (c) 2014 Marvin Scholz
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

// Ported to Go from libavformat/icecast.c in FFmpeg 9.1.

package http

import (
	"bytes"
	"errors"
	"net/url"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "icecast", Options: avformat.OptionNames(new(icecastOptions).read), Open: openIcecast,
	})
}

// icecastOptions has the options of the protocol icecast.
type icecastOptions struct {
	name, description, url, genre  string
	public, legacy, tls            bool
	password, contentType, program string
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (i *icecastOptions) read(o *avutil.Options) {
	i.name, i.description = o.String("ice_name", ""), o.String("ice_description", "")
	i.url, i.genre = o.String("ice_url", ""), o.String("ice_genre", "")
	i.public, i.legacy, i.tls = o.Bool("ice_public", false), o.Bool("legacy_icecast", false), o.Bool("tls", false)
	i.password, i.contentType = o.String("password", ""), o.String("content_type", "")
	i.program = o.String("user_agent", "")
}

// headers returns the headers that describe the station.
//
// Parameters:
//   - warn: shows a warning.
func (i *icecastOptions) headers(warn func(string)) string {
	public := "0"
	if i.public {
		public = "1"
	}
	var b strings.Builder
	for _, h := range [][2]string{
		{"Ice-Name", i.name}, {"Ice-Description", i.description}, {"Ice-URL", i.url}, {"Ice-Genre", i.genre}, {"Ice-Public", public},
	} {
		if strings.ContainsAny(h[1], "\r\n") {
			warn("The header " + h[0] + " must not contain a line break. The program does not send it.")
		} else if h[1] != "" {
			b.WriteString(h[0] + ": " + h[1] + "\r\n")
		}
	}
	return b.String()
}

// icecast sends audio to an internet radio server.
type icecast struct {
	avformat.Resource
	warn func(string) // It is nil after the examination of the first data.
}

// openIcecast opens "icecast://user:password@host:port/mountpoint".
//
// Parameters: refer to [avformat.Protocol].
func openIcecast(address string, a *avformat.Access) (avformat.Resource, error) {
	if a.Direction&avformat.ForReading != 0 {
		return nil, errors.New("the protocol icecast is only for output; read the station with the protocol http")
	}
	var o icecastOptions
	if err := a.ReadOptions("", o.read); err != nil {
		return nil, err
	}
	target := avformat.SplitAddress(address)
	if target.Path == "" || target.Path == "/" {
		return nil, errors.New("no mountpoint (path) specified")
	}
	user, password, found := target.Credentials()
	if user == "" {
		user = "source"
	}
	if !found {
		password = o.password
	} else if o.password != "" {
		a.Warn("Overwriting -password <pass> with URI password!")
	}
	target.User = url.UserPassword(user, password).String()
	target.Scheme = "http"
	if o.tls {
		target.Scheme = "https"
	}

	settings := map[string]string{
		"method": "PUT", "auth_type": "basic", "chunked_post": "0", "send_expect_100": "1", "headers": o.headers(a.Warn),
		"content_type": "audio/mpeg",
	}
	if o.legacy {
		settings["method"], settings["send_expect_100"] = "SOURCE", "-1"
	}
	if o.contentType != "" {
		settings["content_type"] = o.contentType
	}
	if o.program != "" {
		settings["user_agent"] = o.program
	}
	resource, err := a.With(avformat.ForWriting, settings).Open(target.String())
	if err != nil {
		return nil, err
	}
	i := &icecast{Resource: resource}
	if o.contentType == "" {
		i.warn = a.Warn
	}
	return i, nil
}

// Write implements [avformat.Resource]. It examines the first data, because the server needs the correct content type.
func (i *icecast) Write(p []byte) (int, error) {
	if i.warn != nil && len(p) >= 8 {
		message := "The program sends a format that Icecast does not officially support. It is possible that it does not operate."
		for _, format := range [][3]string{
			{"OggS", "Ogg", "application/ogg"}, {"OpusHead", "Opus", "audio/ogg"}, {"\x1A\x45\xDF\xA3", "WebM", "video/webm"},
		} {
			if bytes.HasPrefix(p, []byte(format[0])) {
				message = "The program sends " + format[1] + ", but not its content type. Use the option -content_type " + format[2]
			}
		}
		if id3 := bytes.HasPrefix(p, []byte("ID3")); !id3 && !(p[0] == 0xFF && p[1]&0xE0 == 0xE0) { // MP3 is the usual format.
			i.warn(message)
		}
		i.warn = nil
	}
	return i.Resource.Write(p)
}
