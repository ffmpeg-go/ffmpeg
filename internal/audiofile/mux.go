// The common part of the muxers for simple audio files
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

package audiofile

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// NewFile is a file that a muxer writes. It contains the functions of the format. A function can be nil.
type NewFile struct {
	*avformat.Writer
	Out     *avformat.Output
	Stream  *avformat.Stream // The only stream.
	Options *avutil.Options

	Header func()                        // Writes the header.
	Packet func(p *avcodec.Packet) error // Writes a packet. If it is nil, the file gets only the data of the packet.

	// End completes the file. Its parameter is the size of the file. Usually, it writes the size into the header.
	End func(size int64) error
	// SeekableEnd is similar to End, but a file that is not seekable stays without a change.
	SeekableEnd func(size int64) error
}

// ErrNotSeekable is the error of a format that must write the header again at the end.
var ErrNotSeekable = errors.New("the format needs an output that is seekable")

// MustSeek returns an error if the output cannot go back to the header.
func (f *NewFile) MustSeek() error {
	if !f.Seekable() {
		return ErrNotSeekable
	}
	return nil
}

// LimitChannels returns an error if the stream has too many channels.
//
// Parameters:
//   - most: the largest number of channels.
func (f *NewFile) LimitChannels(most int) error {
	if channels := f.Stream.Layout.Channels; channels > most {
		return fmt.Errorf("the format supports only %d channels, but the stream has %d", most, channels)
	}
	return nil
}

// Patch replaces a number in the header, and goes back to the end of the file.
//
// Parameters:
//   - position: the position of the number.
//   - write: writes the number.
func (f *NewFile) Patch(position int64, write func()) {
	end := f.Tell()
	f.SeekTo(position)
	write()
	f.SeekTo(end)
}

// WriteHeader implements [avformat.Muxer].
func (f *NewFile) WriteHeader() error {
	if f.Header != nil {
		f.Header()
	}
	return nil
}

// WritePacket implements [avformat.Muxer].
func (f *NewFile) WritePacket(p *avcodec.Packet) error {
	if f.Packet != nil {
		return f.Packet(p)
	}
	f.Write(p.Data)
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (f *NewFile) WriteTrailer() error {
	switch {
	case f.End != nil:
		return f.End(f.Tell())
	case f.SeekableEnd != nil && f.Seekable():
		return f.SeekableEnd(f.Tell())
	}
	return nil
}

// RegisterMuxer adds a format to the list of muxers. A file has only one audio stream.
//
// Parameters:
//   - d: the description of the format, without its function New.
//   - create: examines the stream, reads the options and sets the functions of the file. If it is nil, the file contains only
//     the data of the packets.
func RegisterMuxer(d avformat.MuxerDescriptor, create func(f *NewFile) error) {
	d.OneStreamPerType = true
	d.New = func(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
		f := &NewFile{Writer: out.Writer, Out: out, Stream: out.Streams[0], Options: options}
		if create == nil {
			return f, nil
		}
		return f, create(f)
	}
	avformat.RegisterMuxer(&d)
}
