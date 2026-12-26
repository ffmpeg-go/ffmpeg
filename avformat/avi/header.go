// The header of AVI files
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

// Ported to Go from libavformat/avidec.c in FFmpeg 9.1.

package avi

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/exif"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/dv"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// metadataNames gives the general names of the tags for one stream.
var metadataNames = []avutil.TagName{
	{Native: "strn", Generic: "title"}, {Native: "isbj", Generic: "subject"}, {Native: "inam", Generic: "title"},
	{Native: "iart", Generic: "artist"}, {Native: "icop", Generic: "copyright"}, {Native: "icmt", Generic: "comment"},
	{Native: "ignr", Generic: "genre"}, {Native: "iprd", Generic: "product"}, {Native: "isft", Generic: "software"},
}

// streamTags lists the chunks that contain metadata for one stream.
var streamTags = strings.Fields("strn isbj inam iart icop icmt ignr ipod isof")

// unofficialTags lists codes that only some programs use.
var unofficialTags = avformat.ParseTags("hevc: HEVC H265")

// bottomUp is the text at the end of the extradata if the first row of the picture is the bottom row.
const bottomUp = "BottomUp\x00"

// headerReader reads the header.
type headerReader struct {
	*demuxer

	kind          avcodec.MediaType // The type of the last stream.
	framePeriod   uint32            // The duration of a frame in microseconds.
	width, height int               // The size of the picture in the main header. Only AMV files use it.
	amv           bool
	innerEnd      int64 // The end of the last list. It can be a list in the header.
	useODML       bool
}

// open reads the header. Refer to [avformat.DemuxerDescriptor].
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{in: in, current: -1}
	d.index.demuxer = d
	h := &headerReader{demuxer: d, kind: avcodec.Unknown, useODML: options.Bool("use_odml", true)}
	r := in.Reader

	name := r.Tag()
	d.riffEnd = int64(d.little32()) + 8
	name += r.Tag()
	if probe([]byte(name[:4]+"    "+name[4:])) == 0 {
		return nil, avutil.ErrInvalidData
	}
	d.realSize = r.Size()
	d.size = d.realSize
	if d.size <= 0 || d.size < d.riffEnd {
		if d.size = d.riffEnd; d.riffEnd == 8 {
			d.size = math.MaxInt64
		}
	}
	for done := false; !done; {
		if r.EOF() {
			return nil, avutil.ErrInvalidData
		}
		var err error
		if done, err = h.readChunk(tagText(d.little32()), d.little32()); err != nil {
			return nil, err
		}
	}
	h.finish()
	return d, nil
}

// finish reads the index and selects the method to read the packets.
func (h *headerReader) finish() {
	d := h.demuxer
	if d.indexLoaded == 0 && d.in.Reader.Seekable() {
		d.loadIndex()
	}
	d.findBitRates()
	d.indexLoaded |= 1
	d.separated = d.index.separated || d.areSeparated() || d.in.Flags&avformat.FlagSortDTS != 0

	if software, _ := d.in.Metadata.Get("ISFT"); software == "PotEncoder" {
		for _, s := range d.in.Streams {
			if s.ID == avcodec.MPEG1Video || s.ID == avcodec.MPEG2Video {
				s.Parsing = avformat.ParseFull
			}
		}
	}
	hasIndex := false
	for _, s := range d.in.Streams {
		hasIndex = hasIndex || len(s.Entries) > 0
	}
	if d.splitter != nil {
		d.separated = false
	}
	if d.separated && !hasIndex {
		d.in.Warn("Non-interleaved AVI without index, switching to interleaved")
		d.separated = false
	}
	if d.separated {
		d.splitEntries()
	}
	for _, names := range [][]avutil.TagName{metadataNames, riff.InfoNames} {
		d.in.Metadata.ToGeneric(names)
		for _, s := range d.in.Streams {
			s.Metadata.ToGeneric(names)
		}
	}
}

// last returns the stream that the present chunk describes, or nil.
func (h *headerReader) last() *stream {
	if len(h.streams) == 0 {
		return nil
	}
	return h.streams[len(h.streams)-1]
}

// inList returns the size of a chunk without the part after the end of its list.
//
// Parameters:
//   - size: the size.
func (h *headerReader) inList(size uint32) uint32 {
	if at := h.in.Reader.Tell(); at < h.innerEnd {
		return uint32(min(int64(size), h.innerEnd-at))
	}
	return size
}

// skipRest skips the end of a chunk.
//
// Parameters:
//   - size: the size of the chunk.
//   - used: the number of bytes that the demuxer read. If it is larger than the size, the chunk is damaged.
func (h *headerReader) skipRest(size, used uint32) { h.in.Reader.Skip(int64(size - used)) }

// readChunk reads one chunk of the header.
//
// Parameters:
//   - name: the name.
//   - size: the number of bytes.
//
// The result is true if this is the end of the header.
func (h *headerReader) readChunk(name string, size uint32) (done bool, err error) {
	r := h.in.Reader
	switch name {
	case "LIST":
		return h.readList(size)
	case "IDIT":
		size += size & 1
		date := make([]byte, min(size, 63))
		h.skipRest(size, uint32(r.Read(date)))
		h.readDate(string(date))
	case "amvh", "avih":
		h.amv = h.amv || name == "amvh"
		h.framePeriod = h.little32()
		r.Skip(8)
		const mustUseIndex = 0x20
		h.index.separated = h.index.separated || h.little32()&mustUseIndex != 0
		r.Skip(16)
		h.width, h.height = int(h.little32()), int(h.little32())
		h.skipRest(size, 40)
	case "strh":
		return false, h.readStreamHeader(size)
	case "strf":
		return false, h.readFormat(size)
	case "strd":
		return false, h.readStreamData(size)
	case "indx":
		start := r.Tell()
		if r.Seekable() && h.in.Flags&avformat.FlagIgnoreIndex == 0 && h.useODML {
			if err := h.index.readODML(0); err != nil && h.in.Detection&avformat.DetectExplode != 0 {
				return false, err
			}
		}
		r.SeekTo(start + int64(size))
	case "vprp":
		if s := h.last(); s != nil && size > 36 {
			h.readShape(s)
			size -= 36
		}
		h.skipRest(size, 0)
	default:
		if slices.Contains(streamTags, name) && h.last() != nil {
			text, err := r.Bytes(int64(size) + int64(size&1))
			if err != nil {
				return false, err
			}
			h.in.Streams[len(h.in.Streams)-1].Metadata.Set(cString(name), cString(string(text)))
			return false, nil
		}
		if size > 1_000_000 && name != "idx1" && name != "dmlh" {
			h.in.Warn(fmt.Sprintf("Something went wrong during header parsing, tag %q has size %d, I will ignore it and try to continue anyway.", name, size))
			if h.in.Detection&avformat.DetectExplode != 0 {
				return false, avutil.ErrInvalidData
			}
			h.listStart, h.listEnd = r.Tell()-4, h.size
			return true, nil
		}
		h.skipRest(size+size&1, 0)
	}
	return false, nil
}

// readList reads the name of a list, and the metadata if the list contains it. Refer to [headerReader.readChunk].
func (h *headerReader) readList(size uint32) (done bool, err error) {
	r := h.in.Reader
	h.innerEnd = r.Tell() + int64(size)
	switch r.Tag() {
	case "movi":
		h.listStart = r.Tell() - 4
		if h.listEnd = h.size; size != 0 {
			h.listEnd = h.listStart + int64(size) + int64(size&1)
		}
		return true, nil
	case "INFO":
		if size < 4 {
			return false, avutil.ErrInvalidData
		}
		riff.ReadInfo(h.in, int64(size)-4)
	case "ncdt":
		h.readNikon()
	}
	return false, nil
}

// cString returns the part of a text before the first zero byte.
//
// Parameters:
//   - s: the text.
func cString(s string) string {
	s, _, _ = strings.Cut(s, "\x00")
	return s
}

// months lists the names of the months in a date.
var months = strings.Fields("Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec")

// readDate sets the date of the file from a text such as "Mon Mar 10 15:04:43 2003" or "2003/03/10 15:04".
//
// Parameters:
//   - text: the text.
func (h *headerReader) readDate(text string) {
	var month, time string
	var day, year int
	text = cString(text)
	if cscan.Scan(text, "%*3[^ ]%*[ ]%3[^ ]%*[ ]%2d%*[ ]%8[^ ]%*[ ]%4d", &month, &day, &time, &year) == 4 {
		for i, name := range months {
			if strings.EqualFold(name, month) {
				h.in.Metadata.Set("creation_time", fmt.Sprintf("%04d-%02d-%02d %s", year, i+1, day, time))
			}
		}
	} else if len(text) > 7 && text[4] == '/' && text[7] == '/' {
		h.in.Metadata.Set("creation_time", text[:4]+"-"+text[5:7]+"-"+text[8:])
	}
}

// readNikon reads a list with the metadata of a camera.
func (h *headerReader) readNikon() {
	r := h.in.Reader
	for r.Tell() < h.innerEnd && !r.EOF() {
		name, size := r.Tag(), int64(h.little32())
		if name != "nctg" {
			r.Skip(size)
			continue
		}
		for end := r.Tell() + size; r.Tell() < end && !r.EOF(); {
			tag, length := h.little16(), int64(h.little16())
			length = min(length, max(end-r.Tell(), 0))
			data := make([]byte, min(length, 63))
			n := r.Read(data)
			text := cString(string(data[:n]))
			switch tag {
			case 0x03:
				h.in.Metadata.Set("maker", text)
			case 0x04:
				h.in.Metadata.Set("model", text)
			case 0x13:
				if len(text) > 7 && text[4] == ':' && text[7] == ':' {
					text = text[:4] + "-" + text[5:7] + "-" + text[8:]
				}
				h.in.Metadata.Set("creation_time", text)
			}
			r.Skip(length - int64(n))
		}
	}
}

// readStreamHeader reads the chunk that starts the description of a stream.
//
// Parameters:
//   - size: the number of bytes.
func (h *headerReader) readStreamHeader(size uint32) error {
	r, number := h.in.Reader, len(h.in.Streams)
	kind, handler := r.Tag(), h.little32()
	if kind == "pads" {
		h.skipRest(size, 8)
		return nil
	}
	if h.amv {
		if kind = "auds"; number == 0 {
			kind = "vids"
		}
	}
	if kind == "iavs" || kind == "ivas" {
		return h.readDVHeader(size, tagText(handler))
	}
	s := &stream{Stream: h.in.AddStream(avcodec.Parameters{Type: avcodec.Unknown}, avutil.Rational{Num: 1, Den: 90000}), handler: handler}
	h.streams = append(h.streams, s)
	s.Code = number
	r.Skip(12) // The flags, the priority, the language and the initial frame.
	s.scale, s.rate = h.little32(), h.little32()
	if s.scale == 0 || s.rate == 0 {
		h.in.Warn(fmt.Sprintf("scale/rate is %d/%d which is invalid. (This file has been generated by broken software.)", s.scale, s.rate))
		if s.rate, s.scale = 25, 1; h.framePeriod != 0 {
			s.rate, s.scale = 1_000_000, h.framePeriod
		}
	}
	s.SetTimeBase(64, int64(s.scale), int64(s.rate))
	s.length, s.Frames, s.Start = int64(h.little32()), int64(h.little32()), 0
	r.Skip(8) // The size of the buffer and the quality.
	if s.length > 3600*int64(s.rate)/int64(s.scale) {
		h.in.Warn("crazy start time, iam scared, giving up")
		s.length = 0
	}
	s.sampleSize = int(int32(h.little32()))
	s.length *= s.divisor()

	switch kind {
	case "vids":
		h.kind, s.sampleSize = avcodec.Video, 0
		s.AverageRate = s.TimeBase.Inverse()
	case "auds":
		h.kind = avcodec.Audio
	case "txts":
		h.kind = avcodec.Subtitle
	case "dats":
		h.kind = avcodec.Data
	default:
		h.in.Warn(fmt.Sprintf("unknown stream type %q", kind))
	}
	if s.sampleSize < 0 {
		h.in.Warn(fmt.Sprintf("Invalid sample_size %d at stream %d setting it to 0", s.sampleSize, number))
		if h.in.Detection&avformat.DetectExplode != 0 {
			return avutil.ErrInvalidData
		}
		s.sampleSize = 0
	}
	if s.sampleSize == 0 {
		if s.Duration = s.Frames; s.Duration > 0 && h.realSize > 0 && h.riffEnd > h.realSize {
			s.Duration = avutil.Rescale(s.Duration, h.realSize, h.riffEnd, avutil.RoundNearest) // The file is not complete.
		}
	}
	s.offset = s.length
	h.skipRest(size, 48)
	return nil
}

// readDVHeader reads the header of a stream in which each chunk contains a DV frame with its audio.
//
// Parameters:
//   - size: the number of bytes of the chunk.
//   - codec: the code of the codec.
func (h *headerReader) readDVHeader(size uint32, codec string) error {
	if len(h.in.Streams) != 0 || codec != "dvsd" && codec != "dvhd" && codec != "dvsl" {
		return avutil.ErrInvalidData
	}
	h.splitter = dv.NewSplitter(h.in)
	s := &stream{Stream: h.splitter.Video}
	h.streams = append(h.streams, s)
	h.in.Reader.Skip(12)
	s.scale, s.rate = h.little32(), h.little32()
	h.in.Reader.Skip(4)
	duration := int64(h.little32())
	if int32(s.scale) > 0 && int32(s.rate) > 0 && duration > 0 {
		h.in.SetDuration(avutil.Rescale(duration*1_000_000, int64(s.scale), int64(s.rate), avutil.RoundNearest))
	}
	h.skipRest(size, 36)
	return nil
}

// readFormat reads the chunk with the format of a stream.
//
// Parameters:
//   - size: the number of bytes.
func (h *headerReader) readFormat(size uint32) error {
	s, r := h.last(), h.in.Reader
	if size == 0 && (h.kind == avcodec.Audio || h.kind == avcodec.Video) {
		return nil
	}
	if s == nil || h.splitter != nil {
		h.skipRest(size, 0)
		return nil
	}
	size = h.inList(size)
	if s.Type != avcodec.Unknown {
		h.skipRest(size, 0)
		return nil
	}
	switch h.kind {
	case avcodec.Video:
		if h.amv {
			s.Type, s.ID, s.Width, s.Height = avcodec.Video, "amv", h.width, h.height
			break
		}
		return h.readVideo(s, size)
	case avcodec.Audio:
		return h.readAudio(s, size)
	case avcodec.Subtitle:
		s.Type = avcodec.Subtitle
		s.ProbeCodec(1)
	default:
		s.Type = avcodec.Data
	}
	r.Skip(int64(size))
	return nil
}

// readVideo reads the format of a video stream.
//
// Parameters:
//   - s: the stream.
//   - size: the number of bytes.
func (h *headerReader) readVideo(s *stream, size uint32) error {
	r := h.in.Reader
	b := riff.ReadBitmapHeader(r)
	s.Width, s.Height, s.BitsPerCodedSample, s.Tag = b.Width, b.Height, b.BitsPerPixel, b.Tag
	if name := tagText(b.Tag); name == "DXSB" || name == "DXSA" {
		s.Type, s.ID = avcodec.Subtitle, "xsub"
		return nil
	}
	if size > 40 && size < 1<<30 && int64(size) < h.size {
		extra := size - 40
		if b.Size == size-1 && b.Size&1 != 0 {
			extra--
		}
		var err error
		if s.Extradata, err = r.Bytes(int64(extra)); err != nil {
			return err
		}
	}
	if len(s.Extradata)&1 != 0 {
		r.Byte()
	}
	if len(s.Extradata) > 0 && s.BitsPerCodedSample <= 8 {
		s.setPalette()
	}
	s.Type = avcodec.Video
	s.ID = avformat.TagTables{riff.VideoTags, isom.VideoTags, unofficialTags}.Codec(b.Tag)

	// The parser finds the type of the picture, which is necessary for the presentation times.
	s.Parsing = avformat.ParseHeaders
	tag := tagText(s.Tag)
	switch {
	case s.ID == avcodec.MPEG4 && tagText(s.handler) == "XVID":
		s.Tag = s.handler
	case tag == "VSSH", s.ID == avcodec.HEVC && tag == "H265":
		s.Parsing = avformat.ParseFull
	case s.ID == "rv40":
		s.Parsing = avformat.ParseNone
	case s.ID == "avrn" && tag == "AVRn" && (len(s.Extradata) < 31 || string(s.Extradata[28:31]) != "1:1"):
		s.ID = avcodec.MJPEG
	}
	if s.Tag == 0 && s.Height > 0 {
		s.Extradata = append(s.Extradata, bottomUp...)
	}
	if s.Height == math.MinInt32 {
		return avutil.ErrInvalidData
	}
	s.Height = max(s.Height, -s.Height)
	return nil
}

// setPalette gets the colors from the end of the extradata.
func (s *stream) setPalette() {
	data := s.Extradata
	size := min(4<<s.BitsPerCodedSample, len(data))
	if start := len(data) - size; start >= len(bottomUp) && strings.HasSuffix(string(data), bottomUp) {
		data = data[:len(data)-len(bottomUp)]
	}
	data = data[len(data)-size:]
	for i := range size / 4 {
		s.palette[i] = 0xFF<<24 | binary.LittleEndian.Uint32(data[4*i:])
	}
	s.newPalette = true
}

// readAudio reads the format of an audio stream.
//
// Parameters:
//   - s: the stream.
//   - size: the number of bytes.
func (h *headerReader) readAudio(s *stream, size uint32) error {
	r := h.in.Reader
	var err error
	if s.Parameters, err = riff.ReadWaveHeader(r, int64(size), binary.LittleEndian, h.in.Warn); err != nil {
		return err
	}
	s.blockSize = s.BlockAlign
	if s.sampleSize != 0 && s.BlockAlign != 0 && s.sampleSize != s.BlockAlign {
		h.in.Warn(fmt.Sprintf("sample size (%d) != block align (%d)", s.sampleSize, s.BlockAlign))
		s.sampleSize = s.BlockAlign
	}
	r.Skip(int64(size & 1))

	// A chunk can contain several frames, and its time belongs to the first of them. AAC without its own headers must be in
	// exact frames, and the FLAC parser cannot calculate the times.
	s.Parsing = avformat.ParseTimestamps
	if s.ID == avcodec.AAC && len(s.Extradata) > 0 || s.ID == avcodec.FLAC {
		s.Parsing = avformat.ParseNone
	}
	if tagText(s.handler) == "Axan" {
		s.ID, s.Tag, s.blockSize = "xan_dpcm", 0, 0
	}
	if h.amv {
		s.ID, s.blockSize = "adpcm_ima_amv", 0
	}
	switch s.ID {
	case avcodec.AAC, "ftr", avcodec.FLAC, avcodec.MP2:
		if s.blockSize <= 4 {
			s.blockSize = 0 // The value is not correct.
		}
	}
	isFrame := s.ID == avcodec.AAC && (s.blockSize == 1024 || s.blockSize == 4096) || s.ID == avcodec.MP3 && s.blockSize == 1152
	if isFrame && s.sampleSize == s.blockSize {
		s.sampleSize = 0 // The value is the number of samples in a frame.
	}
	return nil
}

// readStreamData reads the chunk with more data for the codec.
//
// Parameters:
//   - size: the number of bytes.
func (h *headerReader) readStreamData(size uint32) error {
	s, r := h.last(), h.in.Reader
	if s == nil || len(s.Extradata) > 0 || tagText(s.Tag) == "H264" {
		h.skipRest(size, 0)
		return nil
	}
	if size = h.inList(size); size < 1<<30 {
		var err error
		if s.Extradata, err = r.Bytes(int64(size)); err != nil {
			return err
		}
	}
	if len(s.Extradata)&1 != 0 {
		r.Byte()
	}
	if len(s.Extradata) >= 8 && string(s.Extradata[:4]) == "AVIF" {
		// The metadata of a camera follows 4 bytes without a function.
		if directory, err := exif.Parse(s.Extradata[8:], exif.LittleEndian); err == nil {
			directory.AddTo(&s.Metadata)
			return nil
		}
	} else if len(s.Extradata) >= 8 {
		return nil
	}
	h.in.Warn("could not decoding EXIF data in stream header.")
	return nil
}

// readShape reads the shape of a pixel.
//
// Parameters:
//   - s: the stream.
func (h *headerReader) readShape(s *stream) {
	h.in.Reader.Skip(20)
	picture := avutil.Rational{Den: int(h.little16()), Num: int(h.little16())}
	size := avutil.Rational{Num: int(int32(h.little32())), Den: int(int32(h.little32()))}
	h.little32() // The number of fields in a frame.
	if picture.Num != 0 && picture.Den != 0 && size.Num != 0 && size.Den != 0 {
		s.Aspect = picture.Mul(size.Inverse())
	}
}
