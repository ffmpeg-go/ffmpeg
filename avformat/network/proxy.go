// Tunnel through an HTTP proxy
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

// Ported to Go from libavformat/http.c and libavformat/network.c in FFmpeg 9.1.

package network

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/httpauth"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{Name: "httpproxy", Options: TCPOptionNames, Open: openProxy})
}

// ProxyFor returns the address of the HTTP proxy for a host, or an empty text.
//
// Parameters:
//   - given: the proxy from the options of the user. If it is empty, the variable http_proxy has the address.
//   - host: the host. The variable no_proxy lists the hosts that need no proxy.
func ProxyFor(given, host string) string {
	proxy := cmp.Or(given, os.Getenv("http_proxy"))
	if !strings.HasPrefix(proxy, "http://") {
		return ""
	}
	excluded := strings.FieldsFunc(os.Getenv("no_proxy"), func(r rune) bool { return r == ',' || r == ' ' })
	for _, pattern := range excluded {
		domain := strings.TrimPrefix(strings.TrimPrefix(pattern, "*"), ".")
		if pattern == "*" || host == domain || strings.HasSuffix(host, "."+domain) {
			return ""
		}
	}
	return proxy
}

// startedConn is a connection whose first bytes the program read already.
type startedConn struct {
	net.Conn
	all io.Reader
}

// Read implements [net.Conn].
func (c *startedConn) Read(p []byte) (int, error) { return c.all.Read(p) }

// openProxy opens "httpproxy://user:password@proxy:port/host:port". The proxy then connects to the host.
//
// Parameters: refer to [avformat.Protocol].
func openProxy(address string, a *avformat.Access) (avformat.Resource, error) {
	proxy := avformat.SplitAddress(address)
	target := strings.TrimPrefix(proxy.Path, "/")
	if strings.ContainsFunc(target, func(r rune) bool { return r <= ' ' || r == 0x7F }) {
		return nil, errors.New("the address behind the proxy is not correct")
	}
	if proxy.Port < 0 {
		proxy.Port = 80
	}
	var auth httpauth.State
	for attempt := 0; ; attempt++ {
		conn, err := Dial("tcp://"+proxy.HostPort(), a, nil)
		if err != nil {
			return nil, err
		}
		status, err := requestTunnel(conn, &proxy, target, &auth)
		if err == nil && status.StatusCode/100 == 2 {
			return conn, nil
		}
		conn.Close()
		if err != nil {
			return nil, fmt.Errorf("HTTP proxy: %w", err)
		}
		// The first answer of the proxy tells which type of password it needs.
		if status.StatusCode != http.StatusProxyAuthRequired || attempt > 0 && !auth.Stale || attempt > 2 || auth.Method == httpauth.None {
			return nil, fmt.Errorf("the HTTP proxy gave the status %s", status.Status)
		}
	}
}

// requestTunnel asks a proxy to connect to a host.
//
// Parameters:
//   - conn: the connection to the proxy.
//   - proxy: the address of the proxy.
//   - target: the host and the port.
//   - auth: the information about the password. The function changes it.
func requestTunnel(conn *Stream, proxy *avformat.Address, target string, auth *httpauth.State) (*http.Response, error) {
	request := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
	if user, password, found := proxy.Credentials(); found {
		if header := auth.Header(user, password, target, http.MethodConnect); header != "" {
			request += "Proxy-Authorization: " + header + "\r\n"
		}
	}
	if _, err := conn.Write([]byte(request + "\r\n")); err != nil {
		return nil, err
	}
	buffer := bufio.NewReader(conn)
	response, err := http.ReadResponse(buffer, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return nil, err
	}
	if n := buffer.Buffered(); n > 0 {
		start, _ := buffer.Peek(n)
		conn.Conn = &startedConn{conn.Conn, io.MultiReader(bytes.NewReader(start), conn.Conn)}
	}
	for _, header := range response.Header.Values("Proxy-Authenticate") {
		auth.Challenge(header)
	}
	return response, nil
}
