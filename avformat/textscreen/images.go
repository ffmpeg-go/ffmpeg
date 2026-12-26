// Muxer for pictures in a terminal
// Copyright (c) 2026 Zhao Zhili <quinkblack@foxmail.com>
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

// Ported to Go from libavformat/iterm2enc.c in FFmpeg 9.1.

package textscreen

import (
	"encoding/base64"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	escape    = "\x1B"
	endOfText = escape + `\`

	startOfFrame = escape + "[?2026h" + escape + "7" + escape + "[H" // Start the synchronized output, keep the position of the cursor, and go to the first line.
	endOfFrame   = escape + "8" + escape + "[?2026l"
	lastLine     = escape + "[999H"

	// largestPart is the largest number of characters in one command. A terminal ignores commands of 1 MiB or more.
	largestPart = 1<<20 - 4096
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "iterm2", LongName: "iTerm2 inline image protocol", Options: []string{"display_width", "display_height", "keep_aspect", "tmux"},
		},
		VideoCodec: avcodec.MJPEG, OneStreamPerType: true, NoTimestamps: true, NoDimensions: true, New: newImages,
	})
}

// images shows pictures in a terminal with the commands of iTerm2. Other terminals also know these commands.
type images struct {
	avformat.RawMuxer
	properties    string // The part of the command that is the same for all pictures.
	before, after string // The characters around a command.
}

// newImages reads the options.
//
// Parameters:
//   - out: the output.
//   - options: the private options: the size on the screen, and the terminal multiplexer.
func newImages(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &images{RawMuxer: avformat.RawMuxer{Out: out}, before: escape + "]1337;", after: "\a"}
	if width := options.String("display_width", ""); width != "" {
		m.properties += ";width=" + width
	}
	if height := options.String("display_height", ""); height != "" {
		m.properties += ";height=" + height
	}
	if !options.Bool("keep_aspect", true) {
		m.properties += ";preserveAspectRatio=0"
	}
	if options.Bool("tmux", false) {
		// The program tmux sends the contents of this command to the terminal.
		m.before, m.after = escape+"Ptmux;"+escape+m.before, m.after+endOfText
	}
	return m, nil
}

// command writes one command.
//
// Parameters:
//   - text: the command.
func (m *images) command(text string) {
	m.Out.Writer.WriteString(m.before + text + m.after)
}

// WritePacket implements [avformat.Muxer].
func (m *images) WritePacket(p *avcodec.Packet) error {
	w := m.Out.Writer
	w.WriteString(startOfFrame)
	m.command(fmt.Sprintf("MultipartFile=inline=1;size=%d%s", len(p.Data), m.properties))
	for part := range slices.Chunk([]byte(base64.StdEncoding.EncodeToString(p.Data)), largestPart) {
		m.command("FilePart=" + string(part))
	}
	m.command("FileEnd")
	w.WriteString(endOfFrame)
	return w.Flush() // The terminal must show the picture now.
}

// WriteTrailer implements [avformat.Muxer].
func (m *images) WriteTrailer() error {
	m.Out.Writer.WriteString(lastLine + "\n")
	return nil
}
