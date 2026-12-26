// Writer for the descriptions and the data of immersive audio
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

// Ported to Go from libavformat/iamf_writer.c in FFmpeg 9.1.

package iamf

import (
	"bytes"
	"math"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
)

// Tags contains the codes of the codecs that immersive audio can use.
var Tags = avformat.ParseTags(`aac: mp4a
flac: fLaC
opus: Opus
pcm_s16le: ipcm
pcm_s16be: ipcm
pcm_s24le: ipcm
pcm_s24be: ipcm
pcm_s32le: ipcm
pcm_s32be: ipcm
`)

// flacTag and pcmTag are the codes of the codecs that have no errors, thus they need no gain to correct errors.
var (
	flacTag = avformat.MakeTag("fLaC")
	pcmTag  = avformat.MakeTag("ipcm")
)

// setExtradata converts the extradata of a stream to the configuration of immersive audio.
//
// Parameters:
//   - extradata: the extradata.
func (c *config) setExtradata(extradata []byte) error {
	data := bytes.Clone(extradata)
	switch c.codec {
	case avcodec.Opus: // The numbers are little-endian in the extradata, but big-endian in the configuration.
		if len(data) != 19 {
			return damaged("the extradata of an Opus stream is not correct")
		}
		data = data[8:]
		data[1] = 2 // The number of channels.
		data[2], data[3] = data[3], data[2]
		data[4], data[5], data[6], data[7] = data[7], data[6], data[5], data[4]
		data[8], data[9] = 0, 0 // The gain.
	case avcodec.FLAC:
		if len(data) < 13 {
			return damaged("the extradata of a FLAC stream is not correct")
		}
		data[12] = data[12]&^0x0E | 1<<1 // The number of channels is 2.
	}
	c.extradata = data
	return nil
}

// addConfig adds the configuration for a stream.
//
// Parameters:
//   - s: the stream.
//
// The result can be a configuration that the sequence already has.
func (s *Sequence) addConfig(stream *avformat.Stream) (*config, error) {
	if stream.FrameSize == 0 {
		return nil, damaged("the stream %d has no frame size", stream.Code)
	}
	c := &config{codec: stream.ID, tag: stream.Tag, rate: stream.SampleRate, samples: stream.FrameSize}
	switch stream.ID {
	case avcodec.Opus:
		c.rate = 48000
		c.samples = int(avutil.Rescale(int64(stream.FrameSize), 48000, int64(stream.SampleRate), avutil.RoundNearest))
		if c.samples != 0 {
			const preRoll = 3840 // The number of samples that the decoder needs before the start.
			c.roll = -(preRoll + c.samples - 1) / c.samples
		}
	case avcodec.AAC:
		c.roll = -1
	}
	if len(stream.Extradata) != 0 {
		if err := c.setExtradata(stream.Extradata); err != nil {
			return nil, err
		}
	}
	if len(s.configs) != 0 { // FFmpeg compares the number also, thus only the first configuration can be equal.
		first := *s.configs[0]
		if first.codec == c.codec && first.tag == c.tag && first.samples == c.samples && first.roll == c.roll && first.rate == c.rate &&
			bytes.Equal(first.extradata, c.extradata) {
			return s.configs[0], nil
		}
	}
	c.id = uint32(len(s.configs))
	s.configs = append(s.configs, c)
	return c, nil
}

// addDefinition adds the definition of a parameter, if the sequence does not have it.
//
// Parameters:
//   - p: the parameter. The function sets the fields that are zero.
//   - e: the audio element, or nil if the parameter does not apply to only one element.
func (s *Sequence) addDefinition(p *iamf.Parameter, e *element) error {
	if s.definition(p.ID) != nil {
		return nil
	}
	if e != nil {
		c := e.config
		if p.Rate == 0 {
			p.Rate = uint32(c.rate)
		}
		duration := uint32(avutil.Rescale(int64(c.samples), int64(p.Rate), int64(c.rate), avutil.RoundNearest))
		if p.Duration == 0 {
			p.Duration = duration
		}
		if p.ConstantDuration == 0 {
			p.ConstantDuration = duration
		}
	}
	if p.Rate == 0 {
		return damaged("the parameter %d has no rate", p.ID)
	}
	s.definitions = append(s.definitions, &definition{p, e, p.Duration != 0})
	return nil
}

// layoutNumber returns the numbers of a channel layout in the file. The second number is negative if it is not necessary.
//
// Parameters:
//   - layout: the channels.
//
// The result known is false if the format has no number for the layout.
func layoutNumber(layout avutil.ChannelLayout) (number, expanded int, known bool) {
	mask := channelMask(layout)
	sameChannels := func(other avutil.ChannelLayout) bool { return channelMask(other) == mask }
	for _, list := range [][]avutil.ChannelLayout{scalableLayouts, expandedLayouts} {
		if number = slices.Index(list, layout); number < 0 {
			number = slices.IndexFunc(list, sameChannels)
		}
		if number >= 0 {
			if len(list) == len(scalableLayouts) {
				return number, -1, true
			}
			return expandedLayout, number, true
		}
	}
	return 0, 0, false
}

// groupStreams returns the streams of a group.
//
// Parameters:
//   - g: the group.
func groupStreams(g *avformat.StreamGroup) (streams []*avformat.Stream, err error) {
	for _, entry := range g.Entries {
		if entry.Stream == nil {
			return nil, damaged("the group %d contains a different group", g.Code)
		}
		streams = append(streams, entry.Stream)
	}
	if len(streams) == 0 {
		return nil, damaged("the group %d has no streams", g.Code)
	}
	return streams, nil
}

// checkLayers examines if the format can have the layers of an element.
//
// Parameters:
//   - e: the element.
//   - streams: the streams of the element.
func checkLayers(e *iamf.AudioElement, streams []*avformat.Stream) error {
	if len(e.Layers) == 0 {
		return damaged("an audio element has no layers")
	}
	if e.Kind == iamf.ElementScene {
		if first := e.Layers[0].Layout; len(e.Layers) != 1 || first.Mask != 0 || first.Order == "" {
			return damaged("a sound field must have one layer with components of the sound field")
		}
		for _, s := range streams {
			if s.Layout.Channels > 1 {
				return damaged("the stream %d of a sound field has more than one channel", s.Index)
			}
		}
		return nil
	}
	for i, layer := range e.Layers {
		if _, _, known := layoutNumber(layer.Layout); !known {
			return damaged("the format does not support the channel layout %s", layer.Layout)
		}
		if i == 0 {
			continue
		}
		previous := e.Layers[i-1].Layout
		if mask := channelMask(previous); channelMask(layer.Layout)&mask != mask || layer.Layout.Channels <= previous.Channels {
			return damaged("the channel layout %s cannot be after the channel layout %s", layer.Layout, previous)
		}
	}
	return nil
}

// AddElement adds an audio element for a file that the program writes.
//
// Parameters:
//   - g: the group with the streams of the element.
//   - parameters: the parameters of the group.
func (s *Sequence) AddElement(g *avformat.StreamGroup, parameters *iamf.AudioElement) error {
	streams, err := groupStreams(g)
	if err != nil {
		return err
	}
	if err := checkLayers(parameters, streams); err != nil {
		return err
	}
	e := &element{AudioElement: parameters, id: uint32(g.Code)}
	if s.element(e.id) != nil {
		return damaged("two audio elements have the number %d", e.id)
	}
	if e.config, err = s.addConfig(streams[0]); err != nil {
		return err
	}
	for _, stream := range streams {
		id := uint32(stream.Code)
		if slices.ContainsFunc(e.substreams, func(other substream) bool { return other.id == id }) {
			return damaged("two streams have the number %d", id)
		}
		e.substreams = append(e.substreams, substream{id: id})
	}

	// Divide the streams between the layers.
	before := 0
	for i, layer := range parameters.Layers {
		var in layerStreams
		channels := layer.Layout.Channels - before
		for channels > 0 && len(streams) > 0 {
			in.count++
			if streams[0].Layout.Channels == 2 {
				in.coupled++
			}
			channels -= streams[0].Layout.Channels
			streams = streams[1:]
		}
		if channels != 0 {
			return damaged("the streams of the layer %d of the group %d do not have the correct number of channels", i, g.Index)
		}
		before = layer.Layout.Channels
		e.layers = append(e.layers, in)
	}
	for _, p := range []*iamf.Parameter{parameters.Demixing, parameters.ReconGain} {
		if p == nil {
			continue
		}
		if len(p.Blocks) != 1 {
			return damaged("a parameter of the group %d does not have one block", g.Index)
		}
		if err := s.addDefinition(p, e); err != nil {
			return err
		}
	}
	s.elements = append(s.elements, e)
	return nil
}

// AddPresentation adds a mix presentation for a file that the program writes.
//
// Parameters:
//   - g: the group with the streams of the presentation.
//   - parameters: the parameters of the group.
func (s *Sequence) AddPresentation(g *avformat.StreamGroup, parameters *iamf.MixPresentation) error {
	if _, err := groupStreams(g); err != nil {
		return err
	}
	p := &presentation{parameters, uint32(g.Code)}
	for _, other := range s.presentations {
		if other.id == p.id {
			return damaged("two mix presentations have the number %d", p.id)
		}
	}
	for _, submix := range p.Submixes {
		gains := []*iamf.Parameter{submix.Output}
		for _, e := range submix.Elements {
			gains = append(gains, e.Gain)
			if s.element(e.Element) == nil {
				return damaged("there is no audio element with the number %d", e.Element)
			}
		}
		for _, gain := range gains {
			if gain == nil {
				return damaged("a gain of the mix presentation %d is missing", p.id)
			}
			if err := s.addDefinition(gain, nil); err != nil {
				return err
			}
		}
	}
	s.presentations = append(s.presentations, p)
	return nil
}

// writeUnit writes a unit.
//
// Parameters:
//   - w: the writer.
//   - kind: the type of the unit.
//   - contents: a writer with the contents.
func writeUnit(w *avformat.Writer, kind unitKind, contents *avformat.Writer) {
	w.Byte(byte(kind) << 3)
	w.LEB128(uint32(len(contents.Contents())))
	w.Write(contents.Contents())
}

// WriteDescriptors writes the descriptions that are before the data of the streams.
//
// Parameters:
//   - w: the writer.
func (s *Sequence) WriteDescriptors(w *avformat.Writer) error {
	profile := byte(0)
	if len(s.elements) > 1 {
		profile = 1
	}
	contents := avformat.NewMemoryWriter()
	contents.WriteString("iamf")
	contents.Write([]byte{profile, profile})
	writeUnit(w, unitSequence, contents)
	for _, c := range s.configs {
		contents.Reset()
		if err := c.write(contents); err != nil {
			return err
		}
		writeUnit(w, unitCodecConfig, contents)
	}
	for _, e := range s.elements {
		contents.Reset()
		if err := s.writeElement(contents, e); err != nil {
			return err
		}
		writeUnit(w, unitAudioElement, contents)
	}
	for _, p := range s.presentations {
		contents.Reset()
		if err := s.writePresentation(contents, p); err != nil {
			return err
		}
		writeUnit(w, unitMixPresentation, contents)
	}
	return nil
}

// write writes the configuration of the codec.
//
// Parameters:
//   - w: the writer.
func (c *config) write(w *avformat.Writer) error {
	w.LEB128(c.id)
	w.Uint32(c.tag)
	w.LEB128(uint32(c.samples))
	w.Big16(uint16(c.roll))
	switch c.codec {
	case avcodec.Opus:
		w.Write(c.extradata)
	case avcodec.AAC:
		return damaged("the program cannot write AAC streams")
	case avcodec.FLAC:
		w.Byte(0x80) // The last block, which has the type STREAMINFO.
		w.Big24(uint32(len(c.extradata)))
		w.Write(c.extradata)
	}
	for order, sizes := range pcmCodecs {
		if i := slices.Index(sizes[:], c.codec); i >= 0 {
			w.Byte(byte(order))
			w.Byte(byte(16 + 8*i))
			w.Big32(uint32(c.rate))
		}
	}
	return nil
}

// scaled converts a fraction to an integer of 16 bits.
//
// Parameters:
//   - r: the fraction.
//   - one: the integer for the value 1.
func scaled(r avutil.Rational, one int64) uint16 {
	v := avutil.Rescale(int64(r.Num), one, int64(r.Den), avutil.RoundNearest)
	return uint16(int16(min(max(v, math.MinInt16), math.MaxInt16)))
}

// gainScale is the integer for the gain 1.
const gainScale = 1 << 8

// writeDefinition writes the definition of a parameter.
//
// Parameters:
//   - w: the writer.
//   - id: the number of the parameter.
func (s *Sequence) writeDefinition(w *avformat.Writer, id uint32) {
	p := s.definition(id)
	w.LEB128(p.ID)
	w.LEB128(p.Rate)
	if p.Duration == 0 {
		w.Byte(1 << 7)
		return
	}
	w.Byte(0)
	w.LEB128(p.Duration)
	w.LEB128(p.ConstantDuration)
	if p.ConstantDuration == 0 {
		w.LEB128(uint32(len(p.Blocks)))
		for _, block := range p.Blocks {
			w.LEB128(block.Duration)
		}
	}
}

// parameterKinds returns the parameters that an element must have in the file. The result has one bit for each parameter, and
// the number of the bit is one less than the [iamf.ParameterKind].
//
// Parameters:
//   - e: the element.
func parameterKinds(e *element) (kinds uint, err error) {
	const demixing, reconGain = 1, 2
	if e.Kind == iamf.ElementScene {
		return 0, nil
	}
	kinds = demixing
	single := len(e.Layers) == 1
	first, _, _ := layoutNumber(e.Layers[0].Layout)
	switch {
	case first == expandedLayout && !single:
		return 0, damaged("the audio element %d cannot have more than one layer", e.id)
	case first == expandedLayout, single && (first == 0 || first == 1 || first == 8): // Mono, stereo and 3.1.2.
		kinds = 0
	}
	if !single && e.config.tag != flacTag && e.config.tag != pcmTag {
		kinds |= reconGain
	}
	if kinds&demixing != 0 && e.Demixing == nil {
		last, _, _ := layoutNumber(e.Layers[len(e.Layers)-1].Layout)
		if !single && (last == 3 || last == 4 || last == 6 || last == 7) { // The layouts 5.1 and 7.1 with channels at the top.
			return 0, damaged("the audio element %d has no parameter for the demixing", e.id)
		}
		kinds &^= demixing
	}
	if kinds&reconGain != 0 && e.ReconGain == nil {
		return 0, damaged("the audio element %d has no parameter for the gains that correct errors", e.id)
	}
	return kinds, nil
}

// writeElement writes an audio element.
//
// Parameters:
//   - w: the writer.
//   - e: the element.
func (s *Sequence) writeElement(w *avformat.Writer, e *element) error {
	kinds, err := parameterKinds(e)
	if err != nil {
		return err
	}
	w.LEB128(e.id)
	w.Byte(byte(e.Kind) << 5)
	w.LEB128(e.config.id)
	w.LEB128(uint32(len(e.substreams)))
	for _, stream := range e.substreams {
		w.LEB128(stream.id)
	}
	w.LEB128(uint32(bits.OnesCount(kinds)))
	if kinds&1 != 0 {
		w.LEB128(uint32(iamf.ParameterDemixing))
		s.writeDefinition(w, e.Demixing.ID)
		w.Byte(byte(e.Demixing.Blocks[0].Values.(*iamf.Demixing).Mode << 5))
		w.Byte(byte(e.DefaultWeight << 4))
	}
	if kinds&2 != 0 {
		w.LEB128(uint32(iamf.ParameterReconGain))
		s.writeDefinition(w, e.ReconGain.ID)
	}
	if e.Kind == iamf.ElementScene {
		return e.writeScene(w)
	}
	e.writeChannelLayers(w)
	return nil
}

// writeChannelLayers writes the layers of an element for loudspeakers.
//
// Parameters:
//   - w: the writer.
func (e *element) writeChannelLayers(w *avformat.Writer) {
	w.Byte(byte(len(e.Layers)) << 5)
	for i, layer := range e.Layers {
		number, expanded, _ := layoutNumber(layer.Layout)
		flags := byte(number) << 4
		if layer.GainChannels != 0 {
			flags |= 1 << 3
		}
		if layer.ReconGain {
			flags |= 1 << 2
		}
		w.Write([]byte{flags, byte(e.layers[i].count), byte(e.layers[i].coupled)})
		if layer.GainChannels != 0 {
			w.Byte(byte(layer.GainChannels) << 2)
			w.Big16(scaled(layer.OutputGain, gainScale))
		}
		if expanded >= 0 {
			w.Byte(byte(expanded))
		}
	}
}

// writeScene writes the layer of a sound field.
//
// Parameters:
//   - w: the writer.
func (e *element) writeScene(w *avformat.Writer) error {
	streams, layer := e.layers[0], e.Layers[0]
	if len(e.substreams) != streams.count {
		return damaged("the number of streams of a sound field is not correct")
	}
	w.LEB128(uint32(layer.AmbisonicsMode))
	w.Byte(byte(layer.Layout.Channels))
	w.Byte(byte(streams.count))
	if layer.AmbisonicsMode == iamf.AmbisonicsMono {
		for _, c := range layer.Layout.List() {
			w.Byte(byte(c)) // The low bits are the number of the component.
		}
		return nil
	}
	if len(layer.Matrix) != (streams.count+streams.coupled)*layer.Layout.Channels {
		return damaged("the size of the matrix of a sound field is not correct")
	}
	w.Byte(byte(streams.coupled))
	for _, v := range layer.Matrix {
		w.Big16(scaled(v, 1<<15))
	}
	return nil
}

// writeText writes a text and a zero.
//
// Parameters:
//   - w: the writer.
//   - text: the text.
func writeText(w *avformat.Writer, text string) {
	w.WriteString(text)
	w.Byte(0)
}

// writePresentation writes a mix presentation.
//
// Parameters:
//   - w: the writer.
//   - p: the presentation.
func (s *Sequence) writePresentation(w *avformat.Writer, p *presentation) error {
	w.LEB128(p.id)
	w.LEB128(uint32(p.Annotations.Len()))
	for language := range p.Annotations.All() {
		writeText(w, language)
	}
	for _, text := range p.Annotations.All() {
		writeText(w, text)
	}
	w.LEB128(uint32(len(p.Submixes)))
	for _, submix := range p.Submixes {
		w.LEB128(uint32(len(submix.Elements)))
		for _, e := range submix.Elements {
			if e.Annotations.Len() != p.Annotations.Len() {
				return damaged("the audio element %d and its mix presentation have different languages", e.Element)
			}
			w.LEB128(e.Element)
			for _, text := range e.Annotations.All() {
				writeText(w, text)
			}
			w.Byte(byte(e.Headphones) << 6)
			w.LEB128(0) // The size of the extension.
			s.writeDefinition(w, e.Gain.ID)
			w.Big16(scaled(e.DefaultGain, gainScale))
		}
		s.writeDefinition(w, submix.Output.ID)
		w.Big16(scaled(submix.DefaultGain, gainScale))
		w.LEB128(uint32(len(submix.Layouts)))
		for _, l := range submix.Layouts {
			if err := writeSubmixLayout(w, l); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeSubmixLayout writes the loudness on a system of loudspeakers.
//
// Parameters:
//   - w: the writer.
//   - l: the loudness.
func writeSubmixLayout(w *avformat.Writer, l *iamf.SubmixLayout) error {
	flags := byte(l.Kind) << 6
	if l.Kind == iamf.LayoutLoudspeakers {
		system := slices.Index(soundSystems, l.System)
		if system < 0 {
			return damaged("the format does not support the system of loudspeakers %s", l.System)
		}
		flags |= byte(system) << 2
	}
	w.Byte(flags)

	info := byte(0)
	if l.TruePeak.Num != 0 {
		info |= 1
	}
	anchors := avformat.NewMemoryWriter()
	count := byte(0)
	for i, loudness := range []avutil.Rational{l.DialogueLoudness, l.AlbumLoudness} {
		if loudness.Num != 0 {
			anchors.Byte(byte(anchorDialogue + i))
			anchors.Big16(scaled(loudness, gainScale))
			count++
			info |= 2
		}
	}
	w.Byte(info)
	w.Big16(scaled(l.IntegratedLoudness, gainScale))
	w.Big16(scaled(l.DigitalPeak, gainScale))
	if info&1 != 0 {
		w.Big16(scaled(l.TruePeak, gainScale))
	}
	if count != 0 {
		w.Byte(count)
		w.Write(anchors.Contents())
	}
	return nil
}

// WriteParameters writes the values of the parameters that a packet has as side data.
//
// Parameters:
//   - w: the writer.
//   - p: the packet.
func (s *Sequence) WriteParameters(w *avformat.Writer, p *avcodec.Packet) error {
	for _, kind := range sideKinds {
		data := p.SideData.Get(kind)
		if data == nil {
			continue
		}
		parameter, correct := iamf.Unpack(data)
		if !correct {
			return damaged("the side data of a packet is not correct")
		}
		if err := s.writeBlock(w, parameter); err != nil {
			return err
		}
	}
	return nil
}

// writeBlock writes the values of a parameter.
//
// Parameters:
//   - w: the writer.
//   - p: the parameter.
func (s *Sequence) writeBlock(w *avformat.Writer, p *iamf.Parameter) error {
	known := s.definition(p.ID)
	if known == nil || known.Kind != p.Kind {
		return damaged("a packet has values for the parameter %d, but the file has no correct definition", p.ID)
	}
	contents := avformat.NewMemoryWriter()
	contents.LEB128(p.ID)
	if !known.complete {
		contents.LEB128(p.Duration)
		contents.LEB128(p.ConstantDuration)
		if p.ConstantDuration == 0 {
			contents.LEB128(uint32(len(p.Blocks)))
		}
	}
	for _, block := range p.Blocks {
		if !known.complete && p.ConstantDuration == 0 {
			contents.LEB128(block.Duration)
		}
		switch v := block.Values.(type) {
		case *iamf.MixGain:
			writeGain(contents, v)
		case *iamf.Demixing:
			contents.Byte(byte(v.Mode << 5))
		case *iamf.ReconGain:
			if known.element == nil {
				return damaged("the parameter %d has no audio element", p.ID)
			}
			known.element.writeReconGain(contents, v)
		}
	}
	writeUnit(w, unitParameterBlock, contents)
	return nil
}

// writeGain writes the gain for a mix.
//
// Parameters:
//   - w: the writer.
//   - v: the gain.
func writeGain(w *avformat.Writer, v *iamf.MixGain) {
	w.LEB128(uint32(v.Animation))
	w.Big16(scaled(v.Start, gainScale))
	if v.Animation >= iamf.AnimationLinear {
		w.Big16(scaled(v.End, gainScale))
	}
	if v.Animation == iamf.AnimationBezier {
		w.Big16(scaled(v.Control, gainScale))
		time := avutil.Rescale(int64(v.ControlTime.Num), gainScale, int64(v.ControlTime.Den), avutil.RoundNearest)
		w.Byte(byte(min(max(time, 0), math.MaxUint8)))
	}
}

// writeReconGain writes the gains that correct the errors of the coder.
//
// Parameters:
//   - w: the writer.
//   - gains: the gains.
func (e *element) writeReconGain(w *avformat.Writer, gains *iamf.ReconGain) {
	for i, layer := range e.Layers {
		if !layer.ReconGain {
			continue
		}
		flags := uint32(0)
		var values []byte
		for j, gain := range gains[i] {
			if gain == 0 {
				continue
			}
			values = append(values, gain)
			if j < firstGains {
				flags |= 1 << j
			} else {
				// FFmpeg uses an incorrect bit instead of moreGains, and then its demuxer cannot read the block.
				flags |= 2<<j | moreGains
			}
		}
		w.LEB128(flags)
		w.Write(values)
	}
}

// SetConfig changes the configuration of the codec for a stream. An encoder can give the correct configuration only at the end.
//
// Parameters:
//   - stream: the number of the stream in the file.
//   - extradata: the new extradata.
func (s *Sequence) SetConfig(stream uint32, extradata []byte) error {
	e := s.elementWith(stream)
	if e == nil || extradata == nil {
		return damaged("an empty packet has no configuration")
	}
	return e.config.setExtradata(extradata)
}

// elementWith returns the element that contains a stream, or nil.
//
// Parameters:
//   - stream: the number of the stream in the file.
func (s *Sequence) elementWith(stream uint32) *element {
	for _, e := range s.elements {
		if slices.ContainsFunc(e.substreams, func(other substream) bool { return other.id == stream }) {
			return e
		}
	}
	return nil
}

// WriteFrame writes a packet of a stream.
//
// Parameters:
//   - w: the writer.
//   - stream: the number of the stream in the file.
//   - timeBase: the unit of the times of the packet.
//   - p: the packet.
func (s *Sequence) WriteFrame(w *avformat.Writer, stream uint32, timeBase avutil.Rational, p *avcodec.Packet) error {
	e := s.elementWith(stream)
	if e == nil {
		return damaged("no audio element contains the stream %d", stream)
	}
	skip, unused := int64(p.SkipStart), int64(p.SkipEnd)
	if e.config.codec == avcodec.Opus {
		if skip == 0 && p.DTS < 0 && p.DTS != avutil.NoTimestamp { // The time before zero is the delay of the encoder.
			skip = avutil.Rescale(-p.DTS, 48000, int64(timeBase.Den), avutil.RoundNearest)
		}
		unused = avutil.Rescale(unused, 48000, int64(timeBase.Den), avutil.RoundNearest)
	}
	contents := avformat.NewMemoryWriter()
	flags := byte(0)
	if skip != 0 || unused != 0 {
		flags = 1 << 1
		contents.LEB128(uint32(unused))
		contents.LEB128(uint32(skip))
	}
	kind := unitAudioFrame
	if direct := unitFirstFrame + unitKind(stream); stream <= uint32(unitLastFrame-unitFirstFrame) {
		kind = direct
	} else {
		contents.LEB128(stream)
	}
	w.Byte(byte(kind)<<3 | flags)
	w.LEB128(uint32(len(contents.Contents()) + len(p.Data)))
	w.Write(contents.Contents())
	w.Write(p.Data)
	return nil
}
