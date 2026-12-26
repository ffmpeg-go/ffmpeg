// The blocks of Matroska files
// Copyright (c) 2003-2008 The FFmpeg project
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

// Ported to Go from libavformat/matroskadec.c in FFmpeg 9.1.

package matroska

import (
	"bytes"
	"compress/bzip2"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/rm"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/lzo"
)

// blockDecoder decompresses the frames of a track.
type blockDecoder struct {
	algorithm uint64
	header    []byte // The start of each frame, for the method compressHeader.
	zlib      io.ReadCloser
}

// newBlockDecoder returns the decoder for a method, or nil if the method is unknown.
//
// Parameters:
//   - algorithm: the method.
//   - settings: the settings of the method.
func newBlockDecoder(algorithm uint64, settings []byte) *blockDecoder {
	if algorithm > compressHeader {
		return nil
	}
	return &blockDecoder{algorithm: algorithm, header: settings}
}

// changesNothing tells if the frames stay the same.
func (b *blockDecoder) changesNothing() bool {
	return b.algorithm == compressHeader && len(b.header) == 0
}

// errCompressed is the error for a frame that the program cannot decompress.
var errCompressed = fmt.Errorf("cannot decompress a block: %w", avutil.ErrInvalidData)

// maxFrame is the limit for the size of a compressed frame.
const maxFrame = 10_000_000

// decode returns the decompressed frame.
//
// Parameters:
//   - data: the compressed frame.
func (b *blockDecoder) decode(data []byte) ([]byte, error) {
	if len(data) >= maxFrame {
		return nil, errCompressed
	}
	if b.algorithm == compressHeader {
		if len(b.header) == 0 {
			return data, nil
		}
		return append(append(make([]byte, 0, len(b.header)+len(data)), b.header...), data...), nil
	}
	if len(data) == 0 {
		return nil, errCompressed
	}
	// FFmpeg makes the output buffer three times larger until it has at least maxFrame bytes.
	limit := len(data) * 3
	for limit < maxFrame {
		limit *= 3
	}
	var source io.Reader
	switch b.algorithm {
	case compressLZO:
		out, err := lzo.Decode(data, limit)
		if err != nil {
			return nil, errCompressed
		}
		return out, nil
	case compressBzip2:
		source = bzip2.NewReader(bytes.NewReader(data))
	default:
		if err := b.resetZlib(data); err != nil {
			return nil, errCompressed
		}
		source = b.zlib
	}
	out, err := io.ReadAll(io.LimitReader(source, int64(limit)+1))
	if err != nil || len(out) > limit {
		return nil, errCompressed
	}
	return out, nil
}

// resetZlib starts the decompression of a zlib stream.
//
// Parameters:
//   - data: the stream.
func (b *blockDecoder) resetZlib(data []byte) (err error) {
	if r, ok := b.zlib.(zlib.Resetter); ok {
		return r.Reset(bytes.NewReader(data), nil)
	}
	b.zlib, err = zlib.NewReader(bytes.NewReader(data))
	return err
}

// cutNumber reads a number with a variable size at the start of a block of data. The size is zero if there is no correct
// number.
//
// Parameters:
//   - data: the data.
func cutNumber(data []byte) (value uint64, size int) {
	if len(data) == 0 {
		return 0, 0
	}
	size = bits.LeadingZeros8(data[0]) + 1
	if size > 8 || size > len(data) {
		return 0, 0
	}
	value = uint64(data[0]) &^ (0x80 >> (size - 1))
	for _, b := range data[1:size] {
		value = value<<8 | uint64(b)
	}
	return value, size
}

// errLaces is the error for a block with incorrect sizes of its frames.
var errLaces = fmt.Errorf("error parsing frame sizes: %w", avutil.ErrInvalidData)

// splitLaces finds the frames in a block.
//
// Parameters:
//   - data: the block after its header.
//   - method: the method that the file uses to write the sizes: 0 is for one frame, 1 is for the method of Xiph, 2 is for
//     frames with equal sizes, and 3 is for differences.
//
// The result contains the sizes of the frames and the position of the first one. The sizes are valid until the next call.
func (d *demuxer) splitLaces(data []byte, method int) (sizes []int, start int, err error) {
	if method == 0 {
		d.laces[0] = len(data)
		return d.laces[:1], 0, nil
	}
	if len(data) == 0 {
		return nil, 0, errLaces
	}
	sizes = d.laces[:int(data[0])+1]
	last := len(sizes) - 1
	at, total := 1, 0 // The position in the data, and the sum of the known sizes.
	switch method {
	case 1:
		for i := range last {
			sizes[i] = 0
			for more := true; more; at++ {
				if len(data)-at <= total {
					return nil, 0, errLaces
				}
				sizes[i] += int(data[at])
				total += int(data[at])
				more = data[at] == 0xFF
			}
		}
	case 2:
		if (len(data)-1)%len(sizes) != 0 {
			return nil, 0, errLaces
		}
		for i := range sizes {
			sizes[i] = (len(data) - 1) / len(sizes)
		}
		return sizes, 1, nil
	case 3:
		size := int64(0)
		for i := range max(last, 1) {
			number, n := cutNumber(data[at:])
			if n == 0 {
				return nil, 0, errLaces
			}
			if i == 0 {
				size = int64(min(number, math.MaxInt64))
			} else {
				size += int64(number) - (1<<(7*n-1) - 1) // The number is a difference, which can be negative.
			}
			if size < 0 || size > math.MaxInt32 {
				return nil, 0, errLaces
			}
			sizes[i] = int(size)
			total += sizes[i]
			at += n
		}
		if last == 0 {
			total = 0 // The only frame has all remaining bytes.
		}
	}
	if sizes[last] = len(data) - at - total; sizes[last] < 0 {
		return nil, 0, errLaces
	}
	return sizes, at, nil
}

// block is a block of a cluster with the information that belongs to it.
type block struct {
	blob
	duration       uint64 // In the time base of the stream. Zero if it is not known.
	key            bool
	additions      []blockAddition
	discardPadding int64
}

// readBlock finds the packets in a block.
//
// Parameters:
//   - b: the block.
//   - simple: the header of the block tells if it is a key frame.
func (d *demuxer) readBlock(b *block, simple bool) error {
	number, n := cutNumber(b.Data)
	if n == 0 {
		return fmt.Errorf("a block has no track number: %w", avutil.ErrInvalidData)
	}
	t := d.trackByNumber(number)
	data := b.Data[n:]
	if t == nil || len(data) < 3 {
		return fmt.Errorf("the header of a block is not correct: %w", avutil.ErrInvalidData)
	}
	s := t.stream
	if s == nil || s.Discard >= avcodec.DiscardAll {
		return nil
	}
	b.duration = min(b.duration, math.MaxInt64)
	offset, flags := int64(int16(binary.BigEndian.Uint16(data))), data[2]
	data = data[3:]
	if simple {
		b.key = flags&0x80 != 0
	}

	clusterTime := d.cluster.Time
	timed := clusterTime != math.MaxUint64 && (offset >= 0 || clusterTime >= uint64(-offset))
	time := int64(avutil.NoTimestamp)
	if timed {
		time = int64(uint64(float64(clusterTime)/t.TimeScale)) + offset - t.delay
		if t.Type == trackSubtitle && uint64(time) < uint64(t.end) {
			b.key = false // Subtitles that overlap are not key frames.
		}
		if b.key {
			d.in.ReduceIndex(s)
			s.AddEntry(avformat.IndexEntry{Position: d.cluster.position, Time: time, Key: true})
		}
	}
	if d.skipToKey && t.Type != trackSubtitle {
		if time < d.skipToTime {
			return nil
		}
		if b.key {
			d.skipToKey = false
		} else if !s.DropsToKey() {
			d.in.Warn("File is broken, keyframes not correctly marked!")
			d.skipToKey = false
		}
	}

	sizes, start, err := d.splitLaces(data, int(flags&6>>1))
	if err != nil {
		return err
	}
	data = data[start:]
	trusted := t.DefaultDuration != 0
	if t.Audio.SampleRate == 8000 && s.ID == avcodec.AC3 && (s.SampleRate != 8000 || s.FrameSize == 0) {
		trusted = false // Some files have the default sample rate and a duration that agrees with it.
	}
	if b.duration == 0 && trusted {
		b.duration = uint64(avutil.RescaleTime(int64(t.DefaultDuration*uint64(len(sizes))), nanoseconds, s.TimeBase))
	}
	if timed {
		t.end = int64(max(uint64(t.end), uint64(time)+b.duration))
	}
	count := uint64(len(sizes))
	for i, size := range sizes {
		duration := int64(b.duration*uint64(i+1)/count - b.duration*uint64(i)/count)
		if err := d.readFrame(t, b, data[:size], time, duration); err != nil {
			return err
		}
		if duration == 0 {
			time = avutil.NoTimestamp
		} else if time != avutil.NoTimestamp {
			time += duration
		}
		data = data[size:]
	}
	return nil
}

// readFrame makes the packets for one frame in a block.
//
// Parameters:
//   - t: the track.
//   - b: the block.
//   - data: the frame.
//   - time: the time of the frame.
//   - duration: the duration of the frame, or zero.
func (d *demuxer) readFrame(t *track, b *block, data []byte, time, duration int64) error {
	buffer := b.buffer // It is nil if the data is not in the block.
	if t.decoder != nil {
		var err error
		if data, err = t.decoder.decode(data); err != nil {
			return err
		}
		buffer = nil
	}
	p := avcodec.Packet{
		PTS: time, DTS: avutil.NoTimestamp, Duration: duration, Position: b.Position, Stream: t.stream.Index, Key: b.key,
	}
	switch t.stream.ID {
	case avcodec.WebVTT:
		return d.queueWebVTT(p, data, buffer)
	case "wavpack":
		var err error
		if data, err = joinWavPack(data, t.wavPack); err != nil {
			return err
		}
		buffer = nil
	case avcodec.ProRes:
		if len(data) < 8 || string(data[4:8]) != "icpf" {
			header := binary.BigEndian.AppendUint32(make([]byte, 0, len(data)+8), uint32(len(data)+8))
			data, buffer = append(append(header, "icpf"...), data...), nil
		}
	default:
		if t.real != nil {
			return t.real.add(d, p, data)
		}
	}
	if len(data) == 0 && len(b.additions) == 0 {
		return nil
	}
	if !d.webM && len(b.additions) > 0 && t.MaxAdditionID == 0 {
		if err := d.deviation(fmt.Sprintf("Unexpected BlockAdditions found in a Block from Track with TrackNumber %d where MaxBlockAdditionID is 0", t.Number)); err != nil {
			return err
		}
	}
	for i := range b.additions {
		if a := &b.additions[i]; len(a.Data.Data) > 0 {
			if err := d.readAddition(t, &p, a.Data.Data, a.ID); err != nil {
				return err
			}
		}
	}
	if b.discardPadding > 0 {
		p.SkipEnd = samples(b.discardPadding, t.stream.SampleRate)
	} else if b.discardPadding < 0 {
		p.SkipStart = -samples(b.discardPadding, t.stream.SampleRate)
	}
	if t.decodeTime {
		p.PTS, p.DTS = p.DTS, p.PTS
	}
	p.SetBuffer(buffer, data)
	d.queue = append(d.queue, p)
	return nil
}

// joinWavPack restores the headers of WavPack blocks, because a Matroska file contains only a part of them.
//
// Parameters:
//   - data: the frame in the file.
//   - version: the version of the format.
func joinWavPack(data []byte, version uint16) ([]byte, error) {
	order := binary.LittleEndian
	invalid := fmt.Errorf("error parsing a wavpack block: %w", avutil.ErrInvalidData)
	if len(data) < 12 {
		return nil, invalid
	}
	samples := order.Uint32(data)
	out := make([]byte, 0, len(data)+32)
	for data = data[4:]; len(data) >= 8; {
		flags, checksum := order.Uint32(data), order.Uint32(data[4:])
		data = data[8:]
		size := len(data)
		if flags&0x1800 != 0x1800 { // The block is not the first one and the last one of the frame.
			if len(data) < 4 {
				return nil, invalid
			}
			given := order.Uint32(data)
			if data = data[4:]; int64(given) > int64(len(data)) {
				return nil, invalid
			}
			size = int(given)
		}
		out = append(out, "wvpk"...)
		out = order.AppendUint32(out, uint32(size+24))
		out = order.AppendUint16(out, version)
		out = append(out, make([]byte, 10)...) // The number of the track, the total number of samples, and the position.
		out = order.AppendUint32(out, samples)
		out = order.AppendUint32(out, flags)
		out = order.AppendUint32(out, checksum)
		out = append(out, data[:size]...)
		data = data[size:]
	}
	return out, nil
}

// queueWebVTT makes a packet from a frame of WebVTT subtitles. The frame starts with two lines: the identifier and the
// settings.
//
// Parameters:
//   - p: the packet without its data.
//   - data: the frame.
//   - buffer: the memory of the frame, or nil.
func (d *demuxer) queueWebVTT(p avcodec.Packet, data []byte, buffer *avutil.Buffer) error {
	for _, kind := range []avcodec.SideDataType{avcodec.SideWebVTTIdentifier, avcodec.SideWebVTTSettings} {
		end := bytes.IndexAny(data, "\r\n")
		if end < 0 {
			return fmt.Errorf("a WebVTT block has no text: %w", avutil.ErrInvalidData)
		}
		line, rest := data[:end], data[end:]
		if rest[0] == '\r' {
			rest = rest[1:]
		}
		if len(rest) == 0 || rest[0] != '\n' {
			return fmt.Errorf("a WebVTT block has an incorrect line: %w", avutil.ErrInvalidData)
		}
		if len(line) > 0 {
			p.SideData.Set(kind, bytes.Clone(line))
		}
		data = rest[1:]
	}
	p.Key = false
	p.SetBuffer(buffer, bytes.TrimRight(data, "\r\n"))
	d.queue = append(d.queue, p)
	return nil
}

// readAddition reads the additional data of a block.
//
// Parameters:
//   - t: the track.
//   - p: the packet that gets the data.
//   - data: the data.
//   - id: the number that selects the description of the data in the track.
func (d *demuxer) readAddition(t *track, p *avcodec.Packet, data []byte, id uint64) error {
	if !d.webM && t.MaxAdditionID != 0 && id > t.MaxAdditionID {
		message := fmt.Sprintf("BlockAddID %d is higher than the reported MaxBlockAdditionID %d for Track with TrackNumber %d", id, t.MaxAdditionID, t.Number)
		if err := d.deviation(message); err != nil {
			return err
		}
	}
	var mapping *additionMapping
	for i := range t.Mappings {
		if t.Mappings[i].Value == id {
			mapping = &t.Mappings[i]
			break
		}
	}
	if mapping == nil && id != additionOpaque && !d.webM {
		d.in.Warn(fmt.Sprintf("BlockAddID %d has no mapping. Skipping", id))
		return nil
	}
	if mapping != nil && mapping.Type != 0 {
		id = mapping.Type
	}
	if id == additionT35 {
		return readMessage(p, data)
	}
	p.SideData.Set(avcodec.SideMatroskaBlockAdditional, append(binary.BigEndian.AppendUint64(nil, id), data...))
	return nil
}

// readMessage reads a message in the format ITU-T T.35. It ignores unknown messages.
//
// Parameters:
//   - p: the packet that gets the data.
//   - data: the message.
func readMessage(p *avcodec.Packet, data []byte) error {
	if len(data) < 6 {
		return nil
	}
	country, order := data[0], binary.BigEndian
	if data = data[1:]; country == countryUK {
		data = data[1:] // The country code has a second byte.
	}
	provider := order.Uint16(data)
	data = data[2:]
	switch {
	case country == countryUS && provider == providerSamsung:
		if order.Uint16(data) != 1 || len(data) < 3 || data[2] != 4 {
			return nil
		}
		metadata, err := avcodec.ParseHDR10Plus(data[3:])
		if err != nil {
			return err
		}
		p.SideData.Set(avcodec.SideHDR10Plus, avcodec.PackSideData(*metadata))
	case country == countryUS && provider == providerSMPTE:
		if order.Uint16(data) != 1 {
			return nil
		}
		metadata, err := avcodec.ParseHDR2094App5(data[2:])
		if err != nil {
			return err
		}
		p.SideData.Set(avcodec.SideHDR2094App5, avcodec.PackSideData(*metadata))
	case country == countryUK && provider == providerVNova:
		if len(data) < 2 {
			return fmt.Errorf("the LCEVC data is too short: %w", avutil.ErrInvalidData)
		}
		p.SideData.Set(avcodec.SideLCEVC, bytes.Clone(data))
	}
	return nil
}

// realAudio puts the parts of RealAudio frames in the correct order. The encoder mixed the parts of several blocks, so that
// the loss of one block has a smaller effect.
type realAudio struct {
	codec      avcodec.ID
	codedSize  int
	rows       int // The number of blocks that belong together.
	rowSize    int // The size of a block.
	partSize   int
	packetSize int // The size of a packet for the decoder.

	data []byte
	row  int   // The number of blocks in data.
	time int64 // The time of the first block.
}

// reset removes the data, because the position in the file changed.
func (a *realAudio) reset() { a.row = 0 }

// add adds a block. It makes packets when all blocks that belong together are present.
//
// Parameters:
//   - d: the demuxer that gets the packets.
//   - p: a packet with the properties of the block.
//   - block: the data of the block.
func (a *realAudio) add(d *demuxer, p avcodec.Packet, block []byte) error {
	if a.row == 0 {
		a.time = p.PTS
	}
	size, half := a.rowSize, a.rows/2
	if a.codec == "ra_288" {
		size = a.codedSize * half
	}
	if len(block) < size {
		return fmt.Errorf("corrupt RM-style audio packet size: %w", avutil.ErrInvalidData)
	}
	switch a.codec {
	case "ra_288":
		for x := range half {
			copy(a.data[2*x*a.rowSize+a.row*a.codedSize:], block[x*a.codedSize:][:a.codedSize])
		}
	case "sipr":
		copy(a.data[a.row*a.rowSize:], block[:a.rowSize])
	default:
		for x := range a.rowSize / a.partSize {
			to := a.rows*x + (a.rows+1)/2*(a.row&1) + a.row>>1
			copy(a.data[a.partSize*to:], block[x*a.partSize:][:a.partSize])
		}
	}
	if a.row++; a.row < a.rows {
		return nil
	}
	a.row = 0
	if a.codec == "sipr" {
		rm.ReorderSipr(a.data, len(a.data))
	}
	for at := 0; at+a.packetSize <= len(a.data); at += a.packetSize {
		next := avcodec.Packet{PTS: a.time, DTS: avutil.NoTimestamp, Position: p.Position, Stream: p.Stream}
		next.Allocate(a.packetSize)
		copy(next.Data, a.data[at:])
		d.queue = append(d.queue, next)
		a.time = avutil.NoTimestamp // The time is only for the first packet.
	}
	return nil
}
