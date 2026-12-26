// The separation of DV frames into video and audio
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

// Ported to Go from libavformat/dv.c in FFmpeg 9.1.

package dv

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/dv"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the time bases of the streams. All frame rates and sample rates divide them.
const (
	videoClock = 60000
	audioClock = 14112000
)

const (
	blockSize   = 80
	segmentSize = 150 * blockSize
	maxPairs    = 4    // The largest number of audio streams. Each of them is stereo.
	bufferSize  = 8192 // It is sufficient for the audio of the longest frame.
)

// The types of the packs, which contain the properties of a frame.
const (
	packTimecode = 0x13
	packAudio    = 0x50
	packVideo    = 0x61
	packSize     = 5
)

// sampleRates lists the sample rates by their code.
var sampleRates = [3]int{48000, 44100, 32000}

// audioTrack is one stereo stream in the frames.
type audioTrack struct {
	stream         *avformat.Stream
	buffer         [bufferSize]byte // A frame keeps the samples of the frame before it if it does not contain all samples.
	rate, lastRate int
	size           int // The number of bytes that wait in the buffer.
	pts, duration  int64
	position       int64
}

// Splitter separates DV frames into a video packet and audio packets. The demuxers for formats with DV frames use it.
type Splitter struct {
	Video *avformat.Stream

	in        *avformat.Input
	profile   *dv.Profile
	tracks    [maxPairs]*audioTrack // Nil for a stream that no frame had.
	present   int                   // The number of audio streams in the last frame.
	nextVideo int64
	nextAudio int64
}

// NewSplitter makes a splitter and adds the video stream. The splitter adds the audio streams when a frame has them.
//
// Parameters:
//   - in: the input.
func NewSplitter(in *avformat.Input) *Splitter {
	video := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: "dvvideo"}, avutil.Rational{Num: 1, Den: videoClock})
	video.Start = 0
	in.NoHeader = true
	return &Splitter{Video: video, in: in}
}

// findPack finds a pack in a frame. The result is nil if the frame does not have it.
//
// Parameters:
//   - frame: the frame.
//   - kind: the type of the pack.
func findPack(frame []byte, kind byte) []byte {
	for segment := range 10 {
		var at int
		odd := segment%2 == 1
		switch {
		case kind == packTimecode:
			at = blockSize + 6
		case kind == packAudio && odd:
			at = 6*blockSize + 3
		case kind == packAudio:
			at = 6*blockSize + 3*16*blockSize + 3
		case odd:
			at = 3*blockSize + 8
		default:
			at = 5*blockSize + 48 + 5
		}
		if kind != packTimecode {
			at += segment * segmentSize
		}
		if frame[at] == kind {
			return frame[at : at+packSize]
		}
	}
	return nil
}

// Timecode returns the timecode of a frame. The second result is false if the frame does not have one.
//
// Parameters:
//   - frame: the first 3 blocks of the frame.
func (s *Splitter) Timecode(frame []byte) (string, bool) {
	pack := findPack(frame, packTimecode)
	if pack == nil {
		return "", false
	}
	// For 25 and 50 frames per second, the bit for omitted numbers has a different meaning.
	drops := s.profile.Divisor%25 != 0
	return avutil.BinaryTimecode(binary.BigEndian.Uint32(pack[1:])).Digits(drops).Text(s.profile.TimeBase.Inverse()), true
}

// findAudio finds the audio streams of a frame and adds those that are new.
//
// Parameters:
//   - frame: the frame.
//
// The result is the number of bytes of each audio stream.
func (s *Splitter) findAudio(frame []byte) int {
	pack := findPack(frame, packAudio)
	if pack == nil {
		s.present = 0
		return 0
	}
	code, layout, compressed := pack[4]>>3&7, pack[3]&0x1F, pack[4]&7 != 0
	if int(code) >= len(sampleRates) {
		s.in.Warn("Unrecognized audio sample rate index")
		return 0
	}
	if layout > 3 {
		s.in.Warn("the number of the audio channels is invalid")
		s.present = 0
		return 0
	}
	rate, pairs := sampleRates[code], [4]int{1, 0, 2, 4}[layout]
	if pairs == 1 && compressed && rate == 32000 {
		pairs = 2
	}
	for i := range pairs {
		if s.tracks[i] == nil {
			stream := s.in.AddStream(avcodec.Parameters{
				Type: avcodec.Audio, ID: "pcm_s16le", Layout: avutil.Stereo, BitRate: int64(2 * rate * 16), SampleRate: rate,
			}, avutil.Rational{Num: 1, Den: audioClock})
			stream.Start = 0
			s.tracks[i] = &audioTrack{stream: stream, lastRate: rate}
		}
		s.tracks[i].rate = rate
	}
	s.present = pairs
	return (s.profile.AudioSamples[code] + int(pack[1]&0x3F)) * 4
}

// expand changes a sample with 12 bits to 16 bits.
//
// Parameters:
//   - sample: the sample. The value 0x800 marks an error.
func expand(sample uint16) uint16 {
	if sample == 0x800 {
		return 0
	}
	if sample > 0x800 {
		sample |= 0xF000
	}
	switch shift := sample & 0xF00 >> 8; {
	case shift < 2 || shift > 13:
		return sample
	case shift < 8:
		shift--
		return (sample - 256*shift) << shift
	default:
		shift = 14 - shift
		return (sample+256*shift+1)<<shift - 1
	}
}

// readAudio copies the samples of a frame to the buffers of the audio streams.
//
// Parameters:
//   - frame: the frame.
//   - size: the number of bytes of each audio stream.
func (s *Splitter) readAudio(frame []byte, size int) {
	pack, p := findPack(frame, packAudio), s.profile
	quantization := pack[4] & 7 // 0 for 16 bits, and 1 for 12 bits.
	half, track, most := p.Segments/2, 0, maxPairs
	if quantization == 1 {
		most = 2
	}
	// A frame of 720 lines is in two parts. The first part has the second pair of streams.
	if p.Height == 720 && frame[1]&0x0C == 0 {
		track = 2
	}
	if quantization > 1 || track+p.Channels > most {
		return
	}
	for range p.Channels {
		for segment := range p.Segments {
			if quantization == 1 && segment == half {
				track++
			}
			if track >= s.present {
				return
			}
			s.tracks[track].readSegment(frame[segment*segmentSize:], p, segment, size, quantization == 1)
		}
		frame = frame[p.Segments*segmentSize:]
		track++
	}
}

// readSegment copies the samples of one segment.
//
// Parameters:
//   - data: the segment.
//   - p: the profile.
//   - segment: the number of the segment.
//   - size: the number of bytes of the stream.
//   - compressed: true if the samples have 12 bits.
func (t *audioTrack) readSegment(data []byte, p *dv.Profile, segment, size int, compressed bool) {
	half := p.Segments / 2
	for sequence := range 9 {
		block := data[(6+16*sequence)*blockSize:][:blockSize]
		if !compressed {
			at := 2 * int(p.AudioShuffle[segment][sequence])
			for d := 8; d < blockSize && at < size; d += 2 {
				low, high := block[d+1], block[d]
				if high == 0x80 && low == 0 {
					high = 0 // This value marks an error.
				}
				t.buffer[at], t.buffer[at+1] = low, high
				at += 2 * p.AudioStride
			}
			continue
		}
		left := 2 * int(p.AudioShuffle[segment%half][sequence])
		right := 2 * int(p.AudioShuffle[segment%half+half][sequence])
		for d := 8; d < blockSize && left < size; d += 3 {
			a, b, c := uint16(block[d]), uint16(block[d+1]), uint16(block[d+2])
			binary.LittleEndian.PutUint16(t.buffer[left:], expand(a<<4|c>>4))
			binary.LittleEndian.PutUint16(t.buffer[right:], expand(b<<4|c&0xF))
			left += 2 * p.AudioStride
			right += 2 * p.AudioStride
		}
	}
}

// NextAudio moves the next audio packet of the last frame to a packet. The result is false if there are no more packets.
//
// Parameters:
//   - p: the packet.
func (s *Splitter) NextAudio(p *avcodec.Packet) bool {
	for _, t := range s.tracks[:s.present] {
		if t.size == 0 {
			continue
		}
		p.Allocate(t.size)
		copy(p.Data, t.buffer[:t.size])
		p.Stream, p.PTS, p.DTS, p.Duration, p.Position, p.Key = t.stream.Index, t.pts, avutil.NoTimestamp, t.duration, t.position, true
		if t.lastRate != t.rate {
			const sampleRate = 4 // The flag for a new sample rate.
			change := binary.LittleEndian.AppendUint32(nil, sampleRate)
			p.SideData.Set(avcodec.SideParameterChange, binary.LittleEndian.AppendUint32(change, uint32(t.rate)))
			t.lastRate = t.rate
		}
		t.size = 0
		return true
	}
	return false
}

// Split changes a packet with a DV frame to a video packet, and keeps the audio for [Splitter.NextAudio].
//
// Parameters:
//   - p: the packet.
func (s *Splitter) Split(p *avcodec.Packet) error {
	frame := p.Data
	if s.profile = dv.FrameProfile(s.profile, frame); s.profile == nil || len(frame) < s.profile.FrameSize {
		return avutil.ErrInvalidData
	}
	size := s.findAudio(frame)
	if s.present > 0 {
		s.timeAudio(size, p.Position)
		if size > 0 {
			s.readAudio(frame, size)
		}
	}
	// The two parts of a frame with 720 lines have different streams.
	if s.profile.Height == 720 {
		unused := s.tracks[:2]
		if frame[1]&0x0C != 0 {
			unused = s.tracks[2:]
		}
		clearTracks(unused)
	}
	s.describeVideo(frame)
	p.Data = frame[:s.profile.FrameSize]
	p.Stream, p.PTS, p.DTS, p.Key = s.Video.Index, s.nextVideo, avutil.NoTimestamp, true
	p.Duration = avutil.RescaleTime(1, s.profile.TimeBase, s.Video.TimeBase)
	s.nextVideo += p.Duration
	return nil
}

// timeAudio sets the times of the audio packets of a frame.
//
// Parameters:
//   - size: the number of bytes of each stream.
//   - position: the position of the frame in the file.
func (s *Splitter) timeAudio(size int, position int64) {
	first := s.tracks[0]
	video := avutil.RescaleTime(s.nextVideo, s.Video.TimeBase, first.stream.TimeBase)
	duration := avutil.RescaleTime(int64(size/4), avutil.Rational{Num: 1, Den: first.rate}, first.stream.TimeBase)
	// If the difference is more than one frame, the file does not have all audio. Then use the time of the video.
	pts := s.nextAudio
	if difference := video - pts; max(difference, -difference) >= duration {
		pts = video
	}
	s.nextAudio = pts + duration
	for _, t := range s.tracks[:s.present] {
		t.size, t.pts, t.duration, t.position = size, pts, duration, position
	}
}

// describeVideo sets the properties of the video stream.
//
// Parameters:
//   - frame: the frame.
func (s *Splitter) describeVideo(frame []byte) {
	wide := 0
	if pack := findPack(frame, packVideo); pack != nil {
		if shape := pack[2] & 7; shape == 2 || shape == 7 && frame[4]&7 == 0 {
			wide = 1
		}
	}
	s.Video.AverageRate = s.Video.TimeBase.Inverse()
	s.Video.Aspect = s.profile.Aspects[wide]
	s.Video.BitRate = bitRate(s.profile)
}

// bitRate returns the number of bits in one second.
//
// Parameters:
//   - p: the profile.
func bitRate(p *dv.Profile) int64 {
	return avutil.RescaleTime(int64(p.FrameSize), avutil.Rational{Num: 8, Den: 1}, p.TimeBase)
}

// clearTracks removes the audio that waits.
//
// Parameters:
//   - tracks: the audio streams.
func clearTracks(tracks []*audioTrack) {
	for _, t := range tracks {
		if t != nil {
			t.size = 0
		}
	}
}

// Reset starts at a different position.
//
// Parameters:
//   - time: the time of the next frame, in the time base of the video.
func (s *Splitter) Reset(time int64) {
	s.nextVideo, s.nextAudio = time, avutil.NoTimestamp
	if s.profile != nil && s.tracks[0] != nil {
		s.nextAudio = avutil.RescaleTime(time, s.Video.TimeBase, s.tracks[0].stream.TimeBase)
	}
	clearTracks(s.tracks[:])
}
