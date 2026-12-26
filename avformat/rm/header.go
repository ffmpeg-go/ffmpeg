// The headers of RealMedia files and IVR files
// Copyright (c) 2000, 2001 Fabrice Bellard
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

// Ported to Go from libavformat/rmdec.c and libavformat/rm.c in FFmpeg 9.1.

package rm

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var little, big = binary.LittleEndian, binary.BigEndian

// These are the marks of the parts of the file.
const (
	tagAudio    = ".ra\xFD" // The header of an audio stream. It is also the start of a RealAudio file.
	tagLossless = "LSD:"    // The header of a RealAudio Lossless stream.
	tagVariants = "MLTI"    // The headers of a stream with several bit rates.
	tagIndex    = "INDX"
	tagData     = "DATA"
)

// These are the methods that change the order of the audio data.
const (
	orderGeneral      = "genr" // For Cook and ATRAC3.
	orderNone         = "Int0"
	orderFrames       = "Int4" // For RealAudio 2 (28.8K).
	orderSipr         = "sipr"
	orderVariable     = "vbrf" // For AAC. The packets have different sizes.
	orderVariableSync = "vbrs"
)

const (
	streamAttachedInfo = "logical-fileinfo" // The type of a stream that contains only metadata.
	mostExtradata      = 1<<24 - 1
	indexEntrySize     = 14
)

// codecTags lists the codes of the codecs.
var codecTags = avformat.ParseTags(`
rv10: RV10
rv20: RV20 RVTR
rv30: RV30
rv40: RV40
rv60: RV60
ac3: dnet
ra_144: lpcJ
ra_288: 28_8
cook: cook
atrac3: atrc
sipr: sipr
aac: raac racp
ralf: LSD:
clearvideo: CLV1
`)

// metadataNames lists the tags in the order of the file.
var metadataNames = [4]string{"title", "author", "copyright", "comment"}

// tagNumber returns the mark of a part as a big-endian number.
//
// Parameters:
//   - tag: the mark.
func tagNumber(tag string) uint32 { return big.Uint32([]byte(tag)) }

// text reads a field with a text.
//
// Parameters:
//   - size: the number of bytes in the field.
//   - most: the largest number of bytes in the result.
func (d *packets) text(size int64, most int) string {
	text, used := d.in.Reader.Text(size, most)
	d.in.Reader.Skip(size - used)
	return text
}

// shortText reads a text after a byte with its size. Refer to [packets.text].
//
// Parameters:
//   - most: the largest number of bytes in the result.
func (d *packets) shortText(most int) string { return d.text(int64(d.in.Reader.Byte()), most) }

// readMetadata reads the four tags of a file.
//
// Parameters:
//   - wide: the sizes have 2 bytes.
func (d *packets) readMetadata(wide bool) {
	for _, name := range metadataNames {
		var size int64
		if wide {
			size = int64(d.in.Reader.Big16())
		} else {
			size = int64(d.in.Reader.Byte())
		}
		if size > 0 {
			d.in.Metadata.Set(name, d.text(size, 1023))
		}
	}
}

// readExtradata reads the data for the decoder.
//
// Parameters:
//   - s: the stream.
//   - size: the number of bytes.
func (d *packets) readExtradata(s *avformat.Stream, size uint32) (err error) {
	if size > mostExtradata {
		return fmt.Errorf("extradata size %d too large: %w", size, avutil.ErrInvalidData)
	}
	if s.Extradata, err = d.in.Reader.Bytes(int64(size)); err == nil && d.in.Reader.EOF() {
		err = avutil.ErrInvalidData
	}
	return err
}

// readAudio reads the header of an audio stream after its mark.
//
// Parameters:
//   - s: the stream.
//   - file: the header is the start of a RealAudio file. Thus it contains metadata, but no data for the decoder.
func (d *packets) readAudio(s *avformat.Stream, file bool) error {
	r, m := d.in.Reader, d.media[s.Index]
	version := r.Big16()
	if version == 3 {
		d.readAudio3(s, m)
		return nil
	}
	r.Skip(2)
	r.Big32() // The mark ".ra4" or ".ra5".
	r.Big32() // The size of the data.
	r.Big16() // The version again.
	r.Big32() // The size of the header.
	flavor := r.Big16()
	codedSize := int32(r.Big32())
	if codedSize < 0 {
		return avutil.ErrInvalidData
	}
	m.codedSize = int(codedSize)
	r.Big32()
	if bytes := r.Big32(); version == 4 && bytes != 0 {
		s.BitRate = 8 * int64(bytes) / 60 // The field gives the number of bytes in a minute.
	}
	r.Big32()
	m.groupHeight, s.BlockAlign, m.subSize = int(r.Big16()), int(r.Big16()), int(r.Big16())
	r.Big16()
	if version == 5 {
		r.Next(6)
	}
	s.SampleRate = int(r.Big16())
	r.Big32()
	s.Layout.Channels = int(r.Big16())

	var code [4]byte
	if version == 5 {
		m.order = r.Tag()
		if r.Read(code[:]) < len(code) {
			return avutil.ErrInvalidData
		}
	} else {
		copy(code[:], d.shortText(255))
		m.order = string(code[:])
		// As in FFmpeg, a shorter text does not replace the last characters.
		if text := d.shortText(255); len(text) < len(code) {
			copy(code[:], text+"\x00")
		} else {
			copy(code[:], text)
		}
	}
	s.Type, s.Tag = avcodec.Audio, little.Uint32(code[:])
	s.ID = avformat.TagTables{codecTags}.Codec(s.Tag)
	if err := d.readCodec(s, m, int(version), int(flavor), file); err != nil {
		return err
	}
	if err := m.checkOrder(s); err != nil {
		return err
	}
	if file {
		r.Next(3)
		d.readMetadata(false)
	}
	return nil
}

// readAudio3 reads the rest of a header with the version 3. The codec is always RealAudio 1 (14.4K).
//
// Parameters:
//   - s: the stream.
//   - m: its state.
func (d *packets) readAudio3(s *avformat.Stream, m *media) {
	r := d.in.Reader
	size := int64(r.Big16())
	end := size + r.Tell()
	r.Skip(8)
	bytes := r.Big16()
	r.Skip(4)
	d.readMetadata(false)
	if end >= r.Tell()+2 {
		r.Byte()
		d.shortText(255) // The code of the codec.
	}
	if end > r.Tell() {
		r.Skip(end - r.Tell())
	}
	if bytes != 0 {
		s.BitRate = 8 * int64(bytes) / 60
	}
	s.SampleRate, s.Layout = 8000, avutil.Mono
	s.Type, s.ID = avcodec.Audio, "ra_144"
	m.order = orderNone
}

// readCodec reads the part of an audio header that is different for each codec.
//
// Parameters:
//   - s: the stream.
//   - m: its state.
//   - version: the version of the header.
//   - flavor: the variant of the codec.
//   - file: refer to [packets.readAudio].
func (d *packets) readCodec(s *avformat.Stream, m *media, version, flavor int, file bool) error {
	switch s.ID {
	case "ac3":
		s.Parsing = avformat.ParseFull
	case "ra_288":
		s.Extradata = nil
		m.partSize, s.BlockAlign = s.BlockAlign, m.codedSize
	case "cook", "atrac3", "sipr":
		if s.ID == "cook" {
			s.Parsing = avformat.ParseHeaders
		}
		var size uint32
		if !file {
			var err error
			if size, err = d.extradataSize(version); err != nil {
				return err
			}
		}
		m.partSize = s.BlockAlign
		if s.ID == "sipr" {
			if flavor >= len(SiprPacketSizes) {
				return fmt.Errorf("bad SIPR file flavor %d: %w", flavor, avutil.ErrInvalidData)
			}
			s.BlockAlign, s.Parsing = SiprPacketSizes[flavor], avformat.ParseRaw
		} else {
			if m.subSize <= 0 {
				return fmt.Errorf("sub_packet_size is invalid: %w", avutil.ErrInvalidData)
			}
			s.BlockAlign = m.subSize
		}
		return d.readExtradata(s, size)
	case "aac":
		size, err := d.extradataSize(version)
		if err != nil || size == 0 {
			return err
		}
		d.in.Reader.Byte()
		return d.readExtradata(s, size-1)
	}
	return nil
}

// extradataSize reads the size of the data for the decoder and the bytes before it.
//
// Parameters:
//   - version: the version of the header.
func (d *packets) extradataSize(version int) (uint32, error) {
	r := d.in.Reader
	r.Next(3)
	if version == 5 {
		r.Byte()
	}
	size := r.Big32()
	if size > mostSize-64 {
		return 0, fmt.Errorf("codecdata_length too large: %w", avutil.ErrInvalidData)
	}
	return size, nil
}

// checkOrder examines the values for the order of the audio data.
//
// Parameters:
//   - s: the stream.
func (m *media) checkOrder(s *avformat.Stream) error {
	switch m.order {
	case orderFrames:
		coded := m.codedSize * m.groupHeight
		if m.codedSize > m.partSize || m.groupHeight <= 1 || coded != 2*m.partSize {
			return fmt.Errorf("mismatching interleaver parameters: %w", avutil.ErrInvalidData)
		}
	case orderGeneral:
		if m.subSize <= 0 || m.subSize > m.partSize || m.partSize%m.subSize != 0 {
			return avutil.ErrInvalidData
		}
	case orderSipr:
	case orderNone, orderVariable, orderVariableSync:
		return nil
	default:
		return fmt.Errorf("unknown interleaver %q: %w", m.order, avutil.ErrInvalidData)
	}
	if size := m.partSize * m.groupHeight; s.BlockAlign <= 0 || size > mostSize || size < s.BlockAlign {
		return avutil.ErrInvalidData
	}
	return nil
}

// readCodecHeader reads the header of the codec of a stream.
//
// Parameters:
//   - s: the stream.
//   - size: the number of bytes.
func (d *packets) readCodecHeader(s *avformat.Stream, size uint32) error {
	if size > mostSize {
		return avutil.ErrInvalidData
	}
	if size == 0 {
		return nil
	}
	if s.Type != avcodec.Unknown && s.Type != avcodec.Data {
		return fmt.Errorf("the stream has two headers: %w", avutil.ErrInvalidData)
	}
	r := d.in.Reader
	s.SetTimeBase(64, 1, 1000)
	start := r.Tell()
	switch tag := string(r.Peek(4)); tag {
	case tagAudio:
		r.Next(4)
		if err := d.readAudio(s, false); err != nil {
			return err
		}
	case tagLossless:
		if err := d.readExtradata(s, size); err != nil {
			return err
		}
		s.Type = avcodec.Audio
		if len(s.Extradata) >= 4 {
			s.Tag = little.Uint32(s.Extradata)
		}
		s.ID = avformat.TagTables{codecTags}.Codec(s.Tag)
	default:
		r.Next(4)
		if err := d.readVideoHeader(s, int64(size), start); err != nil {
			return err
		}
	}
	d.skipHeader(start, size)
	return nil
}

// skipHeader goes to the end of the header of a codec.
//
// Parameters:
//   - start: the position of the header.
//   - size: the number of its bytes.
func (d *packets) skipHeader(start int64, size uint32) {
	if used := d.in.Reader.Tell() - start; used <= int64(size) {
		d.in.Reader.Skip(int64(size) - used)
	} else {
		d.in.Warn(fmt.Sprintf("codec_data_size %d < size %d", size, used))
	}
}

// readVideoHeader reads the header of a video stream after its size. A stream with a different type stays a data stream.
//
// Parameters:
//   - s: the stream.
//   - size: the number of bytes in the header.
//   - start: the position of the header.
func (d *packets) readVideoHeader(s *avformat.Stream, size, start int64) error {
	r := d.in.Reader
	video := r.Tag() == "VIDO"
	if video {
		s.Tag = r.Uint32(little)
		s.ID = avformat.TagTables{codecTags}.Codec(s.Tag)
	}
	if !video || s.ID == avcodec.None {
		d.in.Warn("Unsupported stream type")
		return nil
	}
	s.Width, s.Height = int(r.Big16()), int(r.Big16())
	r.Skip(6)
	s.Type, s.Parsing = avcodec.Video, avformat.ParseTimestamps
	rate := int32(r.Big32())
	if err := d.readExtradata(s, uint32(size-(r.Tell()-start))); err != nil {
		return err
	}
	if rate > 0 {
		s.AverageRate, _ = avutil.Reduce(int64(rate), 0x10000, 1<<30-1)
		s.BaseRate = s.AverageRate
	} else if d.in.Detection&avformat.DetectExplode != 0 {
		return fmt.Errorf("invalid framerate: %w", avutil.ErrInvalidData)
	}
	return nil
}

// readVariants reads the headers of a stream with several bit rates. Each variant after the first one gets a new stream.
//
// Parameters:
//   - s: the stream.
func (d *packets) readVariants(s *avformat.Stream) error {
	r := d.in.Reader
	for range r.Big16() {
		r.Big16()
	}
	count := int(r.Big16())
	if count != 1 {
		d.in.Warn(fmt.Sprintf("MLTI with multiple (%d) MDPR", count))
	}
	first := s
	for i := range count {
		if i > 0 {
			s = d.addStream(avcodec.Data)
			s.Code, s.BitRate, s.Start, s.Duration = first.Code+i<<16, first.BitRate, first.Start, first.Duration
			if s.Index >= d.in.StreamLimit() {
				return errors.New("too many streams")
			}
		}
		if err := d.readCodecHeader(s, r.Big32()); err != nil {
			return err
		}
	}
	return nil
}

// readFileInfo reads the names and the values of a stream that contains only metadata.
func (d *packets) readFileInfo() {
	r := d.in.Reader
	r.Next(4) // The size.
	if r.Big16() != 0 {
		d.in.Warn("Unsupported version")
		return
	}
	r.Skip(6 * int64(r.Big16())) // The streams.
	r.Skip(2 * int64(r.Big16())) // The rules.
	for range r.Big16() {
		r.Big32()
		if r.Big16() != 0 {
			d.in.Warn("Unsupported Name value property version")
			return
		}
		name := d.shortText(127)
		if kind, size := r.Big32(), int64(r.Big16()); kind == 2 {
			d.in.Metadata.Set(name, d.text(size, 127))
		} else {
			r.Skip(size)
		}
	}
}

// open implements the function Open of the descriptor of RealMedia files.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	d, r := &demuxer{packets: packets{in: in}}, in.Reader
	switch r.Tag() {
	case tagAudio:
		d.audioFile = true
		return d, d.readAudio(d.addStream(avcodec.Unknown), true)
	case ".RMF", ".RMP":
	default:
		return nil, avutil.ErrInvalidData
	}
	size := int32(r.Big32())
	if size < 0 {
		return nil, avutil.ErrInvalidData
	}
	r.Skip(int64(size) - 8)

	var index, data int64
	for {
		if r.EOF() {
			return nil, avutil.ErrInvalidData
		}
		tag, size, version := r.Tag(), int32(r.Big32()), r.Big16()
		if size < 10 && tag != tagData || version != 0 && version != 2 {
			return nil, avutil.ErrInvalidData
		}
		switch tag {
		case "PROP":
			r.Next(5 * 4) // The bit rates, the sizes and the number of the packets.
			in.SetDuration(int64(r.Big32()) * 1000)
			r.Big32() // The time to fill the buffer of the player.
			if version == 0 {
				index = int64(r.Big32())
			} else {
				index = int64(r.Big64())
			}
			data = int64(r.Big32())
			r.Next(4) // The number of streams, and flags.
		case "CONT":
			d.readMetadata(true)
		case "MDPR":
			if err := d.readStream(); err != nil {
				return nil, err
			}
		case tagData:
			r.Big32() // The number of packets.
			headerSize := int64(18)
			if version == 2 {
				headerSize = 30
				r.Skip(12)
			}
			r.Big32() // The position of the next data.
			if data == 0 {
				data = r.Tell() - headerSize
			}
			if index != 0 && r.Seekable() && in.Flags&avformat.FlagIgnoreIndex == 0 && r.SeekTo(index) == nil {
				if err := d.readIndex(); err != nil {
					in.Warn(err.Error())
				}
				r.SeekTo(data + headerSize)
			}
			return d, nil
		default:
			r.Skip(int64(size) - 10)
		}
	}
}

// readStream reads the description of a stream.
func (d *demuxer) readStream() error {
	r := d.in.Reader
	var s avformat.Stream // The values before the type of the stream is known.
	s.Code = int(r.Big16())
	r.Big32() // The highest bit rate.
	s.BitRate = int64(r.Big32())
	r.Next(2 * 4) // The sizes of the packets.
	s.Start = int64(r.Big32())
	r.Big32() // The time to fill the buffer of the player.
	if s.Duration = int64(r.Big32()); s.Duration > 0 {
		d.in.SetDuration(avutil.NoTimestamp)
	}
	d.shortText(127) // The description.
	kind := d.shortText(127)
	size := r.Big32()
	start, tag := r.Tell(), string(r.Peek(4))
	if kind == streamAttachedInfo && size > 0 && size <= mostSize && tag != tagVariants && tag != tagAudio && tag != tagLossless {
		d.readFileInfo()
		d.skipHeader(start, size)
		return nil
	}
	stream := d.addStream(avcodec.Data)
	stream.Code, stream.BitRate, stream.Start, stream.Duration = s.Code, s.BitRate, s.Start, s.Duration
	if tag != tagVariants {
		return d.readCodecHeader(stream, size)
	}
	r.Next(4)
	if err := d.readVariants(stream); err != nil {
		return err
	}
	r.SeekTo(start + int64(size))
	return nil
}

// readIndex reads the positions of the key frames of all streams.
func (d *demuxer) readIndex() error {
	r := d.in.Reader
	for {
		if r.Tag() != tagIndex {
			return errors.New("the index has an incorrect mark")
		}
		if size := r.Big32(); size < 20 {
			return errors.New("the index is too short")
		}
		version := r.Big16()
		if version != 0 && version != 2 {
			return avutil.ErrInvalidData
		}
		count, number, next := int64(r.Big32()), int(r.Big16()), int64(r.Big32())
		if version == 2 {
			r.Skip(4)
		}
		if err := d.readEntries(number, count, version == 2); err != nil {
			return err
		}
		if next == 0 {
			return nil
		}
		if r.Tell() < next && r.SeekTo(next) != nil {
			return errors.New("non-linear index detected, not supported")
		}
	}
}

// readEntries reads the entries of the index of one stream.
//
// Parameters:
//   - number: the number of the stream.
//   - count: the number of entries.
//   - wide: the positions have 8 bytes.
func (d *demuxer) readEntries(number int, count int64, wide bool) error {
	r := d.in.Reader
	var stream *avformat.Stream
	for _, s := range d.in.Streams {
		if s.Code == number {
			stream = s
			break
		}
	}
	if stream == nil {
		d.in.Warn(fmt.Sprintf("Invalid stream index %d for index at pos %d", number, r.Tell()))
		return nil
	}
	if (r.Size()-r.Tell())/indexEntrySize < count {
		d.in.Warn(fmt.Sprintf("Nr. of packets in packet index for stream index %d exceeds filesize", number))
		return nil
	}
	for range count {
		if r.EOF() {
			return avutil.ErrInvalidData
		}
		r.Skip(2)
		e := avformat.IndexEntry{Time: int64(r.Big32()), Key: true}
		if wide {
			e.Position = int64(r.Big64())
		} else {
			e.Position = int64(r.Big32())
		}
		r.Skip(4) // The number of the packet.
		stream.AddEntry(e)
	}
	return nil
}
