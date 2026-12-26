// Buffered file I/O
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavformat/file.c in FFmpeg 9.1.

// Package file contains the protocols for files, pipes and file descriptors.
package file

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
)

func init() {
	avformat.RegisterProtocol(&avformat.Protocol{Name: "file", Open: openFile, Allowed: "file,crypto,data"})
	avformat.RegisterProtocol(&avformat.Protocol{Name: "pipe", Open: openPipe, Allowed: "crypto,data"})
	avformat.RegisterProtocol(&avformat.Protocol{Name: "fd", Open: openDescriptor, Allowed: "crypto,data"})
}

// resource is an open file or pipe.
type resource struct {
	*os.File
	seekable bool
	keep     bool // True for the standard streams, which stay open.
}

// Close closes the file.
func (r *resource) Close() error {
	if r.keep {
		return nil
	}
	return r.File.Close()
}

// Seekable tells if Seek operates.
func (r *resource) Seekable() bool { return r.seekable }

// Size returns the number of bytes in the file, or -1 if it is not known.
func (r *resource) Size() int64 {
	if info, err := r.Stat(); r.seekable && err == nil {
		return info.Size()
	}
	return -1
}

// openFile opens a path. The prefix "file:" is optional.
//
// Parameters: refer to [avformat.Protocol].
func openFile(address string, a *avformat.Access) (avformat.Resource, error) {
	path := strings.TrimPrefix(address, "file:")
	var f *os.File
	var err error
	if isOutput(a) {
		f, err = os.Create(path)
	} else {
		f, err = os.Open(path)
	}
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && info.IsDir() {
		err = fmt.Errorf("%s is a directory", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return &resource{File: f, seekable: info.Mode()&fs.ModeNamedPipe == 0}, nil
}

// openPipe opens "pipe:" or "pipe:NUMBER". The number is a file descriptor. A pipe is never seekable.
//
// Parameters: refer to [avformat.Protocol].
func openPipe(address string, a *avformat.Access) (avformat.Resource, error) {
	number := strings.TrimPrefix(address, "pipe:")
	if number == "" {
		return &resource{File: standardStream(isOutput(a)), keep: true}, nil
	}
	descriptor, err := strconv.ParseUint(number, 10, 31)
	if err != nil {
		return nil, fmt.Errorf("%q is not a file descriptor", number)
	}
	f := os.NewFile(uintptr(descriptor), address)
	if f == nil {
		return nil, fmt.Errorf("file descriptor %d is not open", descriptor)
	}
	return &resource{File: f, keep: descriptor <= 2}, nil
}

// openDescriptor opens "fd:", which is the standard input or output. It is seekable if it is a file.
//
// Parameters: refer to [avformat.Protocol].
func openDescriptor(address string, a *avformat.Access) (avformat.Resource, error) {
	if address != "fd:" {
		return nil, errors.New("the fd protocol does not support a file descriptor in the address")
	}
	f := standardStream(isOutput(a))
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return &resource{File: f, seekable: info.Mode().IsRegular(), keep: true}, nil
}

// isOutput tells if the program writes to the resource.
//
// Parameters:
//   - a: refer to [avformat.Protocol].
func isOutput(a *avformat.Access) bool { return a.Direction&avformat.ForWriting != 0 }

// standardStream returns the standard output or the standard input.
//
// Parameters:
//   - write: true for the output.
func standardStream(write bool) *os.File {
	if write {
		return os.Stdout
	}
	return os.Stdin
}
