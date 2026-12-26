// Descriptions of immersive audio in a file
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

// Ported to Go from libavformat/iamf.c and libavformat/iamf.h in FFmpeg 9.1.

// Package iamf contains the demuxer and the muxer for files with immersive audio (IAMF). The formats that can contain such
// audio, such as MP4, also use it.
package iamf

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
)

// unitKind is the type of a unit (OBU) in the data.
type unitKind int

// These are the types.
const (
	unitCodecConfig unitKind = iota
	unitAudioElement
	unitMixPresentation
	unitParameterBlock
	unitTemporalDelimiter
	unitAudioFrame          // A number after the header tells to which stream the data belongs.
	unitFirstFrame          // The type of the unit tells to which stream the data belongs.
	unitLastFrame           = unitFirstFrame + 17
	unitSequence   unitKind = 31
)

// isFrame tells if a unit contains the data of a stream.
func (k unitKind) isFrame() bool { return k >= unitAudioFrame && k <= unitLastFrame }

// These are the types of the loudness of a part of the sound.
const (
	anchorDialogue = 1
	anchorAlbum    = 2
)

// expandedLayout is the number in the first list of layouts that tells to use the second list.
const expandedLayout = 15

// scalableLayouts contains the channel layouts of the layers. The index is the number in the file.
var scalableLayouts = parseLayouts("mono", "stereo", "5.1(side)", "5.1.2", "5.1.4", "7.1", "7.1.2", "7.1.4", "3.1.2", "binaural")

// expandedLayouts contains the channel layouts for an element with one layer. The index is the number in the file.
var expandedLayouts = parseLayouts(
	"LFE", "SL+SR", "SL+SR", "BL+BR", "TFL+TFR", "TBL+TBR", "TFL+TFR+TBL+TBR", "3.0", "9.1.6", "stereo", "SL+SR", "TSL+TSR",
	"TFL+TFR+TBL+TBR+TSL+TSR")

// soundSystems contains the systems of loudspeakers for a mix. The index is the number in the file.
var soundSystems = parseLayouts(
	"stereo", "5.1(side)", "5.1.2", "5.1.4", "FL+FR+FC+LFE+SL+SR+TFL+TFR+TBL+TBR+BFC", "7.2.3", "9.1.4", "22.2", "7.1", "7.1.4",
	"7.1.2", "3.1.2", "mono", "9.1.6")

// parseLayouts reads a table of layouts.
//
// Parameters:
//   - names: the names. The function panics if a name is not correct, because only the port contains such tables.
func parseLayouts(names ...string) (layouts []avutil.ChannelLayout) {
	for _, name := range names {
		l, err := avutil.ParseLayout(name)
		if err != nil {
			panic(err)
		}
		layouts = append(layouts, l)
	}
	return layouts
}

// channelMask returns one bit for each loudspeaker in a layout. The order of the channels has no effect.
//
// Parameters:
//   - layout: the layout.
func channelMask(layout avutil.ChannelLayout) (mask uint64) {
	for _, c := range layout.List() {
		if c < 64 {
			mask |= 1 << c
		}
	}
	return mask
}

// config describes how a codec makes the data of some streams.
type config struct {
	id        uint32
	codec     avcodec.ID // It is avcodec.None if the program does not know the codec.
	tag       uint32
	samples   int // The number of samples in each frame.
	roll      int // The number of frames before the start that a decoder needs. It is not positive.
	rate      int
	extradata []byte
}

// substream is a stream of an element.
type substream struct {
	id         uint32
	parameters avcodec.Parameters // Only the demuxer uses it.
}

// layerStreams gives the number of streams of a layer.
type layerStreams struct {
	count   int
	coupled int // The number of streams with two channels. They are the first ones.
}

// element is an audio element in a file.
type element struct {
	*iamf.AudioElement
	id         uint32
	config     *config
	substreams []substream
	layers     []layerStreams
}

// presentation is a mix presentation in a file.
type presentation struct {
	*iamf.MixPresentation
	id uint32
}

// definition describes the blocks of a parameter in a file.
type definition struct {
	*iamf.Parameter
	element  *element // It is nil if the parameter applies to a sum of elements.
	complete bool     // The definition has the durations. If not, each block has them.
}

// Sequence contains the descriptions at the start of immersive audio.
type Sequence struct {
	Warn func(message string) // It gets messages about problems that do not stop the operation.

	configs       []*config
	elements      []*element
	presentations []*presentation
	definitions   []*definition
}

// warn makes a message.
//
// Parameters:
//   - format, values: refer to [fmt.Sprintf].
func (s *Sequence) warn(format string, values ...any) { s.Warn(fmt.Sprintf(format, values...)) }

// config returns the last configuration with a number, or nil.
//
// Parameters:
//   - id: the number.
func (s *Sequence) config(id uint32) (found *config) {
	for _, c := range s.configs {
		if c.id == id {
			found = c
		}
	}
	return found
}

// element returns the element with a number, or nil.
//
// Parameters:
//   - id: the number.
func (s *Sequence) element(id uint32) *element {
	for _, e := range s.elements {
		if e.id == id {
			return e
		}
	}
	return nil
}

// definition returns the definition of a parameter, or nil.
//
// Parameters:
//   - id: the number of the parameter.
func (s *Sequence) definition(id uint32) *definition {
	for _, d := range s.definitions {
		if d.ID == id {
			return d
		}
	}
	return nil
}

// damaged returns an error for incorrect data.
//
// Parameters:
//   - format, values: refer to [fmt.Sprintf].
func damaged(format string, values ...any) error {
	return errors.New("damaged immersive audio: " + fmt.Sprintf(format, values...))
}

// AddGroups adds the groups for all elements and presentations to a file.
//
// Parameters:
//   - contents: the contents of the file.
//   - newStream: a function that returns the stream for a part of an element. It can add a stream to the file.
//   - metadata: the tags that each group gets.
func (s *Sequence) AddGroups(contents *avformat.Contents, newStream func(Part) *avformat.Stream, metadata *avutil.Dict) {
	groups := map[uint32]*avformat.StreamGroup{}
	for i, e := range s.elements {
		g := contents.AddGroup(int64(e.id), e.AudioElement)
		g.Metadata.Merge(metadata)
		groups[e.id] = g
		for j := range e.substreams {
			g.AddStreams(newStream(Part{
				Parameters: e.substreams[j].parameters, Code: int(e.substreams[j].id), First: i == 0 && j == 0,
				Alone: e.layers[0].count == 1, Dependent: len(e.layers) > 1 || e.layers[0].count > 1, Scene: e.Kind == iamf.ElementScene,
			}))
		}
	}
	for _, p := range s.presentations {
		g := contents.AddGroup(int64(p.id), p.MixPresentation)
		g.Metadata.Merge(metadata)
		for _, submix := range p.Submixes {
			for _, e := range submix.Elements {
				for _, entry := range groups[e.Element].Entries {
					g.AddStreams(entry.Stream)
				}
			}
		}
	}
}

// Part describes one stream of an audio element.
type Part struct {
	Parameters avcodec.Parameters
	Code       int  // The number of the stream in the file.
	First      bool // It is the first stream of the first element.
	Alone      bool // The first layer of the element has only one stream.
	Dependent  bool // The element has more than one stream.
	Scene      bool // The element is a sound field.
}
