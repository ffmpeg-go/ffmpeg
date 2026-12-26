// The elements of Matroska files
// Copyright (c) 2003-2008 The FFmpeg project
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

// Ported to Go from libavformat/matroskadec.c and libavformat/matroska.h in FFmpeg 9.1.

package matroska

import (
	"reflect"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// Refer to newSyntax for the tags in this file. The names of the elements are in the specification of Matroska.

const (
	docTypeMatroska = "matroska"
	docTypeWebM     = "webm"
)

// These are the numbers of the elements that are directly in the segment.
const (
	idHeader      = 0x1A45DFA3
	idSegment     = 0x18538067
	idInfo        = 0x1549A966
	idTracks      = 0x1654AE6B
	idCues        = 0x1C53BB6B
	idTags        = 0x1254C367
	idSeekHead    = 0x114D9B74
	idAttachments = 0x1941A469
	idCluster     = 0x1F43B675
	idChapters    = 0x1043A770
)

// headerFile is the start of a file.
type headerFile struct {
	Header header `ebml:"1A45DFA3"`
	_      stop   `ebml:"18538067"`
}

// header describes the version of the format.
type header struct {
	Version        uint64  `ebml:"42F7" default:"1"`
	SizeLength     uint64  `ebml:"42F3" default:"8"`
	IDLength       uint64  `ebml:"42F2" default:"4"`
	DocType        *string `ebml:"4282" default:"(none)"`
	DocTypeVersion uint64  `ebml:"4285" default:"1"`
	_              ignored `ebml:"4286 4287"`
}

// segment contains all parts of a file, but not the clusters.
type segment struct {
	Info struct {
		TimeScale uint64  `ebml:"2AD7B1" default:"1000000"` // In nanoseconds.
		Duration  float64 `ebml:"4489"`
		Title     *string `ebml:"7BA9"`
		Program   *string `ebml:"4D80"`
		Date      blob    `ebml:"4461"`
		_         ignored `ebml:"5741 73A4"`
	} `ebml:"1549A966 top"`
	Tracks struct {
		Entries []track `ebml:"AE"`
	} `ebml:"1654AE6B top"`
	Attachments struct {
		Files []attachment `ebml:"61A7"`
	} `ebml:"1941A469 top"`
	Chapters struct {
		Edition struct {
			Atoms []chapter `ebml:"B6"`
			_     ignored   `ebml:"45BC 45BD 45DB 45DD"`
		} `ebml:"45B9"`
	} `ebml:"1043A770 top"`
	Cues struct {
		Points []cue `ebml:"BB"`
	} `ebml:"1C53BB6B top"`
	Tags struct {
		Entries []tag `ebml:"7373"`
	} `ebml:"1254C367 top"`
	SeekHead struct {
		Entries []seekEntry `ebml:"4DBB"`
	} `ebml:"114D9B74 top"`
	_ stop `ebml:"1F43B675"`
}

// track describes one stream.
type track struct {
	Number           uint64  `ebml:"D7"`
	Name             *string `ebml:"536E"`
	UID              uint64  `ebml:"73C5"`
	Type             uint64  `ebml:"83"`
	CodecID          *string `ebml:"86"`
	Private          blob    `ebml:"63A2"`
	CodecDelay       uint64  `ebml:"56AA"` // In nanoseconds, as all durations of a track.
	Language         *string `ebml:"22B59C" default:"eng"`
	DefaultDuration  uint64  `ebml:"23E383"`
	TimeScale        float64 `ebml:"23314F" default:"1"`
	Commentary       uint64  `ebml:"55AF"`
	Default          uint64  `ebml:"88" default:"1"`
	Forced           uint64  `ebml:"55AA"`
	HearingImpaired  uint64  `ebml:"55AB"`
	VisualImpaired   uint64  `ebml:"55AC"`
	TextDescriptions uint64  `ebml:"55AD"`

	Original counted[uint64] `ebml:"55AE"`

	Video     video `ebml:"E0"`
	Audio     audio `ebml:"E1"`
	Operation struct {
		Combine struct {
			Planes []plane `ebml:"E4"`
		} `ebml:"E3"`
	} `ebml:"E2"`
	Encodings struct {
		List []encoding `ebml:"6240"`
	} `ebml:"6D80"`
	MaxAdditionID uint64            `ebml:"55EE"`
	Mappings      []additionMapping `ebml:"41E4"`
	SeekPreroll   uint64            `ebml:"56BB"`

	_ ignored `ebml:"B9 9C 258688 AA 3B4040 26B240 6DE7 6DF8"`

	trackState
}

// video describes the pictures of a track.
type video struct {
	FrameRate     float64    `ebml:"2383E3"`
	DisplayWidth  uint64     `ebml:"54B0" default:"-1"`
	DisplayHeight uint64     `ebml:"54BA" default:"-1"`
	Width         uint64     `ebml:"B0"`
	Height        uint64     `ebml:"BA"`
	ColorSpace    blob       `ebml:"2EB524"`
	AlphaMode     uint64     `ebml:"53C0"`
	Color         []color    `ebml:"55B0"`
	Projection    projection `ebml:"7670"`
	CropBottom    uint64     `ebml:"54AA"`
	CropTop       uint64     `ebml:"54BB"`
	CropLeft      uint64     `ebml:"54CC"`
	CropRight     uint64     `ebml:"54DD"`
	DisplayUnit   uint64     `ebml:"54B2"`
	Interlaced    uint64     `ebml:"9A"`
	FieldOrder    uint64     `ebml:"9D" default:"2"`
	StereoMode    uint64     `ebml:"53B8" default:"15"` // The default value is not a mode.
	_             ignored    `ebml:"54B3"`
}

// color describes the color of a video track. The numbers for the first elements are the same as in FFmpeg.
type color struct {
	Matrix           uint64 `ebml:"55B1" default:"2"`
	BitsPerChannel   uint64 `ebml:"55B2"`
	ChromaHorizontal uint64 `ebml:"55B3"`
	ChromaVertical   uint64 `ebml:"55B4"`
	BlueHorizontal   uint64 `ebml:"55B5"`
	BlueVertical     uint64 `ebml:"55B6"`
	SitingHorizontal uint64 `ebml:"55B7"`
	SitingVertical   uint64 `ebml:"55B8"`
	Range            uint64 `ebml:"55B9"`
	Transfer         uint64 `ebml:"55BA" default:"2"`
	Primaries        uint64 `ebml:"55BB" default:"2"`
	MaxContent       uint64 `ebml:"55BC"`
	MaxAverage       uint64 `ebml:"55BD"`

	Mastering struct {
		RedX         float64          `ebml:"55D1"`
		RedY         float64          `ebml:"55D2"`
		GreenX       float64          `ebml:"55D3"`
		GreenY       float64          `ebml:"55D4"`
		BlueX        float64          `ebml:"55D5"`
		BlueY        float64          `ebml:"55D6"`
		WhiteX       float64          `ebml:"55D7"`
		WhiteY       float64          `ebml:"55D8"`
		MaxLuminance float64          `ebml:"55D9"`
		MinLuminance counted[float64] `ebml:"55DA"`
	} `ebml:"55D0"`
}

// projection tells how to show a spherical video.
type projection struct {
	Type    uint64  `ebml:"7671"`
	Private blob    `ebml:"7672"`
	Yaw     float64 `ebml:"7673"`
	Pitch   float64 `ebml:"7674"`
	Roll    float64 `ebml:"7675"`
}

// audio describes the sound of a track.
type audio struct {
	SampleRate       float64 `ebml:"B5" default:"8000"`
	OutputSampleRate float64 `ebml:"78B5"`
	BitDepth         uint64  `ebml:"6264"`
	Channels         uint64  `ebml:"9F" default:"1"`
}

// plane is a part of a stereoscopic track that uses a different track.
type plane struct {
	UID  uint64 `ebml:"E5"`
	Type uint64 `ebml:"E6"`
}

// encoding tells how the file compresses or encrypts a track.
type encoding struct {
	Scope       uint64 `ebml:"5032" default:"1"`
	Type        uint64 `ebml:"5033"`
	Compression struct {
		Algorithm uint64 `ebml:"4254"`
		Settings  blob   `ebml:"4255"`
	} `ebml:"5034"`
	Encryption struct {
		Algorithm uint64  `ebml:"47E1"`
		KeyID     blob    `ebml:"47E2"`
		_         ignored `ebml:"47E7 47E5 47E6 47E4 47E3"`
	} `ebml:"5035"`
	_ ignored `ebml:"5031"`
}

// additionMapping describes one type of additional data in the blocks of a track.
type additionMapping struct {
	Value   uint64  `ebml:"41F0"`
	Name    *string `ebml:"41A4"`
	Type    uint64  `ebml:"41E7"`
	Private blob    `ebml:"41ED"`
}

// attachment is a file in the file.
type attachment struct {
	UID         uint64  `ebml:"46AE"`
	Name        *string `ebml:"466E"`
	MIMEType    *string `ebml:"4660"`
	Data        blob    `ebml:"465C"`
	Description *string `ebml:"467E"`

	stream *avformat.Stream
}

// chapter is a part of the file that has a title. The times are in nanoseconds.
type chapter struct {
	Start   uint64 `ebml:"91" default:"-9223372036854775808"`
	End     uint64 `ebml:"92" default:"-9223372036854775808"`
	UID     uint64 `ebml:"73C4"`
	Display struct {
		Title *string `ebml:"85"`
		_     ignored `ebml:"437C 437E"`
	} `ebml:"80"`
	_ ignored `ebml:"98 4598 63C3 B6"`

	chapter *avformat.Chapter
}

// cue is an entry of the index.
type cue struct {
	Time      uint64 `ebml:"B3"`
	Positions []struct {
		Track   uint64  `ebml:"F7"`
		Cluster uint64  `ebml:"F1"`
		_       ignored `ebml:"F0 B2 5378"`
	} `ebml:"B7"`
}

// tag contains the metadata for one target.
type tag struct {
	Values  []simpleTag `ebml:"67C8"`
	Targets struct {
		Type       *string `ebml:"63CA"`
		TypeValue  uint64  `ebml:"68CA" default:"50"`
		Track      uint64  `ebml:"63C5"`
		Chapter    uint64  `ebml:"63C4"`
		Attachment uint64  `ebml:"63C6"`
	} `ebml:"63C0"`
}

// simpleTag is one value of the metadata. It can contain more values.
type simpleTag struct {
	Name     *string     `ebml:"45A3"`
	Text     *string     `ebml:"4487"`
	Language *string     `ebml:"447A" default:"und"`
	Default  uint64      `ebml:"4484 44B4"` // The second number is incorrect, but some files use it.
	Values   []simpleTag `ebml:"67C8"`
}

// seekEntry is the position of an element that is directly in the segment.
type seekEntry struct {
	ID       uint64 `ebml:"53AB"`
	Position uint64 `ebml:"53AC" default:"-1"`
}

// clusterStart is the part of a cluster before the blocks.
type clusterStart struct {
	Time uint64  `ebml:"E7"`
	_    ignored `ebml:"A7 AB"`
	_    stop    `ebml:"A3 A0"`
}

// cluster contains blocks. The parser reads one block at a time.
type cluster struct {
	Simple blob       `ebml:"A3"`
	Group  blockGroup `ebml:"A0"`
	Time   uint64     `ebml:"E7"`
	_      ignored    `ebml:"A7 AB"`

	position int64
}

// blockGroup is a block with more information.
type blockGroup struct {
	Block     blob `ebml:"A1"`
	Additions struct {
		More []blockAddition `ebml:"A6"`
	} `ebml:"75A1"`
	Duration       uint64         `ebml:"9B"`
	DiscardPadding int64          `ebml:"75A2"` // In nanoseconds.
	Reference      counted[int64] `ebml:"FB"`
	_              ignored        `ebml:"A4"`
}

// blockAddition is additional data for a block.
type blockAddition struct {
	ID   uint64 `ebml:"EE" default:"1"`
	Data blob   `ebml:"A5"`
}

// These are the parts of a file that the demuxer reads with separate calls. The higher level of a cluster is the segment,
// but a segment has no higher level. Thus damaged data cannot end the segment.
var (
	headerSyntax       = syntaxOf[headerFile](nil)
	segmentSyntax      = syntaxOf[segment](nil)
	clusterSyntax      = syntaxOf[cluster](segmentSyntax)
	segmentFileSyntax  = containerOf(idSegment, segmentSyntax)
	clusterStartSyntax = containerOf(idCluster, syntaxOf[clusterStart](segmentSyntax))
)

// syntaxOf makes the syntax for a type.
//
// Parameters:
//   - parent: the syntax of the higher level, or nil.
func syntaxOf[T any](parent *syntax) *syntax {
	return newSyntax(reflect.TypeFor[T](), parent, map[reflect.Type]*syntax{})
}

// containerOf makes the syntax for a structure with one field, which is a master element.
//
// Parameters:
//   - id: the number of the element.
//   - contents: the elements in it.
func containerOf(id uint32, contents *syntax) *syntax {
	return &syntax{elements: []element{{id: id, kind: kindMaster, child: contents}}}
}
