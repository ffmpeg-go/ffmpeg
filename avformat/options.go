// General options of the file formats
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/options_table.h in FFmpeg 9.1.

package avformat

import (
	"math"

	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// FormatFlags changes how the program reads or writes all formats. The option fflags sets it.
type FormatFlags int

// These are the values of [FormatFlags]. They can be combined.
const (
	FlagMakePTS        FormatFlags = 0x1  // Calculate the missing presentation times, also if this needs future packets.
	FlagIgnoreIndex    FormatFlags = 0x2  // Do not use the index of the file.
	FlagIgnoreDTS      FormatFlags = 0x8  // Ignore the decoding times if there are presentation times.
	FlagNoFill         FormatFlags = 0x10 // Do not calculate missing values.
	FlagNoParse        FormatFlags = 0x20 // Do not use parsers. This also needs FlagNoFill.
	FlagNoBuffer       FormatFlags = 0x40
	FlagDiscardCorrupt FormatFlags = 0x100
	FlagFlushPackets   FormatFlags = 0x200 // Write each packet to the file immediately.
	FlagBitExact       FormatFlags = 0x400 // Do not write data that depends on the version of the program or on the date.
	FlagSortDTS        FormatFlags = 0x10000
	FlagFastSeek       FormatFlags = 0x80000
	FlagAutoFilters    FormatFlags = 0x200000 // Add the bitstream filters that a format needs.
)

// formatFlagNames connects the flags with their names.
var formatFlagNames = map[string]FormatFlags{
	"genpts": FlagMakePTS, "ignidx": FlagIgnoreIndex, "igndts": FlagIgnoreDTS, "nofillin": FlagNoFill, "noparse": FlagNoParse,
	"nobuffer": FlagNoBuffer, "discardcorrupt": FlagDiscardCorrupt, "flush_packets": FlagFlushPackets,
	"bitexact": FlagBitExact, "sortdts": FlagSortDTS, "fastseek": FlagFastSeek, "autobsf": FlagAutoFilters,
}

// Compliance tells how strictly the program must follow the standards. A larger value is stricter.
type Compliance int

// These are the values of [Compliance].
const (
	ComplianceExperimental Compliance = -2
	ComplianceUnofficial   Compliance = -1
	ComplianceNormal       Compliance = 0
	ComplianceStrict       Compliance = 1
	ComplianceVeryStrict   Compliance = 2
)

// Detection tells which errors in a file the program must find.
type Detection int

// These are the values of [Detection]. They can be combined.
const (
	DetectChecksums  Detection = 1 << 0
	DetectBitstream  Detection = 1 << 1
	DetectBuffer     Detection = 1 << 2
	DetectExplode    Detection = 1 << 3 // Stop at the first error.
	DetectIgnore     Detection = 1 << 15
	DetectCareful    Detection = 1 << 16
	DetectCompliant  Detection = 1<<17 | DetectCareful
	DetectAggressive Detection = 1<<18 | DetectCompliant
)

// GeneralOptions contains the options that demuxers and muxers have in common.
type GeneralOptions struct {
	Flags     FormatFlags
	Strict    Compliance
	Detection Detection
	MaxDelay  int64 // In microseconds. It is negative if the user did not give it.
}

// read gets the common options.
//
// Parameters:
//   - o: the options that the user gave.
func (g *GeneralOptions) read(o *avutil.Options) {
	g.Flags = avutil.Flags(o, "fflags", FlagAutoFilters, formatFlagNames)
	g.Strict = avutil.Choice(o, "strict", ComplianceNormal, map[string]Compliance{
		"very": ComplianceVeryStrict, "strict": ComplianceStrict, "normal": ComplianceNormal,
		"unofficial": ComplianceUnofficial, "experimental": ComplianceExperimental,
	})
	g.Detection = avutil.Flags(o, "err_detect", DetectChecksums, map[string]Detection{
		"crccheck": DetectChecksums, "bitstream": DetectBitstream, "buffer": DetectBuffer, "explode": DetectExplode,
		"ignore_err": DetectIgnore, "careful": DetectCareful, "compliant": DetectCompliant, "aggressive": DetectAggressive,
	})
	g.MaxDelay = int64(o.Int("max_delay", -1, -1, math.MaxInt32))
}

// inputOptions contains the general options of the demuxers. The times are in microseconds.
type inputOptions struct {
	correctOverflow bool
	wallClock       bool
	seekAny         bool
	skipDuration    bool
	probeSize       int   // The number of bytes to read for the stream information.
	formatProbeSize int   // The number of bytes to read to find the format.
	analyze         int64 // The duration to read for the stream information. If it is zero, the format selects it.
	durationProbe   int64 // The number of bytes to read to find the duration.
	skipBytes       int64 // The number of bytes before the header.
	indexEntries    int   // The largest number of entries in an index.
	rateProbe       int   // The number of frames to read to find the frame rate, or -1.
	timeProbe       int   // The number of packets to read to find the first time.
	probePackets    int   // The number of packets to read to find a codec.
	maxStreams      int
}

// indexEntrySize is the size of an index entry in FFmpeg. The option indexmem gives the size of the index in bytes.
const indexEntrySize = 24

// read gets the general options of a demuxer.
//
// Parameters:
//   - o: the options that the user gave.
func (i *inputOptions) read(o *avutil.Options) {
	i.correctOverflow = o.Bool("correct_ts_overflow", true)
	i.wallClock = o.Bool("use_wallclock_as_timestamps", false)
	i.seekAny = o.Bool("seek2any", false)
	i.skipDuration = o.Bool("skip_estimate_duration_from_pts", false)
	i.probeSize = o.Int("probesize", 5_000_000, 32, math.MaxInt64)
	i.formatProbeSize = o.Int("formatprobesize", 1<<20, 0, math.MaxInt32-1)
	i.analyze = int64(o.Int("analyzeduration", 0, 0, math.MaxInt64))
	i.durationProbe = int64(o.Int("duration_probesize", 0, 0, math.MaxInt64))
	i.skipBytes = int64(o.Int("skip_initial_bytes", 0, 0, math.MaxInt64-1))
	i.indexEntries = o.Int("indexmem", 1<<20, 0, math.MaxInt32) / indexEntrySize
	i.rateProbe = o.Int("fpsprobesize", -1, -1, math.MaxInt32-1)
	i.timeProbe = o.Int("max_ts_probe", 50, 0, math.MaxInt32)
	i.probePackets = o.Int("max_probe_packets", 2500, 0, math.MaxInt32)
	i.maxStreams = o.Int("max_streams", 1000, 0, math.MaxInt32)
}

// AvoidMode tells how to prevent negative times in a file.
type AvoidMode int

// These are the values of [AvoidMode].
const (
	AvoidAuto     AvoidMode = iota - 1 // Add a value to the times if the format cannot have negative times.
	AvoidNothing                       // Do not change the times.
	AvoidNegative                      // Add a value to the times if the first time is negative.
	AvoidNonZero                       // Add a value so that the first time is zero.
)

// OutputOptions contains the general options of the muxers.
type OutputOptions struct {
	Avoid         AvoidMode
	AvoidByPTS    bool  // The first presentation time selects the value to add, not the first decoding time.
	TimeOffset    int64 // The value to add to all times, in microseconds.
	HeaderPadding int   // The number of empty bytes after the metadata. It is negative if the user did not give it.
	PacketSize    int   // The size of the packets for formats that need it, or zero.
	RealStart     int64 // The date of the time zero in microseconds since 1970, or avutil.NoTimestamp.

	longestWait   int64 // The largest difference of the times of the packets that wait, in microseconds.
	audioPreload  int64 // The time by which the audio comes earlier in the file, in microseconds.
	chunkDuration int64 // The duration of the parts of one stream that stay together, in microseconds.
	chunkSize     int   // The size of these parts.
	flushPackets  int   // Refer to FlagFlushPackets. A negative value selects the usual operation.
}

// read gets the general options of a muxer.
//
// Parameters:
//   - o: the options that the user gave.
func (g *OutputOptions) read(o *avutil.Options) {
	g.Avoid = avutil.Choice(o, "avoid_negative_ts", AvoidAuto, map[string]AvoidMode{
		"auto": AvoidAuto, "disabled": AvoidNothing, "make_non_negative": AvoidNegative, "make_zero": AvoidNonZero,
	})
	g.TimeOffset = o.Duration("output_ts_offset", 0)
	g.HeaderPadding = o.Int("metadata_header_padding", -1, -1, math.MaxInt32)
	g.PacketSize = o.Int("packetsize", 0, 0, math.MaxInt32)
	g.RealStart = int64(o.Int("start_time_realtime", avutil.NoTimestamp, math.MinInt64, math.MaxInt64))
	g.longestWait = int64(o.Int("max_interleave_delta", 10_000_000, 0, math.MaxInt64))
	g.audioPreload = int64(o.Int("audio_preload", 0, 0, math.MaxInt32-1))
	g.chunkDuration = int64(o.Int("chunk_duration", 0, 0, math.MaxInt32-1))
	g.chunkSize = o.Int("chunk_size", 0, 0, math.MaxInt32-1)
	g.flushPackets = o.Int("flush_packets", -1, -1, 1)
}

// InputOptionNames and OutputOptionNames list the general options that all demuxers and all muxers have.
var (
	InputOptionNames = optionNames(func(o *avutil.Options) {
		new(GeneralOptions).read(o)
		new(inputOptions).read(o)
	})
	OutputOptionNames = optionNames(func(o *avutil.Options) {
		new(GeneralOptions).read(o)
		new(OutputOptions).read(o)
	})
)

// optionNames returns the names of the options that a function reads.
//
// Parameters:
//   - read: the function.
func optionNames(read func(o *avutil.Options)) []string {
	o := avutil.NewOptions(nil)
	read(o)
	return o.Names()
}
