// The demuxer for raw DV files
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

// Ported to Go from libavformat/dv.c in FFmpeg 9.1.

// Package dv contains the demuxer for DV files. The demuxers for other formats use its [Splitter] for DV frames.
package dv

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/dv"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "dv", LongName: "DV (Digital Video)", Extensions: []string{"dv", "dif"}},
		Probe:      probe, Open: open,
	})
}

// These are the first bytes of a header block, and of the two blocks after it.
const (
	headerBlock     = 0x1F07003F
	headerMask      = 0xFFFFFF7F // The flag for 50 fields can be different.
	subcodeBlock    = 0x003F0700
	subcodeBlock1   = 0xFF3F0700
	subcodeBlock2   = 0xFF3F0701
	timecodeSection = 3 * blockSize
)

// probe examines the start of a file. Refer to [avformat.DemuxerDescriptor].
func probe(start []byte) int {
	marker, matches, weak, atStart := 0, 0, 0, false
	for i := range max(len(start)-4, 0) {
		state := binary.BigEndian.Uint32(start[i:])
		if state&0x0007F840 != 0x00070000 {
			continue
		}
		if state&0xFF07FF7F == headerBlock {
			// This is a header with any number of the segment. A frame has a minimum of 10 of them.
			weak++
			if state&headerMask == headerBlock {
				matches++
				atStart = atStart || i == 0
			}
		}
		if state == subcodeBlock || state == subcodeBlock1 {
			marker = i
		}
		if state == subcodeBlock2 && i-marker == blockSize {
			matches++
		}
	}
	if matches == 0 || len(start)/matches >= 1<<20 {
		return 0
	}
	if matches > 4 || atStart || weak >= 10 && len(start)/weak < 24000 {
		return avformat.ProbeScoreMax * 3 / 4 // A QuickTime file can also contain DV frames.
	}
	return avformat.ProbeScoreMax / 4
}

// demuxer reads DV files.
type demuxer struct {
	in       *avformat.Input
	splitter *Splitter
	start    int64
	frame    []byte // The last frame. If the last frame of the file is short, its end has the data of the frame before it.
}

// open reads the header. Refer to [avformat.DemuxerDescriptor].
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in, splitter: NewSplitter(in)}
	if err := d.findStart(); err != nil {
		return nil, err
	}
	d.start = in.Reader.Tell()
	header := in.Reader.Peek(dv.ProfileSize)
	d.splitter.profile = dv.FrameProfile(nil, header)
	if d.splitter.profile == nil {
		in.Warn("Can't determine profile of DV input stream.")
		return nil, avutil.ErrInvalidData
	}
	in.SetBitRate(bitRate(d.splitter.profile))
	d.frame = make([]byte, 0, d.splitter.profile.FrameSize)
	d.frame = append(d.frame, header...)
	if in.Reader.Seekable() {
		if text, ok := d.splitter.Timecode(header[:timecodeSection]); ok {
			in.Metadata.Set("timecode", text)
		} else {
			in.Warn("Detected timecode is invalid")
		}
	}
	return d, nil
}

// findStart goes to the first header block.
func (d *demuxer) findStart() error {
	r, marker := d.in.Reader, int64(0)
	for state := r.Big32(); state&headerMask != headerBlock; state = state<<8 | uint32(r.Byte()) {
		if r.EOF() {
			d.in.Warn("Cannot find DV header.")
			return avutil.ErrInvalidData
		}
		if state == subcodeBlock || state == subcodeBlock1 {
			marker = r.Tell()
		}
		if state == subcodeBlock2 && r.Tell()-marker == blockSize {
			// These are the two blocks after the header. The header itself is damaged.
			return r.Skip(-2*blockSize - 3)
		}
	}
	return r.Skip(-4)
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.splitter.NextAudio(p) {
		return nil
	}
	if d.splitter.profile == nil {
		return avutil.ErrInvalidData
	}
	size := d.splitter.profile.FrameSize
	if err := d.in.Reader.ReadPacket(p, size); err != nil {
		return err
	}
	if n := len(p.Data); n < size {
		start, position := append([]byte(nil), p.Data...), p.Position
		p.Release()
		p.Allocate(size)
		clear(p.Data[copy(p.Data, d.frame):])
		copy(p.Data, start)
		p.Position, p.Corrupt = position, false
	}
	d.frame = append(d.frame[:0], p.Data...)
	if err := d.splitter.Split(p); err != nil {
		p.Release()
		return err
	}
	return nil
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, _ avformat.SeekFlags) error {
	p, video := d.splitter.profile, d.splitter.Video
	if p == nil {
		return avutil.ErrInvalidData
	}
	frame := avutil.RescaleTime(avutil.RescaleTime(time, s.TimeBase, video.TimeBase), video.TimeBase, p.TimeBase)
	if size := d.in.Reader.Size(); size >= d.start {
		frame = min(frame, (size-d.start-1)/int64(p.FrameSize))
	}
	frame = max(frame, 0)
	if err := d.in.Reader.SeekTo(d.start + frame*int64(p.FrameSize)); err != nil {
		return err
	}
	d.splitter.Reset(avutil.RescaleTime(frame, p.TimeBase, video.TimeBase))
	return nil
}
