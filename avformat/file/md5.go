// Copyright (c) 2010 Mans Rullgard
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

// Ported to Go from libavformat/md5proto.c in FFmpeg 9.1.

package file

import (
	"crypto/md5"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
)

func init() { avformat.RegisterProtocol(&avformat.Protocol{Name: "md5", Open: openMD5}) }

// digest calculates the MD5 checksum of an output. It writes only this checksum.
type digest struct {
	hash.Hash
	access  *avformat.Access
	address string // The destination of the checksum, or empty for the standard output.
}

// openMD5 opens "md5:" or "md5:ADDRESS".
//
// Parameters: refer to [avformat.Protocol].
func openMD5(address string, a *avformat.Access) (avformat.Resource, error) {
	if !isOutput(a) {
		return nil, errors.New("the md5 protocol is only for outputs")
	}
	return &digest{md5.New(), a, strings.TrimPrefix(address, "md5:")}, nil
}

// Close writes the checksum.
func (d *digest) Close() error {
	address := d.address
	if address == "" {
		address = "pipe:"
	}
	out, err := d.access.Open(address)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%x\n", d.Sum(nil))
	return errors.Join(err, out.Close())
}

// Read implements [avformat.Resource].
func (d *digest) Read([]byte) (int, error) { return 0, io.EOF }

// Seek implements [avformat.Resource].
func (d *digest) Seek(int64, int) (int64, error) { return 0, errors.ErrUnsupported }

// Seekable implements [avformat.Resource].
func (d *digest) Seekable() bool { return false }

// Size returns -1, because the resource does not keep the data. It replaces the method of the hash function.
func (d *digest) Size() int64 { return -1 }
