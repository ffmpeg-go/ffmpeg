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
	"runtime"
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

// authorityEnd returns the end of the scheme and the host in an address. The second result is false if the address has no
// host, for example the path of a file.
//
// Parameters:
//   - address: the address.
func authorityEnd(address string) (int, bool) {
	scheme := strings.IndexAny(address, ":/?#")
	if scheme < 0 || address[scheme] != ':' {
		scheme = -1
	}
	rest := address[scheme+1:]
	if !strings.HasPrefix(rest, "//") {
		return scheme + 1, false
	}
	if i := strings.IndexAny(rest[2:], "/?#"); i >= 0 {
		return scheme + 1 + 2 + i, true
	}
	return len(address), true
}

// onWindows tells if the paths of files can have drives and backslashes.
const onWindows = runtime.GOOS == "windows"

// isDrivePath tells if a path starts with a Windows drive or a network share, such as "C:\\".
//
// Parameters:
//   - path: the path.
func isDrivePath(path string) bool {
	isSeparator := func(c byte) bool { return c == '/' || c == '\\' }
	return onWindows && len(path) > 2 && (path[1] == ':' && isSeparator(path[2]) || isSeparator(path[0]) && isSeparator(path[1]))
}

// ResolveAddress returns the full address for an address in a file, such as a playlist.
//
// The parts ".." remove a directory only if the address has a host. In the path of a file, a directory can be a link, thus
// they stay in the path.
//
// Parameters:
//   - base: the address of the file.
//   - relative: the address in the file. It can be a full address.
func ResolveAddress(base, relative string) string {
	if isDrivePath(relative) {
		return relative
	}
	start, hasHost := authorityEnd(relative)
	path := relative[start:]
	if start > 0 {
		if strings.HasPrefix(relative, "//") {
			if scheme, _, found := strings.Cut(base, ":"); found && isProtocolName(scheme) {
				relative, start = scheme+":"+relative, start+len(scheme)+1
			}
		}
		if !hasHost {
			return relative
		}
		return relative[:start] + simplifyPath(path)
	}
	end, hasHost := authorityEnd(base)
	separators := "/"
	if onWindows && !hasHost && (isDrivePath(base) || end == 0 || strings.HasPrefix(base, "file:")) {
		separators = `/\`
	}
	if isDrivePath(base) {
		end = 0
	}
	directory := base[end:]
	switch {
	case strings.HasPrefix(path, "/"):
		directory = ""
	case strings.HasPrefix(path, "#"):
		directory, _, _ = strings.Cut(directory, "#")
	case path == "":
	default:
		directory = directory[:pathEnd(directory)]
		if path[0] != '?' {
			directory = directory[:strings.LastIndexAny(directory, separators)+1]
		}
	}
	if path = directory + path; hasHost && relative != "" {
		path = simplifyPath(path)
	}
	return base[:end] + path
}

// pathEnd returns the position of the query, or the length of the text.
//
// Parameters:
//   - path: the path with the query.
func pathEnd(path string) int {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		return i
	}
	return len(path)
}

// simplifyPath removes the parts "." and "..".
//
// Parameters:
//   - path: the path with the query.
func simplifyPath(path string) string {
	end := pathEnd(path)
	query := path[end:]
	if path = strings.TrimPrefix(path[:end], "/"); path == "" {
		if end > 0 {
			return "/" + query
		}
		return query
	}
	var parts []string
	for part := range strings.SplitAfterSeq(path, "/") {
		switch strings.TrimSuffix(part, "/") {
		case ".":
		case "..":
			parts = parts[:max(len(parts)-1, 0)]
		default:
			parts = append(parts, part)
		}
	}
	return "/" + strings.Join(parts, "") + query
}
