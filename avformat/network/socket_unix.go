// Socket options on Unix
// Copyright (c) 2007 The FFmpeg Project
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

// Ported to Go from libavformat/tcp.c and libavformat/udp.c in FFmpeg 9.1.

//go:build unix

package network

import "syscall"

// setOption sets an option of a socket that has a number as its value.
//
// Parameters:
//   - c: the socket.
//   - level, option, value: refer to setsockopt.
func setOption(c syscall.RawConn, level, option, value int) (err error) {
	controlErr := c.Control(func(fd uintptr) { err = syscall.SetsockoptInt(int(fd), level, option, value) })
	if controlErr != nil {
		return controlErr
	}
	return err
}

// setSegmentSize sets the largest size of a TCP segment.
//
// Parameters:
//   - c: the socket.
//   - size: the number of bytes.
func setSegmentSize(c syscall.RawConn, size int) error {
	return setOption(c, syscall.IPPROTO_TCP, syscall.TCP_MAXSEG, size)
}
