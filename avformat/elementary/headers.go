// The demuxers for files with a short header before each picture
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

// Ported to Go from libavformat/ipudec.c, ingenientdec.c, vc1test.c and iv8.c in FFmpeg 9.1.

package elementary

import (
	"encoding/binary"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, d := range []avformat.DemuxerDescriptor{
		{
			Descriptor: avformat.Descriptor{Name: "ipu", LongName: "raw IPU Video", Extensions: []string{"ipu"}, Options: raw.Options},
			Probe:      probeIPU, Open: openIPU,
		},
		{
			Descriptor: avformat.Descriptor{
				Name: "ingenient", LongName: "raw Ingenient MJPEG", Extensions: []string{"cgi"}, Options: append([]string{"framerate"}, raw.Options...),
			},
			Probe: probeIngenient, Open: openIngenient,
		},
		{
			Descriptor: avformat.Descriptor{Name: "vc1test", LongName: "VC-1 test bitstream", Extensions: []string{"rcv"}},
			Probe:      probeVC1Test, Open: openVC1Test,
		},
		{Descriptor: avformat.Descriptor{Name: "iv8", LongName: "IndigoVision 8000 video"}, Probe: probeIV8, Open: openIV8},
	} {
		d.GenericIndex = true
		avformat.RegisterDemuxer(&d)
	}
}

var little = binary.LittleEndian

// probeIPU examines the start of a file with video for the PlayStation 2.
//
// Parameters:
//   - data: the start of the file.
func probeIPU(data []byte) int {
	const headerSize = 16
	if len(data) < headerSize || string(data[:4]) != "ipum" || little.Uint32(data[4:]) == 0 || little.Uint32(data[12:]) == 0 ||
		little.Uint16(data[8:]) == 0 || little.Uint16(data[10:]) == 0 {
		return 0
	}
	return avformat.ProbeScoreMax
}

// openIPU makes a demuxer for IPU video.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openIPU(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	r.Skip(8)
	width, height := int(r.Uint16(little)), int(r.Uint16(little))
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.IPU, Width: width, Height: height}, avutil.Rational{Num: 1, Den: 25})
	s.Start, s.Duration = 0, int64(int32(r.Uint32(little)))
	s.Frames = s.Duration
	demuxer := raw.New(in, s, options)
	return demuxer, options.Err()
}

// probeIngenient examines the start of a file from a video recorder.
//
// Parameters:
//   - data: the start of the file.
func probeIngenient(data []byte) int {
	const headerSize = 48
	if len(data) < headerSize+2 || string(data[:4]) != "MJPG" || data[headerSize] != 0xFF || data[headerSize+1] != 0xD8 {
		return 0
	}
	return avformat.ProbeScoreMax * 3 / 4
}

// openIngenient makes a demuxer for Ingenient files.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openIngenient(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	if _, err := opener(avcodec.MJPEG)(in, options); err != nil {
		return nil, err
	}
	return packetReader(func(p *avcodec.Packet) error {
		r := in.Reader
		if r.Tag() != "MJPG" {
			return avutil.ErrInvalidData
		}
		size := int32(r.Uint32(little))
		r.Skip(40) // The size of the picture and the date.
		if size < 0 {
			return avutil.ErrInvalidData
		}
		return r.ReadPacket(p, int(size))
	}), nil
}

// packetReader is a demuxer that has only a function to read packets.
type packetReader func(p *avcodec.Packet) error

// ReadPacket implements [avformat.Demuxer].
func (f packetReader) ReadPacket(p *avcodec.Packet) error { return f(p) }

// The values in the header of a VC-1 test file. The number of frames is before the signature.
const (
	signatureVC1Test = 0xC5
	extradataVC1Test = 4
	structBVC1Test   = 0xC
)

// probeVC1Test examines the start of a file of the VC-1 test set.
//
// Parameters:
//   - data: the start of the file.
func probeVC1Test(data []byte) int {
	if len(data) < 24 {
		return 0
	}
	size := int64(little.Uint32(data[4:]))
	if data[3] != signatureVC1Test || size < extradataVC1Test || size > int64(len(data)-20) || little.Uint32(data[size+16:]) != structBVC1Test {
		return 0
	}
	return avformat.ProbeScoreExtension
}

// openVC1Test makes a demuxer for a file of the VC-1 test set.
//
// Parameters:
//   - in: the input.
func openVC1Test(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	start := r.Uint32(little)
	size := r.Uint32(little)
	if start>>24 != signatureVC1Test || size < extradataVC1Test {
		return nil, avutil.ErrInvalidData
	}
	extradata, err := r.Bytes(extradataVC1Test)
	if err != nil {
		return nil, err
	}
	r.Skip(int64(size) - extradataVC1Test)
	height, width := int(int32(r.Uint32(little))), int(int32(r.Uint32(little)))
	if r.Uint32(little) != structBVC1Test {
		return nil, avutil.ErrInvalidData
	}
	r.Skip(8)
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Video, ID: "wmv3", Extradata: extradata, Width: width, Height: height,
	}, avutil.Rational{Num: 1, Den: 1000})
	rate := r.Uint32(little)
	hasTimes := rate == math.MaxUint32
	if hasTimes {
		s.SetTimeBase(32, 1, 1000)
	} else {
		if rate == 0 {
			in.Warn("Zero FPS specified, defaulting to 1 FPS")
			rate = 1
		}
		s.SetTimeBase(24, 1, int64(rate))
		s.Duration = int64(start & 0xFFFFFF)
	}
	hasTimes = hasTimes || rate == 1000

	return packetReader(func(p *avcodec.Packet) error {
		if r.EOF() {
			return io.EOF
		}
		start, time := r.Uint32(little), r.Uint32(little)
		if r.ReadPacket(p, int(start&0xFFFFFF)) != nil {
			return avutil.ErrInvalidData // FFmpeg also reports this at the end of a correct file.
		}
		if hasTimes {
			p.PTS = int64(time)
		}
		p.Key = start>>31 != 0
		p.Position -= 8
		return nil
	}), nil
}

// probeIV8 examines the start of a file from a camera of IndigoVision.
//
// Parameters:
//   - data: the start of the file.
func probeIV8(data []byte) int {
	if strings.HasPrefix(string(data[:min(len(data), 6)]), "\x01\x01\x03\xB8\x80\x60") {
		return avformat.ProbeScoreMax - 2
	}
	return 0
}

// openIV8 makes a demuxer for IV8 files.
//
// Parameters:
//   - in: the input.
func openIV8(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.MPEG4}, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, 1, 90000)
	s.Parsing = avformat.ParseFull
	return packetReader(func(p *avcodec.Packet) error { return readIV8(in.Reader, p) }), nil
}

// readIV8 reads the parts of a picture until the part with the mark of the end.
//
// Parameters:
//   - r: the reader.
//   - p: the packet.
func readIV8(r *avformat.Reader, p *avcodec.Packet) error {
	const (
		headerSize = 16
		otherData  = 258 // The type of a part that is not video.
		lastPart   = 0x80
	)
	for started := false; ; {
		kind, size, flags := r.Big16(), int(r.Big16())-12, r.Big16()
		r.Skip(2) // The number of the packet.
		time := int32(r.Big32())
		r.Skip(4)
		if size < 1 {
			return avutil.ErrInvalidData // FFmpeg also reports an error at the end of a correct file.
		}
		if kind == otherData {
			r.Skip(int64(size))
			continue
		}
		var err error
		if started {
			err = r.AppendPacket(p, size)
		} else {
			err = r.ReadPacket(p, size)
			p.PTS = int64(time)
			p.Position -= headerSize
			started = true
		}
		if err != nil || p.Corrupt || flags&lastPart != 0 {
			return err
		}
	}
}
