// RTMP network protocol
// Copyright (c) 2009 Konstantin Shishkov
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

// Ported to Go from libavformat/rtmpproto.c in FFmpeg 9.1.

package rtmp

import (
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/network"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the ports that the protocols use if the address has no port.
const (
	defaultPort       = 1935
	defaultSecurePort = 443
)

func init() {
	names := slices.Concat(avformat.OptionNames(new(options).read), network.TLSOptionNames, network.TCPOptionNames)
	for _, name := range []string{"rtmp", "rtmpe", "rtmps", "rtmpt", "rtmpte", "rtmpts"} {
		avformat.RegisterProtocol(&avformat.Protocol{Name: name, Options: names, Open: open})
	}
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "ffrtmphttp", Options: []string{"ffrtmphttp_tls"}, Allowed: "https,http,tcp,tls", Open: openTunnel,
	})
	avformat.RegisterProtocol(&avformat.Protocol{
		Name: "ffrtmpcrypt", Options: []string{"ffrtmpcrypt_tunneling"}, Open: openCrypt,
	})
}

// options has the options of the protocols.
type options struct {
	app, playPath   string // The name of the application and of the stream on the server.
	subscribe       string
	flashVersion    string
	pageAddress     string
	targetAddress   string
	playerAddress   string
	verifyAddress   string // The address of the Flash player for the verification.
	playerDigest    []byte
	playerSize      int
	extra           string   // The values that follow the command to connect.
	codecs          []string // The new codecs that the program can send.
	bufferTime      int      // In milliseconds.
	live            int
	listen, noDelay bool
	listenTime      int // The longest wait for a client in seconds, or a value that is not positive.
}

// These are the special values of the option rtmp_live. The other values are a time in seconds.
const (
	liveOrRecorded = -2
	onlyLive       = -1
	onlyRecorded   = 0
)

// read reads the options.
//
// Parameters:
//   - o: the options.
func (r *options) read(o *avutil.Options) {
	r.app, r.playPath, r.subscribe = o.String("rtmp_app", ""), o.String("rtmp_playpath", ""), o.String("rtmp_subscribe", "")
	r.flashVersion, r.pageAddress = o.String("rtmp_flashver", ""), o.String("rtmp_pageurl", "")
	r.targetAddress, r.extra = o.String("rtmp_tcurl", ""), o.String("rtmp_conn", "")
	r.playerAddress, r.verifyAddress = o.String("rtmp_swfurl", ""), o.String("rtmp_swfverify", "")
	r.playerDigest = avutil.Option(o, "rtmp_swfhash", nil, hex.DecodeString)
	r.playerSize = o.Int("rtmp_swfsize", 0, 0, math.MaxInt32)
	r.codecs = avutil.Option(o, "rtmp_enhanced_codecs", nil, parseCodecs)
	r.bufferTime = o.Int("rtmp_buffer", 3000, 0, math.MaxInt32)
	r.live = o.NamedInt("rtmp_live", liveOrRecorded, math.MinInt32, math.MaxInt32, map[string]int{
		"any": liveOrRecorded, "live": onlyLive, "recorded": onlyRecorded,
	})
	r.listenTime = o.Int("timeout", -1, math.MinInt32, math.MaxInt32)
	for _, name := range []string{"rtmp_listen", "listen"} {
		r.listen = o.Int(name, 0, math.MinInt32, math.MaxInt32) != 0 || r.listen
	}
	r.listen = r.listen || r.listenTime > 0
	r.noDelay = o.Bool("tcp_nodelay", false)
	// The tunnel always sends all data that waits in one request, thus this option has no function here.
	o.Int("rtmp_flush_interval", 10, 0, math.MaxInt32)
}

// parseCodecs reads the list of the codecs that the program can send.
//
// Parameters:
//   - text: the codes of the codecs, with commas between them.
func parseCodecs(text string) ([]string, error) {
	if text == "" {
		return nil, nil
	}
	known := []string{"ac-3", "av01", "avc1", "ec-3", "fLaC", "hvc1", "vvc1", ".mp3", "mp4a", "Opus", "vp09"}
	codecs := strings.Split(text, ",")
	for _, codec := range codecs {
		if !slices.Contains(known, codec) {
			return nil, fmt.Errorf("the codec %q is not one of %v", codec, known)
		}
	}
	return codecs, nil
}

// open opens "rtmp://host:port/application/stream".
//
// Parameters: refer to [avformat.Protocol].
func open(address string, a *avformat.Access) (avformat.Resource, error) {
	s := &session{access: a, target: avformat.SplitAddress(address), plays: a.Direction&avformat.ForWriting == 0}
	// The question mark in an address is a part of the name of the stream.
	if err := a.ReadOptions("", s.options.read); err != nil {
		return nil, err
	}
	if path, _, found := strings.Cut(s.target.Path, " "); found {
		a.Warn("The program does not support the parameters after a space in an RTMP address. Use the options.")
		s.target.Path = path
	}
	if s.listen && s.target.Scheme != "rtmp" {
		return nil, fmt.Errorf("the option listen is not available for %s", s.target.Scheme)
	}
	if err := s.open(); err != nil {
		return nil, err
	}
	if s.plays {
		return newPlayer(s)
	}
	return newPublisher(s), nil
}

// dial opens the connection for the messages.
func (s *session) dial() (avformat.Resource, error) {
	lower := avformat.Address{Scheme: "tcp", Host: s.target.Host, Port: s.target.Port}
	options := map[string]string{
		"timeout": "-1", // This protocol uses the option with a different meaning.
		"listen":  "0", "tcp_nodelay": strconv.FormatBool(s.noDelay),
	}
	port := defaultPort
	switch s.target.Scheme {
	case "rtmpt", "rtmpts":
		lower.Scheme = "ffrtmphttp"
		options["ffrtmphttp_tls"] = strconv.FormatBool(s.target.Scheme == "rtmpts")
	case "rtmpe", "rtmpte":
		lower.Scheme = "ffrtmpcrypt"
		options["ffrtmpcrypt_tunneling"] = strconv.FormatBool(s.target.Scheme == "rtmpte")
	case "rtmps":
		lower.Scheme, port = "tls", defaultSecurePort
		fallthrough
	default:
		if lower.Port < 0 {
			lower.Port = port
		}
		if s.listen {
			options["listen"], options["listen_timeout"] = "1", strconv.Itoa(max(s.listenTime*1000, -1))
		}
	}
	s.target.Port = lower.Port
	return s.access.With(avformat.ForReading|avformat.ForWriting, options).Open(lower.String())
}

// splitPath divides the path of an address into the name of the application and the name of the stream. The application is
// usually the first part or the first two parts of the path.
//
// Parameters:
//   - path: the path.
//   - app: the name of the application from the user, or empty.
func splitPath(path, app string) (application, stream string) {
	rest := strings.TrimPrefix(path, "/")
	_, query, _ := strings.Cut(path, "?")
	if strings.Contains(query, "slist=") {
		_, stream, _ = strings.Cut(path, "slist=")
		stream, _, _ = strings.Cut(stream, "&")
		application = rest
	} else if name, found := strings.CutPrefix(path, "/ondemand/"); found {
		application, stream = "ondemand", name
	} else if first, after, found := strings.Cut(rest, "/"); found {
		application, stream = first, after
		// A colon shows that the stream starts, for example in "application/mp4:directory/name".
		if second, name, found := strings.Cut(after, "/"); found && !strings.Contains(second, ":") {
			application, stream = first+"/"+second, name
		}
	} else if app != "" {
		stream = rest // The user gave the application, thus the address has only the stream.
	} else {
		application = rest
	}
	if app != "" {
		application = app
	}
	if !strings.Contains(stream, ":") && (strings.HasSuffix(stream, ".f4v") || strings.HasSuffix(stream, ".mp4")) {
		return application, "mp4:" + stream
	}
	return application, strings.TrimSuffix(stream, ".flv")
}
