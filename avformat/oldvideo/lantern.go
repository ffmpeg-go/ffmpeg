// The Magic Lantern Video format
// Copyright (c) 2014 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/mlvdec.c in FFmpeg 9.1.

package oldvideo

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mlv", LongName: "Magic Lantern Video (MLV)"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "MLVI") && start.Number(little, 4) >= lanternHeader && start.Has(8, lanternVersion) {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openLantern)
}

const (
	lanternHeader  = 52 // The number of bytes in the smallest header.
	lanternVersion = "v2.0\x00"
	lanternFirst   = 100 // The number of the first file in the index. The numbers of the other files are 0 to 99.
)

// These are the flags of the class of a stream. The class is the type of the data.
const (
	lanternIsJPEG  = 0x20 // Lossless JPEG.
	lanternIsDelta = 0x40
	lanternIsLZMA  = 0x80
	lanternUnknown = lanternIsDelta | lanternIsLZMA
)

// lantern reads the files of the firmware Magic Lantern. A video can have more than one file: MLV, M00, M01 and so on. The size in
// an entry of the index is the number of the file.
type lantern struct {
	*file
	files        map[int]*avformat.Reader
	extra        []avformat.Resource
	classes      [2]int
	video, audio *avformat.Stream // Nil if there is no such stream.
	stream       int              // The number of the next stream.
	time         uint64
	black, white uint32
	colors       [9 * 8]byte // The color matrix.
}

// openLantern reads the headers of all files.
func openLantern(f *file) error {
	l := &lantern{file: f, files: map[int]*avformat.Reader{lanternFirst: f.Reader}}
	f.read, f.seek, f.close = l.readPacket, l.seekFrame, l.closeOthers
	f.Skip(4)
	size := f.int32()
	if size < lanternHeader {
		return fmt.Errorf("the header has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	f.Skip(8)
	id := f.Uint64(little)
	f.in.Metadata.Set("guid", fmt.Sprintf("0x%x", id))
	f.Skip(8)
	l.classes = [2]int{f.half(), f.half()}
	frames, sounds := f.int32(), f.int32()
	if frames != 0 && l.classes[0] != 0 {
		l.addPictures(frames)
	}
	if sounds != 0 && l.classes[1] != 0 {
		const wave = 1
		if l.classes[1] != wave {
			f.in.Warn(fmt.Sprintf("unknown audio class %d", l.classes[1]))
		}
		l.audio = f.in.AddStream(avcodec.Parameters{Type: avcodec.Audio}, avutil.Rational{Num: 1, Den: 90000})
		l.audio.Code, l.audio.Frames = 1, int64(sounds)
	}
	if num, den := int64(f.Uint32(little)), int64(f.Uint32(little)); l.video != nil {
		l.video.SetTimeBase(64, int64(int32(den)), int64(int32(num)))
	}
	f.Skip(int64(size - lanternHeader))
	if err := l.scan(lanternFirst); err != nil {
		return err
	}
	l.openOthers(id)

	first := int64(math.MaxInt64)
	for _, s := range f.in.Streams {
		if s.Duration = int64(len(s.Entries)); s.Duration == 0 {
			return fmt.Errorf("no index entries found: %w", avutil.ErrInvalidData)
		}
		first = min(first, s.Entries[0].Position)
	}
	if len(f.in.Streams) > 0 {
		f.SeekTo(first)
	}
	return nil
}

// addPictures adds the video stream.
//
// Parameters:
//   - frames: the number of frames.
func (l *lantern) addPictures(frames int) {
	const raw, yuv, jpeg, h264 = 1, 2, 3, 4
	s := l.addVideo(avcodec.None, 0, 0, 1, 1)
	s.SetTimeBase(33, 1, 90000)
	s.Frames, l.video = int64(frames), s
	switch class := l.classes[0] &^ lanternUnknown; class {
	case raw:
		s.ID = avcodec.RawVideo
	case yuv:
		s.ID, s.PixelFormat = avcodec.RawVideo, avutil.PixelFormatYUV420P
	case raw | lanternIsJPEG:
		s.ID = "tiff"
	case jpeg:
		s.ID = avcodec.MJPEG
	case h264:
		s.ID = "h264"
	default:
		l.in.Warn(fmt.Sprintf("unknown video class %d", class))
	}
}

// openOthers opens the other files of the video. The last two characters of the names are digits.
//
// Parameters:
//   - id: the number that is the same in all files of a video.
func (l *lantern) openOthers(id uint64) {
	address := l.in.Address
	if len(address) <= 2 {
		return
	}
	for i := range lanternFirst {
		name := fmt.Sprintf("%s%02d", address[:len(address)-2], i)
		resource, err := l.in.Access.Open(name)
		if err != nil {
			return
		}
		r := avformat.NewReader(resource)
		r.Skip(4)
		size, version := r.Uint32(little), make([]byte, 8)
		r.Read(version)
		if size < lanternHeader || string(version[:len(lanternVersion)]) != lanternVersion || r.Uint64(little) != id {
			l.in.Warn(fmt.Sprintf("ignoring %s; bad format or guid mismatch", name))
			resource.Close()
			continue
		}
		r.Skip(int64(size - 24))
		l.files[i] = r
		if err := l.scan(i); err != nil {
			l.in.Warn(fmt.Sprintf("ignoring %s; %s", name, err))
			delete(l.files, i)
			resource.Close()
			continue
		}
		l.extra = append(l.extra, resource)
	}
}

// closeOthers closes the other files of the video.
func (l *lantern) closeOthers() (err error) {
	for _, resource := range l.extra {
		err = errors.Join(err, resource.Close())
	}
	return err
}

// lanternField is a number or a text in a block. The program adds it to the metadata.
type lanternField struct {
	key  string
	size int // The number of bytes of a text. If it is negative, the field is a number with this number of bytes.
}

// lanternFields contains the fields of the blocks that have only metadata. The second list is only for blocks that are large enough.
var lanternFields = map[string][2][]lanternField{
	"IDNT": {{{"cameraName", 32}, {"cameraModel", -4}}, {{"cameraSerial", 32}}},
	"LENS": {
		{
			{"focalLength", -2}, {"focalDist", -2}, {"aperture", -2}, {"stabilizerMode", -1}, {"autofocusMode", -1}, {"flags", -4},
			{"lensID", -4}, {"lensName", 32},
		},
		{{"lensSerial", 32}},
	},
	"WBAL": {{
		{"wb_mode", -4}, {"kelvin", -4}, {"wbgain_r", -4}, {"wbgain_g", -4}, {"wbgain_b", -4}, {"wbs_gm", -4}, {"wbs_ba", -4},
	}},
	"EXPO": {{{"isoMode", -4}, {"isoValue", -4}, {"isoAnalog", -4}, {"digitalGain", -4}}, {{"shutterValue", -8}}},
	"STYL": {{
		{"picStyleId", -4}, {"contrast", -4}, {"sharpness", -4}, {"saturation", -4}, {"colortone", -4}, {"picStyleName", 16},
	}},
}

// readFields adds the fields of a block to the metadata. The result is the number of bytes in the block that remain.
//
// Parameters:
//   - r: the reader.
//   - lists: the fields.
//   - size: the number of bytes in the block.
func (l *lantern) readFields(r *avformat.Reader, lists [2][]lanternField, size uint32) uint32 {
	for _, fields := range lists {
		used := 0
		for _, field := range fields {
			used += max(field.size, -field.size)
		}
		if size < uint32(used) {
			return size
		}
		size -= uint32(used)
		for _, field := range fields {
			if field.size > 0 {
				l.readText(r, field.key, uint32(field.size))
				continue
			}
			number := uint64(0)
			for i := range -field.size {
				number |= uint64(r.Byte()) << (8 * i)
			}
			value := strconv.FormatInt(int64(number), 10)
			if field.key == "isoMode" {
				if value = "manual"; number != 0 {
					value = "auto"
				}
			}
			l.in.Metadata.Set(field.key, value)
		}
	}
	return size
}

// readText adds a text to the metadata if it is not empty.
//
// Parameters:
//   - r: the reader.
//   - key: the name of the text.
//   - size: the number of bytes.
func (l *lantern) readText(r *avformat.Reader, key string, size uint32) {
	data, err := r.Bytes(int64(size))
	if text := cString(data); err == nil && text != "" {
		l.in.Metadata.Set(key, text)
	}
}

// scan reads the headers of all blocks in a file.
//
// Parameters:
//   - number: the number of the file.
func (l *lantern) scan(number int) error {
	const header, raw, date = 16, 164, 20
	r := l.files[number]
	for !r.EOF() {
		mark, size := r.Tag(), r.Uint32(little)
		r.Skip(8) // The time.
		if size < header {
			break
		}
		size -= header
		frames := map[string]*avformat.Stream{"VIDF": l.video, "AUDF": l.audio}[mark]
		fields, isText := lanternFields[mark]
		switch {
		case mark == "RAWI" && l.video != nil && size >= raw:
			if err := l.readRaw(r); err != nil {
				return err
			}
			size -= raw
		case mark == "WAVI" && l.audio != nil && size >= 16:
			parameters, err := riff.ReadWaveHeader(r, 16, little, l.in.Warn)
			if err != nil {
				return err
			}
			l.audio.Parameters = parameters
			size -= 16
		case mark == "INFO":
			l.readText(r, "info", size)
			continue
		case frames != nil && size >= 4:
			time := int64(r.Uint32(little))
			frames.Entries.Add(avformat.IndexEntry{Position: r.Tell() - header - 4, Time: time, Size: number, Key: true})
			size -= 4
		case mark == "RTCI" && size >= date:
			var parts [10]int
			for i := range parts {
				parts[i] = int(r.Uint16(little))
			}
			l.in.Metadata.Set("time", fmt.Sprintf("%d-%02d-%02d %02d:%02d:%02d",
				parts[5]+1900, parts[4]+1, parts[3], parts[2], parts[1], parts[0]))
			size -= date
		case mark == "VERS" && size >= 4:
			length := r.Uint32(little)
			l.readText(r, "version", length)
			size -= length + 4
		case isText && (mark != "WBAL" || l.video != nil):
			size = l.readFields(r, fields, size)
		}
		r.Skip(int64(size))
	}
	return nil
}

// readRaw reads the format of uncompressed pictures.
//
// Parameters:
//   - r: the reader.
func (l *lantern) readRaw(r *avformat.Reader) error {
	const usualColors = 0x2010100
	s := l.video
	width, height := int(r.Uint16(little)), int(r.Uint16(little))
	if err := avutil.CheckImageSize(width, height); err != nil {
		return err
	}
	if version := r.Uint32(little); version != 1 {
		l.in.Warn(fmt.Sprintf("raw api version %d", version))
	}
	r.Skip(20)
	bits := r.Uint32(little)
	if bits > uint32((math.MaxInt32-7)/(width*height)) {
		return fmt.Errorf("invalid bits_per_coded_sample %d (size: %dx%d): %w", bits, width, height, avutil.ErrInvalidData)
	}
	s.Width, s.Height, s.BitsPerCodedSample = width, height, int(bits)
	l.black, l.white = r.Uint32(little), r.Uint32(little)
	r.Skip(40)
	if colors := r.Uint32(little); colors != usualColors {
		l.in.Warn(fmt.Sprintf("the order of the colors is 0x%x", colors))
	}
	r.Skip(4)
	r.Read(l.colors[:])
	r.Skip(4)
	s.PixelFormat, s.Tag = avutil.PixelFormatBAYERRGGB16LE, avformat.MakeTag("BIT\x10")
	return nil
}

func (l *lantern) readPacket(p *avcodec.Packet) error {
	if len(l.in.Streams) == 0 {
		return io.EOF
	}
	s := l.in.Streams[l.stream]
	if l.time >= uint64(s.Duration) {
		return io.EOF
	}
	i := s.Entries.Search(int64(l.time), avformat.SeekAny)
	if i < 0 {
		return fmt.Errorf("could not find index entry for frame %d: %w", l.time, avutil.ErrInvalidData)
	}
	r, time := l.files[s.Entries[i].Size], l.time
	if r != nil {
		if err := l.readFrame(p, s, r, s.Entries[i].Position); err != nil {
			return err
		}
		p.Stream, p.PTS = l.stream, int64(time)
	}
	if l.stream++; l.stream == len(l.in.Streams) {
		l.stream = 0
		l.time++
	}
	if r == nil {
		return avformat.ErrAgain // The program ignores the file with this frame.
	}
	return nil
}

// readFrame reads the data of a frame.
//
// Parameters:
//   - p: receives the packet.
//   - s: the stream.
//   - r, position: the file and the position of the block.
func (l *lantern) readFrame(p *avcodec.Packet, s *avformat.Stream, r *avformat.Reader, position int64) error {
	r.SeekTo(position + 4)
	size, header := int64(r.Uint32(little)), int64(12)
	r.Skip(12)
	if s == l.video {
		header += 8
		r.Skip(8)
	}
	space := int64(r.Uint32(little)) // The number of unused bytes before the data.
	if size -= header; size < space+4 {
		return fmt.Errorf("a block has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	r.Skip(space)
	size -= space
	switch {
	case l.classes[s.Code]&lanternUnknown != 0:
		return fmt.Errorf("the compression of the stream %d is not supported: %w", s.Index, avutil.ErrUnsupported)
	case s != l.video:
		return r.ReadPacket(p, int(size)-4)
	case s.ID == "tiff":
		return l.readJPEG(p, r, int(size))
	}
	return r.ReadPacket(p, (s.Width*s.Height*s.BitsPerCodedSample+7)>>3)
}

// readJPEG reads a picture with lossless JPEG. The packet is a DNG file, because such a file also contains the levels and the
// colors.
//
// Parameters:
//   - p: receives the packet.
//   - r: the reader.
//   - size: the number of bytes of the JPEG data.
func (l *lantern) readJPEG(p *avcodec.Packet, r *avformat.Reader, size int) error {
	const (
		isByte, isShort, isLong, isFraction = 1, 3, 4, 10 // The types of the values.
		entries, entrySize, mostHeader      = 18, 12, 2048
		matrixAt                            = 8 + 2 + entries*entrySize + 4
		headerSize                          = matrixAt + len(l.colors)
	)
	if size > math.MaxInt32-mostHeader {
		return fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrUnsupported)
	}
	picture := []byte("II*\x00\x08\x00\x00\x00")
	picture = little.AppendUint16(picture, entries)
	add := func(tag, kind uint16, count, value uint32) {
		picture = little.AppendUint16(picture, tag)
		picture = little.AppendUint16(picture, kind)
		picture = little.AppendUint32(picture, count)
		picture = little.AppendUint32(picture, value)
	}
	s := l.video
	add(0xFE, isLong, 1, 0)
	add(0x100, isLong, 1, uint32(s.Width))
	add(0x101, isLong, 1, uint32(s.Height))
	add(0x102, isLong, 1, uint32(s.BitsPerCodedSample))
	add(0x103, isShort, 1, 7)     // The compression is JPEG.
	add(0x106, isShort, 1, 32803) // The pictures contain the values of the sensor.
	add(0x10A, isShort, 1, 1)
	add(0x111, isLong, 1, uint32(headerSize))
	add(0x115, isLong, 1, 1)
	add(0x116, isShort, 1, uint32(uint16(s.Height)))
	add(0x117, isLong, 1, uint32(size))
	add(0x11C, isShort, 1, 1)
	add(0x828D, isShort, 2, 2<<16|2)
	add(0x828E, isByte, 4, 2<<24|1<<16|1<<8) // Red, green, green, blue.
	add(0xC612, isByte, 4, 4<<8|1)           // The version of DNG is 1.4.
	add(0xC61A, isLong, 1, l.black)
	add(0xC61D, isLong, 1, l.white)
	add(0xC621, isFraction, 9, matrixAt)
	picture = append(little.AppendUint32(picture, 0), l.colors[:]...)
	return (&file{Reader: r}).appended(p, picture, size)
}

// seekFrame selects the next frame.
//
// Parameters:
//   - time: the number of the frame.
//   - flags: the options.
func (l *lantern) seekFrame(_ *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if flags&avformat.SeekByte != 0 || !l.Seekable() {
		return avutil.ErrUnsupported
	}
	l.time = uint64(time)
	return nil
}
