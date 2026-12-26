// The muxer for MPEG transport streams
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegtsenc.c in FFmpeg 9.1.

package mpegts

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the numbers of units in a second.
const (
	clockRate = 27_000_000 // For the clock.
	timeRate  = 90_000     // For the times of the packets.
)

// These are the limits for the numbers of the packets that a user can select.
const (
	pidFirstOther = 0x0020
	pidLastOther  = 0x1FFA
)

// muxFlags is the type of the option "mpegts_flags".
type muxFlags int

// These are the values of [muxFlags].
const (
	flagResendTables   muxFlags = 1 << iota // Write the tables before the next packet.
	flagLATM                                // Put AAC in LATM packets.
	flagTablesAtFrames                      // Write the tables before each video frame.
	flagSystemB                             // Obey the rules for Europe (DVB), not those for America (ATSC).
	flagDiscontinuity                       // Mark the first packets as the start of a new stream.
	flagNIT                                 // Write the table with the information about the network.
	flagNoRandomAccess                      // Do not mark the key frames.
)

// muxOptions contains the private options of the muxer.
type muxOptions struct {
	transportCode int
	networkCode   int
	serviceCode   int
	serviceType   int
	firstPMT      int
	firstPID      int
	disc          bool // Write the packets for a Blu-ray disc.
	rate          int  // The constant bit rate. It is 1 if the bit rate can change.
	payloadSize   int  // The smallest quantity of audio data in a PES packet.
	flags         muxFlags
	keepTimes     bool
	version       int
	omitLength    bool // Do not write the length of the PES packets with video.
	clockPeriod   int  // The time between two clocks in milliseconds, or -1.
	clockPID      int  // The number of the packets that contain only the clock, or -1.
	// These are the times between two tables in units of 27 MHz.
	periodPAT, periodSDT, periodNIT int64
}

// muxOptionNames lists the names of the options.
var muxOptionNames = strings.Fields("mpegts_transport_stream_id mpegts_original_network_id mpegts_service_id " +
	"mpegts_service_type mpegts_pmt_start_pid mpegts_start_pid mpegts_m2ts_mode muxrate pes_payload_size mpegts_flags " +
	"mpegts_copyts tables_version omit_video_pes_length pcr_period mpegts_pcr_pid pat_period sdt_period nit_period")

// readMuxOptions reads the private options.
//
// Parameters:
//   - o: the options.
//   - address: the name of the file. The name "m2ts" after the last period selects the format for a Blu-ray disc.
func readMuxOptions(o *avutil.Options, address string) muxOptions {
	// period reads the time between two tables.
	period := func(name string, milliseconds int64) int64 {
		return avutil.Rescale(o.Duration(name, milliseconds*1000), clockRate, 1_000_000, avutil.RoundNearest)
	}
	const usualPayload = 15*payloadSize + 170
	return muxOptions{
		transportCode: o.Int("mpegts_transport_stream_id", 1, 1, 0xFFFF),
		networkCode:   o.Int("mpegts_original_network_id", 0xFF01, 1, 0xFFFF),
		serviceCode:   o.Int("mpegts_service_id", 1, 1, 0xFFFF),
		serviceType: o.NamedInt("mpegts_service_type", 1, 1, 0xFF, map[string]int{
			"digital_tv": 0x01, "digital_radio": 0x02, "teletext": 0x03, "advanced_codec_digital_radio": 0x0A,
			"mpeg2_digital_hdtv": 0x11, "advanced_codec_digital_sdtv": 0x16, "advanced_codec_digital_hdtv": 0x19,
			"hevc_digital_hdtv": 0x1F,
		}),
		firstPMT:    o.Int("mpegts_pmt_start_pid", 0x1000, pidFirstOther, pidLastOther),
		firstPID:    o.Int("mpegts_start_pid", 0x0100, pidFirstOther, pidLastOther),
		disc:        o.Bool("mpegts_m2ts_mode", strings.EqualFold(filepath.Ext(address), ".m2ts")),
		rate:        o.Int("muxrate", 1, 0, math.MaxInt32),
		payloadSize: o.Int("pes_payload_size", usualPayload, 0, math.MaxInt32),
		flags: avutil.Flags(o, "mpegts_flags", 0, map[string]muxFlags{
			"resend_headers": flagResendTables, "latm": flagLATM, "pat_pmt_at_frames": flagTablesAtFrames,
			"system_b": flagSystemB, "initial_discontinuity": flagDiscontinuity, "nit": flagNIT, "omit_rai": flagNoRandomAccess,
		}),
		keepTimes:   o.Bool("mpegts_copyts", false),
		version:     o.Int("tables_version", 0, 0, 31),
		omitLength:  o.Bool("omit_video_pes_length", true),
		clockPeriod: o.Int("pcr_period", -1, -1, math.MaxInt32),
		clockPID:    o.Int("mpegts_pcr_pid", -1, -1, pidLastOther),
		periodPAT:   period("pat_period", 100),
		periodSDT:   period("sdt_period", 500),
		periodNIT:   period("nit_period", 500),
	}
}

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "mpegts", LongName: "MPEG-TS (MPEG-2 Transport Stream)",
			Extensions: []string{"ts", "m2t", "m2ts", "mts"}, Options: muxOptionNames,
		},
		AudioCodec: avcodec.MP2, VideoCodec: avcodec.MPEG2Video, VariableRate: true, NoDimensions: true, New: newMuxer,
	})
}

// line counts the packets with one number (PID).
type line struct {
	pid           int
	counter       byte
	discontinuity bool // The next packet starts a new stream.
}

// newLine returns the state before the first packet.
//
// Parameters:
//   - pid: the number of the packets.
func (m *muxer) newLine(pid int) line {
	return line{pid: pid, counter: 15, discontinuity: m.flags&flagDiscontinuity != 0} // The first counter will be zero.
}

// clockSource tells when the next clock is necessary. The times are in units of 27 MHz.
type clockSource struct{ period, last int64 }

// due tells if it is time for a clock, and then selects the time for the next one.
//
// Parameters:
//   - now: the present time.
func (c *clockSource) due(now int64) bool {
	if now-c.last < c.period {
		return false
	}
	c.last = max(now-c.period, c.last+c.period)
	return true
}

// next returns the time of the next clock.
func (c *clockSource) next() int64 { return c.last + c.period }

// muxStream is one stream of the output.
type muxStream struct {
	*avformat.Stream
	line
	clock   clockSource // The period is zero if the stream has no clock.
	started bool        // The stream has a packet.
	lastKey bool        // The last PES packet contained a key frame.
	warned  bool

	// These fields contain the audio packets for the next PES packet.
	payload  []byte
	pts, dts int64
	key      bool

	aac           *avformat.Output // It puts the headers for a transport stream before each AAC packet. It can be nil.
	opusSamples   int              // The number of samples in payload.
	opusSkip      int              // The number of samples to remove from the start.
	ac3Descriptor []byte

	enhancements []*avformat.Stream // The LCEVC streams that add details to this stream. An LCEVC stream has itself in the list.
}

// muxer writes a transport stream.
type muxer struct {
	muxOptions
	out     *avformat.Output
	streams []*muxStream

	pat, sdt, nit             line
	lastPAT, lastSDT, lastNIT int64
	services                  []*service
	provider                  []byte
	delay                     int64 // The time between the clock and the decoding time, in the time base of the streams.

	size       int64       // The number of bytes in the file, without the time before each packet.
	startClock int64       // The clock at the start of the file.
	hasStart   bool        // The first time is in startClock.
	nextClock  int64       // The time at which a stream needs a clock.
	ownClock   clockSource // It is for the packets with only the clock.
	packet     [packetSize]byte
}

// newMuxer makes the muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{
		muxOptions: readMuxOptions(options, out.Address), out: out,
		lastPAT: avutil.NoTimestamp, lastSDT: avutil.NoTimestamp, lastNIT: avutil.NoTimestamp,
	}
	if m.disc {
		m.firstPMT = discPMT
		if len(out.Programs) > 1 {
			return nil, errors.New("only one program is possible on a Blu-ray disc")
		}
	}
	if m.clockPID != -1 && m.clockPID < pidFirstOther {
		return nil, fmt.Errorf("the PID %d of the clock is not in the range from %d to %d", m.clockPID, pidFirstOther, pidLastOther)
	}
	out.MaxDelay = max(out.MaxDelay, 0)
	m.delay = avutil.Rescale(out.MaxDelay, timeRate, 1_000_000, avutil.RoundNearest)
	// Fill the last transport packet.
	const header = 14
	m.payloadSize = (m.payloadSize+header+payloadSize-1)/payloadSize*payloadSize - header
	m.pat, m.sdt, m.nit = m.newLine(pidPAT), m.newLine(pidSDT), m.newLine(pidNIT)
	if err := m.addServices(); err != nil {
		return nil, err
	}
	if err := m.addStreams(); err != nil {
		return nil, err
	}
	if err := m.addLayers(); err != nil {
		return nil, err
	}
	if !m.keepTimes {
		m.startClock = avutil.Rescale(out.MaxDelay, clockRate, 1_000_000, avutil.RoundNearest)
	}
	m.selectClocks()
	return m, nil
}

// addStreams selects the number (PID) of each stream.
func (m *muxer) addStreams() error {
	used := map[int]bool{}
	for _, s := range m.services {
		if s.pid > pidLastOther {
			return fmt.Errorf("the PID %d of a program is larger than %d", s.pid, pidLastOther)
		}
		used[s.pid] = true
	}
	next := map[int]int{} // The number of streams on a disc for each type.
	for i, s := range m.out.Streams {
		s.SetTimeBase(33, 1, timeRate)
		pid := s.Code
		const reserved = 16 // The numbers below this one are for tables.
		if pid < reserved {
			pid = m.firstPID + i
			if m.disc {
				first, most := discPID(s)
				if pid = first + next[first]; next[first] >= most {
					return fmt.Errorf("a PID for stream %d is not available", i)
				}
				next[first]++
			}
		}
		if pid >= pidNull {
			return fmt.Errorf("the number %d of a stream is not less than %d", pid, pidNull)
		}
		if used[pid] {
			return fmt.Errorf("two streams or a stream and a program have the PID %d", pid)
		}
		used[pid] = true

		stream := &muxStream{Stream: s, line: m.newLine(pid), pts: avutil.NoTimestamp, dts: avutil.NoTimestamp}
		switch {
		case s.ID == avcodec.AAC && len(s.Extradata) > 0:
			if err := stream.openAAC(m.flags&flagLATM != 0); err != nil {
				return err
			}
		case s.ID == avcodec.Opus && s.SampleRate > 0:
			stream.opusSkip = s.InitialPadding * opusRate / s.SampleRate
		}
		m.streams = append(m.streams, stream)
	}
	return nil
}

// discPID returns the first number (PID) for a type of stream on a Blu-ray disc, and the number of permitted streams.
//
// Parameters:
//   - s: the stream.
func discPID(s *avformat.Stream) (first, most int) {
	switch {
	case s.Type == avcodec.Video:
		return discVideo, 1
	case s.Type == avcodec.Audio:
		return discAudio, 32
	case s.ID == avcodec.PGSSubtitle:
		return discGraphics, 32
	case s.ID == "hdmv_text_subtitle":
		return discTextSubtitle, 1
	}
	return 0, 0
}

// selectClocks selects the stream with the clock for each program. It is the first video stream, or the first stream.
func (m *muxer) selectClocks() {
	period := avutil.Rescale(int64(m.clockPeriod), clockRate, 1000, avutil.RoundNearest)
	if m.clockPeriod == -1 {
		period = clockRate / 50
	}
	if m.clockPID >= 0 {
		m.ownClock = clockSource{period, m.startClock - period}
	}
	for _, service := range m.services {
		if m.clockPID >= 0 {
			service.clockPID = m.clockPID
			continue
		}
		var best *muxStream
		for _, s := range m.streams {
			if service.contains(s.Index) && (best == nil || best.Type != avcodec.Video && s.Type == avcodec.Video) {
				best = s
			}
		}
		if best == nil {
			continue
		}
		service.clockPID = best.pid
		best.clock.period = period
		if m.rate <= 1 && m.clockPeriod < 0 {
			best.clock.period = m.framePeriod(best.Stream)
		}
		best.clock.last = m.startClock - best.clock.period // Write the first clock immediately.
	}
}

// framePeriod returns the largest multiple of the duration of a frame that is not more than 100 milliseconds. A stream
// without a constant bit rate has a clock at the start of a frame.
//
// Parameters:
//   - s: the stream.
func (m *muxer) framePeriod(s *avformat.Stream) int64 {
	frame := int64(0)
	if s.Type == avcodec.Audio {
		samples := s.SamplesIn(0)
		if samples == 0 {
			m.out.Warn("frame size not set")
			samples = 512
		}
		frame = avutil.Rescale(samples, clockRate, int64(s.SampleRate), avutil.RoundUp)
	} else if s.AverageRate.Num != 0 {
		frame = avutil.Rescale(int64(s.AverageRate.Den), clockRate, int64(s.AverageRate.Num), avutil.RoundUp)
	}
	const most = clockRate / 10
	if frame <= 0 || frame > most {
		return 1
	}
	return most / frame * frame
}

// WriteHeader implements [avformat.Muxer]. The tables come before the first packet.
func (m *muxer) WriteHeader() error { return nil }

// CheckStream implements [avformat.StreamChecker].
func (m *muxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	// These filters replace the sizes before the units with start codes. The first byte of the extradata tells if it has the
	// format of MP4.
	filter, mask, value := "", byte(0xFF), byte(1)
	switch s.ID {
	case avcodec.H264:
		filter = "h264_mp4toannexb"
	case avcodec.HEVC:
		filter = "hevc_mp4toannexb"
	case avcodec.LCEVC:
		filter = "lcevc_metadata"
	case avcodec.VVC:
		filter, mask, value = "vvc_mp4toannexb", 0xF8, 0xF8
	default:
		return true, nil
	}
	if len(p.Data) < 5 || binary.BigEndian.Uint32(p.Data) == 1 ||
		binary.BigEndian.Uint32(p.Data)>>8 == 1 && (len(s.Extradata) == 0 || s.Extradata[0]&mask != value) {
		return true, nil
	}
	return true, m.out.AddFilter(s, filter, nil)
}

// ResendTables writes the tables again before the next packet. Then the data from this position is a complete file.
func (m *muxer) ResendTables() { m.flags |= flagResendTables }

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error { return m.FlushPackets() }

// FlushPackets implements [avformat.PacketFlusher].
func (m *muxer) FlushPackets() error {
	for _, s := range m.streams {
		m.writeAudio(s, -1)
	}
	if m.disc {
		const group = 32 // A disc has this number of packets in an encrypted part.
		for count := m.out.Writer.Tell() / tapeSize % group; count < group; count++ {
			m.writeNull()
		}
	}
	return m.out.Writer.Err()
}

// time returns the clock for the present position of a file with a constant bit rate.
func (m *muxer) time() int64 {
	const position = 11 // The distance from the start of a packet to the last byte of the clock.
	return avutil.Rescale(m.size+position, 8*clockRate, int64(m.rate), avutil.RoundNearest) + m.startClock
}

// send writes a transport packet.
//
// Parameters:
//   - packet: the packet.
func (m *muxer) send(packet *[packetSize]byte) {
	if m.disc {
		const wrap = 0x3FFFFFFF
		m.out.Writer.Big32(uint32(m.time() % wrap))
	}
	m.out.Writer.Write(packet[:])
	m.size += packetSize
}

// writeNull writes a packet without contents.
func (m *muxer) writeNull() {
	p := &m.packet
	copy(p[:], []byte{syncByte, pidNull >> 8, pidNull & 0xFF, 0x10})
	fill(p[4:])
	m.send(p)
}

// fill writes the bytes that have no contents.
//
// Parameters:
//   - dst: the memory.
func fill(dst []byte) {
	for i := range dst {
		dst[i] = stuffing
	}
}
