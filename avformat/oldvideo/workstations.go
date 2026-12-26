// The movies of Silicon Graphics workstations and of Adobe Filmstrip
// Copyright (c) 2012 Peter Ross (pross@xvid.org)
// Copyright (c) 2010 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/mvdec.c, filmstripdec.c and filmstripenc.c in FFmpeg 9.1.

package oldvideo

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mv", LongName: "Silicon Graphics Movie"},
	}, func(start audiofile.Head) int {
		if start.Has(0, "MOVI") && start.Half(big, 4) < 3 {
			return avformat.ProbeScoreMax
		}
		return 0
	}, openMovie)
	strip := avformat.Descriptor{Name: "filmstrip", LongName: "Adobe Filmstrip", Extensions: []string{"flm"}}
	register(avformat.DemuxerDescriptor{Descriptor: strip}, nil, openFilmstrip)
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: strip, VideoCodec: avcodec.RawVideo, OnlyUsualCodecs: true, OneStreamPerType: true,
		New: func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
			if out.Streams[0].PixelFormat != avutil.PixelFormatRGBA {
				return nil, fmt.Errorf("the format permits only the pixel format rgba: %w", avutil.ErrInvalidData)
			}
			return &filmstripMuxer{avformat.RawMuxer{Out: out}}, nil
		},
	})
}

const movieSigned = 401 // The number for audio samples with a sign.

// movie reads the movie files of IRIX. All packets are in the indexes of the streams, and the streams take turns.
type movie struct {
	*file
	stream      int
	next        []int // The number of the next entry of each stream.
	ended       int   // The number of streams without a packet since the last packet.
	pictures    int   // The number of video tracks.
	sounds      int   // The number of audio tracks.
	compression int   // The compression of the audio.
	samples     int   // The type of the audio samples.
}

func openMovie(f *file) error {
	m := &movie{file: f}
	f.read, f.seek = m.readPacket, m.seekFrame
	f.Skip(4)
	var err error
	switch version := f.Big16(); {
	case version == 2:
		err = m.readOldHeader()
	case version == 0 && f.Big16() == 3:
		f.Skip(4)
		err = m.readTables()
	default:
		err = fmt.Errorf("the version %d is not supported: %w", version, avutil.ErrUnsupported)
	}
	m.next = make([]int, len(f.in.Streams))
	return err
}

// text reads a text with a constant size.
//
// Parameters:
//   - size: the number of bytes.
func (m *movie) text(size int64) string {
	text, used := m.Text(size, int(size))
	m.Skip(size - used)
	return text
}

// signedBig reads a big-endian number with 32 bits and a sign.
func (m *movie) signedBig() int { return int(int32(m.Big32())) }

// addMovieStream adds a stream with the usual unit for its times.
//
// Parameters:
//   - kind: the type of the stream.
func (m *movie) addMovieStream(kind avcodec.MediaType) *avformat.Stream {
	return m.in.AddStream(avcodec.Parameters{Type: kind}, avutil.Rational{Num: 1, Den: 90000})
}

// readOldHeader reads the header and the index of version 2.
func (m *movie) readOldHeader() error {
	const hasSound, isSilent = 1, 2
	m.Skip(10)
	fps := avutil.FromFloat(math.Float64frombits(m.Big64()), math.MaxInt32)
	var audio *avformat.Stream
	switch sound := m.Big16(); sound {
	case hasSound:
		audio = m.addMovieStream(avcodec.Audio) // The audio of a frame is before the picture.
	case isSilent:
	default:
		return fmt.Errorf("the type of the audio is %d: %w", sound, avutil.ErrInvalidData)
	}
	m.Skip(2)
	video := m.addMovieStream(avcodec.Video)
	video.SetTimeBase(64, int64(fps.Den), int64(fps.Num))
	video.AverageRate = fps
	frames := m.signedBig()
	video.Duration, video.Frames = int64(frames), int64(frames)
	switch compression := m.signedBig(); compression {
	case 1:
		video.ID = "mvc1"
	case 2:
		video.ID, video.PixelFormat = avcodec.RawVideo, avutil.PixelFormatARGB
	default:
		m.in.Warn(fmt.Sprintf("Video compression %d", compression))
	}
	video.Width, video.Height = m.signedBig(), m.signedBig()
	m.Skip(12)
	size := uint32(0) // The number of bytes of a sample.
	if audio == nil {
		m.Skip(24)
	} else {
		audio.Frames, audio.SampleRate = int64(frames), m.signedBig()
		if audio.SampleRate <= 0 {
			return fmt.Errorf("invalid sample rate %d: %w", audio.SampleRate, avutil.ErrInvalidData)
		}
		audio.SetTimeBase(33, 1, int64(audio.SampleRate))
		size = m.Big32()
		format, channels := m.Big32(), m.signedBig()
		if audio.ID = map[uint32]avcodec.ID{1: "pcm_s8", 2: "pcm_s16be"}[size]; format != movieSigned || audio.ID == "" {
			audio.ID = avcodec.None
			m.in.Warn(fmt.Sprintf("Audio compression (format %d, sample size %d bytes)", format, size))
		}
		if size == 0 || channels <= 0 {
			return fmt.Errorf("the audio has %d channels with %d bytes: %w", channels, size, avutil.ErrInvalidData)
		}
		audio.Layout = avutil.DefaultLayout(channels)
		m.Skip(8)
	}
	m.in.Metadata.Set("title", m.text(0x80))
	m.in.Metadata.Set("comment", m.text(0x100))
	m.Skip(0x80)
	time := int64(0)
	for i := range int64(frames) {
		position, sound, picture := int64(m.Big32()), int64(m.Big32()), int(m.Big32())
		if m.EOF() {
			return fmt.Errorf("the index is not complete: %w", avutil.ErrInvalidData)
		}
		m.Skip(8)
		if audio != nil {
			audio.AddEntry(avformat.IndexEntry{Position: position, Time: time, Size: int(sound), Key: true})
			time += sound / (int64(audio.Layout.Channels) * int64(size))
		}
		video.AddEntry(avformat.IndexEntry{Position: position + sound, Time: i, Size: picture, Key: true})
	}
	return nil
}

// readTables reads the header of version 3. It has one table of variables for the file and one table for each stream.
func (m *movie) readTables() error {
	if err := m.readTable(m.setGlobal); err != nil {
		return err
	}
	switch {
	case m.sounds < 0 || m.pictures < 0 || m.sounds == 0 && m.pictures == 0:
		return fmt.Errorf("the number of streams is not correct: %w", avutil.ErrInvalidData)
	case m.sounds > 1 || m.pictures > 1:
		return fmt.Errorf("the file has %d audio tracks and %d video tracks: %w", m.sounds, m.pictures, avutil.ErrUnsupported)
	}
	if m.sounds > 0 {
		const uncompressed = 100
		s := m.addMovieStream(avcodec.Audio)
		if err := m.readTable(func(name string, size int64) bool { return m.setAudio(s, name, size) }); err != nil {
			return err
		}
		if m.compression == uncompressed && m.samples == movieSigned && s.BitsPerCodedSample == 16 {
			s.ID = "pcm_s16be"
		} else {
			m.in.Warn(fmt.Sprintf("Audio compression %d (format %d, sr %d)", m.compression, m.samples, s.BitsPerCodedSample))
		}
		if s.Layout.Channels <= 0 {
			return fmt.Errorf("no valid channel count found: %w", avutil.ErrInvalidData)
		}
	}
	if m.pictures > 0 {
		s := m.addMovieStream(avcodec.Video)
		if err := m.readTable(func(name string, size int64) bool { return m.setVideo(s, name, size) }); err != nil {
			return err
		}
	}
	for _, s := range m.in.Streams {
		m.readIndex(s)
	}
	return nil
}

// readTable reads a table of variables.
//
// Parameters:
//   - set: reads the value of a variable. Its result is false if it does not know the variable, or if the value is not correct.
func (m *movie) readTable(set func(name string, size int64) bool) error {
	m.Skip(4)
	count := m.Big32()
	m.Skip(4)
	for range count {
		var name [16]byte
		if m.EOF() {
			return io.EOF
		}
		if m.Read(name[:]) < len(name) {
			return fmt.Errorf("a table is not complete: %w", avutil.ErrInvalidData)
		}
		size := int64(m.signedBig())
		if size < 0 {
			return fmt.Errorf("entry size %d is invalid: %w", size, avutil.ErrInvalidData)
		}
		if key := cString(name[:]); !set(key, size) {
			m.in.Warn("Variable " + key)
			m.Skip(size)
		}
	}
	return nil
}

// setGlobal uses a variable of the file.
//
// Parameters: refer to readTable.
func (m *movie) setGlobal(name string, size int64) bool {
	switch name {
	case "__NUM_I_TRACKS":
		m.pictures = cscan.Number(m.text(size))
	case "__NUM_A_TRACKS":
		m.sounds = cscan.Number(m.text(size))
	case "COMMENT", "TITLE":
		m.in.Metadata.Set(name, m.text(size))
	case "LOOP_MODE", "NUM_LOOPS", "OPTIMIZED":
		m.Skip(size)
	default:
		return false
	}
	return true
}

// setAudio uses a variable of the audio stream.
//
// Parameters:
//   - s: the stream.
//   - name, size: refer to readTable.
func (m *movie) setAudio(s *avformat.Stream, name string, size int64) bool {
	if name == "DEFAULT_VOL" {
		m.in.Metadata.Set(name, m.text(size))
		return true
	}
	number := func() int { return cscan.Number(m.text(size)) }
	switch name {
	case "__DIR_COUNT":
		s.Frames = int64(number())
	case "AUDIO_FORMAT":
		m.samples = number()
	case "COMPRESSION":
		m.compression = number()
	case "NUM_CHANNELS":
		channels := number()
		if channels <= 0 {
			return false
		}
		s.Layout = avutil.DefaultLayout(channels)
	case "SAMPLE_RATE":
		rate := number()
		if rate <= 0 {
			return false
		}
		s.SampleRate = rate
		s.SetTimeBase(33, 1, int64(rate))
	case "SAMPLE_WIDTH":
		bytes := number()
		if bytes < 0 || bytes > 2 {
			return false
		}
		s.BitsPerCodedSample = 8 * bytes
	default:
		return false
	}
	return true
}

// setVideo uses a variable of the video stream.
//
// Parameters:
//   - s: the stream.
//   - name, size: refer to readTable.
func (m *movie) setVideo(s *avformat.Stream, name string, size int64) bool {
	const isBottomUp = 1101
	number := func() int { return cscan.Number(m.text(size)) }
	fraction := func() avutil.Rational {
		value, _ := cscan.Decimal(m.text(size))
		return avutil.FromFloat(value, math.MaxInt32)
	}
	switch name {
	case "__DIR_COUNT":
		s.Frames = int64(number())
		s.Duration = s.Frames
	case "COMPRESSION":
		switch compression := m.text(size); compression {
		case "1":
			s.ID = "mvc1"
		case "2":
			s.ID, s.PixelFormat = avcodec.RawVideo, avutil.PixelFormatABGR
		case "3":
			s.ID = "sgirle"
		case "10":
			s.ID = avcodec.MJPEG
		case "MVC2":
			s.ID = "mvc2"
		default:
			m.in.Warn("Video compression " + compression)
		}
	case "FPS":
		fps := fraction()
		s.SetTimeBase(64, int64(fps.Den), int64(fps.Num))
		s.AverageRate = fps
	case "HEIGHT":
		s.Height = number()
	case "WIDTH":
		s.Width = number()
	case "PIXEL_ASPECT":
		s.Aspect = fraction()
	case "ORIENTATION":
		if number() == isBottomUp {
			s.Extradata = []byte(bottomUp)
		}
	case "Q_SPATIAL", "Q_TEMPORAL":
		m.in.Metadata.Set(name, m.text(size))
	case "INTERLACING", "PACKING":
		m.Skip(size)
	default:
		return false
	}
	return true
}

// readIndex reads the index of a stream.
//
// Parameters:
//   - s: the stream.
func (m *movie) readIndex(s *avformat.Stream) {
	time := int64(0)
	for range s.Frames {
		position, size := int64(m.Big32()), m.Big32()
		m.Skip(8)
		if m.EOF() {
			return
		}
		s.AddEntry(avformat.IndexEntry{Position: position, Time: time, Size: int(size), Key: true})
		if s.Type == avcodec.Audio {
			time += int64(size) / int64(2*s.Layout.Channels)
		} else {
			time++
		}
	}
}

func (m *movie) readPacket(p *avcodec.Packet) error {
	s := m.in.Streams[m.stream]
	next := m.next[m.stream]
	if next >= len(s.Entries) { // As in FFmpeg, the program does not go to the next stream.
		if m.ended++; m.ended >= len(m.in.Streams) {
			return io.EOF
		}
		return avformat.ErrAgain
	}
	entry := s.Entries[next]
	if err := m.SeekTo(entry.Position); err != nil {
		return err
	}
	if err := m.ReadPacket(p, entry.Size); err != nil {
		return err
	}
	p.Stream, p.PTS, p.Key = m.stream, entry.Time, true
	m.next[m.stream]++
	m.ended, m.stream = 0, (m.stream+1)%len(m.in.Streams)
	return nil
}

// seekFrame selects the next frame of all streams.
//
// Parameters:
//   - s: the stream.
//   - time: the time.
//   - flags: the options.
func (m *movie) seekFrame(s *avformat.Stream, time int64, flags avformat.SeekFlags) error {
	if flags&avformat.SeekByte != 0 || !m.Seekable() {
		return avutil.ErrUnsupported
	}
	frame := s.Entries.Search(time, flags)
	if frame < 0 {
		return fmt.Errorf("the index does not contain the time %d: %w", time, avutil.ErrInvalidData)
	}
	for i := range m.next {
		m.next[i] = frame
	}
	return nil
}

const filmstripMark = "Rand"

// openFilmstrip reads the header of a Filmstrip file. It is at the end of the file.
func openFilmstrip(f *file) error {
	const size, pixel = 36, 4
	if !f.Seekable() {
		return fmt.Errorf("the header is at the end of the file, but the input is not seekable: %w", avutil.ErrUnsupported)
	}
	f.SeekTo(f.Size() - size)
	if f.Tag() != filmstripMark {
		return fmt.Errorf("magic number not found: %w", avutil.ErrInvalidData)
	}
	frames := int64(int32(f.Big32()))
	if packing := f.Big16(); packing != 0 {
		return fmt.Errorf("unsupported packing method %d: %w", packing, avutil.ErrUnsupported)
	}
	f.Skip(2)
	width, height, space := int(f.Big16()), int(f.Big16()), int64(f.Big16())
	if err := avutil.CheckImageSize(width, height); err != nil {
		return err
	}
	s := f.addVideo(avcodec.RawVideo, width, height, 1, 90000)
	s.PixelFormat, s.Frames = avutil.PixelFormatRGBA, frames
	s.SetTimeBase(64, 1, int64(f.Big16()))
	f.SeekTo(0)
	line, picture := int64(width)*pixel, width*height*pixel
	f.read = func(p *avcodec.Packet) error {
		if f.EOF() {
			return io.EOF
		}
		// As in FFmpeg, the packets have no times. The program calculates them from the frame rate.
		err := f.ReadPacket(p, picture)
		p.Key = true
		f.Skip(line * space)
		return err
	}
	f.seek = func(_ *avformat.Stream, time int64, _ avformat.SeekFlags) error {
		return f.SeekTo(max(time, 0) * int64(picture))
	}
	return nil
}

// filmstripMuxer writes uncompressed pictures and a header at the end.
type filmstripMuxer struct{ avformat.RawMuxer }

// WriteTrailer implements [avformat.Muxer].
func (m *filmstripMuxer) WriteTrailer() error {
	const reserved = 16
	w, s := m.Out.Writer, m.Out.Streams[0]
	w.WriteString(filmstripMark)
	w.Big32(uint32(s.Frames))
	w.Big32(0) // The packing method.
	w.Big16(uint16(s.Width))
	w.Big16(uint16(s.Height))
	w.Big16(0) // The space between the pictures.
	w.Big16(uint16(s.TimeBase.Den / s.TimeBase.Num))
	w.Zeros(reserved)
	return w.Err()
}
