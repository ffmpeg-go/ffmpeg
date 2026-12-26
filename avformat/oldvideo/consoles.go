// The videos of the consoles of Sony and Sega
// Copyright (c) 2003 The FFmpeg project
// Copyright (c) 2018 Misty De Meo
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavformat/psxstr.c, segafilm.c, segafilmenc.c and sga.c in FFmpeg 9.1.

package oldvideo

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "psxstr", LongName: "Sony Playstation STR"}, NoByteSeek: true,
	}, probeSTR, openSTR)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "film_cpk", LongName: "Sega FILM / CPK"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "FILM") && start.Has(16, "FDSC") {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openFilm)
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "film_cpk", LongName: "Sega FILM / CPK", Extensions: []string{"cpk"}},
		AudioCodec: "pcm_s16be_planar", VideoCodec: "cinepak", OneStreamPerType: true, New: newFilmMuxer,
	})
	register(avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "sga", LongName: "Digital Pictures SGA", Extensions: []string{"sga"}},
		GenericIndex: true,
	}, probeSGA, openSGA)
}

// These are the values in the sectors of a CD-ROM XA.
const (
	strSector   = 2352
	strSync     = "\x00\xFF\xFF\xFF\xFF\xFF\xFF\xFF\xFF\xFF\xFF\x00" // The first bytes of a sector.
	strChannels = 32
	strRIFF     = 0x2C // The size of the header before the first sector.
	strPicture  = 2016 // The number of bytes of a picture in one sector.
	strSound    = 2304 // The number of bytes of audio in one sector.

	strTypes     = 0x0E // The bits of the type of a sector.
	strData      = 0x08
	strAudioType = 0x04
	strVideoType = 0x02
)

// strPart returns the place of a sector in a picture. The last result is false if the values are not correct.
//
// Parameters:
//   - sector: the sector.
func strPart(sector []byte) (part, parts, size int, correct bool) {
	part, parts = int(little.Uint16(sector[0x1C:])), int(little.Uint16(sector[0x1E:]))
	size = int(int32(little.Uint32(sector[0x24:])))
	return part, parts, size, size >= 0 && part < parts && parts*strPicture >= size
}

func probeSTR(start audiofile.Head) int {
	if len(start) < strSector {
		return 0
	}
	if start.Has(0, "RIFF") && start.Has(8, "CDXA") {
		start = start[strRIFF:]
	}
	used := 0
	for ; len(start) >= strSector; start = start[strSector:] {
		if !start.Has(0, strSync) || start[0x11] >= strChannels {
			return 0
		}
		switch start[0x12] & strTypes {
		case strData, strVideoType:
			if _, _, _, correct := strPart(start); !correct {
				return 0
			}
			used++
		case strAudioType:
			if start[0x13]&0x2A != 0 {
				return 0
			}
			used++
		case 0:
		default:
			return 0
		}
	}
	switch {
	case used > 3:
		return avformat.ProbeScoreExtension // MPEG files from a video CD can have the same sectors.
	case used > 0:
		return 1
	}
	return 0
}

// str reads the STR files of the PlayStation. Each sector belongs to one of 32 channels.
type str struct {
	*file
	sector   []byte
	channels [strChannels]strChannel
}

// strChannel is one channel. A stream is nil before its first sector.
type strChannel struct {
	video, audio *avformat.Stream
	picture      []byte // The incomplete picture.
	position     int64  // The position of its first sector.
}

func openSTR(f *file) error {
	x := &str{file: f, sector: make([]byte, strSector)}
	f.read = x.readPacket
	header, err := f.exact(strRIFF)
	if err != nil {
		return err
	}
	f.in.NoHeader = true // The first sectors add the streams.
	if string(header[:4]) == "RIFF" {
		return nil
	}
	return f.SeekTo(0)
}

func (x *str) readPacket(p *avcodec.Packet) error {
	incorrect := fmt.Errorf("a sector is not correct: %w", avutil.ErrInvalidData)
	for {
		switch x.Read(x.sector) {
		case 0:
			return io.EOF
		case strSector:
		default:
			return incorrect
		}
		number := x.sector[0x11]
		if number >= strChannels {
			return incorrect
		}
		c := &x.channels[number]
		switch kind := x.sector[0x12]; kind & strTypes {
		case strData, strVideoType:
			if x.addPart(c, p) {
				return nil
			}
		case strAudioType:
			if c.audio == nil {
				x.addSound(c, x.sector[0x13])
			}
			p.SetBuffer(nil, slices.Clone(x.sector[24:][:strSound]))
			p.Stream, p.Position, p.Duration = c.audio.Index, -1, 1
			return nil
		case 0:
		default:
			x.in.Warn(fmt.Sprintf("Unknown sector type %02X", kind))
		}
		if x.EOF() {
			return incorrect
		}
	}
}

// addSound adds an audio stream.
//
// Parameters:
//   - c: the channel.
//   - format: the byte with the format.
func (x *str) addSound(c *strChannel, format byte) {
	const stereo, isSlow = 1, 4
	channels, rate := 1, 37800
	if format&stereo != 0 {
		channels = 2
	}
	if format&isSlow != 0 {
		rate /= 2
	}
	s := x.addAudio("adpcm_xa", rate, channels, 0)
	s.SetTimeBase(64, int64(18*224/channels), int64(rate))
	s.BlockAlign, s.Start = 128, 0
	c.audio = s
}

// addPart adds a sector to a picture. The function returns true if the packet has the complete picture.
//
// Parameters:
//   - c: the channel.
//   - p: receives the packet.
func (x *str) addPart(c *strChannel, p *avcodec.Packet) bool {
	part, parts, size, correct := strPart(x.sector)
	if !correct {
		x.in.Warn(fmt.Sprintf("Invalid parameters %d %d %d", part, parts, size))
		return false
	}
	if c.video == nil {
		c.video = x.addVideo("mdec", int(little.Uint16(x.sector[0x28:])), int(little.Uint16(x.sector[0x2A:])), 1, 15)
	}
	if len(c.picture) != parts*strPicture {
		if c.picture != nil {
			x.in.Warn("mismatching sector_count")
		}
		c.picture, c.position = make([]byte, parts*strPicture), x.Tell()-strSector
	}
	const header = 0x38
	copy(c.picture[part*strPicture:], x.sector[header:][:strPicture])
	if part != parts-1 {
		return false
	}
	p.SetBuffer(nil, c.picture[:size])
	p.Stream, p.Position = c.video.Index, c.position
	c.picture = nil
	return true
}

const filmHasNoKey = 1 << 31 // This bit of the time of a picture shows that the picture is not a key frame.

// film reads the FILM files of Sega. The header has a table of all packets.
type film struct {
	*file
	table []filmPacket
	next  int // The number of the next packet.
}

// filmPacket is an entry of the table. The duration is zero for the last packet of a stream.
type filmPacket struct {
	stream         int
	position       int64
	size           int
	time, duration int64
	key            bool
}

func openFilm(f *file) error {
	const (
		adxBlock, adxSamples = 18, 32 // The size of a block for one channel, and the number of its samples.
		planar8, planar16    = "pcm_s8_planar", "pcm_s16be_planar"
	)
	x := &film{file: f}
	f.read, f.seek = x.readPacket, x.seekPacket
	incorrect := fmt.Errorf("the header is not correct: %w", avutil.ErrInvalidData)
	header, err := f.exact(16)
	if err != nil {
		return err
	}
	start, version := big.Uint32(header[4:]), big.Uint32(header[8:])
	rate, channels, bits := 22050, 1, 8 // The audio of the files of the game Lemmings.
	codec, size := avcodec.ID("pcm_s8"), int64(20)
	if version != 0 {
		size = 32
	}
	if header, err = f.exact(size); err != nil {
		return err
	}
	if version != 0 {
		rate, channels, bits = int(big.Uint16(header[24:])), int(header[21]), int(header[22])
		switch {
		case channels == 0:
			codec = avcodec.None
		case header[23] == 2:
			codec = "adpcm_adx"
		case bits == 8:
			codec = planar8
		case bits == 16:
			codec = planar16
		default:
			codec = avcodec.None
		}
	}
	if string(header[:4]) != "FDSC" {
		return incorrect
	}
	var video, audio *avformat.Stream
	id := map[string]avcodec.ID{"cvid": "cinepak", "raw ": avcodec.RawVideo}[string(header[8:12])]
	if id == "" && codec == avcodec.None {
		return incorrect
	}
	if id != "" {
		video = f.addVideo(id, int(int32(big.Uint32(header[16:]))), int(int32(big.Uint32(header[12:]))), 1, 1)
		if id == avcodec.RawVideo {
			if version != 0 && header[20] != 24 {
				return fmt.Errorf("uncompressed pictures with %d bits are not supported", header[20])
			}
			video.PixelFormat = avutil.PixelFormatRGB24
		}
	}
	if codec != avcodec.None {
		audio = f.addAudio(codec, rate, 1, bits)
		audio.Layout, audio.Tag = avutil.ChannelLayout{Channels: channels}, 1
		if setBitRate(audio); codec == "adpcm_adx" {
			audio.BitsPerCodedSample = adxBlock * 8 / adxSamples
			audio.BitRate = int64(channels * rate * audio.BitsPerCodedSample)
			audio.BlockAlign, audio.Parsing = channels*adxBlock, avformat.ParseFull
		}
	}
	if header, err = f.exact(16); err != nil || string(header[:4]) != "STAB" {
		return incorrect
	}
	if video != nil {
		video.TimeBase = avutil.Rational{Num: 1, Den: 90000}
		video.SetTimeBase(33, 1, int64(big.Uint32(header[8:])))
	}
	// samples returns the number of samples in an audio packet.
	samples := func(size uint32) uint32 {
		switch {
		case audio == nil:
			return 0
		case codec == "adpcm_adx":
			return size * adxSamples / uint32(adxBlock*channels)
		}
		return size / uint32(channels*bits/8)
	}
	time, pictures := uint32(0), int64(0)
	for range big.Uint32(header[12:]) {
		entry, err := f.exact(16)
		if err != nil {
			return err
		}
		size, info := big.Uint32(entry[4:]), big.Uint32(entry[8:])
		if size > math.MaxInt32/4 {
			return fmt.Errorf("a packet has %d bytes: %w", size, avutil.ErrInvalidData)
		}
		p := filmPacket{position: int64(start + big.Uint32(entry)), size: int(size), key: true}
		if info == math.MaxUint32 {
			if p.time = int64(time); audio != nil {
				p.stream = audio.Index
			}
			time += samples(size)
		} else {
			p.time, p.key = int64(info&^filmHasNoKey), info&filmHasNoKey == 0
			if pictures++; video != nil {
				video.AddEntry(avformat.IndexEntry{Position: p.position, Time: p.time, Size: p.size, Key: p.key})
			}
		}
		x.table = append(x.table, p)
	}
	if audio != nil {
		audio.Duration = int64(time)
	}
	if video != nil {
		video.Duration = pictures
	}
	x.setDurations()
	return nil
}

// setDurations calculates the durations of the packets from the times of the next packets.
func (x *film) setDurations() {
	next := map[int]int64{}
	for i := len(x.table) - 1; i >= 0; i-- {
		p := &x.table[i]
		if time, found := next[p.stream]; found {
			p.duration = time - p.time
		}
		next[p.stream] = p.time
	}
}

func (x *film) readPacket(p *avcodec.Packet) error {
	if x.next >= len(x.table) {
		return io.EOF
	}
	entry := &x.table[x.next]
	x.next++
	x.SeekTo(entry.position)
	if x.ReadPacket(p, entry.size); len(p.Data) != entry.size {
		return fmt.Errorf("a packet is not complete: %w", avutil.ErrInvalidData)
	}
	p.Stream, p.DTS, p.PTS, p.Duration, p.Key = entry.stream, entry.time, entry.time, entry.duration, entry.key
	return nil
}

// seekPacket finds the packet for a time.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
//   - flags: the options.
func (x *film) seekPacket(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	found := s.Entries.Search(time, flags)
	if found < 0 {
		return fmt.Errorf("the index does not contain the time %d: %w", time, avutil.ErrInvalidData)
	}
	x.next = found // As in FFmpeg, this is the number of the picture and not the number of the packet.
	return x.SeekTo(s.Entries[found].Position)
}

// filmAudioCodes contains the codes of the audio codecs.
var filmAudioCodes = map[avcodec.ID]byte{"pcm_s8_planar": 0, "pcm_s16be_planar": 0, "adpcm_adx": 2}

// filmMuxer writes FILM files. The header is at the start of the file, but the program writes it at the end.
type filmMuxer struct {
	out          *avformat.Output
	video, audio *avformat.Stream // The audio is nil if there is none.
	table        *avformat.Writer // The entries of the packets.
	position     uint32           // The position of the next packet.
}

// newFilmMuxer returns a muxer for a file with a picture stream and possibly an audio stream.
func newFilmMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	m := &filmMuxer{out: out, table: avformat.NewMemoryWriter()}
	for _, s := range out.Streams {
		switch s.Type {
		case avcodec.Audio:
			if _, found := filmAudioCodes[s.ID]; !found {
				return nil, errors.New("Incompatible audio stream format")
			}
			m.audio = s
		case avcodec.Video:
			if s.ID != "cinepak" && s.ID != avcodec.RawVideo {
				return nil, errors.New("Incompatible video stream format")
			}
			if s.PixelFormat != avutil.PixelFormatRGB24 {
				return nil, errors.New("Pixel format must be rgb24")
			}
			m.video = s
		}
	}
	if m.video == nil {
		return nil, errors.New("No video stream present")
	}
	return m, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *filmMuxer) WriteHeader() error { return nil }

// WritePacket implements [avformat.Muxer].
func (m *filmMuxer) WritePacket(p *avcodec.Packet) error {
	const cinepakHeader = 10
	w, size, data := m.out.Writer, len(p.Data), p.Data
	if m.out.Streams[p.Stream].ID == "cinepak" && size >= cinepakHeader {
		// The header of a picture for Sega has 2 more bytes. The size in the header is then 8 bytes too small.
		inHeader := int(big.Uint32(data) & 0xFFFFFF)
		if inHeader == size || inHeader > 0 && size%inHeader == 0 {
			reported := size + 2 - 8
			w.Write([]byte{data[0], byte(reported >> 16), byte(reported >> 8), byte(reported)})
			w.Write(data[4:cinepakHeader])
			w.Big16(0)
			data = data[cinepakHeader:]
			size += 2
		}
	}
	w.Write(data)
	first, second := uint32(math.MaxUint32), uint32(1) // These are the values for audio.
	if m.audio == nil || p.Stream != m.audio.Index {
		first, second = uint32(p.PTS), uint32(p.Duration)
		if !p.Key {
			first |= filmHasNoKey
		}
	}
	for _, value := range []uint32{m.position, uint32(size), first, second} {
		m.table.Big32(value)
	}
	m.position += uint32(size)
	return w.Err()
}

// WriteTrailer implements [avformat.Muxer].
func (m *filmMuxer) WriteTrailer() error {
	const first, entry = 64, 16 // The size of the header without the table, and the size of an entry.
	w, table := m.out.Writer, m.table.Contents()
	size := first + len(table)
	if err := w.MakeSpace(0, int64(size)); err != nil {
		return err
	}
	w.SeekTo(0)
	w.WriteString("FILM")
	w.Big32(uint32(size))
	w.WriteString("1.09")
	w.Big32(0)
	w.WriteString("FDSC")
	w.Big32(32)
	if m.video.ID == avcodec.RawVideo {
		w.WriteString("raw ")
	} else {
		w.WriteString("cvid")
	}
	w.Big32(uint32(m.video.Height))
	w.Big32(uint32(m.video.Width))
	w.Byte(24)
	if a := m.audio; a != nil {
		w.Byte(byte(a.Layout.Channels))
		w.Byte(byte(a.BitsPerCodedSample))
		w.Byte(filmAudioCodes[a.ID])
		w.Big16(uint16(a.SampleRate))
	} else {
		w.Zeros(5)
	}
	w.Zeros(6)
	w.WriteString("STAB")
	w.Big32(uint32(16 + len(table)))
	w.Big32(uint32(m.video.TimeBase.Den / m.video.TimeBase.Num))
	w.Big32(uint32(len(table) / entry))
	w.Write(table)
	return w.Err()
}

// These are the values in SGA files.
const (
	sgaSector = 2048
	sgaFill   = 0x7FE // The number of bytes in a sector after its header.
)

// isSGAAudio reports whether a packet has audio.
//
// Parameters:
//   - kind: the type of the packet.
func isSGAAudio(kind int) bool { return kind == 0xA1 || kind == 0xA2 || kind == 0xA3 || kind == 0xAA }

// isSGAVideo reports whether a packet has a picture.
//
// Parameters:
//   - kind: the type of the packet.
func isSGAVideo(kind int) bool {
	return slices.Contains([]int{0xC1, 0xC6, 0xC7, 0xC8, 0xC9, 0xCB, 0xCD, 0xE7}, kind)
}

// isSGAPacket reports whether the first bytes of a sector cannot be the header of a sector.
//
// Parameters:
//   - header: the first 2 bytes.
func isSGAPacket(header int) bool {
	return header > sgaFill && header < 0x8100 || header > 0x8200 && header < 0xA100 || header > 0xA200 && header < 0xC100
}

// sgaRate converts the clock value of the audio to a sample rate.
//
// Parameters:
//   - clock: the value.
func sgaRate(clock uint16) int {
	const num, den = 12_500_000, 786_432
	return int(avutil.Rescale(int64(clock), num, den, avutil.RoundNearest))
}

func probeSGA(start audiofile.Head) int {
	if len(start) < sgaSector {
		return 0
	}
	at := func(position int) int { return int(start.Half(big, position)) }
	hasSectors := true // The sectors have headers.
	for i := 0; i+2 < len(start) && hasSectors; i += sgaSector {
		hasSectors = !isSGAPacket(at(i))
	}
	score, rate, before := 0, -1, 0 // The last value is the number of bytes of the packet that the next sectors have.
	for i := 0; i+4 < len(start); {
		header, left := at(i), at(i+2)
		if before < 0 {
			return 0
		}
		switch {
		case !hasSectors:
		case header != 0 && before == 0:
			if header>>12 == 0 {
				left = header
			}
			before = left
		case header != 0:
			left = header
			before -= left
			if header != sgaFill && left < 7 {
				return 0
			}
		case left <= 8:
			return 0
		default:
			i += sgaSector
			before = 0
			continue
		}
		position := 0 // The position of the next packet.
		switch {
		case hasSectors && i > 0 && left < sgaFill && i+left+14 < len(start):
			position = i + left + 2
		case hasSectors && i > 0:
			i += sgaSector
			before -= min(before, sgaFill)
			continue
		default:
			before = left
		}
		for at(position)>>8 == 0 {
			if position++; position+4 >= len(start) {
				break
			}
		}
		if position+12 >= len(start) {
			break
		}
		found, size := checkSGA(start[position:], &rate)
		if !found {
			return 0
		}
		if at(position) != sgaFill {
			score += 10
		}
		if i += sgaSector; !hasSectors {
			i += size + 4 - sgaSector
		}
		before -= min(before, sgaFill)
	}
	return min(score, avformat.ProbeScoreMax)
}

// checkSGA examines the header of a packet. The first result is false if the header is not correct. The second result is the
// size of the packet.
//
// Parameters:
//   - packet: the packet. It has 12 bytes or more.
//   - rate: the sample rate of the packets before, or -1.
func checkSGA(packet audiofile.Head, rate *int) (correct bool, size int) {
	const mostPalettes, mostWidth, mostHeight = 4, 80, 60
	header, size := int(packet.Half(big, 0)), int(packet.Half(big, 2))+4
	within := func(value, most byte) bool { return value > 0 && value <= most }
	switch kind := header >> 8; {
	case header&0xFF > 1:
		return false, 0
	case isSGAAudio(kind):
		value := int(packet.Half(big, 8))
		if *rate < 0 {
			*rate = value
		}
		return size > 12 && value != 0 && value == *rate && packet[10] == 1, size
	case isSGAVideo(kind):
		return size > 12 && within(packet[9], mostPalettes) && within(packet[10], mostWidth) && within(packet[11], mostHeight), size
	}
	return header == sgaFill, size
}

// sga reads the files of Digital Pictures for the Sega CD.
type sga struct {
	*file
	hasSectors   bool   // The sectors have headers.
	size         int64  // The size of the first audio packet.
	rate         int    // The sample rate.
	data         []byte // The bytes that the program did not use.
	key          bool   // The next packet is a key frame.
	video, audio *avformat.Stream
}

func openSGA(f *file) error {
	x := &sga{file: f, hasSectors: true}
	f.read = x.readPacket
	f.seek = func(*avformat.Stream, int64, avformat.SeekFlags) error {
		x.data = nil
		return avutil.ErrUnsupported // The generic method finds the time.
	}
	f.in.NoHeader = true // The first packets add the streams.
	if !f.in.Reader.Seekable() {
		return nil
	}
	for next := int64(0); next < f.Size() && x.hasSectors; next += sgaSector {
		f.SeekTo(next)
		header := int(f.Big16())
		if x.size == 0 && isSGAAudio(header>>8) {
			x.size = int64(f.Big16())
			f.Skip(4)
			x.rate = sgaRate(f.Big16())
		}
		x.hasSectors = !isSGAPacket(header)
	}
	return f.SeekTo(0)
}

func (x *sga) readPacket(p *avcodec.Packet) error {
	const header = 4
	position := x.Tell()
	for {
		size, isComplete := 0, false // The size of the data of the next packet.
		if len(x.data) >= header {
			size = int(big.Uint16(x.data[2:]))
			isComplete = len(x.data) >= size+header
		}
		if x.EOF() && (size == 0 || !isComplete) {
			return io.EOF
		}
		if !isComplete {
			x.readSector()
			continue
		}
		kind := int(x.data[0])
		if kind == 0 { // The bytes between two packets are zero.
			x.data = x.data[1:]
			continue
		}
		if size <= 8 || !isSGAAudio(kind) && !isSGAVideo(kind) {
			return fmt.Errorf("a packet has the type %#x and %d bytes: %w", kind, size, avutil.ErrInvalidData)
		}
		if isSGAAudio(kind) {
			x.takeAudio(p, size+header)
		} else {
			x.takePicture(p, size+header)
		}
		x.data = x.data[size+header:]
		p.Position, p.Key = position, x.key
		x.key = false
		return nil
	}
}

// readSector reads the next sector.
func (x *sga) readSector() {
	header, left := x.Big16(), sgaFill
	if header == 0 {
		if !x.EOF() {
			x.Skip(sgaFill)
		}
		return
	}
	if !x.EOF() && (header>>15 != 0 || !x.hasSectors) {
		x.Skip(-2)
		x.key = true
		left = sgaSector
	}
	sector := make([]byte, left)
	x.data = append(x.data, sector[:x.Read(sector)]...)
}

// takePicture makes a video packet from the first bytes.
//
// Parameters:
//   - p: receives the packet.
//   - size: the size of the packet with its header.
func (x *sga) takePicture(p *avcodec.Packet, size int) {
	if x.video == nil {
		num, den := int64(1), int64(15)
		if x.size > 0 && x.rate > 0 {
			num, den = x.size, int64(x.rate)
		}
		x.video = x.addVideo("sga", 0, 0, num, den)
		x.video.Start = 0
	}
	p.SetBuffer(nil, slices.Clone(x.data[:size]))
	p.Stream, p.Duration = x.video.Index, 1
}

// takeAudio makes an audio packet from the first bytes.
//
// Parameters:
//   - p: receives the packet.
//   - size: the size of the packet with its header.
func (x *sga) takeAudio(p *avcodec.Packet, size int) {
	const header = 12
	if x.audio == nil {
		x.audio = x.addAudio("pcm_sga", sgaRate(big.Uint16(x.data[8:])), 1, 0)
		x.audio.Start = 0
	}
	p.SetBuffer(nil, slices.Clone(x.data[header:size]))
	p.Stream, p.Duration = x.audio.Index, int64(size-header)
}
