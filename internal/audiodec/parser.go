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

package audiodec

import "github.com/avsuite-go/ffmpeg/avcodec"

// BlockParser is a parser for streams whose frames all have the same size. It implements [avcodec.FrameParser].
type BlockParser struct {
	// Block returns the number of bytes in a block and its number of samples. The parser calls it one time. If the size is 0,
	// the parser does not change the data.
	Block func(stream *avcodec.Parameters) (size, samples int)

	avcodec.Combiner
	isReady       bool
	size, samples int
	remaining     int // The number of bytes of the present block that are in the next data.
}

// Parse implements [avcodec.FrameParser].
func (p *BlockParser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if !p.isReady {
		p.isReady = true
		p.size, p.samples = p.Block(stream)
		p.remaining = p.size
	}
	if p.size == 0 {
		return data, len(data)
	}
	frame, used = p.Split(parent, data, func(data []byte) int {
		if p.remaining > len(data) {
			p.remaining -= len(data)
			return avcodec.NotFound
		}
		end := p.remaining
		p.remaining = p.size
		return end
	})
	if frame != nil {
		parent.Duration = p.samples
	}
	return frame, used
}
