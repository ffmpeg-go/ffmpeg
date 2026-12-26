// The filter hdcd, which decodes the format HDCD
//
// Copyright (C) 2010, Chris Moeller,
// All rights reserved.
// Optimizations by Gumboot
// Additional work by Burt P.
// Original code reverse engineered from HDCD decoder library by Christopher Key,
// which was likely reverse engineered from Windows Media Player.
//
// Redistribution and use in source and binary forms, with or without modification,
// are permitted provided that the following conditions are met:
//   1. Redistributions of source code must retain the above copyright
//      notice, this list of conditions and the following disclaimer.
//   2. Redistributions in binary form must reproduce the above copyright
//      notice, this list of conditions and the following disclaimer in the
//      documentation and/or other materials provided with the distribution.
//   3. The names of its contributors may not be used to endorse or promote
//      products derived from this software without specific prior written
//      permission.
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// "AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED.  IN NO EVENT SHALL THE COPYRIGHT OWNER OR
// CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL,
// EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO,
// PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR
// PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF
// LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING
// NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS
// SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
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

// Ported to Go from libavfilter/af_hdcd.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "hdcd", Description: "Apply High Definition Compatible Digital (HDCD) decoding.",
		Options: []string{"disable_autoconvert", "process_stereo", "cdt_ms", "force_pe", "analyze_mode", "bits_per_sample"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, New: newHighDefinition,
	})
}

const (
	expansionStart = 0x5981        // The lowest sample with 16 bits that the expansion of the peaks changes.
	fullLevel      = 0x8000        // The largest level with 16 bits.
	gainStep       = 1 << 7        // The number of units of the gain for the smallest step in a packet, which is 0.5 dB.
	largestGain    = 15 * gainStep // The largest decrease of the volume.
)

// analysisMode selects the information that the filter hdcd shows with the volume of a tone.
type analysisMode int

// These are the modes. The values are the numbers of the option.
const (
	analyzeNothing  analysisMode = iota
	analyzeGain                  // The gain.
	analyzePeaks                 // The samples that become louder.
	analyzeTimer                 // The samples for which a code is in effect.
	analyzeMismatch              // The samples for which the two channels have different gains.
)

// analysisNames has the names of the modes.
var analysisNames = map[string]int{
	"off": int(analyzeNothing), "lle": int(analyzeGain), "pe": int(analyzePeaks), "cdt": int(analyzeTimer), "tgm": int(analyzeMismatch),
}

// expansion has the result for each sample from expansionStart.
var expansion = func() (table [fullLevel - expansionStart + 1]int32) {
	level := uint32(0x2cc08300)
	for i, part := range expansionSteps {
		end := len(table)
		if i+1 < len(expansionSteps) {
			end = expansionSteps[i+1].start
		}
		for j := part.start; j < end; j++ {
			table[j] = int32(level)
			level += uint32(part.step) << 8
		}
	}
	return table
}()

// highDefinition is the filter hdcd. The lowest bits of the samples can contain packets. A packet changes the gain, and
// makes the peaks louder.
type highDefinition struct {
	context      *avfilter.Context
	together     bool // The two channels use the same gain.
	timeout      int  // The number of milliseconds for which a packet is in effect.
	forceExpand  bool
	mode         analysisMode
	bits         int
	target       int // The gain from the last packets.
	channels     []*packetChannel
	found        bool
	packetTypes  int // The bit 0 shows packets with 8 bits, and the bit 1 shows packets with 16 bits.
	expansionUse expansionUse
}

// expansionUse tells how many packets make the peaks louder.
type expansionUse int

// These are the values.
const (
	expandNever expansionUse = iota
	expandSometimes
	expandAlways
)

// String returns the text for the message.
func (u expansionUse) String() string {
	return [...]string{"never enabled", "enabled intermittently", "enabled permanently"}[u]
}

// newHighDefinition makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newHighDefinition(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	if o.Bool("disable_autoconvert", true) {
		c.Graph.NoConversion = true
	}
	return &highDefinition{
		context: c, together: o.Bool("process_stereo", true), timeout: o.Int("cdt_ms", 2000, 100, 60000), forceExpand: o.Bool("force_pe", false),
		mode: analysisMode(o.NamedInt("analyze_mode", 0, 0, int(analyzeMismatch), analysisNames)), bits: o.Int("bits_per_sample", 16, 16, 24),
	}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (h *highDefinition) Negotiate() error {
	h.context.Inputs[0].To.SampleFormats = avfilter.NewList(avutil.SampleS16, avutil.SampleS16Planar, avutil.SampleS32, avutil.SampleS32Planar)
	h.context.SetCommon(avfilter.Formats{
		SampleFormats: avfilter.NewList(avutil.SampleS32), Layouts: avfilter.NewList(avutil.DefaultLayout(1), avutil.DefaultLayout(2)),
		Rates: avfilter.NewList(44100, 48000, 88200, 96000, 176400, 192000),
	})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (h *highDefinition) ConfigureInput(in *avfilter.Link) error {
	c := h.context
	if in.SampleFormat.Size() == 2 && h.bits != 16 {
		c.Log("bits_per_sample %d does not fit into sample format %s, falling back to 16", h.bits, in.SampleFormat)
		h.bits = 16
	}
	if h.bits != 16 {
		c.Log("20 and 24-bit HDCD decoding is experimental")
	}
	if in.SampleRate != 44100 {
		c.Log("HDCD decoding for sample rates other than 44100 is experimental")
	}
	if in.Layout.Channels != 2 && h.together {
		c.Log("process_stereo disabled (channels = %d)", in.Layout.Channels)
		h.together = false
	}
	h.channels = make([]*packetChannel, in.Layout.Channels)
	for i := range h.channels {
		h.channels[i] = &packetChannel{skip: 32, rate: in.SampleRate, timeout: h.timeout * in.SampleRate / 1000}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (h *highDefinition) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	out := h.context.Outputs[0].NewAudioFrame(frame.Samples)
	out.CopyProperties(frame)
	samples, channels := avutil.View[int32](out.Data[0]), len(h.channels)
	for plane, data := range frame.Data {
		_, step := frame.SampleFormat.Planes(channels)
		stride := channels / step // The distance in the output between two samples of the plane.
		if frame.SampleFormat.Size() == 2 {
			for i, x := range avutil.View[int16](data)[:frame.Samples*step] {
				samples[plane+i*stride] = int32(x)
			}
			continue
		}
		for i, x := range avutil.View[int32](data)[:frame.Samples*step] {
			samples[plane+i*stride] = x >> (32 - h.bits)
		}
	}
	samples = samples[:frame.Samples*channels]
	if h.together {
		h.decode(h.channels, samples)
	} else {
		for i := range h.channels {
			h.decode(h.channels[i:i+1], samples[i:])
		}
	}
	h.update()
	return h.context.Outputs[0].Push(out)
}

// decode changes samples of one or more channels.
//
// Parameters:
//   - group: the channels. They use the same gain.
//   - samples: the samples of all channels, from the first sample of the group.
func (h *highDefinition) decode(group []*packetChannel, samples []int32) {
	stride := len(h.channels)
	count := (len(samples) + stride - 1) / stride
	if h.mode != analyzeNothing {
		for i, c := range group {
			c.replace(samples[i:], stride)
		}
	}
	mismatch := h.control(group)
	// change writes the first samples to the output.
	change := func(n int) {
		if n == 0 {
			return
		}
		for i, c := range group {
			part := samples[i : i+(n-1)*stride+1]
			if h.mode != analyzeNothing {
				c.analyze(part, stride, h.target, h.mode, mismatch)
			} else {
				c.change(part, stride, h.target, h.bits)
			}
		}
		samples, count = samples[min(n*stride, len(samples)):], count-n
	}
	// The last sample of a packet is the first sample with the new gain.
	for lead := 0; count > lead; lead = 1 {
		change(lead + scan(group, samples[lead*stride:], count-lead) - 1)
		mismatch = h.control(group)
	}
	change(count)
}

// control gets the parameters from the last packets. It returns true if the channels have different gains.
//
// Parameters:
//   - group: the channels.
func (h *highDefinition) control(group []*packetChannel) bool {
	for _, c := range group {
		c.expand = h.forceExpand || c.code&16 != 0
	}
	target := int(group[0].code&15) * gainStep
	for _, c := range group[1:] {
		if int(c.code&15)*gainStep != target {
			return true
		}
	}
	h.target = target
	return false
}

// update examines the packets for the message at the end.
func (h *highDefinition) update() {
	active := 0
	for _, c := range h.channels {
		if c.short > 0 {
			h.packetTypes |= 1
		}
		if c.long > 0 {
			h.packetTypes |= 2
		}
		if c.expansions > 0 && h.expansionUse != expandSometimes {
			h.expansionUse = expandSometimes
			if c.expansions == c.short+c.long {
				h.expansionUse = expandAlways
			}
		}
		if c.remaining > 0 {
			active++
		}
	}
	h.found = h.found || active == len(h.channels)
}

// Close implements [avfilter.Closer]. It shows the result.
func (h *highDefinition) Close() {
	if !h.found {
		h.context.Log("HDCD detected: no")
		return
	}
	most, errors, transients, advice := 0, 0, "not detected", ""
	for _, c := range h.channels {
		most = max(most, c.most)
		errors += c.errors
		if c.transients > 0 {
			transients = "detected"
		}
	}
	if errors > 0 {
		advice = " (try -v verbose)"
	}
	h.context.Log("HDCD detected: yes, peak_extend: %s, max_gain_adj: %0.1f dB, transient_filter: %s, detectable errors: %d%s",
		h.expansionUse, float64(-most)/2, transients, errors, advice)
}

// packetChannel finds the packets in a channel.
type packetChannel struct {
	window             uint64 // The lowest bits of the last samples.
	skip               int    // The number of samples until the next possible end of a packet or of its start.
	inPacket           bool   // The start of a packet was found.
	code               uint8  // The gain in steps of 0.5 dB, and bits for the expansion (16) and for a filter (32).
	expand             bool   // The peaks become louder.
	remaining, timeout int    // The number of samples until the packet is not in effect.
	gain               int    // The present decrease of the volume in units of 1/256 dB.

	short, long, errors    int // The number of packets with 8 bits and with 16 bits, and the number of incorrect packets.
	expansions, transients int // The number of packets with these bits.
	most                   int // The largest gain in a packet.
	rate, toneIndex        int // These are for the tone.
}

// scan finds the next packet. It returns the number of samples to its end.
//
// Parameters:
//   - group: the channels.
//   - samples: the samples of the channels. For one channel, there is no distance between its samples, although the caller can
//     have two channels. FFmpeg does the same.
//   - count: the largest result.
func scan(group []*packetChannel, samples []int32, count int) int {
	for _, c := range group {
		if c.remaining == 0 {
			continue
		}
		if c.remaining <= count {
			c.code, count = 0, c.remaining
		}
		c.remaining -= count
	}
	position := 0
	for found := false; position < count && !found; {
		n := count - position
		for _, c := range group {
			n = min(n, c.skip)
		}
		for i, c := range group {
			for j := range n {
				c.window = c.window<<1 | uint64(samples[(position+j)*len(group)+i]&1)
			}
			c.skip -= n
			if c.skip == 0 && c.examine() {
				found, c.remaining = true, c.timeout
			}
		}
		position += n
	}
	return position
}

// examine finds a packet at the end of the window. It returns true if there is a correct one.
func (c *packetChannel) examine() bool {
	bits := uint32(c.window ^ c.window>>5 ^ c.window>>23)
	found := false
	if c.inPacket {
		c.inPacket = false
		switch {
		case bits&0x0fa00500 == 0x0fa00500:
			if found = bits&0xc8 == 0; found {
				c.code = uint8(bits + bits&7)
				c.short++
			} else {
				c.errors++
			}
		case bits&0xa0060000 == 0xa0060000:
			if found = (bits^(^bits>>8&255))&0xffff00ff == 0xa0060000; found {
				c.code = uint8(bits >> 8)
				c.long++
			} else {
				c.errors++
			}
		}
	}
	if found {
		c.expansions += int(c.code >> 4 & 1)
		c.transients += int(c.code >> 5 & 1)
		c.most = max(c.most, int(c.code&15))
	}
	switch bits {
	case 0x7e0fa005, 0x7e0fa006:
		c.skip, c.inPacket = int(bits&3)*8, true
	case 0:
		c.skip = 31
	default:
		c.skip = int(codeDistances[bits&255])
	}
	return found
}

// ramp moves the gain to its target and applies it. The gain decreases slowly and increases quickly.
//
// Parameters:
//   - samples, stride: the samples, and the distance between two samples of the channel.
//   - target: the target.
//   - apply: applies a gain to a sample.
func (c *packetChannel) ramp(samples []int32, stride, target int, apply func(x int32, gain int) int32) {
	i, step := 0, 1
	if c.gain > target {
		step = -8
	}
	for n := (target - c.gain) / step; i < len(samples) && n > 0; i, n = i+stride, n-1 {
		c.gain += step
		samples[i] = apply(samples[i], c.gain)
	}
	if step < 0 && c.gain-8 < target {
		c.gain = target
	}
	if c.gain == 0 {
		return
	}
	for ; i < len(samples); i += stride {
		samples[i] = apply(samples[i], c.gain)
	}
}

// change writes samples with 32 bits.
//
// Parameters:
//   - samples, stride, target: refer to [packetChannel.ramp].
//   - bits: the number of bits of the input.
func (c *packetChannel) change(samples []int32, stride, target, bits int) {
	shift := 31 - bits
	if c.expand {
		start := int32(1<<(bits-1) - fullLevel + expansionStart)
		for i := 0; i < len(samples); i += stride {
			x := samples[i]
			if y := max(x, -x) - start; y < 0 {
				samples[i] = x << shift
			} else if x >= 0 {
				samples[i] = expansion[y]
			} else {
				samples[i] = -expansion[y]
			}
		}
	} else {
		for i := 0; i < len(samples); i += stride {
			samples[i] <<= shift
		}
	}
	c.ramp(samples, stride, target, func(x int32, gain int) int32 { return int32(int64(x) * int64(attenuations[gain]) >> 23) })
}

// replace writes a tone to the samples. The lowest bit stays the same. The next bit shows a peak.
//
// Parameters:
//   - samples, stride: refer to [packetChannel.ramp].
func (c *packetChannel) replace(samples []int32, stride int) {
	const frequency = 300
	for i := 0; i < len(samples); i += stride {
		x := samples[i]
		low := x & 1
		if max(x, -x) >= expansionStart {
			low |= 2
		}
		phase := float64(float64(6.28318530718*float64(c.toneIndex))*frequency) / float64(c.rate)
		samples[i] = int32(int16(float64(float64(libm.Sin(phase)*0.1)*math.MaxInt16)))&^3 | low
		if c.toneIndex++; c.toneIndex > c.rate/frequency {
			c.toneIndex = 0
		}
	}
}

// analyze writes the tone with a volume that shows information.
//
// Parameters:
//   - samples, stride, target: refer to [packetChannel.ramp].
//   - mode: selects the information.
//   - mismatch: the two channels have different gains.
func (c *packetChannel) analyze(samples []int32, stride, target int, mode analysisMode, mismatch bool) {
	louder := func(x int32, level int) int32 {
		const one = 1024
		return int32(int64(x) * int64(one+level*18*one/largestGain) / one)
	}
	show := mode == analyzeMismatch && mismatch || mode == analyzeTimer && c.remaining > 0
	peaks := mode == analyzePeaks && c.expand
	for i := 0; i < len(samples); i += stride {
		peak := samples[i]&2 != 0
		samples[i] <<= 15
		if show || peaks && peak {
			samples[i] = louder(samples[i], largestGain)
		}
	}
	c.ramp(samples, stride, target, func(x int32, gain int) int32 {
		if mode != analyzeGain {
			return x
		}
		return louder(x, gain)
	})
}
