// WAV demuxer
// Copyright (c) 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/wavdec.c in FFmpeg 9.1.

// Package wav contains the demuxer and the muxer for WAVE files.
//
// It also reads and writes RF64 files, which can be larger than 4 GiB. The demuxer reads BW64 and big-endian
// RIFX files too. It does not support XMA2 audio and SMV video. A file with the header of PCM audio can contain a
// compressed stream, such as AC-3 from an audio CD.
package wav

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
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avformat/spdif"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// description is the part that the demuxer and the muxer have in common.
var description = avformat.Descriptor{Name: "wav", LongName: "WAV / WAVE (Waveform Audio)"}

func init() {
	d := description
	d.Options = []string{"ignore_length", "max_size"}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Probe: probe, Open: id3.WithTags(open)})
}

// unknownSize is the size of a chunk when the program that made the file could not go back to write it.
const unknownSize = math.MaxUint32

// maxProbePackets is the largest number of packets to find a compressed stream in a file with the header of PCM audio.
const maxProbePackets = 32

// errCompressed makes the program use the index of the frames to find a time.
var errCompressed = errors.New("the sample rate does not give the positions of a compressed stream")

// demuxer reads a WAVE file.
type demuxer struct {
	*avformat.PCMDemuxer
	order        binary.ByteOrder // The byte order of the sizes and of the header.
	unaligned    int64            // 1 if the file starts at an odd position.
	ignoreLength bool
	hasBursts    bool                                    // The samples contain a compressed stream.
	next         func(r *avformat.Reader) (int64, error) // Finds the next "data" chunk and returns its size.

	// These fields come from the header.
	stream      *avformat.Stream // Nil before the "fmt " chunk.
	dataStart   int64            // Negative before the "data" chunk.
	dataEnd     int64
	dataSize    int64
	sampleCount int64
	is64        bool // The sizes of a large file are in a "ds64" chunk.
}

// probe examines the start of a file. Refer to [avformat.DemuxerDescriptor].
func probe(start []byte) int {
	if len(start) <= 32 || string(start[8:12]) != "WAVE" {
		return 0
	}
	switch string(start[:4]) {
	case "RIFF", "RIFX":
		// Another format starts with a WAVE header. Thus the score is not the maximum.
		return avformat.ProbeScoreMax - 1
	case "RF64", "BW64":
		if string(start[12:16]) == "ds64" {
			return avformat.ProbeScoreMax
		}
	}
	return 0
}

// open reads all chunks before the samples. If the file is seekable, it also reads the chunks after them.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	d := &demuxer{
		order:        binary.LittleEndian,
		unaligned:    r.Tell() & 1,
		dataStart:    -1,
		ignoreLength: options.Bool("ignore_length", false),
	}
	d.next = d.nextData
	packetSize := options.Int("max_size", 0, 0, 1<<22)

	if err := d.readFileHeader(in); err != nil {
		return nil, err
	}
	for {
		tag, size := r.Tag(), int64(r.Uint32(d.order))
		if r.EOF() {
			break
		}
		next, err := d.readChunk(in, tag, size)
		if err != nil {
			return nil, err
		}
		if next < 0 || r.Size() > 0 && next >= r.Size() || d.seekChunk(r, next) != nil {
			break
		}
	}
	if d.stream == nil {
		return nil, fmt.Errorf("no 'fmt ' tag found: %w", avutil.ErrInvalidData)
	}
	if d.dataStart < 0 {
		return nil, fmt.Errorf("no 'data' tag found: %w", avutil.ErrInvalidData)
	}
	if err := r.SeekTo(d.dataStart); err != nil {
		return nil, err
	}
	d.finishStream(r.Size())
	d.findBursts(r)
	in.Metadata.ToGeneric(broadcastNames)
	in.Metadata.ToGeneric(riff.InfoNames)

	d.startSamples(in, packetSize)
	return d, nil
}

// startSamples prepares the function that reads the samples.
//
// Parameters:
//   - in: the input. Its reader is at the first sample.
//   - packetSize: the largest number of bytes in a packet, or zero for the usual number.
func (d *demuxer) startSamples(in *avformat.Input, packetSize int) {
	d.PCMDemuxer = avformat.NewPCMDemuxer(in, d.stream)
	if packetSize == 0 {
		packetSize = avformat.PCMPacketSize(&d.stream.Parameters)
	}
	d.PacketSize = packetSize
	if block := d.stream.BlockAlign; block > 1 {
		d.PacketSize = max(d.PacketSize, block) / block * block
	}
}

// readFileHeader reads the identifier of the file, and the sizes in an RF64 or BW64 file.
//
// Parameters:
//   - in: the input.
func (d *demuxer) readFileHeader(in *avformat.Input) error {
	r := in.Reader
	switch tag := r.Tag(); tag {
	case "RIFF":
	case "RIFX":
		d.order = binary.BigEndian
	case "RF64", "BW64":
		d.is64 = true
	default:
		return fmt.Errorf("invalid start code %q in RIFF header: %w", tag, avutil.ErrInvalidData)
	}
	r.Uint32(d.order) // The size of the file. It is frequently wrong.
	if r.Tag() != "WAVE" {
		return fmt.Errorf("invalid format in RIFF header: %w", avutil.ErrInvalidData)
	}
	if !d.is64 {
		return nil
	}
	tag, size := r.Tag(), int64(r.Uint32(d.order))
	if tag != "ds64" || size < 24 {
		return fmt.Errorf("invalid 'ds64' tag: %w", avutil.ErrInvalidData)
	}
	r.Uint64(d.order) // The size of the file.
	d.dataSize = int64(r.Uint64(d.order))
	d.sampleCount = int64(r.Uint64(d.order))
	if d.dataSize < 0 || d.sampleCount < 0 {
		return fmt.Errorf("negative size in 'ds64' tag: %w", avutil.ErrInvalidData)
	}
	r.Skip(size - 24)
	return nil
}

// seekChunk goes to a chunk. Chunks start at even positions.
//
// Parameters:
//   - r: the reader.
//   - position: the end of the chunk before it.
func (d *demuxer) seekChunk(r *avformat.Reader, position int64) error {
	if position < math.MaxInt64 {
		position += (position + d.unaligned) & 1
	}
	return r.SeekTo(position)
}

// readChunk reads one chunk of the header.
//
// Parameters:
//   - in: the input. Its reader is at the contents of the chunk.
//   - tag, size: the identifier and the size of the chunk.
//
// The result is the position of the next chunk. It is negative if the header is complete.
func (d *demuxer) readChunk(in *avformat.Input, tag string, size int64) (next int64, err error) {
	r := in.Reader
	next = r.Tell() + size + size&1
	switch tag {
	case "fmt ":
		if d.stream != nil {
			in.Warn("found more than one 'fmt ' tag")
			break
		}
		parameters, err := riff.ReadWaveHeader(in.Reader, size, d.order, in.Warn)
		if err != nil {
			return 0, err
		}
		d.stream = in.AddStream(parameters, avutil.Rational{Num: 1, Den: parameters.SampleRate})
		d.stream.Parsing = avformat.ParseRaw
	case "data":
		return d.readDataHeader(in, size)
	case "fact":
		if d.sampleCount == 0 {
			d.sampleCount = int64(r.Uint32(d.order))
		}
	case "bext":
		return next, readBroadcast(in, size)
	case "LIST", "list":
		if size < 4 {
			return 0, fmt.Errorf("too short LIST tag: %w", avutil.ErrInvalidData)
		}
		switch r.Tag() {
		case "INFO":
			riff.ReadInfo(in, size-4)
		case "adtl":
			d.readLabels(in, next)
		}
	case "ID3 ", "id3 ":
		tag := id3.Read(in, "ID3")
		in.Metadata.AddAll(&tag.Metadata)
		tag.Apply(in)
	case "cue ":
		return next, d.readCues(in, size)
	case "XMA2", "SMV0":
		return 0, fmt.Errorf("WAVE file with %s data: %w", tag, avutil.ErrUnsupported)
	}
	return next, nil
}

// cueSize is the number of bytes in the description of a mark.
const cueSize = 24

// readCues adds a chapter for each mark in the audio.
//
// Parameters:
//   - in: the input.
//   - size: the size of the chunk.
func (d *demuxer) readCues(in *avformat.Input, size int64) error {
	r := in.Reader
	if size < 4 || d.stream == nil || d.stream.SampleRate <= 0 {
		return nil
	}
	count := int64(r.Uint32(binary.LittleEndian))
	if size < 4+cueSize*count {
		return nil
	}
	for range count {
		code := int64(r.Uint32(binary.LittleEndian))
		if r.EOF() {
			return fmt.Errorf("incomplete 'cue ' tag: %w", avutil.ErrInvalidData)
		}
		r.Skip(cueSize - 8)
		in.AddChapter(code, avutil.Rational{Num: 1, Den: d.stream.SampleRate}, int64(r.Uint32(binary.LittleEndian)), avutil.NoTimestamp, "")
	}
	return nil
}

// maxLabel is the largest number of bytes in a title.
const maxLabel = 511

// readLabels reads the titles of the marks.
//
// Parameters:
//   - in: the input.
//   - end: the position after the list.
func (d *demuxer) readLabels(in *avformat.Input, end int64) {
	r := in.Reader
	for len(in.Chapters) > 0 && r.Tell() < end && !r.EOF() && r.Tag() == "labl" {
		size := r.Uint32(binary.LittleEndian)
		if size < 5 {
			break
		}
		code := int64(r.Uint32(binary.LittleEndian))
		label, _, found := strings.Cut(string(r.Peek(int(min(size-4, 1<<16)))), "\x00")
		if found {
			r.Skip(int64(len(label)) + 1)
		} else {
			r.Skip(int64(size) - 4)
		}
		r.Skip(r.Tell() & 1)
		for _, c := range in.Chapters {
			if c.Code == code {
				c.Metadata.Set("title", label[:min(len(label), maxLabel)])
				break
			}
		}
	}
}

// readDataHeader finds where the samples start and end.
//
// Parameters and result: refer to readChunk.
func (d *demuxer) readDataHeader(in *avformat.Input, size int64) (next int64, err error) {
	r := in.Reader
	d.dataStart = r.Tell()
	switch {
	case !r.Seekable() && d.stream == nil:
		return 0, fmt.Errorf("found no 'fmt ' tag before the 'data' tag: %w", avutil.ErrInvalidData)
	case d.is64:
		d.dataEnd = addSaturated(d.dataStart, d.dataSize)
		next = addSaturated(d.dataEnd, d.dataSize&1)
	case size > 0 && size != unknownSize:
		d.dataSize = size
		d.dataEnd = d.dataStart + size
		next = d.dataEnd + size&1
	default:
		in.Warn("ignoring maximum wav data size, file may be invalid")
		d.dataSize = 0
		d.dataEnd = math.MaxInt64
		next = math.MaxInt64
	}
	// The chunks after the samples can contain metadata.
	if !r.Seekable() || !d.is64 && size == 0 {
		return -1, nil
	}
	return next, nil
}

// addSaturated adds two numbers that are not negative. The result is not more than the maximum.
func addSaturated(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// finishStream calculates the duration and finds two codecs that the header describes in an unusual manner.
//
// Parameters:
//   - fileSize: the number of bytes in the file, or -1.
func (d *demuxer) finishStream(fileSize int64) {
	p := &d.stream.Parameters
	if d.dataSize > math.MaxInt64>>3 {
		d.dataSize = 0
	}
	channels := int64(p.Layout.Channels)
	if sampleBits := channels * int64(p.ID.BitsPerSample()); sampleBits > 0 && d.dataSize > 0 && d.dataEnd <= fileSize {
		d.sampleCount = d.dataSize * 8 / sampleBits
	}
	if d.sampleCount > 0 {
		d.stream.Duration = d.sampleCount
	}

	if int64(p.BlockAlign) == channels*4 {
		switch {
		case p.ID == avcodec.PCMS32LE && p.BitsPerCodedSample == 32 && string(p.Extradata) == "\x01\x00":
			p.ID = avcodec.PCMF16LE
			p.BitsPerCodedSample = 16
		case p.ID == avcodec.PCMS24LE && p.BitsPerCodedSample == 24:
			p.ID = avcodec.PCMF24LE
		}
	}
	d.probeSamples()
}

// probeSamples makes the program examine PCM samples, because they can be the packets of a compressed stream.
func (d *demuxer) probeSamples() {
	if d.stream.ID == avcodec.PCMS16LE {
		d.stream.ProbeCodec(avformat.ProbeScoreExtension + 1)
		d.stream.LimitProbe(maxProbePackets)
	}
}

// findBursts examines the samples. They can contain the bursts of a compressed stream for an S/PDIF cable.
//
// Parameters:
//   - r: the reader. Its position does not change.
func (d *demuxer) findBursts(r *avformat.Reader) {
	const size = 1 << 16
	if d.stream.Tag != riff.TagPCM {
		return
	}
	if score, id := spdif.Probe(r.Peek(size)); score > avformat.ProbeScoreExtension {
		d.stream.ID, d.hasBursts = id, true
	}
}

// Seek implements [avformat.Seeker].
func (d *demuxer) Seek(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	switch d.stream.ID {
	case avcodec.MP2, avcodec.MP3, avcodec.AC3, avcodec.DTS:
		return errCompressed
	}
	return d.PCMDemuxer.Seek(s, time, flags)
}

// ReadPacket reads the next packet. After the end of a "data" chunk, it looks for another one.
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.hasBursts {
		return spdif.ReadPacket(d.In, p)
	}
	r := d.In.Reader
	left := d.dataEnd - r.Tell()
	if d.ignoreLength {
		left = math.MaxInt32
	}
	for left <= 0 {
		var err error
		if left, err = d.next(r); err != nil {
			return err
		}
		d.dataEnd = r.Tell() + left
	}
	return r.ReadPacket(p, int(min(int64(d.PacketSize), left)))
}

// nextData finds the next "data" chunk and returns its size.
//
// Parameters:
//   - r: the reader.
func (d *demuxer) nextData(r *avformat.Reader) (int64, error) {
	if (r.Tell()+d.unaligned)&1 != 0 {
		r.Skip(1)
	}
	for {
		tag, size := r.Tag(), int64(r.Uint32(d.order))
		if r.EOF() {
			return 0, io.EOF
		}
		if tag == "data" {
			return size, nil
		}
		if r.Skip(size+size&1) != nil {
			return 0, io.EOF
		}
	}
}

// broadcastNames gives the general names of the tags in a "bext" chunk.
var broadcastNames = []avutil.TagName{
	{Native: "description", Generic: "comment"},
	{Native: "originator", Generic: "encoded_by"},
	{Native: "origination_date", Generic: "date"},
	{Native: "origination_time", Generic: "creation_time"},
}

// broadcastTexts lists the texts at the start of a "bext" chunk and their sizes.
var broadcastTexts = []struct {
	key  string
	size int
}{
	{"description", 256}, {"originator", 32}, {"originator_reference", 32},
	{"origination_date", 10}, {"origination_time", 8},
}

// These are the sizes of the parts of a "bext" chunk.
const (
	broadcastIDSize       = 64  // The unique material identifier (UMID).
	broadcastReservedSize = 190 // The bytes without a function.
	broadcastHeaderSize   = 602 // All bytes before the coding history.
	maxCodingHistory      = 1 << 20
)

// readBroadcast reads the metadata from a "bext" chunk.
//
// Parameters:
//   - in: the input. Its reader is at the contents of the chunk.
//   - size: the size of the chunk.
func readBroadcast(in *avformat.Input, size int64) error {
	r := in.Reader
	// readText reads a text that can have zero bytes at the end.
	readText := func(size int) (string, error) {
		b := make([]byte, size)
		if r.Read(b) < size {
			return "", avutil.ErrInvalidData
		}
		text, _, _ := strings.Cut(string(b), "\x00")
		return text, nil
	}
	for _, t := range broadcastTexts {
		text, err := readText(t.size)
		if err != nil {
			return err
		}
		if text != "" {
			in.Metadata.Set(t.key, text)
		}
	}
	in.Metadata.Set("time_reference", fmt.Sprint(r.Uint64(binary.LittleEndian)))

	version := r.Uint16(binary.LittleEndian)
	var id [broadcastIDSize]byte
	r.Read(id[:])
	// Version 0 has no identifier. A short identifier uses only the first half.
	if version >= 1 && id != [broadcastIDSize]byte{} {
		used := id[:]
		if [broadcastIDSize / 2]byte(id[broadcastIDSize/2:]) == [broadcastIDSize / 2]byte{} {
			used = id[:broadcastIDSize/2]
		}
		in.Metadata.Set("umid", fmt.Sprintf("0x%X", used))
	}
	r.Skip(broadcastReservedSize)

	if size > broadcastHeaderSize {
		size -= broadcastHeaderSize
		if size > maxCodingHistory {
			return fmt.Errorf("coding history too large (%d): %w", size, avutil.ErrInvalidData)
		}
		history, err := readText(int(size))
		if err != nil {
			return err
		}
		in.Metadata.Set("coding_history", history)
	}
	return nil
}
