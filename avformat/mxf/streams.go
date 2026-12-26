// The streams of an MXF file
// Copyright (c) 2006 SmartJog S.A., Baptiste Coudurier <baptiste dot coudurier at smartjog dot com>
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

// Ported to Go from libavformat/mxfdec.c in FFmpeg 9.1.

package mxf

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avformat/language"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// wrapping tells how the file divides the essence of a stream into parts.
type wrapping int

// These are the values of [wrapping].
const (
	wrappedUnknown wrapping = iota
	wrappedFrame            // Each part has one edit unit.
	wrappedClip             // One part has all edit units.
)

// wrappingOf returns the wrapping from the label of the essence container.
//
// Parameters:
//   - container: the label.
func wrappingOf(container *ul) wrapping {
	entry := cmp.Or(find(pictureContainers, container), find(soundContainers, container), find(dataContainers, container))
	if entry == nil || entry.wrapAt == 0 {
		return wrappedUnknown
	}
	code := container[entry.wrapAt]
	switch entry.wrapKind {
	case wrapRawVideo:
		code %= 4
	case wrapRawAudio:
		if code == 3 || code == 4 {
			code -= 2
		}
	case wrapD10:
		if code == 2 {
			code = 1
		}
	case wrapJPEG2000:
		if code != 2 {
			code = 1
		}
	}
	switch code {
	case 1:
		return wrappedFrame
	case 2:
		return wrappedClip
	}
	return wrappedUnknown
}

// pcmCodecs lists the codecs with a constant number of bits for each sample that the demuxer can divide into packets.
var pcmCodecs = []avcodec.ID{
	avcodec.PCMS16LE, "pcm_s16be", "pcm_u16le", "pcm_u16be", "pcm_s8", avcodec.PCMU8, avcodec.PCMMulaw, avcodec.PCMAlaw,
	avcodec.PCMS32LE, "pcm_s32be", "pcm_u32le", "pcm_u32be", avcodec.PCMS24LE, "pcm_s24be", "pcm_u24le", "pcm_u24be",
}

// isPCM tells if a codec is in the list pcmCodecs.
//
// Parameters:
//   - id: the codec.
func isPCM(id avcodec.ID) bool { return slices.Contains(pcmCodecs, id) }

// errStructure is the error if the metadata refers to a part that does not exist.
var errStructure = fmt.Errorf("a part of the metadata is missing: %w", avutil.ErrInvalidData)

// addStreams makes the streams from the material package. Each track of this package refers to a track in a source package,
// which gives the format of the essence.
func (d *demuxer) addStreams() error {
	var material *pack
	for _, id := range d.packages {
		if material = resolve[pack](d, materialPackage, id); material != nil {
			break
		}
	}
	if material == nil {
		return errStructure
	}
	metadata := &d.in.Metadata
	metadata.Set("material_package_umid", material.id.String())
	setText(metadata, "material_package_name", material.name)
	for _, id := range material.comments {
		if c := resolve[taggedValue](d, setTaggedValue, id); c != nil && c.name != "" && c.value != "" {
			metadata.Set("comment_"+c.name, c.value)
		}
	}
	for _, id := range material.tracks {
		if t := resolve[track](d, setTrack, id); t != nil {
			if err := d.addTrack(t); err != nil {
				return err
			}
		}
	}
	d.shareWrapping()
	return nil
}

// setText adds a text to the metadata if it is not empty.
//
// Parameters:
//   - metadata: the metadata.
//   - key: the name of the text.
//   - text: the text.
func setText(metadata *avutil.Dict, key, text string) {
	if text != "" {
		metadata.Set(key, text)
	}
}

// addTrack makes the stream for a track of the material package.
//
// Parameters:
//   - material: the track.
func (d *demuxer) addTrack(material *track) error {
	setTime := func(id ul) bool {
		if t := resolve[timecode](d, setTimecode, id); t != nil {
			if text, correct := t.text(0); correct {
				d.in.Metadata.Set("timecode", text)
				return true
			}
		}
		return false
	}
	setTime(material.sequence)
	parts := resolve[sequence](d, setSequence, material.sequence)
	if parts == nil {
		return nil
	}
	for _, id := range parts.components {
		if setTime(id) {
			break
		}
	}

	clip, source, t, err := d.findSource(parts)
	if err != nil {
		return err
	}
	if t == nil {
		d.addMetadataStream(material, parts)
		return nil
	}
	sourceParts := resolve[sequence](d, setSequence, t.sequence)
	if sourceParts == nil {
		return errStructure
	}
	// Two files of the pattern OPAtom can have the same identifier. Then the file does not contain the essence of all tracks.
	if parts.dataType != sourceParts.dataType {
		return nil
	}

	if material.editRate.Num <= 0 || material.editRate.Den <= 0 {
		material.editRate = avutil.Rational{Num: 25, Den: 1}
	}
	t.editRate = material.editRate
	s := d.in.AddStream(avcodec.Parameters{Type: lookup(trackTypes, &sourceParts.dataType, avcodec.Data)}, avutil.Rational{Num: 1, Den: 90000})
	d.tracks = append(d.tracks, t)
	s.Code, s.Start = int(int32(material.number)), clip.start
	s.SetTimeBase(64, int64(material.editRate.Den), int64(material.editRate.Num))
	format := d.findDescriptor(source.descriptor, t.number)
	// A clip can repeat one frame of the essence. Then the descriptor has the correct duration of the essence.
	s.Duration = clip.duration
	if format != nil && format.duration != avutil.NoTimestamp {
		s.Duration = min(s.Duration, format.duration)
	}
	if t.duration = s.Duration; t.duration == -1 {
		s.Duration = avutil.NoTimestamp
	}
	if format == nil {
		return nil
	}
	return (&streamBuilder{d: d, s: s, material: material, source: t, format: format}).build(source, sourceParts)
}

// findSource finds the essence of a track of the material package.
//
// Parameters:
//   - parts: the parts of the track.
//
// The result is the clip that refers to the essence, its package and its track. The track is nil if it is not in the file.
func (d *demuxer) findSource(parts *sequence) (*sourceClip, *pack, *track, error) {
	for _, id := range parts.components {
		clip := d.findClip(id)
		if clip == nil {
			continue
		}
		source := d.findPackage(clip.source)
		if source == nil {
			continue
		}
		for _, id := range source.tracks {
			t := resolve[track](d, setTrack, id)
			if t == nil {
				return nil, nil, nil, errStructure
			}
			if t.number != clip.track {
				continue
			}
			for _, id := range d.containers {
				if c := resolve[containerData](d, setContainerData, id); c != nil && c.source == clip.source {
					t.bodySID, t.indexSID = c.bodySID, c.indexSID
					break
				}
			}
			return clip, source, t, nil
		}
		break
	}
	return nil, nil, nil, nil
}

// findPackage returns the source package with an identifier, or nil.
//
// Parameters:
//   - id: the identifier.
func (d *demuxer) findPackage(id packageID) *pack {
	for _, reference := range d.packages {
		if p := resolve[pack](d, sourcePackage, reference); p != nil && p.id == id {
			return p
		}
	}
	return nil
}

// findClip returns the clip to which a reference points, or nil. If the reference points to a group of clips with the same
// contents, the result is the first one with a descriptor.
//
// Parameters:
//   - id: the reference.
func (d *demuxer) findClip(id ul) *sourceClip {
	if clip := resolve[sourceClip](d, setSourceClip, id); clip != nil {
		return clip
	}
	if group := resolve[essenceGroup](d, setEssenceGroup, id); group != nil {
		for _, id := range group.components {
			if clip := resolve[sourceClip](d, setSourceClip, id); clip != nil {
				if p := d.findPackage(clip.source); p != nil && resolve[descriptor](d, setDescriptor, p.descriptor) != nil {
					return clip
				}
			}
		}
	}
	return nil
}

// findDescriptor returns the descriptor of a track, or nil.
//
// Parameters:
//   - id: the reference in the package.
//   - number: the number of the track.
func (d *demuxer) findDescriptor(id ul, number uint32) *descriptor {
	if format := resolve[descriptor](d, setDescriptor, id); format != nil {
		return format
	}
	if list := resolve[descriptor](d, setDescriptorGroup, id); list != nil {
		for _, id := range list.children {
			if format := resolve[descriptor](d, setDescriptor, id); format != nil && format.track == number {
				return format
			}
		}
	}
	return nil
}

// addMetadataStream adds a stream without data for a track that has its essence in a different file.
//
// Parameters:
//   - t: the track.
//   - parts: the parts of the track.
func (d *demuxer) addMetadataStream(t *track, parts *sequence) {
	for _, id := range parts.components {
		if clip := d.findClip(id); clip != nil {
			s := d.in.AddStream(avcodec.Parameters{Type: avcodec.Data}, avutil.Rational{Num: 1, Den: 90000})
			d.tracks = append(d.tracks, nil)
			s.Code = int(int32(t.number))
			s.Metadata.Set("file_package_umid", clip.source.String())
			setText(&s.Metadata, "track_name", t.name)
			s.Metadata.Set("data_type", lookup(trackTypes, &parts.dataType, avcodec.Data).String())
			return
		}
	}
}

// shareWrapping gives the wrapping of a stream to the other streams in the same essence container, if it is not known.
func (d *demuxer) shareWrapping() {
	for i, a := range d.tracks {
		if a == nil || a.bodySID == 0 {
			continue
		}
		for _, b := range d.tracks[i+1:] {
			if b == nil || b.bodySID != a.bodySID {
				continue
			}
			if a.wrapping == wrappedUnknown {
				a.wrapping = b.wrapping
			} else if b.wrapping == wrappedUnknown {
				b.wrapping = a.wrapping
			}
		}
	}
}

// streamBuilder sets the properties of a stream from its descriptor.
type streamBuilder struct {
	d         *demuxer
	s         *avformat.Stream
	material  *track // The track of the material package.
	source    *track // The track of the source package.
	format    *descriptor
	container ul // The method to put the essence into the file.
}

// build sets all properties of the stream.
//
// Parameters:
//   - source: the source package.
//   - parts: the parts of the source track.
func (b *streamBuilder) build(source *pack, parts *sequence) error {
	d, s, t, format := b.d, b.s, b.source, b.format
	b.container = format.container
	if t.wrapping = wrappedClip; !d.atom {
		t.wrapping = wrappingOf(&b.container)
	}
	if b.container == encryptedEssence {
		// The standard does not permit this label, but it occurs in files. The correct label is in the metadata of the encryption.
		if list := d.sets[setEncryption].list; len(list) > 0 {
			b.container = list[0].(*encryption).container
		}
	}
	if s.ID = lookup(codecs, &format.coding, avcodec.None); s.ID == avcodec.None {
		s.ID = lookup(codecs, &format.codec, avcodec.None)
	}
	s.Metadata.Set("file_package_umid", source.id.String())
	setText(&s.Metadata, "file_package_name", source.name)
	setText(&s.Metadata, "track_name", b.material.name)
	b.addReel(parts)

	switch s.Type {
	case avcodec.Video:
		b.setVideo()
	case avcodec.Audio:
		if err := b.setAudio(); err != nil {
			return err
		}
	case avcodec.Data:
		b.setData()
	}
	b.setExtradata()
	if s.Type != avcodec.Data && t.wrapping != wrappedFrame {
		s.Parsing = avformat.ParseTimestamps
	}
	return nil
}

// addReel adds the name and the timecode of the tape or of the file from which the essence came.
//
// Parameters:
//   - parts: the parts of the source track.
func (b *streamBuilder) addReel(parts *sequence) {
	d, metadata := b.d, &b.s.Metadata
	for _, id := range parts.components {
		clip := resolve[sourceClip](d, setSourceClip, id)
		if clip == nil {
			continue
		}
		reel := d.findPackage(clip.source)
		if reel == nil {
			return
		}
		metadata.Set("reel_umid", reel.id.String())
		setText(metadata, "reel_name", reel.name)
		for _, id := range reel.tracks {
			t := resolve[track](d, setTrack, id)
			if t == nil {
				continue
			}
			parts := resolve[sequence](d, setSequence, t.sequence)
			if parts == nil {
				continue
			}
			if t.editRate.Num <= 0 || t.editRate.Den <= 0 {
				t.editRate = avutil.Rational{Num: 25, Den: 1}
			}
			for _, id := range parts.components {
				start := d.findTimecode(id)
				if start == nil {
					continue
				}
				// The clip gives the start of the essence on the tape.
				if text, correct := start.text(avutil.RescaleTime(clip.start, t.editRate, b.source.editRate)); correct {
					metadata.Set("timecode", text)
					return
				}
			}
		}
	}
}

// findTimecode returns the timecode to which a reference points, or nil. The reference can point to a change of the frame rate,
// which refers to the timecode.
//
// Parameters:
//   - id: the reference.
func (d *demuxer) findTimecode(id ul) *timecode {
	if t := resolve[timecode](d, setTimecode, id); t != nil {
		return t
	}
	if p := resolve[pulldown](d, setPulldown, id); p != nil {
		return resolve[timecode](d, setTimecode, p.input)
	}
	return nil
}

// setVideo sets the properties of video.
func (b *streamBuilder) setVideo() {
	s, t, format := b.s, b.source, b.format
	t.intraOnly = intraOnlyContainer.matches(&format.container, 14) || intraOnlyH264.matches(&format.coding, 14) ||
		intraOnlyJPEG2000.matches(&format.coding, 14)
	if s.ID == avcodec.None {
		s.ID = lookup(pictureContainers, &b.container, avcodec.None)
	}
	b.setPictureSize()
	if jpeg2000Container.matches(&b.container, 14) {
		// The byte tells if a part of the file has a frame or a field.
		switch b.container[14] {
		case 2, 3, 4, 6:
			s.AverageRate = t.editRate
		case 5:
			s.AverageRate = avutil.Rational{Num: 2, Den: 1}.Mul(t.editRate)
		}
		if s.AverageRate.Num != 0 {
			s.BaseRate = s.AverageRate
		}
	}
	switch s.ID {
	case avcodec.ProRes:
		if tags := []string{"apco", "apcs", "apcn", "apch", "ap4h", "ap4x"}; format.coding[14] >= 1 && int(format.coding[14]) <= len(tags) {
			s.Tag = avformat.MakeTag(tags[format.coding[14]-1])
		}
	case avcodec.RawVideo:
		if s.PixelFormat = format.pixelFormat; s.PixelFormat != avutil.PixelNone {
			break
		}
		if s.PixelFormat = lookup(pixelFormats, &format.coding, avutil.PixelNone); s.PixelFormat != avutil.PixelNone {
			break
		}
		if uncompressedAvid.matches(&format.coding, 15) {
			s.Tag = avformat.MakeTag("AVup")
		} else if format.chromaX == 2 && format.chromaY == 1 && format.depth == 8 {
			s.PixelFormat = avutil.PixelFormatUYVY422 // Files from before version 10 of the register have no label for it.
		}
	}
	s.Parsing = avformat.ParseHeaders
	if b.material.origin != 0 {
		s.Metadata.Set("material_track_origin", strconv.FormatInt(b.material.origin, 10))
	}
	if t.origin != 0 {
		s.Metadata.Set("source_track_origin", strconv.FormatInt(t.origin, 10))
	}
	if format.aspect.Num != 0 && format.aspect.Den != 0 {
		s.SetDisplayAspect(format.aspect)
	}
	s.Color.Range = format.colorRange()
	s.Color.Primaries = lookup(primaries, &format.primaries, avutil.PrimariesUnspecified)
	s.Color.Transfer = lookup(transfers, &format.transfer, avutil.TransferUnspecified)
	s.Color.Space = lookup(spaces, &format.space, avutil.SpaceUnspecified)
	// As in FFmpeg, only the first stream with a descriptor gets this data.
	if format.display != nil {
		s.SideData.Set(avcodec.SideMasteringDisplay, avcodec.PackSideData(*format.display))
	}
	if format.light != nil {
		s.SideData.Set(avcodec.SideContentLightLevel, avcodec.PackSideData(*format.light))
	}
	format.display, format.light = nil, nil
}

// setPictureSize sets the size of the picture and the order of its fields.
func (b *streamBuilder) setPictureSize() {
	s, format := b.s, b.format
	s.Width, s.Height = int(format.width), int(format.height)
	switch format.layout {
	case layoutFull:
		s.FieldOrder = avcodec.FieldProgressive
	case layoutSegmentedFrame, layoutSeparateFields:
		if format.layout == layoutSegmentedFrame {
			s.FieldOrder = avcodec.FieldProgressive
		}
		if format.lines[0] > 0 && format.lines[1] > 0 && format.dominance <= 2 {
			// The top field is first in the file if one line number is even and the other one is odd.
			order := [2]avcodec.FieldOrder{avcodec.FieldBottomBottom, avcodec.FieldBottomTop}
			if (format.lines[0]+format.lines[1])%2 != 0 {
				order = [2]avcodec.FieldOrder{avcodec.FieldTopTop, avcodec.FieldTopBottom}
			}
			s.FieldOrder = order[format.dominance/2]
		}
		s.Height = int(format.height * 2) // The descriptor has the height of a field.
	}
}

// colorRange returns the range of the color values from the levels of black and white.
func (d *descriptor) colorRange() avutil.ColorRange {
	if d.depth == 0 || d.depth >= 31 {
		return avutil.RangeUnknown
	}
	colors := uint32(1) << d.depth
	if d.black == 0 && d.white == colors-1 && (d.chromaRange == colors || d.chromaRange == colors-1) {
		return avutil.RangeFull
	}
	if d.depth >= 8 && d.black == colors/16 && d.white == 235<<(d.depth-8) && d.chromaRange == 14*(colors/16)+1 {
		return avutil.RangeLimited
	}
	return avutil.RangeUnknown
}

// setAudio sets the properties of audio.
func (b *streamBuilder) setAudio() error {
	s, format := b.s, b.format
	// A-law is the default codec of the standard. Thus the essence container has priority over it.
	if id := lookup(soundContainers, &b.container, avcodec.None); s.ID == avcodec.None || s.ID == avcodec.PCMAlaw && id != avcodec.None {
		s.ID = id
	}
	s.Layout = avutil.ChannelLayout{Channels: int(format.channels)}
	if rate := format.sampleRate; rate.Den > 0 {
		s.SampleRate = rate.Num / rate.Den
		s.SetTimeBase(64, int64(rate.Den), int64(rate.Num))
	} else {
		s.SetTimeBase(64, 1, 48000)
	}
	s.Duration = avutil.RescaleTime(s.Duration, b.material.editRate.Inverse(), s.TimeBase)

	switch s.ID {
	case avcodec.PCMS16LE, "pcm_s16be":
		order := s.ID[len(s.ID)-2:]
		if format.sampleBits > 16 && format.sampleBits <= 24 {
			s.ID = "pcm_s24" + order
		} else if format.sampleBits == 32 {
			s.ID = "pcm_s32" + order
		}
	case avcodec.MP2, avcodec.AAC:
		s.Parsing = avformat.ParseFull
	}
	s.BitsPerCodedSample = s.ID.BitsPerSample()
	if format.channels <= 0 || format.channels >= 512 {
		return fmt.Errorf("the file has %d audio channels: %w", format.channels, avutil.ErrInvalidData)
	}
	return b.setLabels()
}

// setLabels sets the channel layout, the language and the purpose of the audio from the labels of the channels.
func (b *streamBuilder) setLabels() error {
	d, s, format := b.d, b.s, b.format
	channels := slices.Repeat([]avutil.Channel{avutil.ChannelUnknown}, int(format.channels))
	var languages []string
	var services []avcodec.AudioService
	for _, id := range format.labels {
		label := resolve[audioLabel](d, setChannelLabel, id)
		if label == nil {
			continue
		}
		if meaning, known := speakers[label.meaning]; known {
			number := label.channel
			if number == 0 && format.channels == 1 {
				number = 1
			}
			if number <= 0 || number > format.channels {
				return fmt.Errorf("a label is for the audio channel %d: %w", number, avutil.ErrInvalidData)
			}
			channel, err := avutil.ParseChannel(meaning.channel)
			if err != nil {
				return err
			}
			channels[number-1] = channel
			services = append(services, meaning.service)
		}
		if text := d.languageOf(label); text != "" {
			languages = append(languages, text)
		}
	}
	s.Layout = avutil.OrderedLayout(channels)
	// The stream gets a language and a purpose only if they are the same for all channels.
	if code, same := common(languages); same && len(code) > 1 {
		tag := code[:min(len(code), 3)]
		if len(tag) == 3 && tag[2] == '-' {
			tag = tag[:2]
		}
		setText(&s.Metadata, "language", language.Convert(tag, language.Bibliographic))
	}
	if service, same := common(services); same && service != avcodec.ServiceMain {
		s.SideData.Set(avcodec.SideAudioService, avcodec.PackSideData(int32(service)))
	}
	return nil
}

// common returns the value of a list if the list has a minimum of one value and all values are the same.
//
// Parameters:
//   - values: the list.
func common[T comparable](values []T) (value T, same bool) {
	if len(values) == 0 {
		return value, false
	}
	value = values[0]
	return value, !slices.ContainsFunc(values, func(v T) bool { return v != value })
}

// languageOf returns the language of an audio channel. If the channel has no language, the function uses the language of the
// group of the channel, or of the group that contains this group.
//
// Parameters:
//   - label: the label of the channel.
func (d *demuxer) languageOf(label *audioLabel) string {
	// follow finds the label to which a link points.
	follow := func(kind setKind, link ul) *audioLabel {
		for _, set := range d.sets[kind].list {
			if other := set.(*audioLabel); other.link == link {
				return other
			}
		}
		return nil
	}
	if label.language != "" {
		return label.language
	}
	group := follow(setGroupLabel, label.group)
	if group == nil || group.language != "" || len(group.groups) == 0 {
		if group == nil {
			return ""
		}
		return group.language
	}
	if groups := follow(setGroupsLabel, group.groups[0]); groups != nil {
		return groups.language
	}
	return ""
}

// setData sets the properties of a stream that is not audio or video.
func (b *streamBuilder) setData() {
	s := b.s
	entry := find(dataContainers, &b.container)
	if entry != nil {
		if s.ID == avcodec.None {
			s.ID = entry.value
		}
		setText(&s.Metadata, "data_type", entry.name)
	}
	if s.ID.Info().Type == avcodec.Subtitle {
		s.Type = avcodec.Subtitle
	}
	if b.d.extractCaptions && s.ID == ancillaryData {
		s.Type, s.ID = avcodec.Subtitle, captions
	}
}

// setExtradata sets the data that the decoder needs before the first packet.
func (b *streamBuilder) setExtradata() {
	d, s, format := b.d, b.s, b.format
	if format.extradata == nil {
		for _, id := range format.labels {
			if f := resolve[ffv1Descriptor](d, setFFV1, id); f != nil {
				format.extradata, f.extradata = f.extradata, nil
				break
			}
		}
	}
	if format.extradata != nil {
		s.Extradata = slices.Clone(format.extradata)
	} else if s.ID == avcodec.H264 && b.source.intraOnly {
		if narrowAVCIntra.matches(&format.coding, 15) && format.coding[15] >= 1 && format.coding[15] <= 4 {
			s.Width = 1440 // The coded width is smaller than the width of the picture.
		}
		s.Extradata = isom.AVCIntraParameters(&s.Parameters)
	}
}
