// The videos of Deluxe Paint, Renderware, THP, Westwood VQA and XMV
// Copyright (c) 2009 Peter Ross <pross@xvid.org>
// Copyright (c) 2007 Ivo van Poorten
// Copyright (c) 2007 Marco Gerards
// Copyright (c) 2003 The FFmpeg project
// Copyright (c) 2011 Sven Hesse <drmccoy@drmccoy.de>
// Copyright (c) 2011 Matthew Hoops <clone2727@gmail.com>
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

// Ported to Go from libavformat/anm.c, txd.c, thp.c, westwood_vqa.c and xmv.c in FFmpeg 9.1.

package oldvideo

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "anm", LongName: "Deluxe Paint Animation"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "LPF ") && start.Has(16, "ANIM") && start.Half(little, 20) != 0 && start.Half(little, 22) != 0 {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openDeluxe)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "txd", LongName: "Renderware TeXture Dictionary"},
	}, func(start audiofile.Head) int {
		if start.Number(little, 0) == textureFile && isTextureMark(start.Number(little, 8)) {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openTextures)
	register(avformat.DemuxerDescriptor{Descriptor: avformat.Descriptor{Name: "thp", LongName: "THP"}}, func(start audiofile.Head) int {
		if !start.Has(0, "THP\x00") {
			return 0
		}
		if rate := math.Float32frombits(start.Number(big, 16)); !(rate >= 0.1 && rate <= 1000) {
			return avformat.ProbeScoreMax / 4
		}
		return avformat.ProbeScoreMax
	}, openTHP)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "wsvqa", LongName: "Westwood Studios VQA"},
	}, hasForm("FORM", "WVQA"), openWestwood)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "xmv", LongName: "Microsoft XMV", Extensions: []string{"xmv"}},
	}, func(start audiofile.Head) int {
		const headerSize, newest = 36, 4
		if version := start.Number(little, 16); len(start) >= headerSize && start.Has(12, "xobX") && version > 0 && version <= newest {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openXMV)
}

// deluxePage is a part of a Deluxe Paint file with 65536 bytes. It contains a sequence of pictures.
type deluxePage struct{ first, count int }

// deluxe reads Deluxe Paint files.
type deluxe struct {
	*file
	pages         [256]deluxePage
	pictures      uint32 // The number of pictures in the file.
	start         int64  // The position of the first page.
	page, picture int    // The picture is a number in the page, or -1 before the header of the page.
}

func openDeluxe(f *file) error {
	d := &deluxe{file: f, picture: -1}
	f.read = d.readPacket
	f.Skip(4)
	if pages := f.half(); pages != len(d.pages) {
		return fmt.Errorf("a table for %d pages is not supported: %w", pages, avutil.ErrUnsupported)
	}
	f.Skip(2) // The number of pages.
	d.pictures = f.Uint32(little)
	f.Skip(2)
	table := int64(f.half())
	if f.Tag() != "ANIM" {
		return fmt.Errorf("the file does not contain an animation: %w", avutil.ErrInvalidData)
	}
	s := f.addVideo("anm", f.half(), f.half(), 1, 1)
	var fields [8]byte
	f.Read(fields[:])
	if fields[2] != 0 { // The last picture is only for a loop.
		d.pictures = max(d.pictures-1, 0)
	}
	if fields[0] != 0 || fields[4] != 0 || fields[5] != 1 || fields[7] != 1 {
		return fmt.Errorf("the header has unusual values: %w", avutil.ErrUnsupported)
	}
	f.Skip(32)
	s.Frames = int64(int32(f.Uint32(little)))
	s.SetTimeBase(33, 1, 90000)
	s.SetTimeBase(64, 1, int64(f.half()))
	f.Skip(58)
	const colors = 16*8 + 4*256
	var err error
	if s.Extradata, err = f.exact(colors); err != nil {
		return err
	}
	if err := f.SeekTo(table); err != nil {
		return err
	}
	for i := range d.pages {
		d.pages[i] = deluxePage{f.half(), f.half()}
		f.Skip(2)
	}
	d.start = table + int64(6*len(d.pages))
	d.page, err = d.findPage(0)
	return err
}

// findPage returns the number of the page with a picture.
//
// Parameters:
//   - picture: the number of the picture.
func (d *deluxe) findPage(picture int) (int, error) {
	if uint32(picture) >= d.pictures {
		return 0, io.EOF
	}
	for i, page := range d.pages {
		if picture >= page.first && picture < page.first+page.count {
			return i, nil
		}
	}
	return 0, fmt.Errorf("no page contains the picture %d: %w", picture, avutil.ErrInvalidData)
}

func (d *deluxe) readPacket(p *avcodec.Packet) error {
	const pageBits, header = 16, 8
	if d.EOF() {
		return io.EOF
	}
	if page := d.pages[d.page]; d.picture >= page.count {
		next, err := d.findPage(page.first + page.count)
		if err != nil {
			return err
		}
		d.page, d.picture = next, -1
	}
	page, sizes := d.pages[d.page], d.start+int64(d.page)<<pageBits+header
	if d.picture < 0 {
		d.SeekTo(sizes + int64(2*page.count))
		d.picture = 0
	}
	position := d.Tell()
	d.SeekTo(sizes + int64(2*d.picture))
	size := d.half()
	d.SeekTo(position)
	if err := d.ReadPacket(p, size); err != nil {
		return err
	}
	p.Key = page.first+d.picture == 0
	d.picture++
	return nil
}

// textureFile is the type of the chunk that contains the complete file.
const textureFile = 0x16

// isTextureMark tells if a number is the mark in the header of a chunk.
//
// Parameters:
//   - mark: the number.
func isTextureMark(mark uint32) bool { return mark == 0x1803FFFF || mark == 0x1003FFFF }

// openTextures sets the function for a dictionary of textures. Each texture is a picture.
func openTextures(f *file) error {
	const info, extra, texture, mostInfo = 0x01, 0x03, 0x15, 100
	s := f.addVideo("txd", 0, 0, 1, 5)
	s.AverageRate = avutil.Rational{Num: 5, Den: 1}
	f.read = func(p *avcodec.Packet) error {
		for {
			kind, size, mark := f.Uint32(little), f.Uint32(little), f.Uint32(little)
			switch {
			case f.EOF():
				return io.EOF
			case !isTextureMark(mark):
				return fmt.Errorf("the mark of a chunk is 0x%08X: %w", mark, avutil.ErrInvalidData)
			case kind == info && size > mostInfo:
				return f.ReadPacket(p, int(int32(size)))
			case kind == info || kind == extra:
				f.Skip(int64(size))
			case kind != textureFile && kind != texture:
				return fmt.Errorf("the chunk type %d is not known: %w", kind, avutil.ErrInvalidData)
			}
		}
	}
	return nil
}

// thp reads the THP files of Nintendo consoles. Each frame has a picture and then audio.
type thp struct {
	*file
	frames, frame uint32
	next, size    int64 // The position and the size of the next frame.
	video, audio  *avformat.Stream
	sound         uint32 // The number of bytes of audio after the last picture, or zero.
}

func openTHP(f *file) error {
	const longVersion = 0x11000 // This version has one more number for the pictures.
	t := &thp{file: f}
	f.read = t.readPacket
	f.Skip(4)
	version := f.Big32()
	f.Skip(8)
	fps := avutil.FromFloat(float64(math.Float32frombits(f.Big32())), math.MaxInt32)
	if fps.Den <= 0 || fps.Num < 0 {
		return fmt.Errorf("the frame rate is not correct: %w", avutil.ErrInvalidData)
	}
	t.frames, t.size = f.Big32(), int64(f.Big32())
	f.Skip(4)
	table := int64(f.Big32())
	f.Skip(4)
	t.next = int64(f.Big32())
	f.SeekTo(table)
	var kinds [16]byte
	count := f.Big32()
	if count > uint32(len(kinds)) {
		return fmt.Errorf("the file has %d components: %w", count, avutil.ErrInvalidData)
	}
	f.Read(kinds[:])
components:
	for _, kind := range kinds[:count] {
		switch kind {
		case 0:
			if t.video != nil {
				break components
			}
			s := f.addVideo("thp", 0, 0, int64(fps.Den), int64(fps.Num))
			s.Width, s.Height = int(int32(f.Big32())), int(int32(f.Big32()))
			s.Frames, s.Duration, t.video = int64(t.frames), int64(t.frames), s
			if version == longVersion {
				f.Skip(4)
			}
		case 1:
			if t.audio != nil {
				break components
			}
			channels, rate := int(int32(f.Big32())), int(int32(f.Big32()))
			s := f.addAudio("adpcm_thp", rate, 1, 0)
			s.Layout, s.Duration, t.audio = avutil.ChannelLayout{Channels: channels}, int64(f.Big32()), s
		}
	}
	if t.video == nil {
		return fmt.Errorf("the file has no pictures: %w", avutil.ErrInvalidData)
	}
	return nil
}

func (t *thp) readPacket(p *avcodec.Packet) error {
	stream, size := t.audio, t.sound
	if t.sound == 0 {
		if t.frame >= t.frames {
			return io.EOF
		}
		t.SeekTo(t.next)
		t.next += max(t.size, 1)
		t.size = int64(t.Big32())
		t.Skip(4) // The size of the previous frame.
		stream, size = t.video, t.Big32()
		if t.audio != nil {
			t.sound = t.Big32()
		} else {
			t.frame++
		}
	}
	if err := t.ReadPacket(p, int(int32(size))); err != nil {
		return err
	}
	if len(p.Data) != int(size) {
		return fmt.Errorf("a packet is not complete: %w", avutil.ErrInvalidData)
	}
	if p.Stream = stream.Index; stream == t.audio {
		if size >= 8 {
			p.Duration = int64(big.Uint32(p.Data[4:]))
		}
		t.sound = 0
		t.frame++
	}
	return nil
}

// westwood reads VQA files.
type westwood struct {
	*file
	version              uint16
	rate, channels, bits int
	audio                *avformat.Stream // Nil before the first audio.
	codebook             int64            // The position of the codebook for the next picture.
	codebookSize         int64            // It is zero if there is no codebook.
}

// westwoodChunks contains the chunks that the program ignores.
var westwoodChunks = map[string]bool{
	"CINF": true, "CINH": true, "CIND": true, "LINF": true, "PINF": true, "PINH": true, "PIND": true, "FINF": true, "CMDS": true,
	"VIEW": true, "ZBUF": true, "SN2J": true,
}

func openWestwood(f *file) error {
	const header, size, mostRate = 20, 0x2A, 30
	w := &westwood{file: f}
	f.read = w.readPacket
	s := f.addVideo("ws_vqa", 0, 0, 1, 1)
	f.SeekTo(header)
	data, err := f.exact(size)
	if err != nil {
		return err
	}
	field := func(at int) int { return int(little.Uint16(data[at:])) }
	s.Extradata, s.Width, s.Height = data, field(6), field(8)
	s.Start, s.Frames, s.Duration = 0, int64(field(4)), int64(field(4))
	rate := int64(data[12])
	if rate < 1 || rate > mostRate {
		return fmt.Errorf("the frame rate is %d: %w", rate, avutil.ErrInvalidData)
	}
	s.SetTimeBase(64, 1, rate)
	w.version, w.rate, w.channels, w.bits = uint16(field(0)), field(24), int(data[26]), int(data[27])
	f.in.NoHeader = true
	for {
		chunk, err := f.exact(8)
		if err != nil {
			return err
		}
		mark := string(chunk[:4])
		if !westwoodChunks[mark] {
			f.in.Warn(fmt.Sprintf("unknown chunk %q", mark))
		}
		f.Skip(int64(big.Uint32(chunk[4:])))
		if mark == "FINF" {
			return nil
		}
	}
}

func (w *westwood) readPacket(p *avcodec.Packet) error {
	const mostCodebook, between = 3 << 20, (512 + 256) << 10
	var header [8]byte
	for w.Read(header[:]) == len(header) {
		mark, size := string(header[:4]), int64(int32(big.Uint32(header[4:])))
		if size < 0 {
			return fmt.Errorf("the chunk %q has %d bytes: %w", mark, size, avutil.ErrInvalidData)
		}
		odd := size & 1
		switch mark {
		case "VQFL":
			// The chunk contains only a codebook. The packet of the next picture gets it, so that each packet is a complete frame.
			w.codebook, w.codebookSize = w.Tell(), size
			if size > mostCodebook {
				return fmt.Errorf("a codebook has %d bytes: %w", size, avutil.ErrInvalidData)
			}
			w.Keep(size + between)
			w.Skip(size + odd)
		case "SND0", "SND1", "SND2", "VQFR":
			if w.ReadPacket(p, int(size)) != nil {
				return fmt.Errorf("the chunk %q is not complete: %w", mark, avutil.ErrInvalidData)
			}
			if mark == "VQFR" {
				if err := w.addCodebook(p); err != nil {
					return err
				}
				p.Duration = 1
			} else {
				w.describeAudio(p, mark, size)
			}
			w.Skip(odd)
			return nil
		default:
			if !westwoodChunks[mark] {
				w.in.Warn(fmt.Sprintf("Skipping unknown chunk %q", mark))
			}
			w.Skip(size + odd)
		}
	}
	return io.EOF
}

// addCodebook adds the last codebook to the packet of a picture.
//
// Parameters:
//   - p: the packet.
func (w *westwood) addCodebook(p *avcodec.Packet) error {
	if w.codebookSize == 0 {
		return nil
	}
	if err := w.SeekTo(w.codebook); err != nil {
		return err
	}
	if w.AppendPacket(p, int(w.codebookSize+w.codebookSize&1)) != nil {
		return fmt.Errorf("a codebook is not complete: %w", avutil.ErrInvalidData)
	}
	w.codebookSize = 0
	return w.SeekTo(p.Position)
}

// describeAudio adds the audio stream at the first audio, and sets the duration of the packet.
//
// Parameters:
//   - p: the packet.
//   - mark: the type of the chunk.
//   - size: the size of the chunk.
func (w *westwood) describeAudio(p *avcodec.Packet, mark string, size int64) {
	if w.audio == nil {
		orDefault := func(value, usual int) int {
			if value == 0 {
				return usual
			}
			return value
		}
		w.rate, w.channels, w.bits = orDefault(w.rate, 22050), orDefault(w.channels, 1), orDefault(w.bits, 8)
		w.audio = w.addAudio(pcm8, w.rate, w.channels, w.bits)
		switch {
		case mark == "SND1":
			w.audio.ID = "westwood_snd1"
		case mark == "SND2":
			w.audio.ID = "adpcm_ima_ws"
			w.audio.Extradata = binary.LittleEndian.AppendUint16(nil, w.version)
		case w.bits == 16:
			w.audio.ID = pcm16
		}
	}
	p.Stream = w.audio.Index
	switch {
	case mark == "SND1" && len(p.Data) >= 2: // The packet starts with its size without compression.
		p.Duration = int64(int(little.Uint16(p.Data)) / w.channels)
	case mark == "SND2":
		p.Duration = 2 * size / int64(w.channels)
	}
}

// xmvPart is the position of the data of one stream that the program did not read.
type xmvPart struct {
	position int64
	size     uint32
}

// xmvAudio is an audio track.
type xmvAudio struct {
	xmvPart
	format    avcodec.Parameters
	stream    *avformat.Stream // Nil before the first packet.
	frameSize uint32           // The number of bytes for a picture.
}

// xmv reads the XMV files of the first Xbox. The file has packets. Each packet has some pictures and the audio for them.
type xmv struct {
	*file
	tracks        []xmvAudio
	video         xmvPart
	picture       *avformat.Stream // Nil before the first packet.
	width, height int
	duration      int64
	next          int64  // The position of the next packet.
	nextSize      uint32 // The size of the next packet.
	frame, frames uint32 // The number of the picture and the number of pictures in the packet.
	stream        int    // The next stream. Zero is the video.
	time          int64
}

func openXMV(f *file) error {
	const adpcm51, blockSize = 7, 36
	x := &xmv{file: f}
	f.read = x.readPacket
	f.in.NoHeader = true
	f.Skip(4)
	size := int64(f.Uint32(little))
	f.Skip(8)
	if version := f.Uint32(little); version != 4 && version != 2 {
		f.in.Warn(fmt.Sprintf("Uncommon version %d", version))
	}
	x.width, x.height, x.duration = f.int32(), f.int32(), int64(f.Uint32(little))
	tracks := f.half()
	f.Skip(2)
	for i := range tracks {
		format := uint16(f.half())
		s := avcodec.Parameters{Type: avcodec.Audio, Tag: uint32(format)}
		s.Layout.Channels, s.SampleRate, s.BitsPerCodedSample = f.half(), f.int32(), f.half()
		if flags := f.half(); flags&adpcm51 != 0 {
			f.in.Warn(fmt.Sprintf("Unsupported 5.1 ADPCM audio stream (0x%04X)", flags))
		}
		channels := s.Layout.Channels
		if channels == 0 || s.SampleRate <= 0 || channels >= math.MaxUint16/blockSize {
			return fmt.Errorf("the parameters of the audio track %d are not correct: %w", i, avutil.ErrInvalidData)
		}
		s.BitRate = int64(s.BitsPerCodedSample) * int64(s.SampleRate) * int64(channels)
		s.BlockAlign, s.ID = blockSize*channels, riff.WaveCodec(uint32(format), s.BitsPerCodedSample)
		x.tracks = append(x.tracks, xmvAudio{format: s})
	}
	if x.next = f.Tell(); size < x.next {
		return fmt.Errorf("the first packet has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	x.nextSize = uint32(size - x.next)
	return nil
}

func (x *xmv) readPacket(p *avcodec.Packet) error {
	if x.frame == x.frames {
		if err := x.openPacket(); err != nil {
			return err
		}
	}
	isComplete, err := true, error(nil)
	if x.stream == 0 {
		isComplete, err = x.readPicture(p)
	} else {
		err = x.readSound(p, &x.tracks[x.stream-1])
	}
	if !isComplete || err != nil { // Continue with the next packet.
		x.stream, x.frame = 0, x.frames
		return err
	}
	if x.stream++; x.stream > len(x.tracks) {
		x.stream = 0
		x.frame++
	}
	return nil
}

// openPacket reads the header of the next packet.
func (x *xmv) openPacket() error {
	const sizeBits, hasExtradata = 0x007FFFFF, 1 << 31
	if x.nextSize == 0 {
		return io.EOF
	}
	if err := x.SeekTo(x.next); err != nil {
		return err
	}
	size := x.nextSize
	if size < uint32(12+4*len(x.tracks)) {
		return fmt.Errorf("a packet has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	x.nextSize = x.Uint32(little)
	head, err := x.exact(8)
	if err != nil {
		return err
	}
	flags := little.Uint32(head)
	x.frame, x.frames, x.stream = 0, flags>>23&0xFF, 0
	if x.picture == nil {
		x.picture = x.addVideo("wmv2", x.width, x.height, 1, 1000)
		x.picture.WrapBits, x.picture.Tag, x.picture.Duration = 32, big.Uint32([]byte("WMV2")), x.duration
	}
	// The size of the pictures includes four bytes for each track. Remove them, because the audio is then correct.
	x.video.size = flags&sizeBits - uint32(4*len(x.tracks))
	if x.frames == 0 {
		x.frames = 1
		x.stream = min(len(x.tracks), 1)
	}
	for i := range x.tracks {
		if err := x.openTrack(i); err != nil {
			return err
		}
	}
	x.video.position = x.Tell()
	position := x.video.position + int64(x.video.size)
	for i := range x.tracks {
		x.tracks[i].position = position
		position += int64(x.tracks[i].size)
	}
	if x.video.size > 0 && flags&hasExtradata != 0 {
		x.picture.Extradata = xmvExtradata(x.Uint32(little))
		x.video.size -= 4
		x.video.position += 4
	}
	x.next += int64(size)
	return nil
}

// openTrack reads the header of an audio track in a packet.
//
// Parameters:
//   - i: the number of the track.
func (x *xmv) openTrack(i int) error {
	const sizeBits = 0x007FFFFF
	head, err := x.exact(4)
	if err != nil {
		return err
	}
	t := &x.tracks[i]
	if t.stream == nil {
		t.stream = x.in.AddStream(t.format, avutil.Rational{Num: 1, Den: 90000})
		t.stream.SetTimeBase(32, 1, int64(t.format.SampleRate))
		t.stream.Duration = x.duration
	}
	if t.size = little.Uint32(head) & sizeBits; t.size == 0 && i > 0 { // The track is the same as the track before it.
		t.size = x.tracks[i-1].size
	}
	t.frameSize = t.size / x.frames
	t.frameSize -= t.frameSize % uint32(t.format.BlockAlign)
	return nil
}

// xmvExtradata converts the options of the video codec to the order of the bits in WMV files.
//
// Parameters:
//   - flags: the options in the file.
func xmvExtradata(flags uint32) []byte {
	const options, first, slices = 6, 15, 7
	data := flags >> options & 7 << slices
	for i := range options {
		data |= flags >> i & 1 << (first - i)
	}
	return big.AppendUint32(nil, data)
}

// readSound reads the audio for one picture. The last picture gets all remaining audio.
//
// Parameters:
//   - p: receives the packet.
//   - t: the track.
func (x *xmv) readSound(p *avcodec.Packet, t *xmvAudio) error {
	if err := x.SeekTo(t.position); err != nil {
		return err
	}
	size := t.size
	if x.frame+1 < x.frames {
		size = min(size, t.frameSize)
	}
	if err := x.ReadPacket(p, int(size)); err != nil || size == 0 {
		return err
	}
	p.Stream = t.stream.Index
	t.size -= size
	t.position += int64(size)
	return nil
}

// readPicture reads one picture. The result is false if the file ends in the picture.
//
// Parameters:
//   - p: receives the packet.
func (x *xmv) readPicture(p *avcodec.Packet) (isComplete bool, err error) {
	const words, timeAt, isDelta = 0x1FFFF, 17, 0x80
	if err := x.SeekTo(x.video.position); err != nil {
		return false, err
	}
	header := x.Uint32(little)
	size, duration := header&words*4+4, int64(header>>timeAt)
	if size+4 > x.video.size {
		return false, fmt.Errorf("a picture has %d bytes: %w", size, avutil.ErrInvalidData)
	}
	if err := x.ReadPacket(p, int(size)); err != nil || len(p.Data) != int(size) {
		return false, err
	}
	for i := 0; i < len(p.Data); i += 4 { // The decoder reads the bits in the usual order.
		big.PutUint32(p.Data[i:], little.Uint32(p.Data[i:]))
	}
	x.time += duration
	p.Stream, p.PTS, p.Key = x.picture.Index, x.time, p.Data[0]&isDelta == 0
	x.video.size -= size + 4
	x.video.position += int64(size) + 4
	return true, nil
}
