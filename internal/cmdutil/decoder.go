// Names of decoders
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

package cmdutil

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// FindDecoder finds a decoder from its name or from the name of its codec. If the port knows the codec, but does not have
// its decoder, the program can still select the codec. Then only the start of the decoder gives an error.
//
// Parameters:
//   - name: the name.
func FindDecoder(name string) (*avcodec.DecoderDescriptor, error) {
	decoder, err := avcodec.DecoderByName(name)
	if err == nil {
		return decoder, nil
	}
	id := avcodec.ID(name)
	if byID, idErr := avcodec.FindDecoder(id); idErr == nil {
		return byID, nil
	}
	info := id.Info()
	if info.Type == avcodec.Unknown {
		return nil, err
	}
	return &avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: name, LongName: info.LongName, ID: id, Type: info.Type},
		New: func(*avcodec.Parameters, *avutil.Options) (avcodec.Decoder, error) {
			return nil, fmt.Errorf("decoder %s: %w", name, avutil.ErrUnsupported)
		},
	}, nil
}
