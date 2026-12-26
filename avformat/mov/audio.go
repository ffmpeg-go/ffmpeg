// Atoms that describe audio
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

// Ported to Go from libavformat/mov.c, libavcodec/mlp_parse.h and libavcodec/mpegaudiotabs.h in FFmpeg 9.1.

package mov

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/flac"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/riff"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// readWave reads the "wave" atom, which contains more atoms about the compression.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readWave(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size > 1<<30 {
		return damaged("the wave atom is too large")
	}
	s := t.stream
	switch {
	case s.ID == "qdm2" || s.ID == "qdmc" || s.ID == avcodec.Speex: // The decoders read the atoms.
		return d.readExtradata(s, a.size)
	case a.size <= 8:
		return nil
	case s.ID == avcodec.ALAC && a.size >= 24:
		start := d.r.Peek(8)
		if len(start) < 8 {
			return damaged("the wave atom is not complete")
		}
		if size := int64(binary.BigEndian.Uint32(start)); string(start[4:]) == "frma" && size >= 8 && size <= a.size-8 {
			break
		}
		if len(s.Extradata) != 0 {
			d.r.Skip(8)
			a.size -= 8
			break
		}
		// The atom contains only the configuration. The decoder also needs the start of the usual atom.
		const header, size = 12, 36
		data := make([]byte, size)
		binary.BigEndian.PutUint32(data, size)
		copy(data[4:], "cala") // FFmpeg writes the code in this order.
		d.r.Read(data[header:])
		s.Extradata = data
		return nil
	}
	return d.readAtoms(a)
}

// readWaveFormat reads a WAVEFORMATEX structure.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readWaveFormat(a atom) error {
	t := d.described()
	if t == nil {
		return nil
	}
	found, err := riff.ReadWaveHeader(d.r, a.size, binary.LittleEndian, d.in.Warn)
	if err != nil {
		return err
	}
	s := t.stream
	s.Type, s.ID, s.Tag, s.Extradata = found.Type, found.ID, found.Tag, found.Extradata
	s.SampleRate, s.Layout, s.BitRate = found.SampleRate, found.Layout, found.BitRate
	s.BlockAlign, s.BitsPerCodedSample = found.BlockAlign, found.BitsPerCodedSample
	return nil
}

// setLittleEndian changes the byte order of uncompressed audio.
func (t *track) setLittleEndian() {
	switch s := t.stream; s.ID {
	case "pcm_s16be", "pcm_s24be", "pcm_s32be", "pcm_f32be", "pcm_f64be":
		s.ID = s.ID[:len(s.ID)-2] + "le"
	}
}

// readEndian reads the byte order of uncompressed audio.
func (d *demuxer) readEndian(atom) error {
	if little := d.r.Big16()&0xFF == 1; little {
		if t := d.described(); t != nil {
			t.setLittleEndian()
		}
	}
	return nil
}

// readPCMConfig reads the format of uncompressed audio in MP4 files.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readPCMConfig(a atom) error {
	if a.size < 6 {
		return damaged("the pcmC atom is empty")
	}
	if version, flags := d.readVersion(); version != 0 || flags != 0 {
		return damaged("the version %d of the pcmC atom is not supported", version)
	}
	little, bits := d.r.Byte()&1 != 0, int(d.r.Byte())
	t := d.described()
	if t == nil {
		return nil
	}
	s := t.stream
	switch {
	case t.format == "fpcm" && (bits == 32 || bits == 64):
		s.ID = isom.PCMFormat(bits, 1|2)
	case t.format == "ipcm" && (bits == 16 || bits == 24 || bits == 32):
		s.ID = isom.PCMFormat(bits, 2|4)
	default:
		return damaged("the sample size %d is not correct for %s", bits, kindName(t.format))
	}
	if little {
		t.setLittleEndian()
	}
	s.BitsPerCodedSample = s.ID.BitsPerSample()
	return nil
}

// acLayouts gives the channels for each audio coding mode of AC-3, without the channel for low frequencies.
var acLayouts = [8]uint64{0x3, 0x4, 0x3, 0x7, 0x103, 0x107, 0x603, 0x607}

// setAC3 sets the channels and the service of an AC-3 or E-AC-3 stream.
//
// Parameters:
//   - mode: the audio coding mode, multiplied by 2. The lowest bit is 1 if the stream has a channel for low frequencies.
//   - service: the code of the service.
func (t *track) setAC3(mode uint32, service avcodec.AudioService) {
	const lowFrequency, karaoke = 0x8, 7
	mask := acLayouts[mode>>1&7]
	if mode&1 != 0 {
		mask |= lowFrequency
	}
	s := t.stream
	s.Layout = avutil.LayoutFromMask(mask)
	if s.Layout.Channels > 1 && service == karaoke {
		service = avcodec.ServiceKaraoke
	}
	s.SideData.Set(avcodec.SideAudioService, avcodec.PackSideData(int32(service)))
}

// readAC3 reads the configuration of AC-3.
func (d *demuxer) readAC3(atom) error {
	if t := d.last(); t != nil {
		info := d.r.Big24()
		t.setAC3(info>>10, avcodec.AudioService(info>>14&7))
	}
	return nil
}

// readEAC3 reads the configuration of E-AC-3.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readEAC3(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 5 {
		return damaged("the E-AC-3 configuration is too short")
	}
	if err := d.readExtradata(t.stream, a.size); err != nil {
		return err
	}
	info := binary.BigEndian.Uint32(t.stream.Extradata[1:]) & 0xFFFFFF
	t.setAC3(info>>8, avcodec.AudioService(info>>12&31))
	return nil
}

// These are the profiles of DTS.
const (
	dtsCore           = 20
	dtsExtended       = 30
	dtsHighRate       = 40
	dtsHighResolution = 50
	dtsMaster         = 60
	dtsExpress        = 70
)

// dtsProfiles gives the profile for each construction of a DTS stream, from table E-2 of ETSI TS 102 114. The first element is
// for the construction 1.
var dtsProfiles = [...]int{
	dtsCore, dtsExtended, dtsExtended, dtsHighRate, dtsHighResolution, dtsHighResolution, dtsHighResolution,
	dtsHighResolution, dtsHighResolution, dtsHighResolution, dtsHighResolution, dtsHighResolution, dtsHighResolution,
	dtsMaster, dtsMaster, dtsMaster, dtsMaster, dtsExpress, dtsCore, dtsHighResolution, dtsMaster,
}

// channelMask returns the mask for some channels.
//
// Parameters:
//   - channels: the numbers of the channels.
func channelMask(channels ...int) (mask uint64) {
	for _, c := range channels {
		mask |= 1 << c
	}
	return mask
}

// dtsChannels gives the channels for each bit in the layout of a DTS stream, from table E-5 of ETSI TS 102 114.
var dtsChannels = [16]uint64{
	channelMask(2), channelMask(0, 1), channelMask(9, 10), channelMask(3), channelMask(8), channelMask(12, 14),
	channelMask(4, 5), channelMask(13), channelMask(11), channelMask(6, 7), channelMask(31, 32), channelMask(41, 42),
	channelMask(35), channelMask(36, 37), channelMask(16), channelMask(15, 17),
}

// trueHDChannels gives the channels for each bit in the layout of a TrueHD stream.
var trueHDChannels = [13]uint64{
	channelMask(0, 1), channelMask(2), channelMask(3), channelMask(9, 10), channelMask(12, 14), channelMask(6, 7),
	channelMask(4, 5), channelMask(8), channelMask(11), channelMask(33, 34), channelMask(31, 32), channelMask(13),
	channelMask(35),
}

// layoutFromBits returns the layout for a number in which each bit is for some channels.
//
// Parameters:
//   - bits: the number.
//   - channels: the mask of the channels for each bit.
func layoutFromBits(bits uint32, channels []uint64) avutil.ChannelLayout {
	var mask uint64
	for i, c := range channels {
		if bits>>i&1 != 0 {
			mask |= c
		}
	}
	return avutil.LayoutFromMask(mask)
}

// readDTS reads the configuration of DTS.
func (d *demuxer) readDTS(atom) error {
	data, err := d.bytes(20)
	if err != nil {
		return err
	}
	t := d.last()
	if t == nil {
		return nil
	}
	s, big := t.stream, binary.BigEndian
	if s.SampleRate = int(int32(big.Uint32(data))); s.SampleRate <= 0 {
		return damaged("the sample rate %d is not correct", s.SampleRate)
	}
	s.BitRate = int64(int32(big.Uint32(data[8:])))
	s.BitsPerCodedSample = int(data[12])
	s.FrameSize = 512 << (data[13] >> 6)
	s.Profile = avcodec.Grade{}
	if construction := int(data[13] >> 1 & 31); construction > 0 && construction <= len(dtsProfiles) {
		s.Profile = avcodec.KnownGrade(dtsProfiles[construction-1])
	}
	// The next fields are the layout of the core with 6 bits, its size with 14 bits, one flag, and the type with 3 bits.
	kind := data[16] & 7
	if layout := uint32(big.Uint16(data[17:])); layout != 0 {
		s.Layout = layoutFromBits(layout, dtsChannels[:])
	} else if kind == 2 || kind == 3 {
		s.Layout = avutil.Stereo
	}
	return nil
}

// readChannels reads the layout of the channels from a QuickTime file.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readChannels(a atom) error {
	t := d.last()
	if t == nil || a.size < 16 {
		return nil
	}
	d.r.Skip(4)
	s := t.stream
	strict := d.in.Strict > avutil.ComplianceUnofficial
	if layout, err := isom.ReadChannels(d.r, a.size-4, s.Layout, strict, d.in.Warn); err == nil {
		s.Layout = layout
	}
	return nil
}

// readChannelLayout reads the layout of the channels from an MP4 file.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readChannelLayout(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	end := d.r.Tell() + a.size
	version, flags := d.readVersion()
	if version > 1 || flags != 0 {
		d.warn("Unsupported 'chnl' box with version %d, flags: %#x", version, flags)
		return nil
	}
	layout, err := isom.ReadChannelLayout(d.r, version, t.stream.Layout, d.in.Warn)
	if err != nil {
		return d.r.SeekTo(end)
	}
	t.stream.Layout = layout
	if left := end - d.r.Tell(); left != 0 {
		d.warn("skip %d bytes of unknown data inside chnl", left)
		return d.r.SeekTo(end)
	}
	return nil
}

// readFLAC reads the configuration of FLAC.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readFLAC(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	const header = 4 // The type and the size of a block.
	if a.size < 4+header+flac.StreamInfoSize || a.size > 1<<30 {
		return damaged("the size of the FLAC configuration is not correct")
	}
	if version, _ := d.readVersion(); version != 0 {
		return damaged("the version %d of the FLAC configuration is not supported", version)
	}
	block := d.r.Big32()
	last := block>>31 != 0
	if block&^(1<<31) != flac.StreamInfoSize { // The type of the first block is 0.
		return damaged("the first block of the FLAC configuration is not correct")
	}
	if !last {
		d.warn("non-STREAMINFO FLACMetadataBlock(s) ignored")
	}
	return d.readExtradata(t.stream, flac.StreamInfoSize)
}

// readOpus reads the configuration of Opus. The extradata has the format of the header in Ogg files.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readOpus(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	s := t.stream
	if a.size < 11 || a.size > 1<<30 || s.Extradata != nil {
		return damaged("the Opus configuration is not correct")
	}
	if version := d.r.Byte(); version != 0 {
		return damaged("the version %d of the Opus configuration is not supported", version)
	}
	data, err := d.bytes(a.size - 1)
	if err != nil {
		return err
	}
	header := append([]byte("OpusHead\x01"), data...)
	big, little := binary.BigEndian, binary.LittleEndian
	skip := big.Uint16(header[10:])
	little.PutUint16(header[10:], skip)
	little.PutUint32(header[12:], big.Uint32(header[12:]))
	little.PutUint16(header[16:], big.Uint16(header[16:]))
	const preroll = 80 * 48 // The decoder needs 80 ms before a position.
	s.Extradata, s.InitialPadding, s.SeekPreroll = header, int(skip), preroll
	return nil
}

// readTrueHD reads the configuration of TrueHD.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readTrueHD(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 10 {
		return damaged("the TrueHD configuration is too short")
	}
	info := d.r.Big32()
	rate, s := info>>28, t.stream
	s.FrameSize = 40 << (rate & 7)
	switch {
	case rate == 15:
		s.SampleRate = 0
	case rate&8 != 0:
		s.SampleRate = 44100 << (rate & 7)
	default:
		s.SampleRate = 48000 << (rate & 7)
	}
	// The first field is for 6 channels, and the second field is for 8 channels.
	channels := info & 0x1FFF
	if channels == 0 {
		channels = info >> 15 & 0x1F
	}
	s.Layout = layoutFromBits(channels, trueHDChannels[:])
	return nil
}

// codePoints gives the names of the layouts for the numbers in ISO/IEC 23091-3.
var codePoints = [...]string{
	"", "mono", "stereo", "3.0", "4.0", "5.0(side)", "5.1(side)", "7.1(wide-side)", "", "3.0(back)", "quad(side)", "6.1",
	"7.1", "22.2", "5.1.2", "7.2.3", "5.1.4", "5.1.6", "7.1.6", "7.1.4",
}

// readMPEGH reads the configuration of MPEG-H 3D Audio.
func (d *demuxer) readMPEGH(atom) error {
	t := d.last()
	if t == nil || t.stream.Type != avcodec.Audio || d.r.Byte() != 1 {
		return nil
	}
	s := t.stream
	grade := int(d.r.Byte()) - 1
	s.Profile, s.Level = avcodec.KnownGrade(grade/5), avcodec.KnownGrade(grade%5+1)
	number, size := int(d.r.Byte()), int64(d.r.Big16())
	if size != 0 {
		if err := d.readExtradata(s, size); err != nil {
			return err
		}
	}
	if number == 0 || number >= len(codePoints) {
		d.warn("Unknown referenceChannelLayout value: %d", number)
		return nil
	}
	if name := codePoints[number]; name != "" {
		layout, err := avutil.ParseLayout(name)
		if err != nil {
			return err
		}
		s.Layout = layout
	}
	return nil
}

// readSampleRate reads a sample rate that is too large for the usual field.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readSampleRate(a atom) error {
	t := d.last()
	if t == nil || a.size < 8 {
		return nil
	}
	if t.stream.Type != avcodec.Audio {
		d.warn("'srat' within non-audio sample entry, skip")
		return nil
	}
	if !d.iso {
		d.warn("'srat' within non-isom, skip")
		return nil
	}
	d.r.Skip(4)
	rate := d.r.Big32()
	if rate == 0 || rate > math.MaxInt32 {
		d.warn("ignore invalid sample rate %d in 'srat'", int32(rate))
		return nil
	}
	t.stream.SampleRate = int(rate)
	return nil
}

// readAmbisonics reads the meaning of the channels in a sound field.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readAmbisonics(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 16 {
		return damaged("the SA3D atom is too small")
	}
	r := d.r
	if version := r.Byte(); version != 0 {
		d.warn("Unsupported SA3D box version %d", version)
		return nil
	}
	kind := r.Byte()
	if kind&0x7F != 0 {
		d.warn("Unsupported ambisonic type %d", kind&0x7F)
		return nil
	}
	extra := uint32(kind>>7) * 2 // Two channels that do not turn with the head.
	order := r.Big32()
	if sequence := r.Byte(); sequence != 0 {
		d.warn("Unsupported channel_order %d", sequence)
		return nil
	}
	if normalization := r.Byte(); normalization != 0 {
		d.warn("Unsupported normalization %d", normalization)
		return nil
	}
	count := r.Big32()
	if order > 31 || count != (order+1)*(order+1)+extra {
		d.warn("Invalid number of channels (%d / %d)", int32(count), int32(order))
		return nil
	}
	channels := make([]avutil.Channel, count)
	for i := range channels {
		c := r.Big32()
		switch {
		case c >= count:
			d.warn("Invalid channel index (%d / %d)", c, order)
			return nil
		case c >= count-extra:
			channels[i] = avutil.Channel(c - (count - extra))
		default:
			channels[i] = avutil.ChannelAmbisonic + avutil.Channel(c)
		}
	}
	t.stream.Layout = avutil.OrderedLayout(channels)
	return nil
}

// readNonDiegetic reads the atom that marks audio which does not belong to the scene.
//
// Parameters:
//   - a: the atom.
func (d *demuxer) readNonDiegetic(a atom) error {
	t := d.last()
	if t == nil {
		return nil
	}
	if a.size < 5 {
		return damaged("the SAND atom is empty")
	}
	if version := d.r.Byte(); version != 0 {
		d.warn("Unsupported SAND box version %d", version)
		return nil
	}
	t.stream.Disposition |= avformat.DispositionNonDiegetic
	return nil
}
