// Search for the properties of the streams in their first packets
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

// Ported to Go from libavformat/demux.c in FFmpeg 9.1.

package avformat

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/rawvideo"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// decoderState tells if the search for the stream information can use a decoder.
type decoderState int

const (
	decoderUntried decoderState = iota
	decoderFound
	decoderMissing
)

// standardRates is the number of usual frame rates.
const standardRates = 30*12 + 30 + 3 + 6

// standardUnit is the divisor of the result of standardRate.
const standardUnit = 12 * 1001

// standardRate returns a usual frame rate, multiplied by standardUnit.
//
// Parameters:
//   - i: the number of the frame rate.
func standardRate(i int) int {
	switch {
	case i < 30*12:
		return (i + 1) * 1001
	case i < 30*12+30:
		return (i - 30*12 + 31) * standardUnit
	case i < 30*12+30+3:
		return [...]int{80, 120, 240}[i-30*12-30] * standardUnit
	}
	return [...]int{24, 30, 60, 12, 15, 48}[i-30*12-30-3] * 1000 * 12
}

// rateError collects the differences between the times of the frames and the times for each usual frame rate.
type rateError struct {
	sum, squares [standardRates]float64
}

// tooLarge marks a frame rate that does not agree with the times.
const tooLarge = 2e10

// streamInfo is the information about a stream that exists only during the search.
type streamInfo struct {
	state      decoderState
	missing    avcodec.ID // The codec that has no decoder.
	decoder    avcodec.Decoder
	bitRate    int64 // The last bit rate of the decoder.
	delayExact bool  // The number of frames that the decoder keeps comes from the header of the stream.

	// These fields find the frame rate from the decoding times.
	last        int64
	gcd         int64
	count       int64
	sum         int64
	errors      *[2]rateError // The second element is for times that are half a frame late.
	delayedSeen bool          // A frame has different decoding and presentation times.

	// These fields calculate the mean frame rate.
	length int64 // The sum of the durations.
	fields int64

	// These fields find gaps in the decoding times.
	firstDTS, lastDTS     int64
	firstIndex, lastIndex int

	lastDuration int64 // The last value for the duration of the stream.
}

// closeDecoder closes the decoder, because the parameters of the stream changed. The receiver can be nil.
func (i *streamInfo) closeDecoder() {
	if i != nil && i.decoder != nil {
		avcodec.Close(i.decoder)
		i.decoder, i.state = nil, decoderUntried
	}
}

// absorb copies the properties that a decoder found.
//
// Parameters:
//   - found: the parameters of the decoder.
func (r *readState) absorb(found *avcodec.Parameters) {
	old := r.codec
	r.codec = *found
	r.codec.ID, r.codec.Type, r.codec.Tag = old.ID, old.Type, old.Tag
	r.codec.SideData = old.SideData
	if found.Width == 0 || found.Height == 0 {
		r.codec.Width, r.codec.Height = old.Width, old.Height // The decoder had no header, but the parser can find one.
	}
	if len(old.Extradata) > 0 {
		r.codec.Extradata = old.Extradata // The decoders for LATM find the extradata in the packets.
	}
	if found.BitRate == r.info.bitRate {
		r.codec.BitRate = old.BitRate // The decoder did not change the value, but the parser can have a new one.
	}
	r.info.bitRate = found.BitRate
	if found.FieldOrder == avcodec.FieldUnknown {
		r.codec.FieldOrder = old.FieldOrder // Only the parser finds this.
	}
	keepVideo(&r.codec, &old)
	r.codec.Device, r.codec.Pool = nil, nil
	if c := &r.codec; c.Type == avcodec.Audio && c.BitRate == 0 {
		c.BitRate = int64(c.SampleRate) * int64(c.Layout.Channels) * int64(c.ID.BitsPerSample())
	}
}

// keepVideo keeps the video properties that the parser found and the decoder did not find. In FFmpeg, the parser and the decoder
// use the same context, thus a decoder that finds no correct frame does not remove the properties.
//
// Parameters:
//   - c: the parameters from the decoder. The function changes them.
//   - old: the parameters before the decoder.
func keepVideo(c, old *avcodec.Parameters) {
	if c.Type != avcodec.Video {
		return
	}
	if c.Width == 0 && c.Height == 0 {
		c.Width, c.Height = old.Width, old.Height
	}
	if c.SampleAspect.Num == 0 {
		c.SampleAspect = old.SampleAspect
	}
	if c.FrameRate.Num == 0 {
		c.FrameRate = old.FrameRate
	}
	if !c.Profile.Known() {
		c.Profile = old.Profile
	}
	if !c.Level.Known() {
		c.Level = old.Level
	}
	color := old.Color
	color.Override(c.Color)
	color.Alpha = c.Color.Alpha
	c.Color = color
}

// openDecoder starts the decoder of a stream for the search.
//
// Parameters:
//   - s: the stream.
//
// The result is false if there is no decoder.
func (in *Input) openDecoder(s *Stream) bool {
	r := &s.read
	descriptor, err := avcodec.FindDecoder(s.ID)
	if err != nil {
		r.info.state, r.info.missing = decoderMissing, s.ID
		return false
	}
	parameters := r.codec
	r.info.bitRate = parameters.BitRate
	decoder, err := avcodec.OpenDecoder(descriptor, &parameters, s.TimeBase, avutil.NewOptions(nil))
	if err != nil {
		in.Warn(fmt.Sprintf("Failed to open codec of stream %d: %v", s.Index, err))
		return false
	}
	r.info.decoder = decoder
	r.absorb(decoder.Parameters())
	return true
}

// missingProperty returns the property that is necessary to use a stream but is not known, or an empty text.
//
// Parameters:
//   - s: the stream.
func missingProperty(s *Stream) string {
	c, info := &s.read.codec, s.read.info
	if c.ID == avcodec.None && c.Type != avcodec.Data {
		return "unknown codec"
	}
	usable := info == nil || info.state != decoderMissing
	switch c.Type {
	case avcodec.Audio:
		constant := c.ID == avcodec.MP1 || c.ID == avcodec.MP2 || c.ID == avcodec.MP3 || c.ID == "codec2"
		switch {
		case c.FrameSize == 0 && constant:
			return "unspecified frame size"
		case usable && c.SampleFormat == avutil.SampleNone:
			return "unspecified sample format"
		case c.SampleRate == 0:
			return "unspecified sample rate"
		case c.Layout.Channels == 0:
			return "unspecified number of channels"
		case usable && s.read.decoded == 0 && c.ID == avcodec.DTS:
			return "no decodable DTS frames"
		}
	case avcodec.Video:
		old := s.ID == "rv30" || s.ID == "rv40"
		switch {
		case c.Width == 0:
			return "unspecified size"
		case usable && c.PixelFormat == avutil.PixelNone:
			return "unspecified pixel format"
		case old && s.Aspect.Num == 0 && s.SampleAspect.Num == 0 && s.read.infoPackets == 0:
			return "no frame in rv30/40 and no sar"
		}
	case avcodec.Subtitle:
		if c.ID == avcodec.PGSSubtitle && c.Width == 0 {
			return "unspecified size"
		}
	}
	return ""
}

// describe finds the properties of a stream that has no decoder. It uses the parser of the codec.
//
// Parameters:
//   - s: the stream.
//   - p: the packet, or nil to use only the extradata, before the first packet.
func (r *readState) describe(s *Stream, p *avcodec.Packet) {
	parser := r.lastParser
	if parser == nil || s.Parsing == ParseNone || p == nil {
		// The parser of the demuxer did not get the data. Use one only for the properties.
		if r.describer == nil {
			if r.describer = avcodec.NewParser(s.ID); r.describer == nil {
				return
			}
			r.describer.Complete = true
		}
		parser = r.describer
	}
	switch {
	case p == nil:
		parser.Parse(&r.codec, nil, avutil.NoTimestamp, avutil.NoTimestamp, -1)
		parser.Describe(&r.codec)
		return
	case r.codec.PixelFormat != avutil.PixelNone && r.codec.Width > 0 && s.delayKnown():
		return
	case parser == r.describer:
		// The parser of AV1 finds the aspect of the samples, but a decoder does not.
		aspect := r.codec.SampleAspect
		parser.Parse(&r.codec, p.Data, p.PTS, p.DTS, p.Position)
		r.codec.SampleAspect = aspect
	}
	r.info.delayExact = parser.Describe(&r.codec)
	if r.codec.Width > 0 { // A decoder cannot decode the packets before the header.
		r.described++
	}
	r.decoded = max(r.decoded, r.described-r.codec.VideoDelay) // A decoder would give this number of frames.
}

// tryDecode decodes a packet if this can give more information about the stream.
//
// Parameters:
//   - s: the stream.
//   - p: the packet, or nil to get the frames that the decoder still has.
func (in *Input) tryDecode(s *Stream, p *avcodec.Packet) {
	r := &s.read
	info := r.info
	if info.decoder == nil && info.state != decoderFound && (s.ID != info.missing || s.ID == avcodec.None) {
		if !in.openDecoder(s) {
			info.state, info.missing = decoderMissing, s.ID
			return
		}
		info.state = decoderFound
	} else if info.state == decoderUntried {
		info.state = decoderFound
	}
	if info.state != decoderFound || info.decoder == nil || p != nil && len(p.Data) == 0 && p.Frame == nil ||
		s.Type != avcodec.Audio && s.Type != avcodec.Video {
		return
	}
	d, _ := avcodec.FindDecoder(s.ID)
	first := r.infoPackets == 0 && d != nil && d.ChannelsFromData
	if missingProperty(s) == "" && s.delayKnown() && !first {
		return
	}
	var data *avcodec.Packet
	if p != nil {
		data = p.Share()
		defer data.Release()
	}
	// A damaged packet is not important here, because the caller will decode it again.
	_ = info.decoder.Decode(data, func(f *avutil.Frame) error {
		r.decoded++
		if s.Type == avcodec.Video && r.codec.PixelFormat == avutil.PixelNone {
			r.codec.PixelFormat = f.PixelFormat
		}
		return nil
	})
	format := r.codec.PixelFormat
	if finder, is := avcodec.DecoderAs[avcodec.OrderFinder](info.decoder); is {
		info.delayExact = finder.DelayExact()
	}
	if r.absorb(info.decoder.Parameters()); r.codec.PixelFormat == avutil.PixelNone {
		r.codec.PixelFormat = format
	}
}

// extractorName is the name of the filter that finds the extradata in the packets.
const extractorName = "extract_extradata"

// canExtract tells if the packets of a stream can contain extradata.
//
// Parameters:
//   - id: the codec.
func canExtract(id avcodec.ID) bool {
	d, err := avcodec.BitstreamFilterByName(extractorName)
	return err == nil && d.Supports(id)
}

// extractExtradata finds the extradata in a packet.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (in *Input) extractExtradata(s *Stream, p *avcodec.Packet) error {
	r := &s.read
	if !canExtract(s.ID) {
		return nil
	}
	if r.extractor == nil {
		format := avcodec.BitstreamFormat{Parameters: s.Parameters, TimeBase: s.TimeBase}
		var err error
		if r.extractor, err = avcodec.NewBitstreamFilter(extractorName, &format, nil); err != nil {
			return err
		}
	}
	copied := p.Share()
	defer copied.Release()
	return r.extractor.Filter(copied, func(out *avcodec.Packet) error {
		if data := out.SideData.Get(avcodec.SideNewExtradata); data != nil && len(r.codec.Extradata) == 0 {
			r.codec.Extradata = data
		}
		return nil
	})
}

// doubtfulBase tells if the time base of a stream is probably not one frame.
//
// Parameters:
//   - s: the stream.
func (in *Input) doubtfulBase(s *Stream) bool {
	c := &s.read.codec
	base := s.TimeBase
	switch {
	case c.FrameRate.Num != 0:
		ticks := 1
		if c.ID.Has(avcodec.Fields) {
			ticks = 2
		}
		base = c.FrameRate.Mul(avutil.Rational{Num: ticks, Den: 1}).Inverse()
	case in.NoHeader || s.Type == avcodec.Audio:
		base = avutil.Rational{Num: 0, Den: 1}
	}
	return int64(base.Den) >= 101*int64(base.Num) || int64(base.Den) < 5*int64(base.Num) || c.Tag == MakeTag("mp4v") ||
		c.ID == avcodec.MPEG2Video || c.ID == avcodec.GIF || c.ID == avcodec.HEVC || c.ID == avcodec.H264
}

// collectInfo returns the information that the search collects about the stream.
func (s *Stream) collectInfo() *streamInfo {
	r := &s.read
	if r.info == nil {
		r.info = &streamInfo{last: avutil.NoTimestamp, firstDTS: avutil.NoTimestamp, lastDTS: avutil.NoTimestamp}
	}
	return r.info
}

// AddFrameTime uses the time of a frame in the header of a file to find the frame rate. Refer to [Input.GuessBaseRates].
//
// Parameters:
//   - time: the decoding time.
func (s *Stream) AddFrameTime(time int64) { s.collectInfo().addFrameTime(s.TimeBase, time) }

// GuessBaseRates finds the lowest frame rate that can represent all times from [Stream.AddFrameTime]. Demuxers call it at the
// end of the header.
func (in *Input) GuessBaseRates() {
	for _, s := range in.Streams {
		if i := s.read.info; i != nil && s.Type == avcodec.Video {
			in.guessBaseRate(s)
			i.last, i.count, i.sum, i.errors = avutil.NoTimestamp, 0, 0, nil
		}
	}
}

// addFrameTime uses the time of a frame to find the frame rate.
//
// Parameters:
//   - base: the time base.
//   - time: the decoding time.
func (i *streamInfo) addFrameTime(base avutil.Rational, time int64) {
	if time == avutil.NoTimestamp {
		return
	}
	last := i.last
	i.last = time
	if last == avutil.NoTimestamp || time <= last || uint64(time)-uint64(last) >= math.MaxInt64 {
		return
	}
	duration := time - last
	seconds := float64(absoluteTime(time)) * base.Float()
	if i.errors == nil {
		i.errors = new([2]rateError)
	}
	for j := range standardRates {
		if i.errors[0].squares[j] >= 1e10 {
			continue
		}
		frames := float64(seconds * float64(standardRate(j)) / standardUnit)
		for k := range i.errors {
			half := float64(float64(k) / 2)
			difference := frames - math.RoundToEven(frames+half) + half
			i.errors[k].sum[j] += difference
			i.errors[k].squares[j] += float64(difference * difference)
		}
	}
	if i.sum <= math.MaxInt64-duration {
		i.count++
		i.sum += duration
	}
	if i.count%10 == 0 {
		for j := range standardRates {
			if i.errors[0].squares[j] < 1e10 && i.errors[0].variance(j, i.count) > 0.04 && i.errors[1].variance(j, i.count) > 0.04 {
				i.errors[0].squares[j], i.errors[1].squares[j] = tooLarge, tooLarge
			}
		}
	}
	// The first times can have a random error.
	if i.count > 3 && isRelative(time) == isRelative(last) {
		i.gcd = avutil.GCD(i.gcd, duration)
	}
}

// variance returns the variance of the differences for a frame rate.
//
// Parameters:
//   - rate: the number of the frame rate.
//   - count: the number of the differences.
func (e *rateError) variance(rate int, count int64) float64 {
	mean := e.sum[rate] / float64(count)
	return e.squares[rate]/float64(count) - float64(mean*mean)
}

// guessBaseRate finds the lowest frame rate that can represent all times of a stream.
//
// Parameters:
//   - s: the stream.
func (in *Input) guessBaseRate(s *Stream) {
	i, base := s.read.info, s.TimeBase
	if s.BaseRate.Num == 0 && in.doubtfulBase(s) {
		finer := i.count > 15 && i.gcd > max(1, int64(base.Den)/(500*int64(base.Num)))
		if finer && i.gcd < math.MaxInt64/int64(base.Num) {
			s.BaseRate, _ = avutil.Reduce(int64(base.Den), int64(base.Num)*i.gcd, math.MaxInt32)
		}
		if i.count > 1 && s.BaseRate.Num == 0 {
			rate := i.bestRate(base)
			// The result must not be more than 1% larger than the time base permits.
			if rate != 0 && float64(rate)/standardUnit < 1.01*base.Inverse().Float() {
				s.BaseRate, _ = avutil.Reduce(int64(rate), standardUnit, math.MaxInt32)
			}
		}
	}
	if s.AverageRate.Num == 0 && s.BaseRate.Num != 0 && i.sum != 0 && i.length <= 0 && i.count > 2 &&
		math.Abs(1/float64(s.BaseRate.Float()*base.Float())-float64(i.sum)/float64(i.count)) <= 1 {
		s.AverageRate = s.BaseRate
	}
}

// bestRate returns the usual frame rate that agrees with the times, multiplied by standardUnit. It is zero if there is no
// such rate.
//
// Parameters:
//   - base: the time base of the stream.
func (i *streamInfo) bestRate(base avutil.Rational) int {
	best, bestError := 0, 0.01
	for j := range standardRates {
		rate := standardRate(j)
		switch {
		case i.length != 0 && float64(i.length)*base.Float() < (1001*11.5)/float64(rate),
			i.length == 0 && rate < standardUnit,
			base.Float()*float64(i.sum)/float64(i.count) < (standardUnit*0.8)/float64(rate):
			continue
		}
		for k := range i.errors {
			if e := i.errors[k].variance(j, i.count); e < bestError && bestError > 0.000000001 {
				best, bestError = rate, e
			}
		}
	}
	return best
}

// guessAverageRate calculates the mean frame rate from the durations of the packets.
//
// Parameters:
//   - s: the stream.
//
// The result is false if the values are too large.
func (in *Input) guessAverageRate(s *Stream) bool {
	i, base, codecRate := s.read.info, s.TimeBase, s.read.codec.FrameRate
	if i.fields == 0 || s.AverageRate.Num != 0 || i.length == 0 {
		return true
	}
	if i.length >= math.MaxInt64/int64(base.Num)/2 || i.fields >= math.MaxInt64/int64(base.Den) || i.length < 0 {
		return false
	}
	s.AverageRate, _ = avutil.Reduce(i.fields*int64(base.Den), i.length*2*int64(base.Num), 60000)

	// Use a usual frame rate if the difference is less than 1%.
	best, bestError := 0, 0.01
	for j := range standardRates {
		rate := avutil.Rational{Num: standardRate(j), Den: standardUnit}
		for _, candidate := range []avutil.Rational{s.AverageRate, codecRate} {
			if e := math.Abs(candidate.Float()/rate.Float() - 1); e < bestError {
				best, bestError = rate.Num, e
			}
			if !in.Format.PreferCodecRate || codecRate.Num <= 0 || codecRate.Den <= 0 {
				break
			}
		}
	}
	if best != 0 {
		s.AverageRate, _ = avutil.Reduce(int64(best), standardUnit, math.MaxInt32)
	}
	return true
}

// complete tells if the search has all information about a stream.
//
// Parameters:
//   - s: the stream.
func (in *Input) complete(s *Stream) bool {
	r := &s.read
	i := r.info
	if missingProperty(s) != "" {
		return false
	}
	// A time base that is not accurate needs more frames.
	necessary := int64(20)
	if s.TimeBase.Float() > 0.0005 {
		necessary *= 2
	}
	if !in.doubtfulBase(s) {
		necessary = 0
	}
	if in.options.rateProbe >= 0 {
		necessary = int64(in.options.rateProbe)
	}
	if s.Attached() {
		necessary = 0
	}
	count := i.count
	if in.Format.NoTimestamps {
		count = i.fields / 2
	}
	if (s.BaseRate.Num == 0 || s.AverageRate.Num == 0) && s.Type == avcodec.Video && count < necessary {
		return false
	}
	if i.delayedSeen && count < 2 && r.codec.VideoDelay == 0 {
		return false
	}
	if len(r.codec.Extradata) == 0 && canExtract(s.ID) {
		return false
	}
	most := in.options.timeProbe
	if s.Attached() {
		most = 1
	}
	return r.first != avutil.NoTimestamp || in.Format.NoTimestamps && s.Parsing != ParseRaw || r.infoPackets >= most ||
		s.Type != avcodec.Video && s.Type != avcodec.Audio
}

// addPacket uses the times of a packet for the search.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
//   - limit: the largest time to examine, in microseconds.
//
// The result is false if the program examined a sufficient part of the stream.
func (in *Input) addPacket(s *Stream, p *avcodec.Packet, limit int64) bool {
	r := &s.read
	i := r.info
	n := r.infoPackets
	if n > 1 && p.DTS != avutil.NoTimestamp {
		if i.lastDTS != avutil.NoTimestamp {
			back := i.lastDTS >= p.DTS
			gap := !back && i.lastIndex > i.firstIndex && (uint64(p.DTS)-uint64(i.lastDTS))/1000 >
				(uint64(i.lastDTS)-uint64(i.firstDTS))/uint64(i.lastIndex-i.firstIndex)
			if gap {
				in.Warn(fmt.Sprintf("DTS discontinuity in stream %d: packet %d with DTS %d, packet %d with DTS %d",
					s.Index, i.lastIndex, i.lastDTS, n, p.DTS))
			}
			if back || gap {
				i.firstDTS = avutil.NoTimestamp
			}
		}
		if i.firstDTS == avutil.NoTimestamp {
			i.firstDTS, i.firstIndex = p.DTS, n
		}
		i.lastDTS, i.lastIndex = p.DTS, n
	}
	if n <= 1 {
		return true
	}
	time := avutil.RescaleTime(i.length, s.TimeBase, avutil.Microseconds)
	if s.AverageRate.Num > 0 {
		time = max(time, avutil.RescaleTime(int64(n), s.AverageRate.Inverse(), avutil.Microseconds))
	}
	if time == 0 && n > 30 && i.firstDTS != avutil.NoTimestamp && i.lastDTS != avutil.NoTimestamp {
		time = max(time, avutil.RescaleTime(i.lastDTS-i.firstDTS, s.TimeBase, avutil.Microseconds))
	}
	if time >= limit {
		return false
	}
	if p.Duration > 0 && p.Duration < math.MaxInt64-i.length {
		length := i.length + p.Duration
		if s.Type == avcodec.Subtitle && p.PTS != avutil.NoTimestamp && s.Start != avutil.NoTimestamp && p.PTS >= s.Start {
			length = min(length, p.PTS-s.Start)
		}
		i.length = length
		if r.parser != nil && s.Parsing != ParseNone && r.codec.ID.Has(avcodec.Fields) {
			i.fields += int64(r.parser.RepeatPict + 1)
		} else {
			i.fields += 2
		}
	}
	return true
}

// startInfo prepares a stream for the search.
//
// Parameters:
//   - s: the stream.
func (in *Input) startInfo(s *Stream) {
	r := &s.read
	s.collectInfo()
	if r.codecStale {
		in.refreshCodec(s, false)
	}
}

// findStreamInfo reads the first packets to find the properties of the streams that are not in the header.
func (in *Input) findStreamInfo() {
	in.setPhase(PhaseAnalysis)
	defer in.setPhase(PhasePackets)
	start := in.Reader.Tell()
	most, mostStream, mostSubtitle := in.options.analyze, in.options.analyze, in.options.analyze
	if most == 0 {
		most, mostStream, mostSubtitle = 5_000_000, 5_000_000, 30_000_000
		if in.Format.AnalyzeLonger > 0 {
			mostStream = in.Format.AnalyzeLonger
		}
	}
	for _, s := range in.Streams {
		in.startInfo(s)
		r := &s.read
		if r.probe <= 0 {
			in.openParser(s)
			r.codecReady = true
			// The decoder can frequently find all properties without a packet.
			if missingProperty(s) != "" || s.Type == avcodec.Subtitle {
				if !in.openDecoder(s) {
					r.describe(s, nil)
				}
			}
		}
	}

	flush := in.options.probeSize > 0
	atEnd := false
	for read := 0; ; {
		all := !in.MoreStreams
		for _, s := range in.Streams {
			in.startInfo(s)
			all = all && in.complete(s)
		}
		if all && !in.NoHeader {
			flush = false
			break
		}
		if read >= in.options.probeSize {
			break
		}
		var next avcodec.Packet
		if in.readFrame(&next) != nil {
			atEnd = true
			break
		}
		p := &next
		in.ahead = append(in.ahead, p)
		s := in.Streams[p.Stream]
		in.startInfo(s)
		r := &s.read
		if !s.Attached() {
			read += len(p.Data)
		}
		r.codecReady = true
		limit := mostStream
		if all {
			limit = most
		} else if s.Type == avcodec.Subtitle {
			limit = mostSubtitle
		}
		if !in.addPacket(s, p, limit) {
			break
		}
		if s.Type == avcodec.Video {
			r.info.addFrameTime(s.TimeBase, p.DTS)
			if p.DTS != p.PTS && p.DTS != avutil.NoTimestamp && p.PTS != avutil.NoTimestamp {
				r.info.delayedSeen = true
			}
		}
		if len(r.codec.Extradata) == 0 {
			if in.extractExtradata(s, p) != nil {
				break
			}
		}
		in.tryDecode(s, p)
		if r.info.state == decoderMissing {
			r.describe(s, p)
		}
		r.infoPackets++
	}

	for _, s := range in.Streams {
		in.startInfo(s) // The demuxer can find a stream at the end of the file.
		r := &s.read
		if atEnd {
			if missingProperty(s) != "" && r.info.decoder == nil {
				if !in.openDecoder(s) {
					r.describe(s, nil)
				}
			}
			if len(in.ahead) > 0 && !s.delayKnown() {
				in.reorderQueued(s)
			}
		}
		if flush && r.info.state == decoderFound {
			in.tryDecode(s, nil)
		}
	}
	for _, s := range in.Streams {
		if s.Type == avcodec.Video {
			in.guessBaseRate(s)
		}
		in.finishInfo(s)
	}
	if in.options.probeSize > 0 {
		in.estimateTimings(start)
	}
	in.InfoErr = nil
	if len(in.Streams) > 0 {
		in.InfoErr = errNoParameters
	}
	for _, s := range in.Streams {
		if !s.read.codecReady {
			if s.Type == avcodec.Audio && s.SampleFormat == avutil.SampleNone {
				s.SampleFormat = s.read.codec.SampleFormat
			}
			s.read.codec = s.Parameters
		} else {
			in.InfoErr = nil // One packet of a stream is sufficient, although a property is missing.
		}
		if missing := missingProperty(s); missing != "" {
			in.Warn(fmt.Sprintf("Could not find codec parameters for stream %d (%s %s): %s\n"+
				"Consider increasing the value for the 'analyzeduration' (%d) and 'probesize' (%d) options",
				s.Index, s.Type, s.ID, missing, in.options.analyze, in.options.probeSize))
		} else {
			in.InfoErr = nil
		}
	}
	in.endChapters()
	for _, s := range in.Streams {
		if s.read.codecReady {
			s.takeParameters()
		}
		s.read.codecReady = false
		s.read.info.closeDecoder()
		s.read.info, s.read.extractor = nil, nil
	}
	in.completeGroups()
}

// audioServices gives the disposition for the purpose of an audio stream.
var audioServices = map[avcodec.AudioService]Disposition{
	avcodec.ServiceEffects:          DispositionCleanEffects,
	avcodec.ServiceVisuallyImpaired: DispositionVisualImpaired,
	avcodec.ServiceHearingImpaired:  DispositionHearingImpaired,
	avcodec.ServiceCommentary:       DispositionComment,
	avcodec.ServiceKaraoke:          DispositionKaraoke,
}

// finishInfo calculates the properties that need all packets of the search.
//
// Parameters:
//   - s: the stream.
func (in *Input) finishInfo(s *Stream) {
	c := &s.read.codec
	switch c.Type {
	case avcodec.Video:
		if c.ID == avcodec.RawVideo && c.Tag == 0 && c.BitsPerCodedSample == 0 {
			if tag := rawvideo.Tag(c.PixelFormat); rawvideo.Format(tag) == c.PixelFormat {
				c.Tag = tag
			}
		}
		if !in.guessAverageRate(s) {
			return
		}
		if s.BaseRate.Num == 0 {
			ticks := 1
			if c.ID.Has(avcodec.Fields) {
				ticks = 2
			}
			rate := avutil.Rational{Num: 0, Den: 1}
			if c.FrameRate.Num != 0 {
				rate = c.FrameRate.Mul(avutil.Rational{Num: ticks, Den: 1})
			}
			if rate.Num != 0 && rate.Den != 0 && avutil.CompareTimes(1, s.TimeBase, 1, rate.Inverse()) <= 0 {
				s.BaseRate = rate
			} else {
				s.BaseRate = s.TimeBase.Inverse()
			}
		}
		s.FrameRate = c.FrameRate
		if aspect := s.read.displayAspect; aspect.Num != 0 && aspect.Den != 0 {
			s.Aspect = aspect.Mul(avutil.Rational{Num: c.Height, Den: c.Width})
		}
	case avcodec.Audio:
		if c.BitsPerCodedSample == 0 {
			c.BitsPerCodedSample = c.ID.BitsPerSample()
		}
		if disposition, known := audioServices[c.Service]; known {
			s.Disposition = disposition
		}
	}
}

// takeParameters copies the parameters that the parser and the decoder found to the stream.
func (s *Stream) takeParameters() {
	header := s.Parameters
	s.Parameters = s.read.codec
	// The file has priority over the codec for the colors.
	s.Color.Override(header.Color)
	if s.Layout.Channels == 0 {
		s.Layout = header.Layout
	}
	if limits := s.RateLimits; limits != (avcodec.RateLimits{}) {
		s.SideData.Set(avcodec.SideCPBProperties, avcodec.PackSideData(avcodec.CodedPicture{
			MaxRate: int64(limits.Max), MinRate: int64(limits.Min), BufferSize: int64(limits.Buffer), Delay: math.MaxUint64,
		}))
	}
}
