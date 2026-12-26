// The demuxer for AIFF files
// Copyright (c) 2011 Carl Eugen Hoyos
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

// Ported to Go from libavformat/aiffdec.c and libavformat/aiff.c in FFmpeg 9.1.

// Package aiff reads and writes AIFF and AIFF-C files, which contain one audio stream in a list of chunks.
package aiff

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/replaygain"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var (
	big    = binary.BigEndian
	little = binary.LittleEndian
)

// description is the part that the demuxer and the muxer have in common.
var description = avformat.Descriptor{Name: "aiff", LongName: "Audio IFF"}

// tags lists the codes of the codecs. The first code of a codec is for the muxer.
var tags = avformat.ParseTags(`
pcm_s16be: NONE twos
pcm_s8: NONE
pcm_u8: 0x20776172
pcm_s24be: NONE in24
pcm_s32be: NONE in32
pcm_f32be: fl32
pcm_f64be: fl64
pcm_alaw: alaw
pcm_mulaw: ulaw
mace3: MAC3
mace6: MAC6
gsm: 0x204D5347
adpcm_g722: G722
adpcm_g726le: G726
g728: G728
pcm_s16le: sowt
adpcm_ima_qt: ima4
qdmc: QDMC
qdm2: QDM2
qcelp: Qclp
cbd2_dpcm: CBD2
sdx2_dpcm: SDX2
adpcm_ima_ws: ADP4
adpcm_n64: VAPC
`)

// These are the versions of the format.
const (
	versionAIFF  = 0
	versionAIFFC = 0xA2805140
)

func init() {
	d := description
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, Probe: probe, Open: open})
}

// demuxer reads AIFF files.
type demuxer struct {
	*avformat.PCMDemuxer
	stream        *avformat.Stream
	version       uint32
	blockDuration int   // The number of samples in a block.
	dataStart     int64 // Zero before the program finds the samples.
	dataEnd       int64
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < 12 || string(start[:4]) != "FORM" || start[4]|start[5]|start[6] == 0 && start[7] < 4 {
		return 0
	}
	if form := string(start[8:12]); form != "AIFF" && form != "AIFC" {
		return 0
	}
	return avformat.ProbeScoreMax
}

// errComplete tells that the program has all data to read the samples.
var errComplete = errors.New("the header is complete")

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	form, left, kind := r.Tag(), int64(r.Big32())-4, r.Tag()
	d := &demuxer{version: versionAIFFC}
	switch {
	case form != "FORM" || left < 0 || kind != "AIFF" && kind != "AIFC":
		return nil, avutil.ErrInvalidData
	case kind == "AIFF":
		d.version = versionAIFF
	}
	d.stream = in.AddStream(avcodec.Parameters{Type: avcodec.Audio}, avutil.Rational{Num: 1, Den: 90000})

	var err error
	for left > 0 && err == nil {
		if r.EOF() {
			return nil, avutil.ErrInvalidData
		}
		tag, size := r.Tag(), int64(r.Big32())
		left -= size + 8 + size&1
		if err = d.readChunk(in, tag, size); err == nil {
			r.Skip(size & 1)
		}
	}
	if err == nil {
		replaygain.FromMetadata(&in.Metadata).Export(&d.stream.Parameters)
	} else if err != errComplete {
		return nil, err
	}
	return d, d.start(in)
}

// start goes to the first sample.
//
// Parameters:
//   - in: the input.
func (d *demuxer) start(in *avformat.Input) error {
	s := d.stream
	if s.BlockAlign == 0 && s.ID == "qcelp" {
		in.Warn("qcelp without wave chunk, assuming full rate")
		s.BlockAlign = 35
	} else if s.BlockAlign <= 0 {
		return fmt.Errorf("could not find COMM tag or invalid block_align value: %w", avutil.ErrInvalidData)
	}
	if d.blockDuration < 0 {
		return avutil.ErrInvalidData
	}
	s.SetTimeBase(64, 1, int64(s.SampleRate))
	s.Start, s.Duration = 0, s.Frames*int64(d.blockDuration)
	if err := in.Reader.SeekTo(d.dataStart); err != nil {
		return err
	}
	d.PCMDemuxer = avformat.NewPCMDemuxer(in, s)
	return nil
}

// textChunks gives the metadata keys of the chunks that contain a text.
var textChunks = map[string]string{"NAME": "title", "AUTH": "author", "(c) ": "copyright", "ANNO": "comment"}

// readChunk reads the contents of a chunk. The result is errComplete if the samples can start.
//
// Parameters:
//   - in: the input.
//   - tag, size: the type and the size of the chunk.
func (d *demuxer) readChunk(in *avformat.Input, tag string, size int64) error {
	r, s := in.Reader, d.stream
	end := r.Tell() + size
	switch tag {
	case "COMM":
		if err := d.readCommon(in, size); err != nil {
			return err
		}
		if d.dataStart > 0 {
			return errComplete
		}
		return nil
	case "ID3 ":
		t := id3.Read(in, "ID3")
		in.Metadata.AddAll(&t.Metadata)
		t.Privates = nil // As in FFmpeg, ignore them.
		t.Apply(in)
		if r.Tell() > end {
			return nil
		}
	case "FVER":
		d.version = r.Big32()
		return nil
	case "NAME", "AUTH", "(c) ", "ANNO":
		data, _ := r.Bytes(size)
		if text, _, _ := strings.Cut(string(data), "\x00"); len(data) > 0 || size == 0 {
			in.Metadata.Set(textChunks[tag], text)
		}
	case "SSND":
		if size < 8 {
			return avutil.ErrInvalidData
		}
		d.dataEnd = end
		offset := int64(r.Big32())
		r.Skip(4) // The size of a block.
		d.dataStart = r.Tell() + offset
		if !r.Seekable() {
			if s.BlockAlign != 0 {
				return errComplete
			}
			return errors.New("file is not seekable")
		}
	case "wave":
		return d.readWave(r, size)
	case "CHAN":
		if size < 12 {
			return avutil.ErrInvalidData
		}
		var err error
		s.Layout, err = isom.ReadChannels(r, size, s.Layout, in.Strict >= avutil.ComplianceStrict, in.Warn)
		if err != nil {
			return err
		}
	case "APCM": // Compressed sound of the PlayStation.
		s.ID = "adpcm_xa"
		d.dataStart, d.dataEnd = r.Tell()+8, end
		r.Skip(4)
		s.BlockAlign = int(int32(r.Big32()))
		return errComplete
	case "APPL":
		const codebook = "\x0BVADPCMCODES"
		if size > 16 && string(r.Peek(16)) == "stoc"+codebook {
			r.Skip(16)
			var err error
			if s.Extradata, err = r.Bytes(end - r.Tell()); err != nil {
				return err
			}
		}
	case "\x00\x00\x00\x00":
		if d.dataStart > 0 && s.BlockAlign != 0 {
			return errComplete
		}
	}
	r.Skip(end - r.Tell())
	return nil
}

// readWave reads the chunk with the configuration of the codec.
//
// Parameters:
//   - r: the reader.
//   - size: the size of the chunk.
func (d *demuxer) readWave(r *avformat.Reader, size int64) (err error) {
	s := d.stream
	if size > 1<<30 {
		return avutil.ErrInvalidData
	}
	if s.Extradata, err = r.Bytes(size); err != nil {
		return err
	}
	switch s.ID {
	case "qdmc", "qdm2":
		if size >= 12*4 && s.BlockAlign == 0 {
			s.BlockAlign = int(int32(big.Uint32(s.Extradata[11*4:])))
			d.blockDuration = int(int32(big.Uint32(s.Extradata[9*4:])))
		}
	case "qcelp":
		s.BlockAlign, d.blockDuration = 35, 160
		if size >= 25 && s.Extradata[24] == 'H' {
			s.BlockAlign = 17 // Half of the usual rate.
		}
		s.BitRate = int64(s.SampleRate) * int64(s.BlockAlign*8) / int64(d.blockDuration)
	}
	return nil
}

// readCommon reads the chunk with the format of the samples.
//
// Parameters:
//   - in: the input.
//   - size: the size of the chunk.
func (d *demuxer) readCommon(in *avformat.Input, size int64) error {
	const commonSize = 18
	r, s := in.Reader, d.stream
	end := r.Tell() + size + size&1
	channels := int(r.Big16())
	if s.Layout.Channels != 0 && s.Layout.Channels != channels {
		return avutil.ErrInvalidData
	}
	s.Layout.Channels = channels
	s.Frames = int64(r.Big32())
	s.BitsPerCodedSample = int(r.Big16())
	rate, err := extendedFloat(r)
	if err != nil {
		return err
	}
	s.SampleRate = rate
	if s.Frames > math.MaxInt32 || size < commonSize-1 {
		return avutil.ErrInvalidData
	}

	version := d.version
	if size+size&1 < commonSize+4 {
		version = versionAIFF
	} else if version == versionAIFFC {
		s.Tag = r.Uint32(little)
		if s.ID = (avformat.TagTables{tags}).Codec(s.Tag); s.ID == avcodec.None {
			in.Warn(fmt.Sprintf("unknown or unsupported codec tag: %#x", s.Tag))
		}
	}
	d.blockDuration = 1
	if version != versionAIFFC || s.ID == "pcm_s16be" {
		s.ID = samplesID(s.BitsPerCodedSample)
		s.BitsPerCodedSample = s.ID.BitsPerSample()
	} else if d.setBlock(); s.BlockAlign > 0 {
		d.blockDuration = int(s.SamplesIn(s.BlockAlign))
	}
	if s.BlockAlign == 0 {
		s.BlockAlign = s.ID.BitsPerSample() * channels >> 3
	}
	if d.blockDuration != 0 {
		s.BitRate = max(0, avutil.Rescale(int64(s.SampleRate), int64(s.BlockAlign)*8, int64(d.blockDuration), avutil.RoundNearest))
	}
	r.Skip(end - r.Tell())
	return nil
}

// extendedFloat reads a number with 80 bits and changes it to an integer.
//
// Parameters:
//   - r: the reader.
func extendedFloat(r *avformat.Reader) (int, error) {
	exponent, mantissa := int(r.Big16())-16383-63, r.Big64()
	if exponent < -63 || exponent > 63 {
		return 0, fmt.Errorf("exp %d is out of range: %w", exponent, avutil.ErrInvalidData)
	}
	if exponent >= 0 {
		mantissa <<= exponent
	} else {
		mantissa = (mantissa + 1<<(-exponent-1)) >> -exponent
	}
	if number := int32(mantissa); number > 0 {
		return int(number), nil
	}
	return 0, avutil.ErrInvalidData
}

// samplesID returns the codec for uncompressed samples.
//
// Parameters:
//   - bits: the number of bits in a sample.
func samplesID(bits int) avcodec.ID {
	switch {
	case bits <= 8:
		return "pcm_s8"
	case bits <= 16:
		return "pcm_s16be"
	case bits <= 24:
		return "pcm_s24be"
	case bits <= 32:
		return "pcm_s32be"
	}
	return avcodec.None
}

// setBlock sets the size of a block of a compressed codec.
func (d *demuxer) setBlock() {
	s := d.stream
	channels := s.Layout.Channels
	switch s.ID {
	case "adpcm_ima_qt":
		s.BlockAlign = 34 * channels
	case "mace3":
		s.BlockAlign = 2 * channels
	case "adpcm_g726le":
		s.BitsPerCodedSample = 5
		s.BlockAlign = channels
	case "adpcm_ima_ws", "adpcm_g722", "mace6", "cbd2_dpcm", "sdx2_dpcm":
		s.BlockAlign = channels
	case "gsm":
		s.BlockAlign = 33
	case "g728":
		s.BlockAlign = 5
	case "adpcm_n64":
		s.BlockAlign = 9
	}
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	const most = 4096
	block := d.stream.BlockAlign
	left := d.dataEnd - d.In.Reader.Tell()
	if left <= 0 {
		return io.EOF
	}
	size := block
	switch d.stream.ID {
	case "adpcm_ima_qt", "gsm", "qdm2", "qcelp":
	default:
		if size = most / block * block; size == 0 {
			return avutil.ErrInvalidData
		}
	}
	size = int(min(left, int64(size)))
	if err := d.In.Reader.ReadPacket(p, size); err != nil {
		return err
	}
	if size >= block {
		p.Corrupt = false
	}
	p.Duration = int64(len(p.Data)/block) * int64(d.blockDuration)
	return nil
}
