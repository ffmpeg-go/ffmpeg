// pictures from files for filters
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

// Ported to Go from libavfilter/lavfutils.c in FFmpeg 9.1.

// Package stillimage reads one picture from a file. The filters use it for masks and backgrounds.
package stillimage

import (
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Load returns the first picture of a file. The program must have the demuxer and the decoder for the file.
//
// Parameters:
//   - name: the address of the file.
func Load(name string) (*avutil.Frame, error) {
	picture, err := load(name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return picture, nil
}

// load is [Load] without the name of the file in the errors.
//
// Parameters:
//   - name: the address of the file.
func load(name string) (picture *avutil.Frame, err error) {
	file, err := avformat.OpenInput(name, avformat.InputOptions{})
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stream := file.BestStream(avcodec.Video, -1)
	if stream == nil {
		return nil, errors.New("the file has no video stream")
	}
	descriptor, err := avcodec.FindDecoder(stream.ID)
	if err != nil {
		return nil, err
	}
	parameters := stream.Parameters
	decoder, err := avcodec.OpenDecoder(descriptor, &parameters, stream.TimeBase, avutil.NewOptions(nil))
	if err != nil {
		return nil, err
	}
	defer avcodec.Close(decoder)
	keep := func(frame *avutil.Frame) error {
		if picture == nil {
			picture = frame.Take()
			picture.ApplyCrop(true)
		}
		return nil
	}
	for picture == nil {
		var packet avcodec.Packet
		if err := file.ReadPacket(&packet); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		if packet.Stream == stream.Index {
			err = decoder.Decode(&packet, keep)
		}
		packet.Release()
		if err != nil {
			return nil, err
		}
	}
	if picture == nil {
		// The decoder can still have pictures.
		if err := decoder.Decode(nil, keep); err != nil {
			return nil, err
		}
	}
	if picture == nil {
		return nil, errors.New("the file has no picture")
	}
	return picture, nil
}
