// Data URIs
// Copyright (c) 2012 Nicolas George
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

// Ported to Go from libavformat/data_uri.c in FFmpeg 9.1.

package file

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
)

func init() { avformat.RegisterProtocol(&avformat.Protocol{Name: "data", Open: openData}) }

// stream is a resource in memory that is not seekable.
type stream struct {
	avformat.Resource
	contentType string
}

// Seekable implements [avformat.Resource].
func (stream) Seekable() bool { return false }

// ContentType implements [avformat.TypedResource].
func (s stream) ContentType() string { return s.contentType }

// openData opens an address that contains the data, such as "data:text/plain;base64,QUJD".
//
// Parameters: refer to [avformat.Protocol].
func openData(address string, a *avformat.Access) (avformat.Resource, error) {
	if isOutput(a) {
		return nil, errors.New("the data protocol is only for inputs")
	}
	header, text, found := strings.Cut(strings.TrimPrefix(address, "data:"), ",")
	if !found {
		return nil, errors.New("the address has no comma before the data")
	}
	contentType, options, _ := strings.Cut(header, ";")
	if header != "" && !strings.Contains(contentType, "/") {
		return nil, fmt.Errorf("invalid content type %q", contentType)
	}
	data := []byte(text)
	for option := range strings.SplitSeq(options, ";") {
		if !strings.EqualFold(option, "base64") {
			continue
		}
		var err error
		if data, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(text, "=")); err != nil {
			return nil, fmt.Errorf("the data in the address: %w", err)
		}
	}
	return stream{avformat.NewMemoryResource(data), contentType}, nil
}
