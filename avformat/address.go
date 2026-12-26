// Addresses of resources
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
// Copyright (c) 2020 Nicolas George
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

// Ported to Go from libavformat/url.c and libavformat/utils.c in FFmpeg 9.1.

package avformat

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Address contains the parts of an address, such as "http://user:password@host:80/path?query".
type Address struct {
	Scheme string
	User   string // The name and the password, as they are in the address.
	Host   string // An IPv6 address has no brackets here.
	Port   int    // It is -1 if the address does not have it.
	Path   string // The rest of the address, with the query.
}

// SplitAddress divides an address into its parts. It never fails, because a user can give an address that does not
// follow the standards.
//
// Parameters:
//   - text: the address.
func SplitAddress(text string) Address {
	a := Address{Port: -1}
	scheme, rest, found := strings.Cut(text, ":")
	if !found {
		a.Path = text // It is the name of a file.
		return a
	}
	a.Scheme = scheme
	rest = strings.TrimPrefix(strings.TrimPrefix(rest, "/"), "/")
	host := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		host, a.Path = rest[:i], rest[i:]
	}
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		a.User, host = host[:i], host[i+1:]
	}
	port := ""
	if inner, after, closed := strings.Cut(strings.TrimPrefix(host, "["), "]"); closed && host[0] == '[' {
		host, port = inner, strings.TrimPrefix(after, ":")
	} else if i := strings.IndexByte(host, ':'); i >= 0 {
		host, port = host[:i], host[i+1:]
	}
	a.Host = host
	if number, err := strconv.ParseUint(port, 10, 16); err == nil {
		a.Port = int(number)
	}
	return a
}

// HostPort returns the host and the port in the form that a connection needs. The port is optional.
func (a *Address) HostPort() string {
	switch {
	case a.Port >= 0:
		return net.JoinHostPort(a.Host, strconv.Itoa(a.Port))
	case strings.Contains(a.Host, ":"):
		return "[" + a.Host + "]"
	}
	return a.Host
}

// String returns the full address.
func (a *Address) String() string {
	user := a.User
	if user != "" {
		user += "@"
	}
	return a.Scheme + "://" + user + a.HostPort() + a.Path
}

// Credentials returns the name and the password of the user without the escape sequences. The last result is false if the
// address has no password.
func (a *Address) Credentials() (name, password string, found bool) {
	name, password, found = strings.Cut(a.User, ":")
	for _, text := range []*string{&name, &password} {
		if plain, err := url.PathUnescape(*text); err == nil {
			*text = plain
		}
	}
	return name, password, found
}
