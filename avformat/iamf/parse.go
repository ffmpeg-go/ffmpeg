// Parser for the descriptions of immersive audio
// Copyright (c) 2023 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavformat/iamf_parse.c in FFmpeg 9.1.

package iamf

import (
	"math"
	"reflect"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// unitHeaderSize is the largest number of bytes before the contents of a unit.
const unitHeaderSize = 1 + 8*3

// unit is the header of a part of the data.
type unit struct {
	kind         unitKind
	start        int // The number of bytes before the contents.
	size         int // The number of bytes of the contents.
	skip, unused int // The numbers of samples to remove from the start and the end of the decoded audio.
}

// parseUnit reads the header of a unit.
//
// Parameters:
//   - data: the first bytes of the unit.
func parseUnit(data []byte) (u unit, err error) {
	r := bitio.NewReader(data[:min(len(data), unitHeaderSize)])
	u.kind = unitKind(r.Bits(5))
	r.Skip(1) // The unit is a copy of an earlier unit.
	trimmed, extended := r.Flag(), r.Flag()
	leb := func() int { return int(uint32(r.LEB128())) }
	size := leb()
	afterSize := r.Position() / 8
	if trimmed {
		u.unused = leb()
		u.skip = leb()
	}
	if extended {
		length := leb()
		if length > math.MaxInt32/8 {
			return u, damaged("the header of a unit is too long")
		}
		r.Skip(8 * length)
	}
	u.start = r.Position() / 8
	u.size = size - (u.start - afterSize)
	if r.Left() < 0 || size+afterSize > math.MaxInt32 {
		return u, damaged("the header of a unit is not correct")
	}
	if u.size < 0 {
		return u, damaged("a unit is shorter than its header")
	}
	return u, nil
}

// nextUnit reads the header of the next unit. The reader stays before the header.
//
// Parameters:
//   - r: the reader.
//   - limit: the number of bytes that the program can read.
func nextUnit(r *avformat.Reader, limit int) (unit, error) {
	u, err := parseUnit(r.Peek(min(unitHeaderSize, limit)))
	if err == nil && u.size > limit {
		err = damaged("a unit is too long")
	}
	return u, err
}

// ReadDescriptors reads the descriptions before the first data of the streams.
//
// Parameters:
//   - r: the reader.
//   - limit: the number of bytes that the program can read.
func (s *Sequence) ReadDescriptors(r *avformat.Reader, limit int) error {
	for limit > 0 {
		u, err := nextUnit(r, limit)
		if err != nil {
			return err
		}
		if u.kind >= unitParameterBlock && u.kind < unitSequence {
			break
		}
		r.Skip(int64(u.start))
		var read func(*avformat.Reader) error
		switch u.kind {
		case unitCodecConfig:
			read = s.readConfig
		case unitAudioElement:
			read = s.readElement
		case unitMixPresentation:
			read = s.readPresentation
		}
		if read == nil {
			err = r.Skip(int64(u.size))
		} else {
			err = s.readUnit(r, u.size, read)
		}
		if err != nil {
			return err
		}
		if limit -= u.start + u.size; limit < 0 {
			return damaged("the last unit is too long")
		}
	}
	return nil
}

// readUnit reads the contents of a unit.
//
// Parameters:
//   - r: the reader.
//   - size: the number of bytes.
//   - read: a function that reads the values from the contents.
func (s *Sequence) readUnit(r *avformat.Reader, size int, read func(*avformat.Reader) error) error {
	data := avcodec.Packet{}
	if err := r.ReadPacket(&data, size); err != nil {
		return err
	}
	defer data.Release()
	if data.Corrupt {
		return damaged("the file ends in a unit")
	}
	contents := avformat.NewMemoryReader(data.Data)
	if err := read(contents); err != nil {
		return err
	}
	if left := int64(size) - contents.Tell(); left != 0 {
		s.warn("%d bytes at the end of a unit have no use", left)
	}
	return nil
}

// readConfig reads the configuration of a codec.
//
// Parameters:
//   - r: the contents of the unit.
func (s *Sequence) readConfig(r *avformat.Reader) error {
	c := &config{id: r.LEB128()}
	tag := r.Tag()
	c.samples, c.roll = int(r.LEB128()), int(int16(r.Big16()))
	if s.config(c.id) != nil {
		return damaged("two configurations have the number %d", c.id)
	}
	var read func(*avformat.Reader) error
	switch tag {
	case "Opus":
		c.codec, read = avcodec.Opus, c.readOpus
	case "mp4a":
		c.codec, read = avcodec.AAC, c.readAAC
	case "fLaC":
		c.codec, read = avcodec.FLAC, c.readFLAC
	case "ipcm":
		read = c.readPCM
	default:
		read = func(*avformat.Reader) error { return nil }
	}
	if err := read(r); err != nil {
		return err
	}
	if c.samples <= 0 || c.samples > math.MaxInt32 || -c.roll > math.MaxInt32/c.samples {
		return damaged("the size of the frames is not correct")
	}
	s.configs = append(s.configs, c)
	return nil
}

// errConfig is the error for an incorrect configuration of a codec.
var errConfig = damaged("the configuration of a codec is not correct")

// readOpus reads the configuration of Opus.
//
// Parameters:
//   - r: the reader.
func (c *config) readOpus(r *avformat.Reader) error {
	left := int(r.Size() - r.Tell())
	if left < 11 || c.roll >= 0 {
		return errConfig
	}
	c.extradata = append([]byte("OpusHead"), r.Next(left)...)
	c.rate = 48000
	return nil
}

// readAAC reads the configuration of AAC.
//
// Parameters:
//   - r: the reader.
func (c *config) readAAC(r *avformat.Reader) error {
	const (
		decoderConfig   = 4
		decoderSpecific = 5
		mpeg4Audio      = 0x40
		audioStream     = 5
	)
	if kind, _ := isom.ReadDescriptor(r); c.roll >= 0 || kind != decoderConfig || r.Byte() != mpeg4Audio {
		return errConfig
	}
	if stream := r.Byte(); stream>>2 != audioStream || stream>>1&1 != 0 {
		return errConfig
	}
	r.Skip(3 + 4 + 4) // The size of the buffer and the bit rates.
	kind, size := isom.ReadDescriptor(r)
	if kind != decoderSpecific || size <= 0 || int64(size) > r.Size()-r.Tell() {
		return errConfig
	}
	c.extradata = append([]byte(nil), r.Next(size)...)
	parsed, err := mpeg4audio.Parse(c.extradata, true)
	if err != nil {
		return err
	}
	if c.rate = parsed.SampleRate; c.rate <= 0 {
		return errConfig
	}
	return nil
}

// readFLAC reads the configuration of FLAC.
//
// Parameters:
//   - r: the reader.
func (c *config) readFLAC(r *avformat.Reader) error {
	const streamInfoSize = 34
	r.Skip(4) // The header of the block.
	left := int(r.Size() - r.Tell())
	if left < streamInfoSize || c.roll != 0 {
		return errConfig
	}
	c.extradata = append([]byte(nil), r.Next(left)...)
	if c.rate = int(c.extradata[10])<<12 | int(c.extradata[11])<<4 | int(c.extradata[12])>>4; c.rate == 0 {
		return errConfig
	}
	return nil
}

// pcmCodecs contains the codecs for samples without compression. The indexes are the byte order, and the size of a sample.
var pcmCodecs = [2][3]avcodec.ID{{"pcm_s16be", "pcm_s24be", "pcm_s32be"}, {"pcm_s16le", "pcm_s24le", "pcm_s32le"}}

// readPCM reads the configuration of samples without compression.
//
// Parameters:
//   - r: the reader.
func (c *config) readPCM(r *avformat.Reader) error {
	order, size := int(r.Byte()), int(r.Byte())/8-2
	if order > 1 || size < 0 || size > 2 || c.roll != 0 {
		return errConfig
	}
	c.rate, c.codec = int(int32(r.Big32())), pcmCodecs[order][size]
	if c.rate <= 0 || r.Tell() != r.Size() {
		return errConfig
	}
	return nil
}

// setChannels changes the number of channels in the parameters and in the extradata of a stream. Then a decoder can decode the
// stream without the description of the element.
//
// Parameters:
//   - p: the parameters.
//   - layout: the channels.
func setChannels(p *avcodec.Parameters, layout avutil.ChannelLayout) error {
	p.Layout = layout
	channels, data := byte(layout.Channels), p.Extradata
	switch p.ID {
	case avcodec.Opus: // The numbers are big-endian in this format, but little-endian in other formats.
		data[9] = channels
		data[10], data[11] = data[11], data[10]
		data[12], data[13], data[14], data[15] = data[15], data[14], data[13], data[12]
		data[16], data[17] = data[17], data[16]
	case avcodec.AAC:
		r := bitio.NewReader(data)
		if r.Bits(5) == 31 { // The type of the object has more bits.
			r.Skip(6)
		}
		if r.Bits(4) == 15 { // The sample rate has no number.
			r.Skip(24)
		}
		at := r.Position()
		if r.Skip(4); r.Left() < 0 {
			return errConfig
		}
		for i := range 4 {
			mask := byte(0x80) >> (at % 8)
			data[at/8] &^= mask
			if channels>>(3-i)&1 != 0 {
				data[at/8] |= mask
			}
			at++
		}
	case avcodec.FLAC:
		data[12] = data[12]&^0x0E | (channels-1)<<1
	}
	return nil
}

// readElement reads an audio element.
//
// Parameters:
//   - r: the contents of the unit.
func (s *Sequence) readElement(r *avformat.Reader) error {
	e := &element{AudioElement: &iamf.AudioElement{}, id: r.LEB128()}
	if s.element(e.id) != nil {
		return damaged("two audio elements have the number %d", e.id)
	}
	ignore := func() error { r.SeekTo(r.Size()); return nil }
	if e.Kind = iamf.ElementKind(r.Byte() >> 5); e.Kind > iamf.ElementScene {
		return ignore()
	}
	configID := r.LEB128()
	if e.config = s.config(configID); e.config == nil {
		return damaged("there is no configuration with the number %d", configID)
	}
	if e.config.codec == avcodec.None {
		return ignore()
	}
	count := int64(r.LEB128())
	if count == 0 || count > r.Size()-r.Tell() {
		return damaged("the number of streams is not correct")
	}
	e.substreams = make([]substream, count)
	for i := range e.substreams {
		e.substreams[i] = substream{id: r.LEB128(), parameters: avcodec.Parameters{
			Type: avcodec.Audio, ID: e.config.codec, FrameSize: e.config.samples, SampleRate: e.config.rate,
			SeekPreroll: -e.config.roll * e.config.samples, Extradata: append([]byte(nil), e.config.extradata...),
		}}
	}
	if err := s.readElementParameters(r, e); err != nil {
		return err
	}
	readLayers := e.readChannelLayers
	if e.Kind == iamf.ElementScene {
		readLayers = e.readScene
	}
	if err := readLayers(r); err != nil {
		return err
	}
	s.elements = append(s.elements, e)
	return nil
}

// readElementParameters reads the parameters of an audio element.
//
// Parameters:
//   - r: the reader.
//   - e: the element.
func (s *Sequence) readElementParameters(r *avformat.Reader, e *element) (err error) {
	count := r.LEB128()
	if count > 2 || count != 0 && e.Kind == iamf.ElementScene {
		return damaged("the audio element %d has %d parameters", e.id, count)
	}
	for range count {
		kind := iamf.ParameterKind(r.LEB128())
		var target **iamf.Parameter
		switch kind {
		case iamf.ParameterMixGain:
			return damaged("an audio element cannot have a mix gain")
		case iamf.ParameterDemixing:
			target = &e.Demixing
		case iamf.ParameterReconGain:
			target = &e.ReconGain
		default:
			r.Skip(int64(r.LEB128()))
			continue
		}
		if *target != nil {
			return damaged("the audio element %d has the same parameter two times", e.id)
		}
		if *target, err = s.readDefinition(r, kind, e, e.config); err != nil {
			return err
		}
	}
	return nil
}

// durations contains the times of the blocks of a parameter.
type durations struct {
	total    uint32
	constant uint32
	count    uint32 // The number of the blocks.
}

// readDurations reads the times of the blocks of a parameter.
//
// Parameters:
//   - r: the reader.
//   - c: the configuration that gives the largest duration. It can be nil.
//   - rate: the number of time units in one second.
func readDurations(r *avformat.Reader, c *config, rate uint32) (d durations, err error) {
	d.total = r.LEB128()
	if d.total == 0 || c != nil && int64(d.total) > avutil.Rescale(int64(c.samples), int64(c.rate), int64(rate), avutil.RoundNearest) {
		return d, damaged("the duration of a parameter is not correct")
	}
	if d.constant = r.LEB128(); d.constant == 0 {
		d.count = r.LEB128()
	} else if d.constant > d.total {
		return d, damaged("the duration of a block is not correct")
	} else {
		d.count = d.total / d.constant
	}
	const most = 1 << 20 // A damaged file can have a number that is too large for the memory.
	if d.count > min(d.total, most) {
		return d, damaged("a parameter has too many blocks")
	}
	return d, nil
}

// blockDuration reads or calculates the duration of a block.
//
// Parameters:
//   - r: the reader.
//   - i: the number of the block.
//   - used: the duration of the blocks before it. The function adds the duration of the block.
//   - stored: the file contains the durations of blocks that are not constant.
func (d *durations) blockDuration(r *avformat.Reader, i int, used *uint32, stored bool) (uint32, error) {
	duration := d.constant
	switch {
	case d.constant == 0 && stored:
		if duration = r.LEB128(); duration > d.total-*used {
			return 0, damaged("the durations of the blocks are not correct")
		}
	case i == int(d.count)-1:
		duration = d.total - uint32(i)*d.constant
	}
	*used += duration
	return duration, nil
}

// readDefinition reads the definition of a parameter.
//
// Parameters:
//   - r: the reader.
//   - kind: the purpose of the parameter.
//   - e: the audio element, or nil if the parameter applies to a sum of elements.
//   - c: the configuration of the codec.
func (s *Sequence) readDefinition(r *avformat.Reader, kind iamf.ParameterKind, e *element, c *config) (*iamf.Parameter, error) {
	id, rate := r.LEB128(), r.LEB128()
	if rate == 0 {
		return nil, damaged("the parameter %d has no rate", id)
	}
	complete := r.Byte()>>7 == 0
	var d durations
	var err error
	if complete {
		if d, err = readDurations(r, c, rate); err != nil {
			return nil, err
		}
	}
	p := iamf.NewParameter(kind, int(d.count))
	p.ID, p.Rate, p.Duration, p.ConstantDuration = id, rate, d.total, d.constant
	used := uint32(0)
	for i := range p.Blocks {
		block := &p.Blocks[i]
		if block.Duration, err = d.blockDuration(r, i, &used, true); err != nil {
			return nil, err
		}
		if v, isDemixing := block.Values.(*iamf.Demixing); isDemixing {
			v.Mode = uint32(r.Byte() >> 5)
			e.DefaultWeight = uint32(r.Byte() >> 4)
		}
	}
	if used != d.total {
		return nil, damaged("the durations of the blocks of the parameter %d are not correct", id)
	}
	if known := s.definition(id); known == nil {
		s.definitions = append(s.definitions, &definition{p, e, complete})
	} else if !reflect.DeepEqual(known.Parameter, p) {
		return nil, damaged("the definitions of the parameter %d are different", id)
	}
	return p, nil
}

// signed88 reads a gain with 8 bits before the point and 8 bits after the point.
//
// Parameters:
//   - r: the reader.
func signed88(r *avformat.Reader) avutil.Rational {
	return avutil.Rational{Num: int(int16(r.Big16())), Den: 1 << 8}
}

// readChannelLayers reads the layers of an element for loudspeakers.
//
// Parameters:
//   - r: the reader.
func (e *element) readChannelLayers(r *avformat.Reader) error {
	count := int(r.Byte() >> 5)
	if count > 6 || count == 0 {
		return damaged("an audio element has %d layers", count)
	}
	used := 0 // The number of the next stream.
	var known []avutil.Channel
	var before avutil.ChannelLayout
	for i := range count {
		layer := iamf.NewLayer()
		flags := r.Byte()
		number := int(flags >> 4)
		layer.ReconGain = flags>>2&1 != 0
		streams := layerStreams{count: int(r.Byte()), coupled: int(r.Byte())}
		if streams.count == 0 || streams.coupled > streams.count || streams.count+used > len(e.substreams) {
			return damaged("the number of streams in a layer is not correct")
		}
		if flags>>3&1 != 0 {
			layer.GainChannels = iamf.GainChannels(r.Byte() >> 2)
			layer.OutputGain = signed88(r)
		}
		full, err := readLayout(r, number, i)
		if err != nil {
			return err
		}
		mask, channels := full.Mask, full.Channels
		if i > 0 {
			previous := channelMask(before)
			// If the first layer is mono, the second layer can be without the center channel.
			if before.Channels == 1 {
				known = known[:0]
			} else if mask&previous != previous {
				return damaged("a layer does not have the channels of the layer before it")
			}
			mask &^= previous
			if channels -= before.Channels; channels <= 0 {
				return damaged("a layer has no new channels")
			}
		}
		if channels != streams.count+streams.coupled {
			return damaged("the number of channels in a layer is not correct")
		}
		for j := range streams.count {
			layout := avutil.Mono
			if j < streams.coupled {
				layout = avutil.Stereo
			}
			if err := setChannels(&e.substreams[used].parameters, layout); err != nil {
				return err
			}
			used++
		}
		known = appendLayer(known, mask, streams)
		if len(known) != full.Channels {
			return damaged("the channels of a layer are not correct")
		}
		layer.Layout = avutil.OrderedLayout(known)
		before = layer.Layout
		e.Layers, e.layers = append(e.Layers, layer), append(e.layers, streams)
	}
	if used != len(e.substreams) {
		return damaged("some streams have no layer")
	}
	return nil
}

// readLayout finds the channel layout of a layer.
//
// Parameters:
//   - r: the reader.
//   - number: the number of the layout.
//   - layer: the number of the layer.
func readLayout(r *avformat.Reader, number, layer int) (l avutil.ChannelLayout, err error) {
	if number < len(scalableLayouts) {
		return scalableLayouts[number], nil
	}
	if number == expandedLayout {
		if layer > 0 {
			return l, damaged("an element with more than one layer has an incorrect layout")
		}
		if number = int(r.Byte()); number < len(expandedLayouts) {
			return expandedLayouts[number], nil
		}
	}
	return l, damaged("the channel layout %d is not known", number)
}

// pairs contains the channels that can be in one stream, in the order of the streams.
var pairs = [][2]avutil.Channel{{0, 1}, {6, 7}, {9, 10}, {4, 5}, {12, 14}, {36, 37}, {15, 17}}

// appendLayer adds the channels of a layer to a list, in the order of the streams.
//
// Parameters:
//   - channels: the list.
//   - mask: the new channels.
//   - streams: the number of streams in the layer.
func appendLayer(channels []avutil.Channel, mask uint64, streams layerStreams) []avutil.Channel {
	// The function adds one more pair, because the second layer has no center channel if the first layer is mono.
	for range streams.coupled + 1 {
		for _, pair := range pairs {
			if both := uint64(1)<<pair[0] | uint64(1)<<pair[1]; mask&both != 0 {
				channels = append(channels, pair[:]...)
				mask &^= both
				break
			}
		}
	}
	const center, lowFrequency = 2, 3
	if streams.count > streams.coupled {
		for _, c := range []avutil.Channel{center, lowFrequency} {
			if mask>>c&1 != 0 {
				channels = append(channels, c)
			}
		}
	}
	return channels
}

// readScene reads the layer of a sound field.
//
// Parameters:
//   - r: the reader.
func (e *element) readScene(r *avformat.Reader) error {
	layer := iamf.NewLayer()
	mode := r.LEB128()
	layer.AmbisonicsMode = iamf.AmbisonicsMode(mode)
	channels, streams := int(r.Byte()), layerStreams{count: int(r.Byte())}
	side := 1 // The number of the components is a square, because some components are missing if not.
	for side*side < channels {
		side++
	}
	if mode > 1 || channels == 0 || side*side != channels || streams.count != len(e.substreams) {
		return damaged("the description of a sound field is not correct")
	}
	list := make([]avutil.Channel, channels)
	for i := range list {
		list[i] = avutil.ChannelAmbisonic + avutil.Channel(i)
	}
	if layer.AmbisonicsMode == iamf.AmbisonicsProjection {
		streams.coupled = int(r.Byte())
		layer.Matrix = make([]avutil.Rational, (streams.count+streams.coupled)*channels)
		for i := range layer.Matrix {
			layer.Matrix[i] = avutil.Rational{Num: int(int16(r.Big16())), Den: 1 << 15}
		}
	} else {
		for i := range list {
			list[i] = avutil.ChannelAmbisonic + avutil.Channel(r.Byte())
		}
	}
	for i := range e.substreams {
		layout := avutil.Mono
		if i < streams.coupled {
			layout = avutil.Stereo
		}
		if err := setChannels(&e.substreams[i].parameters, layout); err != nil {
			return err
		}
	}
	layer.Layout = avutil.OrderedLayout(list)
	e.Layers, e.layers = []*iamf.Layer{layer}, []layerStreams{streams}
	return nil
}

// readLabel reads a text that ends with a zero.
//
// Parameters:
//   - r: the reader.
func readLabel(r *avformat.Reader) (string, error) {
	const longest = 128 // This includes the zero.
	var text []byte
	for range longest {
		c := r.Byte()
		if c == 0 {
			break
		}
		text = append(text, c)
	}
	if r.EOF() {
		return "", damaged("a text is not complete")
	}
	return string(text[:min(len(text), longest-1)]), nil
}

// readAnnotations reads a description for each language.
//
// Parameters:
//   - r: the reader.
//   - languages: the languages.
//   - annotations: the descriptions.
func readAnnotations(r *avformat.Reader, languages []string, annotations *avutil.Dict) error {
	for _, language := range languages {
		text, err := readLabel(r)
		if err != nil {
			return err
		}
		if _, found := annotations.Get(language); !found {
			annotations.Set(language, text)
		}
	}
	return nil
}

// readPresentation reads a mix presentation.
//
// Parameters:
//   - r: the contents of the unit.
func (s *Sequence) readPresentation(r *avformat.Reader) error {
	p := &presentation{&iamf.MixPresentation{}, r.LEB128()}
	for _, other := range s.presentations {
		if other.id == p.id {
			return damaged("two mix presentations have the number %d", p.id)
		}
	}
	count := int64(r.LEB128())
	if count > r.Size()-r.Tell() {
		return damaged("a mix presentation has too many languages")
	}
	languages := make([]string, count)
	for i := range languages {
		var err error
		if languages[i], err = readLabel(r); err != nil {
			return err
		}
	}
	if err := readAnnotations(r, languages, &p.Annotations); err != nil {
		return err
	}
	submixes := r.LEB128()
	if submixes == 0 {
		return damaged("the mix presentation %d is empty", p.id)
	}
	var c *config // The configuration with the longest frames.
	for range submixes {
		submix := iamf.NewSubmix()
		if err := s.readSubmix(r, submix, languages, &c); err != nil {
			return err
		}
		p.Submixes = append(p.Submixes, submix)
	}
	s.presentations = append(s.presentations, p)
	return nil
}

// readSubmix reads one sum of audio elements.
//
// Parameters:
//   - r: the reader.
//   - submix: the result.
//   - languages: the languages of the descriptions.
//   - longest: the configuration with the longest frames in the presentation. The function updates it.
func (s *Sequence) readSubmix(r *avformat.Reader, submix *iamf.Submix, languages []string, longest **config) (err error) {
	count := r.LEB128()
	if count == 0 {
		return damaged("a sum has no audio elements")
	}
	for range count {
		e := iamf.NewSubmixElement(r.LEB128())
		source := s.element(e.Element)
		if source == nil {
			return damaged("there is no audio element with the number %d", e.Element)
		}
		if err := readAnnotations(r, languages, &e.Annotations); err != nil {
			return err
		}
		e.Headphones = iamf.HeadphonesMode(r.Byte() >> 6)
		r.Skip(int64(r.LEB128())) // An extension.
		if e.Gain, err = s.readDefinition(r, iamf.ParameterMixGain, source, source.config); err != nil {
			return err
		}
		e.DefaultGain = signed88(r)
		if c := *longest; c == nil ||
			int64(source.config.samples) > avutil.Rescale(int64(c.samples), int64(c.rate), int64(source.config.rate), avutil.RoundNearest) {
			*longest = source.config
		}
		submix.Elements = append(submix.Elements, e)
	}
	if submix.Output, err = s.readDefinition(r, iamf.ParameterMixGain, nil, *longest); err != nil {
		return err
	}
	submix.DefaultGain = signed88(r)
	for range r.LEB128() {
		l, err := readSubmixLayout(r)
		if err != nil {
			return err
		}
		submix.Layouts = append(submix.Layouts, l)
	}
	return nil
}

// readSubmixLayout reads the loudness on a system of loudspeakers.
//
// Parameters:
//   - r: the reader.
func readSubmixLayout(r *avformat.Reader) (*iamf.SubmixLayout, error) {
	l := iamf.NewSubmixLayout()
	flags := r.Byte()
	switch l.Kind = iamf.LayoutKind(flags >> 6); l.Kind {
	case iamf.LayoutLoudspeakers:
		system := int(flags >> 2 & 15)
		if system >= len(soundSystems) {
			return nil, damaged("the system of loudspeakers %d is not known", system)
		}
		l.System = soundSystems[system]
	case iamf.LayoutBinaural:
		l.System = scalableLayouts[len(scalableLayouts)-1]
	default:
		return nil, damaged("the layout type %d of a sum is not known", l.Kind)
	}
	info := r.Byte()
	l.IntegratedLoudness, l.DigitalPeak = signed88(r), signed88(r)
	if info&1 != 0 {
		l.TruePeak = signed88(r)
	}
	if info&2 != 0 {
		for range r.Byte() {
			switch anchor, loudness := r.Byte(), signed88(r); anchor {
			case anchorDialogue:
				l.DialogueLoudness = loudness
			case 0, anchorAlbum:
				l.AlbumLoudness = loudness
			}
		}
	}
	if info&0xFC != 0 {
		r.Skip(int64(r.LEB128()))
	}
	return l, nil
}
