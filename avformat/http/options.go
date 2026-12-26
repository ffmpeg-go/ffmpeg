// Options of the HTTP protocol
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/http.c in FFmpeg 9.1.

// Package http contains the protocols http and https, which read and write files on web servers, and the protocol icecast,
// which sends audio to an internet radio server.
package http

import (
	"encoding/hex"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/httpauth"
)

func init() {
	names := slices.Concat(avformat.OptionNames(new(options).read), network.TLSOptionNames, network.TCPOptionNames)
	const allowed = "http,https,tls,rtp,tcp,udp,crypto,httpproxy"
	avformat.RegisterProtocol(&avformat.Protocol{Name: "http", Options: names, Allowed: allowed + ",data", Open: open})
	avformat.RegisterProtocol(&avformat.Protocol{Name: "https", Options: names, Allowed: allowed, Open: open})
}

// options has the options of the protocol.
type options struct {
	seekable   int // 0 is never, 1 is always, and -1 examines the answer of the server.
	proxy      string
	headers    string // More header lines. Each line ends with CR and LF.
	method     string
	userAgent  string
	referer    string
	cookies    string // The values of the header Set-Cookie, with a line feed between them.
	authMethod httpauth.Method
	icy        bool // Ask for the metadata of an internet radio station.

	contentType string
	chunked     bool
	postData    []byte
	expect      int // The value of the option send_expect_100. It is -1 if the user did not give it.

	offset, end        int64 // The part of the file to read. If end is zero, there is no limit.
	keepAlive          int   // -1 keeps the connection only for the requests for a part of the file.
	requestSize        int64 // The size of the parts, or zero to read the file with one request.
	initialRequestSize int64 // The same before the first seek operation.
	shortSeek          int
	maxRedirects       int
	listen             int

	retry
}

// retry has the options that tell when to connect again.
type retry struct {
	onEarlyEnd     bool
	atEnd          bool
	onNetworkError bool
	streamed       bool // Also connect again if the program cannot continue at the same position.
	codes          []string
	useRetryAfter  bool
	largestDelay   time.Duration
	largestTotal   time.Duration
	attempts       int // The largest number of attempts, or -1.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (h *options) read(o *avutil.Options) {
	size := func(name string) int64 { return int64(o.Int(name, 0, 0, math.MaxInt64)) }
	h.seekable = o.AutoBool("seekable")
	h.proxy, h.headers, h.method = o.String("http_proxy", ""), o.String("headers", ""), o.String("method", "")
	h.userAgent, h.referer = o.String("user_agent", avformat.EncoderName), o.String("referer", "")
	h.cookies, h.icy = o.String("cookies", ""), o.Bool("icy", true)
	h.authMethod = avutil.Choice(o, "auth_type", httpauth.None, map[string]httpauth.Method{
		"none": httpauth.None, "basic": httpauth.Basic,
	})
	h.contentType, h.chunked = o.String("content_type", ""), o.Bool("chunked_post", true)
	h.postData = avutil.Option(o, "post_data", nil, hex.DecodeString)
	h.expect = o.AutoBool("send_expect_100")
	h.offset, h.end = size("offset"), size("end_offset")
	h.keepAlive = o.AutoBool("multiple_requests")
	h.requestSize, h.initialRequestSize = size("request_size"), size("initial_request_size")
	h.shortSeek = o.Int("short_seek_size", 0, 0, math.MaxInt32)
	h.maxRedirects = o.Int("max_redirects", 8, 0, math.MaxInt32)
	h.listen = o.Int("listen", 0, 0, 2)

	const mostSeconds = math.MaxUint32 / 1_000_000
	seconds := func(name string, value int) time.Duration {
		return time.Duration(o.Int(name, value, 0, mostSeconds)) * time.Second
	}
	h.onEarlyEnd, h.atEnd = o.Bool("reconnect", false), o.Bool("reconnect_at_eof", false)
	h.onNetworkError, h.streamed = o.Bool("reconnect_on_network_error", false), o.Bool("reconnect_streamed", false)
	h.codes = strings.Split(o.String("reconnect_on_http_error", ""), ",")
	h.useRetryAfter = o.Bool("respect_retry_after", true)
	h.largestDelay, h.largestTotal = seconds("reconnect_delay_max", 120), seconds("reconnect_delay_total_max", 256)
	h.attempts = o.Int("reconnect_max_retries", -1, -1, math.MaxInt32)
}

// open opens "http://host/path" or "https://host/path".
//
// Parameters: refer to [avformat.Protocol].
func open(address string, a *avformat.Access) (avformat.Resource, error) {
	var o options
	// The question mark in an address starts the query of the server, not the options.
	if err := a.ReadOptions("", o.read); err != nil {
		return nil, err
	}
	if o.headers != "" && !strings.HasSuffix(o.headers, "\r\n") {
		a.Warn("No trailing CRLF found in HTTP header. Adding it.")
		o.headers += "\r\n"
	}
	if o.listen > 0 {
		return listen(address, &o, a)
	}
	s, err := newSession(address, &o, a)
	if err != nil {
		return nil, err
	}
	if a.Direction&avformat.ForReading == 0 {
		return newUpload(s)
	}
	return newDownload(s)
}
