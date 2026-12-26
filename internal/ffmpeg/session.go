// Description of RTP sessions
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_mux.c in FFmpeg 9.1.

package ffmpeg

import (
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/rtp"
)

// isRTP tells if the output sends RTP packets.
func (f *outputFile) isRTP() bool { return f.format.Name == "rtp" }

// needsDescription tells if the program writes the description of the RTP outputs. It is necessary if all outputs are RTP outputs, or if
// the user gave the option -sdp_file.
func (c *conversion) needsDescription() bool {
	_, given := c.command.text("sdp_file")
	return given || !slices.ContainsFunc(c.outputs, func(f *outputFile) bool { return !f.isRTP() })
}

// describeSession writes the description of the RTP outputs to a file, or to the standard output.
func (c *conversion) describeSession() (err error) {
	var outputs []*avformat.Output
	for _, f := range c.outputs {
		if f.isRTP() {
			outputs = append(outputs, f.out)
		}
	}
	text, err := rtp.Describe(c.context, outputs)
	if err != nil {
		return err
	}
	path, given := c.command.text("sdp_file")
	if !given {
		_, err = fmt.Fprintf(c.stdout, "SDP:\n%s\n", text)
		return err
	}
	access := avformat.Access{Direction: avformat.ForWriting, Context: c.context}
	file, err := access.Open(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	_, err = io.WriteString(file, text)
	return err
}
