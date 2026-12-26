// Demuxers for the files of voice recorders and small devices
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

// Ported to Go from libavformat/act.c, libavformat/qcp.c, libavformat/rso.c, libavformat/rsodec.c and libavformat/wvedec.c in FFmpeg 9.1.

package recorder

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "act", LongName: "ACT Voice file format"},
	}, probeACT, openACT)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "qcp", LongName: "QCP"},
	}, probeQCP, openQCP)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "rso", LongName: "Lego Mindstorms RSO", Extensions: []string{"rso"}},
	}, nil, openRSO)
	audiofile.Register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "wve", LongName: "Psion 3 audio"},
	}, probeWVE, openWVE)
}

// probeACT examines a header that is almost equal to that of a WAV file. The remaining part of the first block must be zero, but
// for the duration.
//
// Parameters:
//   - start: the start of the file.
func probeACT(start audiofile.Head) int {
	const header, duration, block = 44, 256, 512
	notZero := func(b byte) bool { return b != 0 }
	if len(start) < block || !start.Has(0, "RIFF") || !start.Has(8, "WAVE") || start.Number(little, 16) != 16 || start[duration] != 0x84 ||
		slices.ContainsFunc(start[header:duration], notZero) || slices.ContainsFunc(start[duration+8:block], notZero) {
		return 0
	}
	return avformat.ProbeScoreMax
}

func openACT(f *audiofile.File) error {
	const (
		block        = 512
		frame        = 10
		frameSamples = 80
		rate         = 8000
	)
	f.Skip(16)
	format, err := riff.ReadWaveHeader(f.Reader, int64(f.Int()), little, f.In.Warn)
	if err != nil {
		return err
	}
	if format.SampleRate != rate {
		return fmt.Errorf("the sample rate is %d: %w", format.SampleRate, avutil.ErrInvalidData)
	}
	f.Format = format
	f.Format.ID, f.Format.FrameSize, f.Format.Layout = "g729", frameSamples, avutil.ChannelLayout{Channels: 1}
	f.SeekTo(257)
	milliseconds, seconds, minutes := f.Uint16(little), f.Byte(), f.Int()
	total := int64(int32(1000*(minutes*60+int(seconds)) + int(milliseconds)))
	f.Duration = avutil.Rescale(total, rate, 1000*frameSamples, avutil.RoundNearest)
	f.TimeBase = avutil.Rational{Num: 1, Den: rate / frameSamples}
	f.SeekTo(block)

	left := block
	f.ReadBlock = func(p *avcodec.Packet) error {
		data, err := f.Bytes(frame)
		if err != nil {
			return fmt.Errorf("a frame is too short: %w", avutil.ErrInvalidData)
		}
		// The file has the bytes with even numbers in its second half.
		p.Allocate(frame)
		for i := range frame / 2 {
			p.Data[2*i], p.Data[2*i+1] = data[frame/2+i], data[i]
		}
		if left -= frame; left < frame {
			f.Skip(int64(left))
			left = block
		}
		p.Position, p.Duration = -1, 1
		return nil
	}
	return nil
}

// qcpCodecs lists the identifiers of the codecs in QCP files.
var qcpCodecs = map[string]avcodec.ID{
	"\x41\x6D\x7F\x5E\x15\xB1\xD0\x11\xBA\x91\x00\x80\x5F\xB4\xB9\x7E": "qcelp",
	"\x42\x6D\x7F\x5E\x15\xB1\xD0\x11\xBA\x91\x00\x80\x5F\xB4\xB9\x7E": "qcelp",
	"\x8D\xD4\x89\xE6\x76\x90\xB5\x46\x91\xEF\x73\x6A\x51\x00\xCE\xB4": "evrc",
	"\xCA\x29\xFD\x3C\x53\xF6\xF5\x4E\x90\xE9\xF4\x23\x6D\x59\x9B\x61": "4gv",
	"\x75\x2B\x7C\x8D\x97\xA7\x49\xED\x98\x5E\xD5\x3C\x8C\xC7\x5F\x84": "smv",
}

// qcp reads the frames of a QCP file. The first byte of each frame is its mode, which gives its size.
type qcp struct {
	*audiofile.File
	frame int    // The number of bytes of a frame with its mode, or zero if it changes.
	sizes [5]int // The number of bytes for each mode, or a negative number.
	left  uint32 // The number of bytes that remain in the part with the frames.
}

func probeQCP(start audiofile.Head) int {
	if start.Has(0, "RIFF") && start.Has(8, "QLCMfmt ") {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openQCP(f *audiofile.File) error {
	const mostModes = 8
	f.Skip(22)
	id, err := f.Bytes(16)
	if err != nil {
		return fmt.Errorf("the header is too short: %w", avutil.ErrInvalidData)
	}
	codec, known := qcpCodecs[string(id)]
	if !known {
		return fmt.Errorf("unknown codec %X: %w", id, avutil.ErrInvalidData)
	}
	f.Skip(82) // The version and the name of the codec.
	f.Format.ID, f.Format.Layout, f.Format.BitRate = codec, avutil.DefaultLayout(1), int64(f.Uint16(little))
	q := &qcp{File: f, frame: int(f.Uint16(little)), sizes: [5]int{-1, -1, -1, -1, -1}}
	f.Skip(2)
	f.Format.SampleRate = int(f.Uint16(little))
	f.Skip(2)
	modes := min(f.Unsigned(), mostModes)
	for range modes {
		size, mode := int(f.Byte()), int(f.Byte())
		if mode >= len(q.sizes) {
			f.In.Warn(fmt.Sprintf("the mode %d with %d bytes is not known", mode, size))
			continue
		}
		q.sizes[mode] = size
	}
	f.Skip(2*int64(mostModes-modes) + 20)
	f.NoRate, f.ReadBlock = true, q.readFrame
	return nil
}

// readFrame reads the next frame, and the headers of the parts before it.
//
// Parameters:
//   - p: receives the packet.
func (q *qcp) readFrame(p *avcodec.Packet) error {
	for !q.EOF() {
		if q.left == 0 {
			q.readPart()
			continue
		}
		mode, size := int(q.Byte()), q.frame-1
		if q.frame == 0 {
			if mode >= len(q.sizes) || q.sizes[mode] < 0 {
				q.left--
				continue
			}
			size = q.sizes[mode]
		}
		if int64(q.left) <= int64(size) {
			q.In.Warn("the part with the frames is too small")
			size = int(q.left) - 1
		}
		if err := q.ReadPacket(p, size); err != nil {
			return err
		}
		q.left -= uint32(size) + 1
		return nil
	}
	return io.EOF
}

// readPart reads the header of a part of the file, and goes to the end of the part if it has no frames.
func (q *qcp) readPart() {
	if q.Tell()%2 != 0 && q.Byte() != 0 {
		q.In.Warn("the byte between two parts is not zero")
	}
	switch tag, size := q.Tag(), q.Unsigned(); tag {
	case "vrat":
		if q.Unsigned() != 0 {
			q.frame = 0
		}
		q.Skip(4) // The number of frames.
	case "data":
		q.left = size
	default:
		q.Skip(int64(size))
	}
}

func openRSO(f *audiofile.File) error {
	const pcm = 0x0100
	code, size, rate := f.Big16(), f.Big16(), int(f.Big16())
	f.Skip(2) // The number of repetitions.
	if code != pcm {
		return fmt.Errorf("the codec has the code %X: %w", code, avutil.ErrUnsupported)
	}
	f.Format.ID, f.Format.Tag, f.Format.Layout, f.Format.SampleRate = avcodec.PCMU8, pcm, avutil.DefaultLayout(1), rate
	f.Format.BlockAlign, f.Duration, f.PCM = 1, int64(size), audiofile.PCM
	return nil
}

func probeWVE(start audiofile.Head) int {
	if start.Has(0, "ALawSoundFile**\x00\x0F\x10") && start.Has(22, "\x00\x00\x00\x01"+strings.Repeat("\x00", 6)) {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openWVE(f *audiofile.File) error {
	f.Skip(18)
	f.Duration, f.PCM = int64(f.Big32()), audiofile.PCM
	f.Format.ID, f.Format.SampleRate, f.Format.Layout.Channels = avcodec.PCMAlaw, 8000, 1
	f.Format.BitsPerCodedSample, f.Format.BlockAlign = 8, 1
	f.Skip(10)
	return nil
}
