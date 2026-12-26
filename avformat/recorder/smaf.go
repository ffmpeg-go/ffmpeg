// Ring tones of telephones with sound chips of Yamaha
// Copyright (c) 2005 Vidar Madsen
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

// Ported to Go from libavformat/mmf.c in FFmpeg 9.1.

package recorder

import (
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

const yamaha avcodec.ID = "adpcm_yamaha"

// smafRates lists the sample rates of ring tones. The position is the number in the file.
var smafRates = []int{4000, 8000, 11025, 22050, 44100}

func init() {
	d := avformat.Descriptor{Name: "mmf", LongName: "Yamaha SMAF"}
	audiofile.Register(avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true}, func(start audiofile.Head) int {
		if start.Has(0, "MMMD") && start.Has(8, "CNTI") {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openSMAF)
	d.Extensions = []string{"mmf"}
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{Descriptor: d, AudioCodec: yamaha, OnlyUsualCodecs: true}, createSMAF)
}

// findChunk skips the chunks that the demuxer does not use. It returns the name and the size of the first other chunk.
//
// Parameters:
//   - f: the file.
//   - unused: the names of the chunks to skip.
func findChunk(f *audiofile.File, unused ...string) (name string, size int64) {
	for {
		header := make([]byte, 8)
		f.Read(header)
		name, size = string(header[:4]), int64(big.Uint32(header[4:]))
		if !slices.Contains(unused, name) {
			return name, size
		}
		f.Skip(size)
	}
}

func openSMAF(f *audiofile.File) error {
	const most = 4096 // The number of bytes of a packet.
	start := make([]byte, 8)
	if f.Read(start); string(start[:4]) != "MMMD" {
		return fmt.Errorf("the file does not have the mark of SMAF: %w", avutil.ErrInvalidData)
	}
	switch name, _ := findChunk(f, "CNTI", "OPDA"); name[:3] {
	case "ATR":
	case "MTR":
		return fmt.Errorf("notes are not supported, but only sampled audio")
	default:
		return fmt.Errorf("the chunk %q is not supported", name)
	}
	f.Skip(2) // The type of the format and of the sequence.
	parameters := f.Byte()
	rate := int(parameters & 0xF)
	if rate >= len(smafRates) {
		return fmt.Errorf("the code %d of the sample rate is not known: %w", rate, avutil.ErrInvalidData)
	}
	f.Skip(3)
	name, size := findChunk(f, "Atsq", "AspI")
	if name[:3] != "Awa" {
		return fmt.Errorf("the chunk %q comes before the audio: %w", name, avutil.ErrInvalidData)
	}
	p := &f.Format
	p.ID, p.SampleRate, p.Layout = yamaha, smafRates[rate], avutil.DefaultLayout(int(parameters>>7)+1)
	p.BitsPerCodedSample, p.BitRate = 4, 4*int64(p.SampleRate)
	end := f.Tell() + size
	f.ReadBlock = func(p *avcodec.Packet) error {
		left := min(end-f.Tell(), most)
		if f.EOF() || left <= 0 {
			return io.EOF
		}
		return f.ReadPacket(p, int(left))
	}
	return nil
}

// createSMAF prepares the muxer for ring tones.
//
// Parameters:
//   - f: the file.
func createSMAF(f *audiofile.NewFile) error {
	const adpcm = 1 // The format of the samples.
	s := f.Stream
	rate := slices.Index(smafRates, s.SampleRate)
	if rate < 0 {
		return fmt.Errorf("the format supports only the sample rates %v, but the stream has %d", smafRates, s.SampleRate)
	}
	stereo := byte(0)
	if s.Layout.Channels > 1 {
		if stereo = 1; f.Out.Strict > avutil.ComplianceExperimental {
			return fmt.Errorf("the support for two channels is experimental. The option -strict -2 permits it")
		}
	}
	s.SetTimeBase(64, 1, int64(s.SampleRate))
	version := "VN:Lavf,"
	if !f.Out.BitExact {
		version = "VN:" + f.Out.Vendor() + ","
	}
	chunk := func(name string, size int) int64 {
		f.WriteString(name)
		f.Big32(uint32(size))
		return f.Tell()
	}
	var track, sequence, samples int64 // The positions of the contents of the chunks.
	f.Header = func() {
		chunk("MMMD", 0)
		chunk("CNTI", 5)
		f.Write([]byte{0, 1, 1, 0, 0}) // The class, the type, the type of the code, the status and the counts.
		chunk("OPDA", len(version))
		f.WriteString(version)
		track = chunk("ATR\x00", 0)
		f.Write([]byte{0, 0, stereo<<7 | adpcm<<4 | byte(rate), 0, 2, 2}) // The last two values are the time bases.
		sequence = chunk("Atsq", 16)
		f.Zeros(16)
		samples = chunk("Awa\x01", math.MaxUint32) // This stays if the output is not seekable.
	}
	f.SeekableEnd = func(size int64) error {
		for _, start := range []int64{samples, track, 8} {
			f.Patch(start-4, func() { f.Big32(uint32(size - start)) })
		}
		duration := smafLength(int((size - samples) * 500 / int64(s.SampleRate)))
		events := append([]byte{0, stereo<<6 | 1}, duration...) // Play the audio immediately.
		events = append(append(events, duration...), 0xFF, 0)   // An event that does nothing.
		f.Patch(sequence, func() { f.Write(append(events, 0, 0, 0, 0)) })
		return nil
	}
	return nil
}

// smafLength returns a number in the form that has a variable length.
//
// Parameters:
//   - value: the number.
func smafLength(value int) []byte {
	if value < 0x80 {
		return []byte{byte(value)}
	}
	value -= 0x80
	return []byte{0x80 | byte(value>>7), byte(value & 0x7F)}
}
