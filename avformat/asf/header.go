// The header of ASF files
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

// Ported to Go from libavformat/asfdec_f.c and libavformat/asf.c in FFmpeg 9.1.

package asf

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avformat/language"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of the values in the metadata.
const (
	valueText   = 0
	valueBytes  = 1
	valueBool   = 2
	valueUint32 = 3
	valueUint64 = 4
	valueUint16 = 5
	valueASCII  = -1 // This type is only for the function readTag.
)

// nameSize is the largest number of bytes in the UTF-8 text of a name.
const nameSize = 1023

// maxValueSize is the limit for the size of a value in the metadata.
const maxValueSize = (math.MaxInt32 - 22) / 2

// headerReader reads the objects in the header.
type headerReader struct {
	*demuxer
	exportXMP bool

	// These fields are from the object with the properties of the file.
	fileSize    int64
	playTime    uint64
	notSeekable bool // The file is a recorded transmission. Its size and its duration are not correct.

	languages []string
	aspects   [streamCount]avutil.Rational // The first element is for the full file.
	details   [streamCount]streamDetails
}

// streamDetails is the information about a stream that is not in its main object.
type streamDetails struct {
	bitRate  int64
	language int // The position in the list of languages, or [noLanguage].
	metadata avutil.Dict
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
//   - options: the options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	h := &headerReader{demuxer: &demuxer{in: in}, exportXMP: options.Bool("export_xmp", false)}
	h.noSearch = options.Bool("no_resync_search", false)
	for i := range streamCount {
		h.media[i].stream = -1
		h.details[i].language = noLanguage
	}
	r := in.Reader
	if string(r.Next(16)) != guidHeader {
		return nil, avutil.ErrInvalidData
	}
	r.Skip(8 + 4 + 2) // The size, the number of objects and constant values.
	if err := h.readObjects(); err != nil {
		return nil, err
	}
	if r.Next(16 + 8 + 2); r.EOF() { // The identifier of the file, the number of packets and a constant value.
		return nil, io.EOF
	}
	h.finish()
	return h.demuxer, nil
}

// readObjects reads the objects until the object with the packets.
func (h *headerReader) readObjects() error {
	r := h.in.Reader
	for {
		start := r.Tell()
		id := string(r.Next(16)) // It must be a different statement, because the next operation changes the buffer.
		size := int64(r.Uint64(little))
		if id == guidData {
			h.dataObject, h.dataSize = r.Tell(), -1
			if !h.notSeekable && size >= 100 {
				h.dataSize = size - objectHeaderSize
			}
			return nil
		}
		if size < objectHeaderSize {
			return avutil.ErrInvalidData
		}
		more, err := h.readObject(id, size)
		if err != nil {
			return err
		}
		if !more {
			r.SeekTo(start + size)
		}
	}
}

// readObject reads the contents of an object.
//
// Parameters:
//   - id: the identifier.
//   - size: the number of bytes in the object with its identifier and its size.
//
// The result is true if the next object is in this object, at the position of the reader.
func (h *headerReader) readObject(id string, size int64) (more bool, err error) {
	r, metadata := h.in.Reader, &h.in.Metadata
	switch id {
	case guidFile:
		return false, h.readFile()
	case guidStream:
		return false, h.readStream(size)
	case guidContent:
		h.readContent()
	case guidLanguages:
		h.readLanguages()
	case guidExtendedContent:
		h.readExtendedContent()
	case guidMetadata, guidMetadataLibrary:
		h.readMetadata()
	case guidExtendedStream:
		h.readExtendedStream()
		return true, nil // An object of the type guidStream can follow.
	case guidExtension:
		r.Skip(16 + 6)
		return true, nil
	case guidMarkers:
		h.readMarkers()
	default:
		if r.EOF() {
			return false, io.EOF
		}
		if len(h.in.Key()) > 0 {
			break
		}
		switch id {
		case guidEncryption:
			h.in.Warn("DRM protected stream detected, decoding will likely fail!")
			r.Skip(int64(r.Uint32(little))) // The secret data.
			for _, name := range []string{"ASF_Protection_Type", "ASF_Key_ID", "ASF_License_URL"} {
				length := r.Uint32(little)
				if length > math.MaxUint16 {
					return false, avutil.ErrInvalidData
				}
				h.readTag(metadata, name, valueASCII, int64(length))
			}
		case guidExtendedEncrypted:
			h.in.Warn("Ext DRM protected stream detected, decoding will likely fail!")
			metadata.Set("encryption", "ASF Extended Content Encryption")
		}
	}
	return false, nil
}

// readFile reads the properties of the file.
func (h *headerReader) readFile() error {
	r := h.in.Reader
	r.Skip(16) // The identifier of the file.
	h.fileSize = int64(r.Uint64(little))
	created := int64(r.Uint64(little))
	r.Skip(8) // The number of packets.
	h.playTime = r.Uint64(little)
	r.Skip(8) // The time to send the file.
	h.preroll = int64(r.Uint32(little))
	r.Skip(4)
	h.notSeekable = r.Uint32(little)&1 != 0
	h.smallestPacket = int64(r.Uint32(little))
	h.packetSize = int64(r.Uint32(little))
	if h.smallestPacket >= maxPacketSize {
		return avutil.ErrInvalidData
	}
	r.Skip(4) // The bit rate.
	h.in.Metadata.Set("creation_time", avutil.FormatDate(time.UnixMicro(created/10-epoch)))
	return nil
}

// duration returns the duration of the streams in milliseconds. The result is false if the header does not have it.
func (h *headerReader) duration() (int64, bool) {
	size := h.in.Reader.Size()
	difference := max(size-h.fileSize, h.fileSize-size)
	known := size <= 0 || h.fileSize <= 0 || difference < min(size, h.fileSize)/20
	return int64(h.playTime/ticksPerMillisecond) - h.preroll, known && !h.notSeekable
}

// readStream reads the format of a stream.
//
// Parameters:
//   - size: the number of bytes in the object.
func (h *headerReader) readStream(size int64) error {
	r := h.in.Reader
	start := r.Tell() - objectHeaderSize
	kind, p := string(r.Next(16)), avcodec.Parameters{}
	switch kind {
	case guidAudio:
		p.Type = avcodec.Audio
	case guidVideo:
		p.Type = avcodec.Video
	case guidJPEG:
		p.Type, p.ID = avcodec.Video, avcodec.MJPEG
	case guidCommand:
		p.Type = avcodec.Data
	case guidEmbedded:
	default:
		return errors.New("unknown type of stream")
	}
	r.Skip(16 + 8) // The type of the error correction, and a time.
	formatSize := int64(int32(r.Uint32(little)))
	r.Skip(4)
	code := int(r.Uint16(little) & 0x7F)
	r.Skip(4)
	if kind == guidEmbedded && string(r.Next(16)) == guidEmbeddedAudio {
		p.Type = avcodec.Audio
		r.Skip(16 + 12 + 16 + 4)
	}

	s := h.in.AddStream(p, avutil.Rational{Num: 1, Den: 1000})
	s.WrapBits, s.Code = 32, code
	if duration, known := h.duration(); known {
		s.Duration = duration
	}
	m := &h.media[code]
	m.stream = s.Index
	switch p.Type {
	case avcodec.Audio:
		format, err := riff.ReadWaveHeader(r, formatSize, little, h.in.Warn)
		if err != nil {
			return err
		}
		s.Parameters = format
		if kind == guidEmbedded {
			// The code is frequently incorrect in the files of television recorders.
			s.Tag = 0
			s.ProbeCodec(1)
		}
		if s.ID != avcodec.AAC {
			s.Parsing = avformat.ParseFull
		}
		if r.Tell()+8-start <= size {
			m.scramble.read(r)
		}
	case avcodec.Video:
		if size-(r.Tell()-start) >= 51 {
			return h.readVideo(s, m, size)
		}
	}
	return nil
}

// readVideo reads the format of a video stream.
//
// Parameters:
//   - s: the stream.
//   - m: the state of the stream.
//   - size: the number of bytes in the object.
func (h *headerReader) readVideo(s *avformat.Stream, m *media, size int64) error {
	r := h.in.Reader
	r.Skip(4 + 4 + 1 + 2) // The dimensions and the size of the format.
	b := riff.ReadBitmapHeader(r)
	s.Width, s.Height, s.BitsPerCodedSample = b.Width, b.Height, b.BitsPerPixel
	if extra := int64(int32(b.Size)) - 40; extra > 0 {
		if size < extra {
			return avutil.ErrInvalidData
		}
		if r.Size() >= 0 {
			extra = min(extra, max(r.Size()-r.Tell(), 0))
		}
		s.Extradata, _ = r.Bytes(extra)
	}
	if len(s.Extradata) > 0 && s.BitsPerCodedSample <= 8 {
		m.palette = make([]byte, paletteSize)
		copy(m.palette, s.Extradata)
	}
	s.Tag = b.Tag
	s.ID = avformat.TagTables{riff.VideoTags, riff.UnofficialTags}.Codec(b.Tag)
	if b.Tag == avformat.MakeTag("DVR ") {
		// The size and the extradata are frequently incorrect in these files.
		s.Parsing = avformat.ParseFull
		s.Width, s.Height, s.Extradata = 0, 0, nil
	}
	switch s.ID {
	case avcodec.H264:
		s.Parsing = avformat.ParseOnce
	case avcodec.MPEG4, avcodec.HEVC:
		s.Parsing = avformat.ParseFull
	}
	return nil
}

// readExtendedStream reads the additional properties of a stream.
func (h *headerReader) readExtendedStream() {
	r := h.in.Reader
	r.Skip(8 + 8) // The start and the end.
	bitRate := r.Uint32(little)
	r.Skip(7 * 4) // The sizes of the buffers, and the flags.
	code, language := int(r.Uint16(little)), int(r.Uint16(little))
	r.Skip(8) // The duration of a frame.
	names, extensions := r.Uint16(little), r.Uint16(little)
	for range names {
		r.Skip(2)
		r.Skip(int64(r.Uint16(little)))
	}
	var m media // The values for a stream that is not possible are not necessary.
	extension := &m.extensions
	if code < streamCount {
		h.details[code].bitRate, h.details[code].language = int64(bitRate), language
		extension = &h.media[code].extensions
	}
	*extension = nil
	for i := range int(extensions) {
		id := r.Tag()
		r.Skip(12)
		size, information := r.Uint16(little), int32(r.Uint32(little))
		if information < 0 {
			return
		}
		r.Skip(int64(information))
		if i < maxExtensions {
			*extension = append(*extension, payloadExtension{id[0], size})
		}
	}
}

// readName reads a text and goes to its end.
//
// Parameters:
//   - size: the number of bytes.
func (h *headerReader) readName(size int64) string {
	r := h.in.Reader
	name, used := r.UTF16(size, little)
	if used < size {
		r.Skip(size - used)
	}
	return name[:min(len(name), nameSize)]
}

// readValue reads a number.
//
// Parameters:
//   - kind: the type of the value. The function reads nothing if this type is not a number.
func (h *headerReader) readValue(kind int) uint64 {
	r := h.in.Reader
	switch kind {
	case valueBool, valueUint16:
		return uint64(r.Uint16(little))
	case valueUint32:
		return uint64(r.Uint32(little))
	case valueUint64:
		return r.Uint64(little)
	}
	return 0
}

// readTag reads a value of the metadata.
//
// Parameters:
//   - metadata: the function adds the value to this list.
//   - name: the name of the tag.
//   - kind: the type of the value.
//   - size: the number of bytes.
func (h *headerReader) readTag(metadata *avutil.Dict, name string, kind int, size int64) {
	r := h.in.Reader
	defer r.SeekTo(r.Tell() + size)
	if !h.exportXMP && strings.HasPrefix(name, "xmp") {
		return
	}
	value := ""
	switch kind {
	case valueText:
		value, _ = r.UTF16(size, little)
	case valueASCII:
		data, err := r.Bytes(size)
		if err != nil {
			return
		}
		value, _, _ = strings.Cut(string(data), "\x00")
	case valueBytes:
		if err := ReadByteArray(h.in, name, size); err != nil {
			h.in.Warn(err.Error())
		}
	case valueBool, valueUint16, valueUint32, valueUint64:
		value = strconv.FormatUint(h.readValue(kind), 10)
	}
	if value != "" {
		metadata.Set(name, value)
	}
}

// readContent reads the usual metadata.
func (h *headerReader) readContent() {
	var sizes [5]int64
	for i := range sizes {
		sizes[i] = int64(h.in.Reader.Uint16(little))
	}
	for i, name := range []string{"title", "author", "copyright", "comment"} {
		h.readTag(&h.in.Metadata, name, valueText, sizes[i])
	}
}

// readTagOrAspect reads a value of the metadata, or a part of the aspect ratio of the samples.
//
// Parameters:
//   - stream: the number of the stream, or zero for the full file.
//   - name: the name of the tag.
//   - kind: the type of the value.
//   - size: the number of bytes.
func (h *headerReader) readTagOrAspect(stream int, name string, kind int, size int64) {
	var aspect avutil.Rational
	target, metadata := &aspect, &h.in.Metadata
	if stream < streamCount {
		target = &h.aspects[stream]
		if stream > 0 {
			metadata = &h.details[stream].metadata
		}
	}
	switch name {
	case "AspectRatioX":
		target.Num = int(int32(h.readValue(kind)))
	case "AspectRatioY":
		target.Den = int(int32(h.readValue(kind)))
	default:
		h.readTag(metadata, name, kind, size)
	}
}

// readExtendedContent reads metadata for the full file.
func (h *headerReader) readExtendedContent() {
	r := h.in.Reader
	for range r.Uint16(little) {
		// The sizes of texts must be even, but some programs write odd numbers.
		size := int64(r.Uint16(little))
		name := h.readName(size + size%2)
		kind := int(r.Uint16(little))
		size = int64(r.Uint16(little))
		switch kind {
		case valueText:
			size += size % 2
		case valueBool:
			kind = valueUint32 // The type has a different size in this object.
		}
		h.readTagOrAspect(0, name, kind, size)
	}
}

// readMetadata reads metadata for the streams and for the full file.
func (h *headerReader) readMetadata() {
	r := h.in.Reader
	for range r.Uint16(little) {
		r.Skip(2) // The number of the language.
		stream := int(r.Uint16(little))
		nameLength, kind := int64(r.Uint16(little)), int(r.Uint16(little))
		size := int64(r.Uint32(little))
		if size >= maxValueSize {
			return
		}
		h.readTagOrAspect(stream, h.readName(nameLength), kind, size)
	}
}

// readLanguages reads the list of languages.
func (h *headerReader) readLanguages() {
	r := h.in.Reader
	h.languages = h.languages[:0]
	for i := range r.Uint16(little) {
		if name := h.readName(int64(r.Byte())); i < noLanguage {
			h.languages = append(h.languages, name)
		}
	}
}

// readMarkers reads the chapters.
func (h *headerReader) readMarkers() {
	r := h.in.Reader
	r.Skip(16)
	count := int32(r.Uint32(little))
	r.Skip(2)
	r.Skip(int64(r.Uint16(little))) // The name of the list.
	for i := range int64(count) {
		if r.EOF() {
			return
		}
		r.Skip(8) // The position in the file.
		start := avutil.AddSaturated(int64(r.Uint64(little)), -h.preroll*ticksPerMillisecond)
		r.Skip(2 + 4 + 4) // The size, the time to send the packet, and the flags.
		length := int64(r.Uint32(little))
		if length > math.MaxInt32/2 {
			return
		}
		name, used := r.UTF16(2*length, little)
		if used < length { // As in FFmpeg, the units of these numbers are not the same.
			r.Skip(length - used)
		}
		chapter := h.in.AddChapter(i, ticks, start, avutil.NoTimestamp, "")
		chapter.Metadata.Set("title", name[:min(len(name), nameSize)]) // It can be empty.
	}
}

// finish gives the streams the information from the different objects.
func (h *headerReader) finish() {
	for code := range streamCount {
		if h.media[code].stream < 0 {
			continue
		}
		s, details := h.in.Streams[h.media[code].stream], &h.details[code]
		for key, value := range details.metadata.All() {
			s.Metadata.Set(key, value)
		}
		s.Metadata.ToGeneric(MetadataNames)
		if s.BitRate == 0 {
			s.BitRate = details.bitRate
		}
		aspect := h.aspects[code]
		if (aspect.Num <= 0 || aspect.Den <= 0) && s.Type == avcodec.Video {
			aspect = h.aspects[0]
		}
		if aspect.Num > 0 && aspect.Den > 0 {
			s.Aspect, _ = avutil.Reduce(int64(aspect.Num), int64(aspect.Den), math.MaxInt32)
		}
		if details.language < len(h.languages) {
			// The country can follow the two letters of the language.
			if name := h.languages[details.language]; len(name) > 1 {
				if name = language.Convert(name[:2], language.Bibliographic); name != "" {
					s.Metadata.Set("language", name)
				}
			}
		}
	}
	h.in.Metadata.ToGeneric(MetadataNames)
}

// ReadByteArray reads a picture or an ID3v2 tag from a value in the metadata, and adds the result to the input. It ignores the
// values with other names.
//
// Parameters:
//   - in: the input. Its reader is at the start of the value. Its position is not specified when the function ends.
//   - name: the name of the tag.
//   - size: the number of bytes.
func ReadByteArray(in *avformat.Input, name string, size int64) error {
	switch name {
	case "WM/Picture":
		return readPicture(in, size)
	case "ID3":
		if size >= id3.HeaderSize {
			tag := id3.Read(in, "ID3")
			tag.Privates = nil
			in.Metadata.AddAll(&tag.Metadata)
			tag.Apply(in)
		}
	}
	return nil
}

// readPicture reads a picture. Refer to [ReadByteArray] for the parameters.
func readPicture(in *avformat.Input, size int64) error {
	r := in.Reader
	if size < 1+4+2+2 {
		return fmt.Errorf("invalid attached picture size: %d", size)
	}
	kind := int(r.Byte())
	if kind >= len(id3.PictureTypes) {
		in.Warn(fmt.Sprintf("Unknown attached picture type: %d.", kind))
		kind = 0
	}
	pictureSize := int64(int32(r.Uint32(little)))
	size -= 5
	media, used := r.UTF16(size, little)
	size -= used
	i := slices.IndexFunc(id3.PictureFormats, func(f id3.PictureFormat) bool { return f.Name == media })
	if i < 0 {
		return fmt.Errorf("unknown attached picture mimetype: %s", media)
	}
	if pictureSize >= size {
		return fmt.Errorf("invalid attached picture data size: %d", pictureSize)
	}
	description, _ := r.UTF16(size-pictureSize, little)
	position := r.Tell()
	picture, err := r.Bytes(pictureSize)
	if err != nil {
		return err
	}
	s := in.AddPicture(id3.PictureFormats[i].ID, picture)
	s.Picture.Position = position
	if description != "" {
		s.Metadata.Set("title", description)
	}
	s.Metadata.Set("comment", id3.PictureTypes[kind])
	return nil
}
