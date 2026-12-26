// Audio of wireless headphones and small computers without a container
// Copyright (C) 2017 Aurelien Jacobs <aurel@gnuage.org>
// Copyright (C) 2024 Antoine Soulier <asoulier@google.com>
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

// Ported to Go from libavformat/ac4dec.c, ac4enc.c, aptxdec.c, dfpwmdec.c, lc3.c, sbcdec.c and rawenc.c in FFmpeg 9.1.

package rawaudio

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	registerAptX("aptx", "raw aptX", "aptx", 4)
	registerAptX("aptx_hd", "raw aptX HD", "aptxhd", 6)

	registerMuxer(avformat.Descriptor{Name: "sbc", LongName: "raw SBC", Extensions: []string{"sbc", "msbc"}}, "sbc", avformat.NewRawMuxer)
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "sbc", LongName: "raw SBC (low-complexity subband codec)", Extensions: []string{"sbc", "msbc"}, Options: raw.Options,
		}, GenericIndex: true,
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			s := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: "sbc"}, avutil.Rational{Num: 1, Den: 90000})
			s.Start = 0
			return raw.New(in, s, options), nil
		},
	})

	dfpwm := avformat.Descriptor{Name: "dfpwm", LongName: "raw DFPWM1a", Extensions: []string{"dfpwm"}}
	registerMuxer(dfpwm, "dfpwm", avformat.NewRawMuxer)
	dfpwm.Options = []string{"sample_rate", "ch_layout"}
	audiofile.Register(avformat.DemuxerDescriptor{Descriptor: dfpwm, GenericIndex: true}, nil, openDFPWM)

	lc3 := avformat.Descriptor{Name: "lc3", LongName: "LC3 (Low Complexity Communication Codec)", Extensions: []string{"lc3"}}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: lc3, GenericIndex: true, Probe: probeLC3, Open: openLC3})
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{Descriptor: lc3, AudioCodec: "lc3", OnlyUsualCodecs: true, NoTimestamps: true}, createLC3)

	ac4 := avformat.Descriptor{Name: "ac4", LongName: "raw AC-4", Extensions: []string{"ac4"}}
	audiofile.Register(avformat.DemuxerDescriptor{Descriptor: ac4, GenericIndex: true}, probeAC4, openAC4)
	ac4.Options = []string{"write_crc"}
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{Descriptor: ac4, AudioCodec: "ac4", OnlyUsualCodecs: true, NoTimestamps: true}, createAC4)
}

// registerAptX adds the demuxer and the muxer for a variant of aptX.
//
// Parameters:
//   - name: the name of the format, which is also the codec.
//   - longName: the description.
//   - extension: the extension of the file names.
//   - block: the number of bytes for 4 samples of 2 channels.
func registerAptX(name, longName, extension string, block int) {
	d := avformat.Descriptor{Name: name, LongName: longName + " (Audio Processing Technology for Bluetooth)", Extensions: []string{extension}}
	registerMuxer(d, avcodec.ID(name), avformat.NewRawMuxer)
	d.LongName, d.Options = longName, []string{"sample_rate"}
	audiofile.Register(avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true}, nil, func(f *audiofile.File) error {
		p := &f.Format
		p.ID, p.SampleFormat, p.Layout = avcodec.ID(name), avutil.SampleS32Planar, avutil.ChannelLayout{Channels: 2}
		p.SampleRate, p.BitsPerCodedSample, p.BlockAlign = f.Options.Int("sample_rate", 48000, 0, math.MaxInt32), block, block
		f.NoRate, f.AtZero = true, true
		f.ReadBlock = func(p *avcodec.Packet) error {
			err := f.ReadPacket(p, 256*block)
			p.Corrupt = p.Corrupt && len(p.Data)%block != 0
			return err
		}
		return nil
	})
}

func openDFPWM(f *audiofile.File) error {
	p := &f.Format
	p.ID, p.BitsPerCodedSample, p.BlockAlign, f.PCM = "dfpwm", 1, 1, audiofile.PCM
	p.SampleRate = f.Options.Int("sample_rate", 48000, 0, math.MaxInt32)
	p.Layout = avutil.Option(f.Options, "ch_layout", avutil.DefaultLayout(1), avutil.ParseLayout)
	if p.SampleRate == 0 {
		return fmt.Errorf("the sample rate is zero")
	}
	return nil
}

const (
	lc3Mark   = 0xCC1C // The first number of an LC3 file.
	lc3Header = 18     // The size of the header without additional parameters.
)

// checkLC3 tells if LC3 supports a sample rate and a duration of the frames.
//
// Parameters:
//   - rate: the sample rate.
//   - duration: the duration of a frame in microseconds.
func checkLC3(rate, duration int) error {
	if !slices.Contains([]int{8000, 16000, 24000, 32000, 48000, 96000}, rate) {
		return fmt.Errorf("LC3 does not support the sample rate %d: %w", rate, avutil.ErrInvalidData)
	}
	if !slices.Contains([]int{2500, 5000, 7500, 10000}, duration) {
		return fmt.Errorf("LC3 does not support frames of %d microseconds: %w", duration, avutil.ErrInvalidData)
	}
	return nil
}

func probeLC3(start []byte) int {
	order := binary.LittleEndian
	if len(start) < 12 || order.Uint16(start) != lc3Mark || order.Uint16(start[2:]) < lc3Header ||
		checkLC3(int(order.Uint16(start[4:]))*100, int(order.Uint16(start[10:]))*10) != nil {
		return 0
	}
	return avformat.ProbeScoreMax
}

// lc3Demuxer reads LC3 files.
type lc3Demuxer struct {
	in      *avformat.Input
	samples int64 // The duration of a frame.
	end     int64 // The end of the last frame, or -1 if the header does not give the duration.
}

func openLC3(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	var fields [9]uint16
	for i := range fields {
		fields[i] = in.Reader.Uint16(binary.LittleEndian)
	}
	size, rate, channels, tenMicroseconds := fields[1], int(fields[2])*100, int(fields[4]), fields[5]
	if fields[0] != lc3Mark || size < lc3Header {
		return nil, fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	}
	duration := int(tenMicroseconds) * 10
	if err := checkLC3(rate, duration); err != nil {
		return nil, err
	}
	extradata := binary.LittleEndian.AppendUint16(nil, tenMicroseconds)
	highResolution := size >= lc3Header+2 && in.Reader.Uint16(binary.LittleEndian) != 0
	for _, flag := range []bool{fields[6] != 0, highResolution} { // The first flag is the protection against errors.
		extradata = append(extradata, 0, 0)
		if flag {
			extradata[len(extradata)-2] = 1
		}
	}
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: "lc3", SampleRate: rate, BitRate: int64(fields[3]) * 100,
		Layout: avutil.ChannelLayout{Channels: channels}, Extradata: extradata,
	}, avutil.Rational{Num: 1, Den: rate})
	in.SetNextTimes(s, 0)
	length := int64(fields[8])<<16 | int64(fields[7])
	delay := int64(2500)
	if duration == 7500 {
		delay = 4000
	}
	samples := func(microseconds int64) int64 {
		return avutil.Rescale(microseconds, int64(rate), 1_000_000, avutil.RoundNearest)
	}
	d := &lc3Demuxer{in: in, samples: samples(int64(duration)), end: -1}
	if s.Duration = length; length != 0 {
		d.end = length + samples(delay)
	}
	return d, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *lc3Demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	position := r.Tell()
	err := r.ReadPacket(p, int(r.Uint16(binary.LittleEndian)))
	p.Position, p.Duration = position, d.samples
	if d.end >= 0 {
		p.Duration = min(d.samples, max(d.end-d.in.Streams[0].NextTime(), 0))
	}
	return err
}

// createLC3 prepares the muxer for LC3 files.
//
// Parameters:
//   - f: the file.
func createLC3(f *audiofile.NewFile) error {
	s := f.Stream
	if len(s.Extradata) < 6 {
		return fmt.Errorf("the stream does not have the parameters of LC3: %w", avutil.ErrInvalidData)
	}
	duration := binary.LittleEndian.Uint16(s.Extradata)
	flag := func(position int) uint16 {
		if binary.LittleEndian.Uint16(s.Extradata[position:]) != 0 {
			return 1
		}
		return 0
	}
	if err := checkLC3(s.SampleRate, int(duration)*10); err != nil {
		return err
	}
	samples := uint32(1) // FFmpeg writes this number if the duration is not known.
	if s.Duration != avutil.NoTimestamp {
		samples = uint32(avutil.RescaleTime(s.Duration, s.TimeBase, avutil.Rational{Num: 1, Den: s.SampleRate}))
	}
	f.Header = func() {
		protection, highResolution := flag(2), flag(4)
		for _, field := range []uint16{
			lc3Mark, lc3Header + 2*highResolution, uint16(s.SampleRate / 100), uint16(s.BitRate / 100), uint16(s.Layout.Channels), duration, protection,
			uint16(samples), uint16(samples >> 16),
		} {
			f.Uint16(field)
		}
		if highResolution != 0 {
			f.Uint16(highResolution)
		}
	}
	f.Packet = func(p *avcodec.Packet) error {
		f.Uint16(uint16(len(p.Data)))
		f.Write(p.Data)
		return nil
	}
	return nil
}

// These are the marks at the start of each frame of AC-4.
const (
	ac4Sync    = 0xAC40
	ac4SyncCRC = 0xAC41 // There is a checksum after the frame.
	ac4Large   = 0xFFFF // The size has 24 bits.
)

func probeAC4(start audiofile.Head) int {
	frames := 0
	for len(start) > 7 && (start.Half(binary.BigEndian, 0) == ac4Sync || start.Half(binary.BigEndian, 0) == ac4SyncCRC) {
		size := int(start.Half(binary.BigEndian, 2))
		if size == ac4Large {
			size = 3 + int(start.Number(binary.BigEndian, 3)&0xFFFFFF)
		}
		if size += 4; start[1] == ac4SyncCRC&0xFF {
			size += 2
		}
		if len(start) < size {
			break
		}
		frames++
		start = start[size:]
	}
	return min(avformat.ProbeScoreMax, frames*7)
}

func openAC4(f *audiofile.File) error {
	f.Format.ID, f.NoRate = "ac4", true
	f.ReadBlock = func(p *avcodec.Packet) error {
		if f.EOF() {
			return io.EOF
		}
		position := f.Tell()
		sync, size := f.Big16(), int(f.Big16())
		if size == ac4Large {
			size = int(f.Big24())
		}
		err := f.ReadPacket(p, size)
		if p.Position = position; sync == ac4SyncCRC {
			f.Skip(2)
		}
		return err
	}
	return nil
}

// createAC4 prepares the muxer for AC-4 files.
//
// Parameters:
//   - f: the file.
func createAC4(f *audiofile.NewFile) error {
	withCRC := f.Options.Bool("write_crc", false)
	f.Packet = func(p *avcodec.Packet) error {
		size := len(p.Data)
		if size == 0 {
			return nil
		}
		if withCRC {
			f.Big16(ac4SyncCRC)
		} else {
			f.Big16(ac4Sync)
		}
		if size >= ac4Large {
			f.Big16(ac4Large)
			f.Big24(uint32(size))
		} else {
			f.Big16(uint16(size))
		}
		if f.Write(p.Data); withCRC {
			f.Big16(uint16(crc.ANSI16.Update(0, p.Data)))
		}
		return nil
	}
	return nil
}
