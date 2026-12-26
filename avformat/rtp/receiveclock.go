// RTP times and reports of a receiver
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/rtpdec.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// clock converts the times of RTP packets to the times of the stream.
//
// The times of a stream start at a random number. The reports of the sender tell the date for a time. Thus the program can put the
// packets of different streams at the correct time relative to each other.
type clock struct {
	// Offset is the time to add to all times. It is the start position after a seek.
	Offset int64

	report     Report
	reported   bool   // The sender sent a report.
	pending    bool   // The next media packet gets the report as side data.
	hasFirst   bool   // The next two fields have values. They can come from the first report of a different stream.
	firstDate  uint64 // The date in the first report.
	fromBase   int64  // The time from the first packet to the first report.
	base       uint32 // The time of the first packet.
	hasBase    bool
	last       uint32 // The time of the last packet.
	unwrapped  int64  // The time of the last packet. It does not become zero when the 32 bits overflow.
	hasLast    bool
	reportedAt time.Time
}

// Report is a report from the sender. It has the form of the side data [avcodec.SideRTCPSenderReport].
type Report struct {
	Source  uint32
	_       uint32
	Date    uint64 // The date in seconds since 1900, with 32 bits after the binary point.
	Time    uint32 // The time in the RTP packets for this date.
	Packets uint32 // The number of packets.
	Bytes   uint32 // The number of bytes in the payloads.
	_       uint32
}

// restart forgets the last times.
func (c *clock) restart() { *c = clock{Offset: c.Offset} }

// SetStart sets the time of the first packet after a new start of the stream.
//
// Parameters:
//   - base: the time in the RTP packets.
func (c *clock) SetStart(base uint32) { c.base, c.hasBase = base, true }

// readSenderReport reads a report of the sender.
//
// Parameters:
//   - b: the report. It must have a minimum of 28 bytes.
func (c *clock) readSenderReport(b []byte) {
	order := binary.BigEndian
	c.report = Report{
		Source: order.Uint32(b[4:]), Date: order.Uint64(b[8:]), Time: order.Uint32(b[16:]),
		Packets: order.Uint32(b[20:]), Bytes: order.Uint32(b[24:]),
	}
	c.reported, c.pending, c.reportedAt = true, true, time.Now()
	if !c.hasFirst {
		c.hasFirst, c.firstDate = true, c.report.Date
		if !c.hasBase {
			c.base, c.hasBase = c.report.Time, true
		}
		c.fromBase = int64(int32(c.report.Time - c.base))
	}
}

// Follow makes the times of this receiver relative to the first report of a different receiver, if it has no report yet. Then the streams of
// one session start at the same date.
//
// Parameters:
//   - other: the receiver of a different stream of the same session.
func (r *Receiver) Follow(other *Receiver) {
	if r.hasFirst || !other.hasFirst || r.Stream == nil || other.Stream == nil {
		return
	}
	r.hasFirst, r.firstDate = true, other.firstDate
	r.fromBase = avutil.RescaleTime(other.fromBase, other.Stream.TimeBase, r.Stream.TimeBase)
}

// StartDate returns the date of the time zero in microseconds since 1970. The second result is false if it is not known.
func (r *Receiver) StartDate() (int64, bool) {
	if !r.hasFirst {
		return 0, false
	}
	date := dateToMicroseconds(r.firstDate) - from1900*1_000_000
	if r.Stream != nil {
		date -= avutil.RescaleTime(r.fromBase, r.Stream.TimeBase, avutil.Microseconds)
	}
	return date, true
}

// Source returns the number that identifies the sender. It is zero before the first packet.
func (r *Receiver) Source() uint32 { return r.source }

// attachReport adds the last report to a media packet.
//
// Parameters:
//   - p: the packet.
func (c *clock) attachReport(p *avcodec.Packet) {
	if c.pending && len(p.Data) > 0 {
		p.SideData.Set(avcodec.SideRTCPSenderReport, avcodec.PackSideData(c.report))
		c.pending = false
	}
}

// convert returns the time of a media packet in the units of its stream, and adds the date of the packet to its side data.
//
// Parameters:
//   - p: the packet.
//   - moment: the time in the RTP packet.
//   - base: the unit of the time.
//   - several: true if the input has more than one stream.
func (c *clock) convert(p *avcodec.Packet, moment uint32, base avutil.Rational, several bool) int64 {
	if c.reported {
		sinceReport := int64(int32(moment - c.report.Time)) // The signed difference is also correct after an overflow.
		const estimated = 24
		date := dateToMicroseconds(c.report.Date) - from1900*1_000_000
		p.SideData.Set(avcodec.SideProducerTime, avcodec.PackSideData(avcodec.ProducerTime{
			Wallclock: date + avutil.RescaleTime(sinceReport, base, avutil.Microseconds), Flags: estimated,
		}))
		if several {
			between := avutil.Rescale(int64(c.report.Date-c.firstDate), int64(base.Den), int64(base.Num)<<32, avutil.RoundNearest)
			return c.Offset + c.fromBase + between + sinceReport
		}
	}
	if !c.hasBase {
		c.base, c.hasBase = moment, true
	}
	if !c.hasLast {
		c.unwrapped, c.hasLast = int64(moment), true
	} else {
		c.unwrapped += int64(int32(moment - c.last))
	}
	c.last = moment
	return c.unwrapped + c.Offset - int64(c.base)
}

// dateToMicroseconds converts the date in a report to microseconds since 1900.
//
// Parameters:
//   - date: the date. Refer to [Report].
func dateToMicroseconds(date uint64) int64 {
	return int64(date>>32)*1_000_000 + int64(date&math.MaxUint32*1_000_000>>32)
}

// reception measures the quality of the connection for the reports to the sender. Refer to RFC 3550, appendix A.
type reception struct {
	source uint32 // The number of the sender.

	highest   uint16 // The highest number of a packet.
	overflows uint32 // The number of overflows of the packet numbers, multiplied by 65536.
	first     uint32 // The number before the first packet.
	restarted uint32 // The number of the next packet if the sender started again.
	unsure    int    // The number of consecutive packets that must arrive before the program is sure about the numbers.

	received, expectedBefore, receivedBefore uint32

	transit uint32 // The difference between the times of the arrival and of the packet.
	jitter  uint32 // The mean change of the difference, multiplied by 16.

	bytes, reportedBytes          uint64
	pictureAskedAt, repeatAskedAt time.Time
	name                          string // The name of this receiver in its reports.
}

// packetNumbers is the number of different packet numbers.
const packetNumbers = 1 << 16

// reset starts a new measurement.
//
// Parameters:
//   - number: the number of the first packet.
func (s *reception) reset(number uint16) {
	const letters = "abcdefghijklmnopqrstuvwxyz234567"
	name := make([]byte, 16)
	for i := range name {
		name[i] = letters[rand.IntN(len(letters))]
	}
	*s = reception{highest: number, unsure: 1, name: string(name)}
}

// restart starts to count from a packet again.
//
// Parameters:
//   - number: the number of the packet.
func (s *reception) restart(number uint16) {
	s.highest, s.overflows, s.first, s.restarted = number, 0, uint32(number)-1, packetNumbers+1
	s.received, s.expectedBefore, s.receivedBefore, s.jitter, s.transit = 0, 0, 0, 0, 0
}

// accept examines the number of a packet. The result is false if the program must ignore the packet.
//
// Parameters:
//   - number: the number.
func (s *reception) accept(number uint16) bool {
	const mostMissing, mostLate = 3000, 100
	distance := int(number - s.highest)
	switch {
	case s.unsure > 0:
		if number != s.highest+1 {
			s.unsure, s.highest = 1, number
			break
		}
		s.unsure = 0
		s.restart(number)
	case distance < mostMissing:
		if number < s.highest {
			s.overflows += packetNumbers
		}
		s.highest = number
	case distance <= packetNumbers-mostLate:
		// The number is far away. If the next packet continues from here, the sender started again.
		if uint32(number) != s.restarted {
			s.restarted = uint32(number + 1)
			return false
		}
		s.restart(number)
	}
	s.received++
	return true
}

// measure measures how much the time on the network changes.
//
// Parameters:
//   - moment: the time in a packet that arrived now.
//   - base: the unit of the time.
func (s *reception) measure(moment uint32, base avutil.Rational) {
	transit := uint32(avutil.RescaleTime(time.Now().UnixMicro(), avutil.Microseconds, base)) - moment
	before := s.transit
	s.transit = transit
	if before != 0 {
		change := int32(transit - before)
		s.jitter += uint32(max(change, -change)) - (s.jitter+8)>>4
	}
}

// These are the types of RTCP packets that tell the sender about problems. Refer to RFC 4585.
const (
	transportFeedback = 205 // Packets are missing.
	pictureFeedback   = 206 // The decoder needs a key frame.
)

// IsReport tells if a packet belongs to RTCP and not to RTP.
//
// Parameters:
//   - packet: the packet. It must have a minimum of 2 bytes.
func IsReport(packet []byte) bool { return packet[1] >= 192 && packet[1] <= 223 }

// readReports reads the reports in a packet.
//
// Parameters:
//   - b: the packet.
func (r *Receiver) readReports(b []byte) {
	const senderReportSize = 28
	for len(b) >= 4 {
		size := min(len(b), 4+4*int(binary.BigEndian.Uint16(b[2:])))
		switch b[1] {
		case senderReport:
			if size < senderReportSize {
				r.warn("RTP: a report of the sender is too short")
				return
			}
			r.readSenderReport(b)
		case sourceEnd:
			r.ended = true
			return
		}
		b = b[size:]
	}
}

// Report counts the received bytes, and returns a report for the sender if it is time to send one. If not, the result is nil.
//
// Parameters:
//   - size: the number of bytes that arrived since the last call.
func (r *Receiver) Report(size int) []byte {
	// The reports can use 0.5 % of the data rate, divided by 50. This is the same as in FFmpeg.
	const least, share = 28, 1000 / 5 * 50
	if r.bytes += uint64(size); (r.bytes-r.reportedBytes)/share < least {
		return nil
	}
	r.reportedBytes = r.bytes

	order := binary.BigEndian
	highest := r.overflows + uint32(r.highest)
	expected := highest - r.first
	lost := min(max(int32(expected-r.received), -1<<23), 1<<23-1)
	expectedNow, receivedNow := expected-r.expectedBefore, r.received-r.receivedBefore
	r.expectedBefore, r.receivedBefore = expected, r.received
	fraction := uint32(0)
	if lostNow := int32(expectedNow - receivedNow); expectedNow > 0 && lostNow > 0 {
		fraction = min(uint32(lostNow)<<8/expectedNow, math.MaxUint8)
	}
	b := order.AppendUint32([]byte{version | 1, receiverReport, 0, 7}, r.source+1)
	b = order.AppendUint32(b, r.source)
	b = order.AppendUint32(b, fraction<<24|uint32(lost)&0xFFFFFF)
	b = order.AppendUint32(b, highest)
	b = order.AppendUint32(b, r.jitter>>4)
	reportDate, delay := uint32(0), uint32(0)
	if r.reported {
		reportDate = uint32(r.report.Date >> 16)
		delay = uint32(time.Since(r.reportedAt).Seconds() * 65536)
	}
	b = order.AppendUint32(b, reportDate)
	b = order.AppendUint32(b, delay)
	return appendName(b, r.source+1, r.name)
}

// Feedback returns a message for the sender if packets are missing, or if the decoder needs a key frame. If not, the result is nil.
func (r *Receiver) Feedback() []byte {
	// FFmpeg waits 200 ms, and asks only for the first 17 numbers. This is not sufficient if a fast stream loses more than a few packets.
	const pictureInterval, repeatInterval = 200 * time.Millisecond, 50 * time.Millisecond
	user, ok := r.unpacker.(keyFrameUser)
	needsKey := ok && user.needsKeyFrame() && time.Since(r.pictureAskedAt) >= pictureInterval
	isMissing := len(r.queue) > 0 && time.Since(r.repeatAskedAt) >= repeatInterval
	order := binary.BigEndian
	var b []byte
	if needsKey {
		r.pictureAskedAt = time.Now()
		b = order.AppendUint32(append(b, version|1, pictureFeedback, 0, 2), r.source+1)
		b = order.AppendUint32(b, r.source)
	}
	if isMissing {
		r.repeatAskedAt = time.Now()
		b = r.appendMissing(b)
	}
	return b
}

// appendMissing adds a message with the numbers of the missing packets before the last packet in the queue. Refer to RFC 4585, section 6.2.1.
//
// Parameters:
//   - b: the message.
func (r *Receiver) appendMissing(b []byte) []byte {
	const mostFields, header, bits = 64, 2, 16
	order := binary.BigEndian
	start := len(b)
	b = order.AppendUint32(append(b, version|1, transportFeedback, 0, 0), r.source+1)
	b = order.AppendUint32(b, r.source)
	fields := 0
	// Each field has the first missing number, and one bit for each of the 16 numbers after it.
	first, mask := uint16(0), uint16(0)
	isOpen := false
	finish := func() {
		if isOpen {
			b = order.AppendUint16(order.AppendUint16(b, first), mask)
			fields++
		}
	}
	next := r.last + 1
	for _, w := range r.queue {
		for ; next != w.number && fields < mostFields; next++ {
			if distance := next - first; isOpen && distance <= bits {
				mask |= 1 << (distance - 1)
				continue
			}
			finish()
			first, mask, isOpen = next, 0, true
		}
		next = w.number + 1
	}
	finish()
	order.PutUint16(b[start+2:], uint16(header+fields))
	return b
}

// Greeting returns an RTP packet and an RTCP packet without contents. A receiver sends them first, thus a router on the way knows that it must
// send the packets of the server to this computer.
func Greeting() (data, report []byte) {
	data = make([]byte, headerSize)
	data[0] = version
	return data, []byte{version, receiverReport, 0, 1, 0, 0, 0, 0}
}
