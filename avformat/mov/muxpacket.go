// Packets of MP4 files for the output
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2009 Baptiste Coudurier <baptiste.coudurier@gmail.com>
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

// Ported to Go from libavformat/movenc.c and libavformat/rawutils.c in FFmpeg 9.1.

package mov

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s, t := m.out.Streams[p.Stream], m.byStream[p.Stream]
	if s.ID == timedID3 {
		return m.writeEvent(s, p)
	}
	if t.immersive != nil {
		if complete, err := t.immersive.add(s, p); err != nil || !complete {
			return err
		}
	}
	if t.isCover() {
		if t.cover == nil {
			t.cover = p.Share()
		} else if s.Frames == 1 {
			m.warn("Got more than one picture in stream %d, ignoring.", s.Index)
		}
		return nil
	}
	if len(p.Data) == 0 {
		return m.writeSample(t, p)
	}
	// Each track must have a sample at the start of the file, and a subtitle stays until the next sample. Thus the muxer writes
	// an empty subtitle if there is a gap.
	for _, other := range m.tracks {
		if other.format.ID == avcodec.MovText && other.duration < p.DTS && (len(other.samples) == 0 || !other.endsWithGap) {
			if err := m.endSubtitle(other, other.duration); err != nil {
				return err
			}
		}
	}
	if t.mode == modeMOV && t.format.Type == avcodec.Video {
		if err := t.convertPicture(p); err != nil {
			return err
		}
	}
	return m.writeSample(t, p)
}

// endSubtitle writes an empty subtitle, which removes the subtitle before it.
//
// Parameters:
//   - t: the track.
//   - time: the time.
func (m *muxer) endSubtitle(t *outputTrack, time int64) error {
	p := &avcodec.Packet{PTS: time, DTS: time}
	p.SetBuffer(nil, make([]byte, 2)) // The length of the text.
	err := m.writeSample(t, p)
	t.endsWithGap = true
	return err
}

// writeEvent writes a packet with ID3 metadata between the fragments.
//
// Parameters:
//   - s: the stream.
//   - p: the packet.
func (m *muxer) writeEvent(s *avformat.Stream, p *avcodec.Packet) error {
	var b boxes
	b.fullBox("emsg", 1, 0, func() {
		b.u32(uint32(s.TimeBase.Den))
		b.u64(uint64(p.PTS))
		b.numbers(math.MaxUint32, 0) // The duration is not known, and the event has no identifier.
		b.textZ("https://aomedia.org/emsg/ID3")
		b.textZ("")
		b.bytes(p.Data)
	})
	m.out.Writer.Write(b)
	return m.out.Writer.Err()
}

// convertPicture changes a packet of raw video to the format of QuickTime. The size of the rows is a multiple of two bytes,
// and zero is white in pictures without colors.
//
// Parameters:
//   - p: the packet.
func (t *outputTrack) convertPicture(p *avcodec.Packet) error {
	const paletteSize = 4 * 256
	var palette []byte
	if t.isAligned {
		bits := int64(t.format.BitsPerCodedSample)
		if bits == 15 {
			bits = 16
		}
		stride := (int64(t.format.Width)*bits + 15) >> 4 * 2
		if size := (int64(t.format.Width)*bits + 7) >> 3 * int64(t.format.Height); bits == 8 && int64(len(p.Data)) == size+paletteSize {
			palette = p.Data[size:]
		}
		if err := changeStride(p, t.format.Height, stride, len(palette)); err != nil {
			return err
		}
	}
	switch {
	case t.format.PixelFormat == avutil.PixelFormatPAL8 && !t.hasPalette:
		if side := p.SideData.Get(avcodec.SidePalette); side != nil {
			if palette = side; len(side) != paletteSize {
				return fmt.Errorf("the size of the palette is not correct: %w", avutil.ErrInvalidData)
			}
		}
		if palette != nil {
			t.hasPalette = true
			for i := range t.palette {
				t.palette[i] = binary.LittleEndian.Uint32(palette[4*i:])
			}
		}
	case t.format.ID == avcodec.RawVideo &&
		(t.format.PixelFormat == avutil.PixelFormatGRAY8 || t.format.PixelFormat == avutil.PixelFormatMONOBLACK):
		inverse := make([]byte, len(p.Data))
		for i, v := range p.Data {
			inverse[i] = ^v
		}
		p.SetBuffer(nil, inverse)
	}
	return nil
}

// changeStride changes the size of the rows of a picture.
//
// Parameters:
//   - p: the packet with the picture.
//   - height: the number of rows.
//   - stride: the new size of a row in bytes.
//   - palette: the number of bytes after the picture that contain a palette. The function removes them.
func changeStride(p *avcodec.Packet, height int, stride int64, palette int) error {
	if height <= 0 || stride <= 0 || stride > math.MaxInt32/int64(height) {
		return errors.New("the size of the raw video is not correct")
	}
	size, next := len(p.Data)-palette, int(stride)
	old := size / height
	if len(p.Data) == next*height || size != old*height {
		return nil
	}
	rows := make([]byte, next*height)
	for y := range height {
		copy(rows[y*next:(y+1)*next], p.Data[y*old:(y+1)*old])
	}
	p.SetBuffer(nil, rows)
	return nil
}

// checkTimes corrects the times of a packet if they are not in the correct order.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (m *muxer) checkTimes(t *outputTrack, p *avcodec.Packet) error {
	last := p.DTS
	if n := len(t.samples); n > 0 {
		last = t.samples[n-1].dts
	} else if t.start != avutil.NoTimestamp && !t.restarted {
		last = t.start + t.duration
	}
	if t.shift != avutil.NoTimestamp {
		last -= t.shift // The value is in the times of the samples, but not in the times of the packets.
	}
	if duration := p.DTS - last; p.DTS < last || uint64(duration) >= math.MaxInt32 {
		m.warn("Packet duration: %d / dts: %s in track %d is out of range", duration, timeText(p.DTS), t.id)
		p.DTS, p.PTS = last+1, avutil.NoTimestamp
	}
	if p.Duration < 0 || p.Duration > math.MaxInt32 {
		return fmt.Errorf("the duration %d of a packet is not correct", p.Duration)
	}
	return nil
}

// timeText returns a time as a text.
//
// Parameters:
//   - time: the time.
func timeText(time int64) string {
	if time == avutil.NoTimestamp {
		return "NOPTS"
	}
	return fmt.Sprint(time)
}

// writeSample writes a packet. Before this, it completes the present fragment if this is necessary.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (m *muxer) writeSample(t *outputTrack, p *avcodec.Packet) error {
	if err := m.checkTimes(t, p); err != nil {
		return err
	}
	if m.has(discontinuous) {
		for _, other := range m.tracks[:m.streams] {
			other.restarted = true
		}
		m.flags &^= discontinuous
	}
	if m.has(negativeOffsets) {
		if t.shift == avutil.NoTimestamp {
			if t.shift = 0; p.PTS != avutil.NoTimestamp {
				t.shift = p.PTS - p.DTS
			}
		}
		p.DTS += t.shift
	}
	switch t.format.ID {
	case "mp4als", "aac", avcodec.AV1, avcodec.FLAC:
		// An encoder sends an empty packet with the final configuration at its end.
		side := p.SideData.Get(avcodec.SideNewExtradata)
		if len(side) > 0 && (len(p.Data) == 0 || len(t.extradata()) == 0) {
			t.descriptions[t.description] = slices.Clone(side)
		}
	}
	if len(p.Data) == 0 {
		if t.start == avutil.NoTimestamp && t.restarted {
			if t.start, t.first = p.DTS, 0; p.PTS != avutil.NoTimestamp {
				t.first = p.PTS - p.DTS
			}
		}
		return nil
	}
	if m.mustCut(t, p) {
		if len(t.samples) > 0 {
			// The next packet of this track gives the exact end of the fragment.
			t.setEnd(p, p.DTS, p.PTS)
			t.endExact = true
		}
		if err := m.flushTwice(false); err != nil {
			return err
		}
	}
	return m.addSample(t, p)
}

// mustCut tells if a new fragment starts at a packet.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (m *muxer) mustCut(t *outputTrack, p *avcodec.Packet) bool {
	duration := int64(0) // In microseconds.
	if len(t.samples) > 0 {
		base := avutil.Rational{Num: 1, Den: int(t.scale)}
		duration = avutil.RescaleTime(p.DTS-t.samples[0].dts, base, avutil.Microseconds)
	}
	mustCut := m.longestFragment != 0 && duration >= int64(m.longestFragment) ||
		m.largestFragment != 0 && m.mediaSize+int64(len(p.Data)) >= int64(m.largestFragment) ||
		m.has(fragmentAtKeys) && t.format.Type == avcodec.Video && len(t.samples) > 0 && p.Key || m.has(fragmentAlways)
	return mustCut && duration >= int64(m.shortestFragment)
}

// setEnd sets the end of a track to the times of its next packet.
//
// Parameters:
//   - next: the packet.
//   - dts, pts: its times.
func (t *outputTrack) setEnd(next *avcodec.Packet, dts, pts int64) {
	t.duration = dts - t.start
	if t.end = pts; pts == avutil.NoTimestamp {
		t.end = dts
	}
	if !next.Discard {
		t.editEnd = t.end
	}
}

// samplesInPacket returns the number of samples in a packet.
//
// Parameters:
//   - data: the packet.
func (t *outputTrack) samplesInPacket(data []byte) (int, error) {
	switch {
	case t.format.ID == "amr_nb":
		sizes := [16]int{13, 14, 16, 18, 20, 21, 27, 32, 6, 15: 1}
		if size := sizes[data[0]>>3&15]; size < len(data) {
			return 0, errors.New("an AMR packet has several frames. A parser must divide the stream")
		}
		return 1, nil
	case t.format.ID == "adpcm_ms" || t.format.ID == "adpcm_ima_wav":
		if t.format.FrameSize < 1 {
			return 0, errors.New("the frame size of the ADPCM stream is not known")
		}
		return t.format.FrameSize, nil
	case t.sampleSize == 0:
		return 1, nil
	case len(data) < t.sampleSize:
		return 0, errors.New("a packet contains no samples")
	}
	return len(data) / t.sampleSize, nil
}

// selectDescription selects the sample description for a packet. It makes a new one if the packet has a new configuration.
//
// Parameters:
//   - p: the packet.
func (t *outputTrack) selectDescription(p *avcodec.Packet) {
	if isAVCIntra(t.tag) {
		return
	}
	if len(t.descriptions[0]) == 0 && t.format.ID != "dnxhd" {
		t.descriptions[0] = slices.Clone(t.format.Extradata)
	}
	if len(t.descriptions[0]) == 0 {
		switch t.format.ID {
		case "dnxhd", avcodec.H264, avcodec.HEVC, "vvc", avcodec.VP9, "evc", "lcevc", "truehd":
			t.descriptions[0] = slices.Clone(p.Data) // The first packet has the information for the description.
		}
	}
}

// changeDescription selects a different sample description if a packet has a new configuration.
//
// Parameters:
//   - p: the packet.
func (t *outputTrack) changeDescription(p *avcodec.Packet) {
	config := p.SideData.Get(avcodec.SideNewExtradata)
	if len(config) == 0 {
		return
	}
	same := func(known []byte) bool { return bytes.Equal(known, config) }
	if t.description = slices.IndexFunc(t.descriptions, same); t.description < 0 {
		t.description = len(t.descriptions)
		t.descriptions = append(t.descriptions, slices.Clone(config))
	}
}

// hasStartCodes tells if the packets of a track have start codes. In a file, they must have the lengths of the units.
func (t *outputTrack) hasStartCodes() bool {
	config := t.extradata()
	switch t.format.ID {
	case avcodec.H264:
		return len(config) > 0 && config[0] != 1 && !isAVCIntra(t.tag)
	case "lcevc":
		return len(config) > 0 && config[0] != 1
	case avcodec.HEVC, "vvc":
		return len(config) > 6 && nal.HasStartCode(config)
	}
	return false
}

// convert returns the contents of a sample. The result is empty if the muxer must wait for more packets.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (m *muxer) convert(t *outputTrack, p *avcodec.Packet) (data []byte, err error) {
	dst, id := m.converted[:0], t.format.ID
	switch {
	case t.hasStartCodes():
		units := nal.Units(p.Data)
		if id == avcodec.HEVC && t.tag == tagHVC1 {
			units = withoutParameters(units)
		}
		if t.encryptor != nil {
			dst, err = t.encryptor.appendUnits(dst, units, 4)
			break
		}
		for unit := range units {
			dst = append(binary.BigEndian.AppendUint32(dst, uint32(len(unit))), unit...)
		}
	case t.encryptor != nil:
		dst, err = t.encryptor.appendPacket(dst, id, t.extradata(), p.Data)
	case id == avcodec.AV1:
		dst, err = av1.AppendStored(dst, p.Data)
	case id == "eia_608":
		dst = appendCaptions(dst, p.Data)
	case id == "apv":
		if problem := t.apv.Add(p.Data); problem != nil {
			m.warn("%v", problem)
		}
		dst = append(binary.BigEndian.AppendUint32(dst, uint32(len(p.Data))), p.Data...)
	default:
		return p.Data, nil
	}
	m.converted = dst
	return dst, err
}

// withoutParameters removes the parameter sets of HEVC from a list of units.
//
// Parameters:
//   - units: the units.
func withoutParameters(units func(func([]byte) bool)) func(func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for unit := range units {
			const first, last = 32, 34 // The types of the parameter sets.
			if kind := unit[0] >> 1 & 0x3F; (kind < first || kind > last) && !yield(unit) {
				return
			}
		}
	}
}

// appendCaptions writes closed captions in the format of QuickTime.
//
// Parameters:
//   - dst: the function adds the result to this buffer.
//   - data: the captions, in groups of 3 bytes.
func appendCaptions(dst, data []byte) []byte {
	const firstField = 0xFC
	b := boxes(dst)
	b.box("cdat", func() {
		for ; len(data) >= 3; data = data[3:] {
			if data[0] == firstField {
				b.bytes(data[1:3])
			}
		}
	})
	return b
}

// store writes the contents of a sample, and returns its position. In a file with fragments, the data stays in memory until the
// end of the fragment. Then the result is the position in the buffer.
//
// Parameters:
//   - t: the track.
//   - data: the contents.
func (m *muxer) store(t *outputTrack, data []byte) int64 {
	if !m.has(fragmented) && m.mode != modeAVIF {
		m.out.Writer.Write(data)
		return m.out.Writer.Tell() - int64(len(data))
	}
	buffer := &m.data
	if m.hasMovie || m.has(emptyMovie) {
		if m.interleave != 0 && m.fragment > 0 && len(t.samples)-t.flushed >= m.interleave {
			m.mixData(t)
		}
		buffer = &t.data
	}
	*buffer = append(*buffer, data...)
	return int64(len(*buffer) - len(data))
}

// addSample writes the contents of a packet, and adds it to the tables.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (m *muxer) addSample(t *outputTrack, p *avcodec.Packet) error {
	if err := m.checkTimes(t, p); err != nil {
		return err
	}
	if p.PTS != avutil.NoTimestamp && int64(int32(p.DTS-p.PTS)) != p.DTS-p.PTS {
		return fmt.Errorf("the difference between the times %d and %d is too large: %w", p.PTS, p.DTS, avutil.ErrUnsupported)
	}
	entries, err := t.samplesInPacket(p.Data)
	if err != nil {
		return err
	}
	t.selectDescription(p)
	t.changeDescription(p)
	if t.format.ID == "aac" && isADTS(p.Data) {
		if t.stream.Frames == 0 {
			return errors.New("malformed AAC bitstream detected: use the audio bitstream filter 'aac_adtstoasc' to fix it")
		}
		m.warn("aac bitstream error")
	}
	if t.format.ID == avcodec.AC3 || t.format.ID == avcodec.EAC3 {
		if t.dolby == nil {
			t.dolby = &dolbyInfo{rateCode: -1}
		}
		if p, err = t.dolby.add(m, t, p); p == nil || err != nil {
			return err
		}
	}
	data, err := m.convert(t, p)
	if err != nil {
		return err
	}
	if m.mode == modeAVIF && m.pictures.sizes[t.stream.Index] == 0 {
		m.pictures.sizes[t.stream.Index] = uint32(len(data))
	}
	sample := outputSample{
		position: m.store(t, data), dts: p.DTS, pts: p.PTS, size: uint32(len(data)), description: t.description,
		entries: entries, inChunk: entries,
	}
	if err := m.setTimes(t, &sample, p); err != nil {
		return err
	}
	t.setFlags(&sample, p)
	if time, ok := avcodec.UnpackSideData[avcodec.ProducerTime](p.SideData.Get(avcodec.SideProducerTime)); ok {
		sample.producer = &time
	}
	t.samples = append(t.samples, sample)
	t.sampleCount += entries
	m.mediaSize += int64(len(data))
	return m.out.Writer.Err()
}

// setTimes calculates the times of a sample, and the start and the end of its track.
//
// Parameters:
//   - t: the track.
//   - sample: the sample. The function changes its times.
//   - p: the packet.
func (m *muxer) setTimes(t *outputTrack, sample *outputSample, p *avcodec.Packet) error {
	if len(t.samples) == 0 {
		m.startTimes(t, sample, p)
	}
	duration := p.Duration
	if (p.SkipStart != 0 || p.SkipEnd != 0) && t.format.FrameSize != 0 {
		// The encoder adds samples to fill the last packet. A player must not play them.
		base := avutil.Rational{Num: 1, Den: t.format.SampleRate}
		duration = max(avutil.RescaleTime(int64(t.format.FrameSize), base, t.stream.TimeBase), duration)
		if m.useEdits != 0 {
			p.Duration = duration
		}
		if duration -= avutil.RescaleTime(int64(p.SkipEnd), base, t.stream.TimeBase); duration < 0 {
			return fmt.Errorf("a packet has less samples than it must remove: %w", avutil.ErrInvalidData)
		}
	}
	t.duration = p.DTS - t.start + p.Duration
	t.endsWithGap = false
	if p.PTS == avutil.NoTimestamp {
		m.warn("pts has no value")
		p.PTS = p.DTS
	}
	offset := p.PTS - p.DTS
	sample.offset = int32(offset)
	t.hasOffsets = t.hasOffsets || offset != 0
	if t.first == avutil.NoTimestamp || p.DTS <= 0 && t.first > offset {
		t.first = offset
	}
	end := sample.dts + int64(sample.offset) + duration
	if t.end == avutil.NoTimestamp || end > t.end {
		t.end = end
	}
	if !p.Discard {
		t.editEnd = t.end
	}
	return nil
}

// startTimes sets the times of the first sample of a track or of a fragment.
//
// Parameters:
//   - t: the track.
//   - sample: the sample. The function can change its time.
//   - p: the packet.
func (m *muxer) startTimes(t *outputTrack, sample *outputSample, p *avcodec.Packet) {
	switch {
	case t.start != avutil.NoTimestamp && t.restarted:
		// The new fragment does not continue the fragment before it.
		t.end, t.editEnd, t.restarted = avutil.NoTimestamp, avutil.NoTimestamp, false
	case t.start != avutil.NoTimestamp:
		// The fragment before this one already has the duration of its last sample. If the duration was not exact, the present
		// sample must start where that sample stops.
		sample.dts = t.start + t.duration
		if m.has(dash) && !m.has(globalIndex|omitIndex) || m.mode == modeISM {
			p.PTS = p.DTS + t.end - sample.dts // The index of the fragment before contains this time.
		}
	case m.useEdits == 0 && m.out.Avoid == avformat.AvoidNonZero:
		// Without an edit list, a track cannot start later. Thus its first sample has a longer duration.
		sample.dts, t.start = 0, 0
	case t.restarted && m.useEdits != 0:
		// The fragments before have the time from zero until this sample.
		t.start, t.restarted = p.DTS-p.PTS, false
	case t.restarted:
		t.start, t.restarted = 0, false
	default:
		if t.start = p.DTS; p.DTS != 0 && m.hasMovie {
			m.warn("Track %d starts with a nonzero dts %d, while the moov already has been written. "+
				"Set the delay_moov flag to handle this case.", t.stream.Index, p.DTS)
		}
	}
}

// setFlags finds if a decoder can start at a sample.
//
// Parameters:
//   - sample: the sample.
//   - p: the packet.
func (t *outputTrack) setFlags(sample *outputSample, p *avcodec.Packet) {
	isKey := p.Key
	switch {
	case t.format.ID == "vc1":
		isKey = t.windowsMedia.add(t, p)
	case t.format.ID == "truehd":
		const majorSync = 0xF8726FBA
		size := 0
		if len(p.Data) >= 8 {
			size = int(binary.BigEndian.Uint16(p.Data)&0xFFF) * 2
		}
		isKey = size >= 8 && size <= len(p.Data) && binary.BigEndian.Uint32(p.Data[4:]) == majorSync
	case p.Key && t.mode == modeMOV && t.format.ID == "mpeg2video" && len(t.samples) > 0:
		var isPartial bool
		if isKey, isPartial = groupStart(p.Data); isPartial {
			sample.flags |= partialSyncSample
			t.hasPartialSync = true
		}
	}
	if isKey {
		sample.flags |= syncSample
		t.keys++
	}
	if p.Disposable {
		sample.flags |= disposableSample
		t.hasDisposable = true
	}
}

// groupStart tells if a decoder can start at a key frame of MPEG-2 video. The result isPartial is true if the frames that a
// player shows before the key frame need the group of pictures before it.
//
// Parameters:
//   - data: the packet.
func groupStart(data []byte) (isKey, isPartial bool) {
	const group, picture = 0xB8, 0
	isClosed := false
	for position, kind := range nal.StartCodes(data) {
		contents := data[position+4:]
		switch {
		case kind == group && len(contents) > 3:
			isClosed = contents[3]>>6&1 != 0
		case kind == picture && len(contents) > 1:
			isFirst := contents[0] == 0 && contents[1]>>6 == 0 // The number of the picture in the group is zero.
			return isFirst || isClosed, !isFirst && !isClosed
		}
	}
	return false, false
}

// windowsMediaInfo collects the information about a VC-1 stream from its packets.
type windowsMediaInfo struct {
	sequences, entries, slices bool // Packets after the first one have sequence headers, entry points or slices.
	firstSequence, firstEntry  bool // The first packet has these headers.
	started                    bool
	nextFragment               bool // The first fragment is complete.
}

// add reads a packet. The result tells if a decoder can start at it.
//
// Parameters:
//   - t: the track.
//   - p: the packet.
func (w *windowsMediaInfo) add(t *outputTrack, p *avcodec.Packet) (isKey bool) {
	const slice, entryPoint, sequenceHeader = 0x0B, 0x0E, 0x0F
	hasSequence, hasEntry := false, false
	for _, kind := range nal.StartCodes(p.Data) {
		hasSequence = hasSequence || kind == sequenceHeader
		hasEntry = hasEntry || kind == entryPoint
		w.slices = w.slices || kind == slice
	}
	isStart := len(t.samples) == 0
	w.nextFragment = w.nextFragment || isStart && w.started
	if isStart && !w.nextFragment {
		w.firstSequence, w.firstEntry, w.started = hasSequence, hasEntry, true
	} else if hasSequence && !w.sequences || hasEntry && !w.entries {
		// Now a key frame must have these headers. Thus the frames before this one are not key frames.
		for i := range t.samples {
			t.samples[i].flags &^= syncSample
		}
		t.keys = 0
		w.sequences, w.entries = w.sequences || hasSequence, w.entries || hasEntry
		if !w.nextFragment && (!hasSequence || w.firstSequence) && (!hasEntry || w.firstEntry) {
			t.samples[0].flags |= syncSample // The first frame has the same headers.
			t.keys = 1
		}
	}
	if !w.sequences && !w.entries {
		return p.Key
	}
	return (hasSequence || !w.sequences) && (hasEntry || !w.entries)
}
