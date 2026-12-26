// Demuxer for transport streams
// Copyright (c) 2002-2003 Fabrice Bellard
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

// Ported to Go from libavformat/mpegts.c in FFmpeg 9.1.

package mpegts

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	// longest gives the duration to read for the stream information. FFmpeg uses it only for one of the two formats.
	longest := map[string]int64{"mpegts": 7_000_000}
	register := func(name, longName string, probe func([]byte) int, options []string,
		open func(*avformat.Input, *avutil.Options) (avformat.Demuxer, error)) {
		avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
			Descriptor: avformat.Descriptor{Name: name, LongName: longName, Options: options},
			Probe:      probe, ShowCodes: true, Discontinuous: true, PreferCodecRate: true, TimesAtEnd: name == "mpegts",
			AnalyzeLonger: longest[name], Open: open,
		})
	}
	register("mpegts", "MPEG-TS (MPEG-2 Transport Stream)", probe, []string{
		"resync_size", "fix_teletext_pts", "scan_all_pmts", "skip_unknown_pmt", "merge_pmt_versions", "skip_changes",
		"skip_clear", "max_packet_size",
	}, open)
	register("mpegtsraw", "raw MPEG-TS (MPEG-2 Transport Stream)", nil, []string{"resync_size", "compute_pcr"}, openRaw)
}

// probeSize is the number of bytes that are necessary to find the size of the packets.
const probeSize = 8192

// score tells how good the data agrees with a packet size.
//
// Parameters:
//   - data: the data.
//   - size: the packet size.
//   - probe: true to count only packets that have a usual header.
func score(data []byte, size int, probe bool) int {
	var counts [fecSize]int
	all, best := 0, 0
	if len(data) < 4 {
		return 0
	}
	empty := binary.BigEndian.Uint16(data[1:])&0x1FFF == pidNull
	for i, c := range data[:len(data)-3] {
		if c != syncByte || probe && !empty && data[i+3]&0x30 == 0 {
			continue
		}
		x := i % size
		counts[x]++
		all++
		best = max(best, counts[x])
	}
	return best - max(all-10*best, 0)/10
}

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
func probe(start []byte) int {
	const (
		checks = 10
		block  = 100
	)
	count := len(start) / fecSize
	if count == 0 {
		return 0
	}
	most, sum := 0, 0
	for i := 0; i < count; i += block {
		best := 0
		for _, size := range []int{packetSize, tapeSize, fecSize} {
			best = max(best, score(start[size*i:][:size*min(count-i, block)], size, true))
		}
		sum += best
		most = max(most, best)
	}
	sum = sum * checks / count
	most = most * checks / block
	switch {
	case count > checks && sum > 6:
		return avformat.ProbeScoreMax + sum - checks
	case count >= checks && (sum > 6 || most > 6):
		return avformat.ProbeScoreMax/2 + sum - checks
	case sum > 6:
		return 2
	}
	return 0
}

// packets reads the packets of a transport stream. It is the common part of the two demuxers.
type packets struct {
	in       *avformat.Input
	r        *avformat.Reader
	size     int   // The size of a packet with the parts that are not in the standard.
	search   int   // The largest number of bytes to examine for the start of a packet.
	code     int   // The number of the transport stream.
	position int64 // The position of a packet with contents.
}

// newPackets finds the size of the packets. The reader stays at its position.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func newPackets(in *avformat.Input, options *avutil.Options) packets {
	t := packets{in: in, r: in.Reader, search: options.Int("resync_size", 65536, 0, math.MaxInt32)}
	if t.size = t.findSize(); t.size == 0 {
		in.Warn("Could not detect TS packet size, defaulting to non-FEC/DVHS")
		t.size = packetSize
	}
	return t
}

// findSize returns the size of the packets at the position of the reader, or zero.
func (t *packets) findSize() int {
	data := t.r.Peek(probeSize)
	usual, tape, fec := score(data, packetSize, false), score(data, tapeSize, false), score(data, fecSize, false)
	// The best size must be better than the second one.
	second := max(min(usual, tape), min(max(usual, tape), fec))
	if len(data) < probeSize {
		second += 5
	}
	switch {
	case usual > second:
		return packetSize
	case tape > second:
		return tapeSize
	case fec > second:
		return fecSize
	}
	return 0
}

// synchronize goes to the next start of a packet. The result is false if there is none.
//
// Parameters:
//   - back: the number of bytes to go back.
//   - packet: the last packet, which does not have the correct first byte.
func (t *packets) synchronize(back int, packet []byte) bool {
	position := t.r.Tell()
	// Some files have packets with 12 additional bytes.
	if packet[0] == 0x80 && packet[12] == syncByte && position >= packetSize {
		_ = t.r.SeekTo(position + 12 - packetSize)
		return true
	}
	_ = t.r.SeekTo(max(position-int64(back), 0))
	for range t.search {
		c := t.r.Byte()
		if t.r.EOF() {
			return false
		}
		if c == syncByte {
			_ = t.r.Skip(-1)
			if size := t.findSize(); size > 0 {
				t.size = size
			}
			return true
		}
	}
	t.in.Warn("max resync size reached, could not find sync byte")
	return false
}

// next returns the next packet. It is valid until the next operation of the reader. The caller must call finish after it.
func (t *packets) next() ([]byte, error) {
	// A packet on a tape has 4 bytes with the time before the usual contents.
	if t.size == tapeSize {
		_ = t.r.Skip(tapeSize - packetSize)
	}
	for {
		data := t.r.Next(packetSize)
		if len(data) < packetSize {
			if err := t.r.Err(); err != nil {
				return nil, err
			}
			return nil, io.EOF
		}
		if data[0] == syncByte {
			return data, nil
		}
		if !t.synchronize(t.size, data) {
			return nil, avformat.ErrAgain
		}
	}
}

// Exported implements [avcodec.Exporter].
func (t *packets) Exported() []avcodec.ExportedValue {
	return []avcodec.ExportedValue{{Name: "ts_id", Value: strconv.Itoa(t.code)}, {Name: "ts_packetsize", Value: strconv.Itoa(t.size)}}
}

// finish goes past the error correction code after a packet.
func (t *packets) finish() {
	if t.size > tapeSize {
		_ = t.r.Skip(int64(t.size - packetSize))
	}
}

// align returns the position of the first packet that starts at a position or after it.
//
// Parameters:
//   - position: the position.
func (t *packets) align(position int64) int64 {
	size := int64(t.size)
	start := t.position % size
	return (position+size-1-start)/size*size + start
}

// ReadTime implements [avformat.TimeReader].
func (t *packets) ReadTime(s *avformat.Stream, position, limit int64) (at, time int64) {
	next := t.align(position)
	t.in.Flush()
	if t.r.SeekTo(next) != nil {
		return position, avutil.NoTimestamp
	}
	var p avcodec.Packet
	defer p.Release()
	for next < limit {
		if t.in.ReadPacket(&p) != nil {
			break
		}
		if p.DTS != avutil.NoTimestamp && p.Position >= 0 {
			from := t.in.Streams[p.Stream]
			t.in.ReduceIndex(from)
			from.AddEntry(avformat.IndexEntry{Position: p.Position, Time: p.DTS, Key: true})
			if p.Stream == s.Index && p.Position >= position {
				return p.Position, p.DTS
			}
		}
		next = p.Position
		p.Release()
	}
	return position, avutil.NoTimestamp
}

// readClock returns the clock in the header of a packet, in units of 27 MHz. The result is false if the packet has no clock.
//
// Parameters:
//   - packet: a minimum of 12 bytes of the packet.
func readClock(packet []byte) (time int64, found bool) {
	if packet[3]&0x20 == 0 || packet[4] < 7 || packet[5]&0x10 == 0 {
		return 0, false
	}
	high := int64(binary.BigEndian.Uint32(packet[6:]))<<1 | int64(packet[10]>>7)
	return high*clockDivider + int64(packet[10]&1)<<8 + int64(packet[11]), true
}

// filter gets the packets with one number (PID).
type filter struct {
	pid     int
	object  int   // The number of the stream in MPEG-4 systems, or -1.
	counter int   // The counter in the last packet, or -1.
	clock   int64 // The last clock, or -1.
	discard bool

	// Only one of these fields is not nil. If both are nil, the filter only reads the clock.
	sections *sections
	stream   *elementary
}

// demuxer reads the streams in a transport stream.
type demuxer struct {
	packets
	guess         bool // Accept streams that no program contains.
	fixTeletext   bool
	scanAll       int
	skipChanges   bool
	skipClear     bool
	skipUnknown   bool
	mergeVersions bool
	largest       int // The largest size of a packet for the program.

	stop int             // 1 after a complete packet, or 2 to end the search in the header.
	out  *avcodec.Packet // The packet for the program. It is nil while the demuxer reads the header.
	last int64           // The position after the last operation. The program went to a different time if it changed.
	now  int             // The number (PID) of the present packet.

	programs []*program
	validity [pidCount]int8 // It tells how frequently the checksums of the sections were correct.
	filters  [pidCount]*filter
	guide    *avformat.Stream // The stream for the program guide, or nil.

	// identifiers contains the component tag of the streams, which starts at 1.
	identifiers map[*avformat.Stream]int
}

// open reads the tables at the start of a transport stream.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{
		fixTeletext:   options.Bool("fix_teletext_pts", true),
		skipUnknown:   options.Bool("skip_unknown_pmt", false),
		mergeVersions: options.Bool("merge_pmt_versions", false),
		skipChanges:   options.Bool("skip_changes", false),
		skipClear:     options.Bool("skip_clear", false),
		largest:       options.Int("max_packet_size", 204800, payloadSize, math.MaxInt32/2),
		scanAll:       options.Int("scan_all_pmts", -1, -1, 1),
		identifiers:   map[*avformat.Stream]int{},
	}
	start, limit := in.Reader.Tell(), in.ProbeSize()
	in.Reader.Keep(limit + probeSize + fecSize)
	d.packets = newPackets(in, options)
	d.addSections(pidSDT, d.readServices)
	d.addSections(pidPAT, d.readPrograms)
	d.addSections(pidEIT, d.readGuide)
	d.addSections(pidCable, d.readAlert)
	if err := d.read(limit / int64(d.size)); err != nil && err != io.EOF && err != avformat.ErrAgain {
		return nil, err
	}
	d.guess = true
	in.NoHeader = true
	return d, in.Reader.SeekTo(start)
}

// SetPhase implements [avformat.PhaseReader].
func (d *demuxer) SetPhase(phase avformat.Phase) {
	d.skipClear, d.skipChanges = phase != avformat.PhasePackets, phase == avformat.PhaseEnd
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	d.out = p
	err := d.read(0)
	if err == nil {
		return nil
	}
	p.Release()
	// Return the data that no other packet completes.
	for _, f := range d.filters {
		if f != nil && f.stream != nil && f.stream.state == inPayload && f.stream.used > 0 {
			f.stream.state = skipping
			return d.emit(f.stream)
		}
	}
	return err
}

// read reads packets until one of the streams has a complete packet.
//
// Parameters:
//   - most: the largest number of packets to read, or zero.
func (d *demuxer) read(most int64) error {
	if d.r.Tell() != d.last {
		d.reset()
	}
	d.stop = 0
	defer func() { d.last = d.r.Tell() }()
	for count := int64(1); ; count++ {
		if most != 0 && count >= most || d.stop > 1 {
			return avformat.ErrAgain
		}
		if d.stop > 0 {
			return nil
		}
		packet, err := d.next()
		if err != nil {
			return err
		}
		err = d.handle(packet, d.r.Tell())
		d.finish()
		if err != nil {
			return err
		}
	}
}

// reset discards the data of all streams after the program went to a different position.
func (d *demuxer) reset() {
	for _, f := range d.filters {
		if f == nil {
			continue
		}
		if f.stream != nil {
			f.stream.clear()
			f.stream.state = skipping
		} else if f.sections != nil {
			f.sections.version = -1
		}
		f.counter, f.clock = -1, -1
	}
}

// addFilter adds a filter for a number. The result is nil if the number already has a filter.
//
// Parameters:
//   - pid: the number.
func (d *demuxer) addFilter(pid int) *filter {
	if d.filters[pid] != nil {
		return nil
	}
	f := &filter{pid: pid, object: -1, counter: -1, clock: -1}
	d.filters[pid] = f
	return f
}

// discarded tells if only programs that the user does not want contain a number.
//
// Parameters:
//   - pid: the number.
func (d *demuxer) discarded(pid int) bool {
	if pid == pidPAT {
		return false
	}
	found := false
	for _, public := range d.in.Programs {
		p := d.program(public.Code)
		if p == nil || !p.has(pid) {
			continue
		}
		if public.Discard != avcodec.DiscardAll {
			return false
		}
		found = true
	}
	return found
}

// handle sends the contents of one packet to its filter.
//
// Parameters:
//   - packet: the packet.
//   - end: the position after the packet.
func (d *demuxer) handle(packet []byte, end int64) error {
	pid := int(binary.BigEndian.Uint16(packet[1:]) & 0x1FFF)
	start := packet[1]&0x40 != 0
	f := d.filters[pid]
	if f == nil {
		if !d.guess || !start {
			return nil
		}
		d.addStream(pid)
		f = d.filters[pid]
	}
	if start {
		f.discard = d.discarded(pid)
	}
	if f.discard {
		return nil
	}
	d.now = pid
	hasField, hasPayload := packet[3]&0x20 != 0, packet[3]&0x10 != 0
	if !hasField && !hasPayload {
		return nil
	}

	counter := int(packet[3] & 15)
	expected := f.counter
	if hasPayload {
		expected = (f.counter + 1) & 15
	}
	jump := hasField && packet[4] != 0 && packet[5]&0x80 != 0
	continuous := pid == pidNull || jump || f.counter < 0 || expected == counter
	f.counter = counter
	hasError := packet[1]&0x80 != 0 // A receiver marked the packet as incorrect.
	if (!continuous || hasError) && f.stream != nil {
		f.stream.corrupt = true
	}

	data := packet[4:]
	if hasField {
		if clock, found := readClock(packet); found {
			f.clock = clock
		}
		data = data[min(int(data[0])+1, len(data)):]
	}
	if len(data) == 0 || !hasPayload {
		return nil
	}
	d.position = end - packetSize

	switch {
	case f.sections != nil:
		d.handleSections(f, data, start, continuous)
	case f.stream != nil:
		return d.push(f.stream, data, start, end-int64(d.size))
	}
	return nil
}

// handleSections sends the contents of one packet to a filter for sections.
//
// Parameters:
//   - f: the filter.
//   - data: the contents.
//   - start: true if a section starts in the packet.
//   - continuous: true if no packet is missing before this one.
func (d *demuxer) handleSections(f *filter, data []byte, start, continuous bool) {
	if start {
		size := int(data[0])
		if data = data[1:]; size > len(data) {
			return
		}
		if size > 0 && continuous {
			f.sections.write(d, f, data[:size], false)
			if d.filters[f.pid] == nil {
				return
			}
		}
		data = data[size:]
	}
	if start && len(data) > 0 || !start && continuous {
		f.sections.write(d, f, data, start)
	}
	// All streams are known after each program has its table.
	if d.in.NoHeader && d.scanAll <= 0 && len(d.programs) > 0 {
		for _, p := range d.programs {
			if !p.hasTable {
				return
			}
		}
		d.in.NoHeader = false
	}
}

// rawDemuxer returns the packets of the transport stream without a change.
type rawDemuxer struct {
	packets
	exact bool  // Calculate the time of each packet.
	clock int64 // The time of the next packet, in units of 27 MHz.
	step  int64 // The duration of a packet.
}

// openRaw reads the clock at the start of a transport stream to find the bit rate.
//
// Parameters: refer to [avformat.DemuxerDescriptor].
func openRaw(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	start := in.Reader.Tell()
	in.Reader.Keep(in.ProbeSize())
	d := &rawDemuxer{packets: newPackets(in, options), exact: options.Bool("compute_pcr", false)}
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "mpegts"}, avutil.Rational{})
	s.SetTimeBase(60, 1, 27_000_000)

	// FFmpeg does not use the packets with which it finds the size of the packets. The results must be the same.
	in.Reader.Skip(int64(len(in.Reader.Peek(probeSize))))
	err := d.findClock()
	if errors.Is(err, io.EOF) { // The file is short.
		if err = in.Reader.SeekTo(start); err == nil {
			err = d.findClock()
		}
	}
	if err != nil {
		return nil, err
	}
	rate := packetSize * 8 * 27_000_000 / d.step
	in.SetBitRate(rate)
	s.BitRate, s.Start = rate, d.clock
	return d, in.Reader.SeekTo(start)
}

// findClock calculates the time of the first packet and the duration of a packet from the first two packets with a clock.
func (d *rawDemuxer) findClock() error {
	clockPID, first := -1, int64(-1)
	for count := int64(0); d.step <= 0; count++ {
		packet, err := d.next()
		if err != nil {
			return fmt.Errorf("the stream has no clock: %w", err)
		}
		pid := int(binary.BigEndian.Uint16(packet[1:]) & 0x1FFF)
		clock, found := readClock(packet)
		d.finish()
		if !found || clockPID != -1 && pid != clockPID {
			continue
		}
		clockPID = pid
		if first >= 0 {
			d.step = clock - first
		}
		first = clock
		d.clock = clock - d.step*count
	}
	return nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *rawDemuxer) ReadPacket(p *avcodec.Packet) error {
	packet, err := d.next()
	if err != nil {
		return err
	}
	p.Allocate(packetSize)
	copy(p.Data, packet)
	p.Position = d.r.Tell()
	d.finish()
	if !d.exact {
		return nil
	}
	if clock, found := readClock(p.Data); found {
		d.clock = clock
		d.findStep()
	}
	p.PTS, p.Duration = d.clock, d.step
	d.clock += d.step
	return nil
}

// findStep calculates the duration of a packet from the next packet with a clock.
func (d *rawDemuxer) findStep() {
	const most = 128 * 1024 / packetSize
	data := d.r.Peek(most * d.size)
	for i := 0; i*d.size+12 <= len(data); i++ {
		if clock, found := readClock(data[i*d.size:]); found {
			d.step = (clock - d.clock) / int64(i+1)
			return
		}
	}
}
