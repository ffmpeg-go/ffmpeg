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

// Package avcodec defines the interfaces of decoders and encoders, and finds them by name.
package avcodec

import (
	"fmt"
	"iter"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/registry"
)

// Version is the name of this package in the files that it makes. It has the same contents as in FFmpeg, because the port must
// make the same files.
const Version = "Lavc63.24.100"

// MediaType is the type of a stream.
type MediaType = avutil.MediaType

// These are the values of [MediaType].
const (
	Unknown    = avutil.MediaUnknown
	Audio      = avutil.MediaAudio
	Video      = avutil.MediaVideo
	Subtitle   = avutil.MediaSubtitle
	Data       = avutil.MediaData
	Attachment = avutil.MediaAttachment
)

// Parameters describes an encoded stream. It is AVCodecParameters in FFmpeg.
type Parameters struct {
	Type      MediaType
	ID        ID
	Tag       uint32 // The code of the codec in the file, or zero.
	Extradata []byte
	BitRate   int64

	// These fields are for audio.
	SampleFormat       avutil.SampleFormat
	SampleRate         int
	Layout             avutil.ChannelLayout
	BitsPerCodedSample int
	BitsPerRawSample   int // The number of bits with information in each decoded sample. Zero if it is not known.
	BlockAlign         int // The number of bytes that belong together, or zero.
	FrameSize          int // The number of samples of each channel in a packet. Zero if it changes or is not known.
	InitialPadding     int // The number of samples that the encoder added at the start.
	TrailingPadding    int // The number of samples that the encoder added at the end.
	SeekPreroll        int // The number of samples to decode before a new position gives correct samples.
	Service            AudioService

	// These fields are for video.
	PixelFormat   avutil.PixelFormat
	Width, Height int
	SampleAspect  avutil.Rational // The width of a pixel divided by its height. Zero if it is not known.
	FrameRate     avutil.Rational // Zero if it is not known.
	TimeBase      avutil.Rational // The time base of the frames for an encoder, or of the packets for a video decoder.
	Color         avutil.Color
	FieldOrder    FieldOrder
	VideoDelay    int // The number of frames that a decoder must keep to put the frames in the correct order.

	// SubtitleHeader is the start of the ASS script to which the events of a text subtitle belong. A subtitle decoder sets it,
	// and a subtitle encoder reads it.
	SubtitleHeader []byte

	Profile, Level Grade
	RateLimits     RateLimits

	// SideData applies to the full stream.
	SideData SideDataList

	// Device is the device that a decoder or an encoder must use, or nil. Pool is the origin of the frames for an
	// encoder, if the frames are in a device. A codec that uses them after New must retain them.
	Device *avutil.Device
	Pool   *avutil.SurfacePool
}

// RateLimits contains the limits of the bit rate that a decoder can expect. The values are zero if they are not known.
type RateLimits struct {
	Min, Max int64 // In bits for each second.
	Buffer   int64 // The size of the buffer of the decoder in bits.
}

// AudioService is the purpose of an audio stream.
type AudioService int

// These are the values of [AudioService]. The numbers are the same as in FFmpeg.
const (
	ServiceMain AudioService = iota
	ServiceEffects
	ServiceVisuallyImpaired
	ServiceHearingImpaired
	ServiceDialogue
	ServiceCommentary
	ServiceEmergency
	ServiceVoiceOver
	ServiceKaraoke
)

// Grade is a profile or a level of a codec. The zero value is a grade that is not known.
type Grade struct {
	number int
	known  bool
}

// KnownGrade returns a grade with a number.
//
// Parameters:
//   - number: the number in the standard of the codec.
func KnownGrade(number int) Grade { return Grade{number, true} }

// Known tells if the grade is known.
func (g Grade) Known() bool { return g.known }

// Or returns the number.
//
// Parameters:
//   - other: the result if the grade is not known.
func (g Grade) Or(other int) int {
	if g.known {
		return g.number
	}
	return other
}

// FieldOrder is the order of the two fields of an interlaced picture.
type FieldOrder int

// These are the values of [FieldOrder]. The first word is the field that is first in the stream, and the second word is
// the field that is first on the display.
const (
	FieldUnknown FieldOrder = iota
	FieldProgressive
	FieldTopTop
	FieldBottomBottom
	FieldTopBottom
	FieldBottomTop
)

// String returns the name that FFmpeg shows.
func (o FieldOrder) String() string {
	return [...]string{"unknown", "progressive", "tt", "bb", "tb", "bt"}[o]
}

// PictureStructure tells which part of a picture a packet contains.
type PictureStructure int

// These are the values of [PictureStructure].
const (
	StructureUnknown PictureStructure = iota
	StructureTopField
	StructureBottomField
	StructureFrame
)

// Packet holds encoded data.
type Packet struct {
	Data     []byte
	PTS      int64 // The presentation time in the time base of the stream, or avutil.NoTimestamp.
	DTS      int64 // The time to decode the packet, in the same time base, or avutil.NoTimestamp.
	Duration int64 // In the same time base.
	Position int64 // The position in the input file. It is negative if the packet does not come from a file.
	Stream   int   // The index of the stream in the file.

	// TimeBase is the unit of the times. Demuxers and codecs do not set it, because a stream has one time base. It is
	// for programs that send packets of different streams to one function. [OpenDecoder] sets it for subtitle decoders.
	TimeBase avutil.Rational

	Key     bool // True if a decoder can start with this packet.
	Corrupt bool // True if data is missing.

	// SkipStart and SkipEnd are the numbers of samples to remove from the start and the end of the decoded audio. The start
	// can continue in the next packets.
	SkipStart, SkipEnd int

	Discard bool // True if a decoder needs the packet, but its frames must not be shown.

	Disposable bool // True if other packets can be decoded without this packet.

	SideData SideDataList

	// Frame is the contents of a packet of the codec [WrappedFrame], which has no data. It is nil for other codecs.
	Frame *avutil.Frame

	// Opaque is a value for the program. Bitstream filters keep it.
	Opaque any

	buffer *avutil.Buffer
}

// Allocate gives a packet new memory. The old memory of the packet is released.
//
// Parameters:
//   - size: the number of bytes.
func (p *Packet) Allocate(size int) {
	p.buffer.Release()
	p.buffer = avutil.NewBuffer(size)
	p.Data = p.buffer.Data
}

// Source describes the packet for a frame.
func (p *Packet) Source() *avutil.FrameSource {
	return &avutil.FrameSource{PTS: p.PTS, Position: p.Position, Size: len(p.Data)}
}

// Buffer returns the memory of the packet. A decoder can use it to make a frame without a copy.
func (p *Packet) Buffer() *avutil.Buffer { return p.buffer }

// SetBuffer connects a packet to memory that it shares. The packet adds its own reference.
//
// Parameters:
//   - b: the memory. It can be nil if the garbage collector owns the memory.
//   - data: the part of the memory that is the packet.
func (p *Packet) SetBuffer(b *avutil.Buffer, data []byte) {
	b.Retain()
	p.buffer.Release()
	p.buffer, p.Data = b, data
}

// SetTimes sets the times of a packet that contains one full frame.
//
// Parameters:
//   - f: the frame.
func (p *Packet) SetTimes(f *avutil.Frame) {
	p.PTS, p.DTS, p.Duration, p.Key = f.PTS, f.PTS, f.Duration, true
	if skip, found := avutil.FindFrameData[avutil.SkipSamples](f.SideData); found {
		p.SkipStart, p.SkipEnd = skip.Start, skip.End
	}
}

// Rescale converts the times and the duration to a different time base.
//
// Parameters:
//   - from, to: the time bases.
func (p *Packet) Rescale(from, to avutil.Rational) {
	p.PTS, p.DTS = avutil.RescaleTime(p.PTS, from, to), avutil.RescaleTime(p.DTS, from, to)
	if p.Duration > 0 {
		p.Duration = avutil.RescaleTime(p.Duration, from, to)
	}
}

// Shift adds a value to the times that are known.
//
// Parameters:
//   - offset: the value.
func (p *Packet) Shift(offset int64) {
	if p.PTS != avutil.NoTimestamp {
		p.PTS += offset
	}
	if p.DTS != avutil.NoTimestamp {
		p.DTS += offset
	}
}

// Share returns a new packet that uses the same memory. Both packets must be released.
func (p *Packet) Share() *Packet {
	shared := *p
	shared.buffer.Retain()
	if p.Frame != nil {
		shared.Frame = p.Frame.Share()
	}
	return &shared
}

// Take moves the contents to a new packet. The old packet becomes empty.
func (p *Packet) Take() *Packet {
	moved := *p
	*p = Packet{}
	return &moved
}

// Release makes the packet empty and releases its memory. Then the packet can be used again.
func (p *Packet) Release() {
	p.buffer.Release()
	if p.Frame != nil {
		p.Frame.Release()
	}
	*p = Packet{}
}

// Decoder converts packets to frames.
type Decoder interface {
	// Parameters returns the format of the frames.
	Parameters() *Parameters

	// Decode decodes one packet and calls emit for each complete frame. A nil packet shows the end of the
	// stream. The frame is valid only until emit returns.
	Decode(packet *Packet, emit func(*avutil.Frame) error) error
}

// Encoder converts frames to packets.
type Encoder interface {
	// Parameters returns the format of the packets. If FrameSize is not zero, all audio frames except the last one must have
	// this number of samples, and the times of the frames and packets are numbers of samples. [OpenEncoder] does this.
	Parameters() *Parameters

	// Encode encodes one frame and calls emit for each complete packet. A nil frame shows the end of the
	// stream. The packet is valid only until emit returns.
	Encode(frame *avutil.Frame, emit func(*Packet) error) error
}

// Exporter is a decoder or a demuxer that has values from the stream for the user.
type Exporter interface {
	// Exported returns the values. A program can call it before the first packet.
	Exported() []ExportedValue
}

// ExportedValue is one value of an [Exporter] as text.
type ExportedValue struct{ Name, Value string }

// wrapper is a decoder that changes the frames of a different decoder.
type wrapper interface {
	// Unwrap returns the other decoder.
	Unwrap() Decoder
}

// DecoderAs finds an interface of a decoder, such as [Exporter]. The second result is false if the decoder does not have it.
//
// Parameters:
//   - d: the decoder from [OpenDecoder]. It can be nil.
func DecoderAs[T any](d Decoder) (value T, found bool) {
	for {
		if value, found = d.(T); found {
			return value, true
		}
		w, wrapped := d.(wrapper)
		if !wrapped {
			return value, false
		}
		d = w.Unwrap()
	}
}

// Closer is a decoder or an encoder that has resources outside of the program, such as a session of a device.
type Closer interface{ Close() }

// Close releases the resources of a decoder or an encoder. The codec must not be used again.
//
// Parameters:
//   - codec: the decoder or the encoder. It can be nil.
func Close(codec any) {
	if c, ok := codec.(Closer); ok {
		c.Close()
	}
}

// DeviceSupport is a type of device that a codec can use.
type DeviceSupport struct {
	Type   string             // The name of the type, such as "cuda".
	Format avutil.PixelFormat // The format of the frames in the device.
}

// Descriptor contains the information that decoders and encoders have in common.
type Descriptor struct {
	Name     string // The name that a user gives, such as "pcm_s16le".
	LongName string
	ID       ID
	Type     MediaType

	Devices []DeviceSupport // It is empty for a codec that does not use a device.

	// Options lists the names of the options that the codec reads.
	Options []string

	// Preferred tells to use this component if there are several for the codec. Without it, the first name has priority.
	Preferred bool

	Experimental bool // The user must permit this codec with the option "strict experimental".
}

// DecoderDescriptor describes a decoder.
type DecoderDescriptor struct {
	Descriptor

	// ChannelsFromData is true if the decoder must decode one packet to find the correct format of the audio.
	ChannelsFromData bool

	// New makes a decoder for a stream.
	New func(stream *Parameters, options *avutil.Options) (Decoder, error)
}

// StatisticsEncoder is an [Encoder] that can encode a stream in two passes. The program must keep the statistics of the first
// pass, and give them to the encoder for the second pass in the option "stats".
type StatisticsEncoder interface {
	Encoder
	// Statistics returns the statistics for the last packet.
	Statistics() string
}

// VideoSupport has the properties of the frames that a video encoder accepts. An empty list or a zero accepts all values.
type VideoSupport struct {
	PixelFormats []avutil.PixelFormat // The best format is first.
	FrameRates   []avutil.Rational
	RateLimit    int // The largest numerator and denominator of the frame rate.
	Ranges       []avutil.ColorRange
	// UnofficialRanges replaces the field Ranges if the option strict permits formats that are not standard. It can be empty.
	UnofficialRanges []avutil.ColorRange
	Location         avutil.ChromaLocation
	Location422      avutil.ChromaLocation // The location for the pixel format yuv422p, if it is different.
}

// EncoderDescriptor describes an encoder.
type EncoderDescriptor struct {
	Descriptor

	// SampleFormats lists the formats that an audio encoder accepts, with the best one first.
	SampleFormats []avutil.SampleFormat
	VideoSupport
	// SampleRates and Layouts list the values that an audio encoder accepts. They are empty if it accepts all values.
	SampleRates []int
	Layouts     []avutil.ChannelLayout

	// AnyFrameSize is true if the encoder accepts all numbers of samples in a frame. If it is false, the field FrameSize of
	// the frames has the size of the first frame, and the encoder must set FrameSize in its parameters.
	AnyFrameSize bool

	// SmallLastFrame is true if the last audio frame can have fewer samples than FrameSize. If it is false, [OpenEncoder]
	// fills the last frame with silence.
	SmallLastFrame bool

	// StatisticsFile is true if the encoder reads and writes the statistics of two passes itself. The option "stats" then has the
	// path of the file. If it is false, refer to [StatisticsEncoder].
	StatisticsFile bool

	// New makes an encoder for frames with the given format.
	New func(frames *Parameters, options *avutil.Options) (Encoder, error)
}

var (
	decoders registry.Registry[DecoderDescriptor]
	encoders registry.Registry[EncoderDescriptor]

	accelerators registry.Registry[DecoderDescriptor]
)

// RegisterDecoder adds a decoder. Call it only from an init function.
func RegisterDecoder(d *DecoderDescriptor) { decoders.Add(d.Name, d) }

// RegisterAccelerator adds a decoder that uses a device. It replaces the usual decoder of its codec only if a user asks for
// the type of device. Call the function only from an init function.
//
// New returns the error [avutil.ErrUnsupported] if the device cannot decode the stream. Decode can also return this error,
// but only for a packet with which a decoder can start. The program then uses the usual decoder.
func RegisterAccelerator(d *DecoderDescriptor) { accelerators.Add(d.Name, d) }

// AcceleratorsFor returns the decoders that can replace the usual decoder of a codec, in the order of their names.
//
// Parameters:
//   - id: the codec.
func AcceleratorsFor(id ID) (found []*DecoderDescriptor) {
	for d := range accelerators.All() {
		if d.ID == id {
			found = append(found, d)
		}
	}
	return found
}

// RegisterEncoder adds an encoder. Call it only from an init function.
func RegisterEncoder(e *EncoderDescriptor) { encoders.Add(e.Name, e) }

// Decoders returns all decoders in the order of their names.
func Decoders() iter.Seq[*DecoderDescriptor] { return decoders.All() }

// Encoders returns all encoders in the order of their names.
func Encoders() iter.Seq[*EncoderDescriptor] { return encoders.All() }

// DecoderByName returns the decoder with a name.
func DecoderByName(name string) (*DecoderDescriptor, error) {
	if d := decoders.Get(name); d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("unknown decoder %q", name)
}

// EncoderByName returns the encoder with a name.
func EncoderByName(name string) (*EncoderDescriptor, error) {
	if e := encoders.Get(name); e != nil {
		return e, nil
	}
	return nil, fmt.Errorf("unknown encoder %q", name)
}

// find returns the component for a codec. The preferred component has priority, and then the first name.
//
// Parameters:
//   - all: the components in the order of their names.
//   - id: the codec.
//   - kind: "decoder" or "encoder", for the error.
//   - describe: returns the description of a component.
func find[T any](all iter.Seq[*T], id ID, kind string, describe func(*T) *Descriptor) (*T, error) {
	var found *T
	for c := range all {
		if d := describe(c); d.ID == id && (found == nil || d.Preferred) {
			found = c
		}
	}
	if found == nil {
		return nil, fmt.Errorf("%s for codec %s: %w", kind, id, avutil.ErrUnsupported)
	}
	return found, nil
}

// FindDecoder returns a decoder for a codec.
func FindDecoder(id ID) (*DecoderDescriptor, error) {
	return find(decoders.All(), id, "decoder", func(d *DecoderDescriptor) *Descriptor { return &d.Descriptor })
}

// FindEncoder returns an encoder for a codec.
func FindEncoder(id ID) (*EncoderDescriptor, error) {
	return find(encoders.All(), id, "encoder", func(d *EncoderDescriptor) *Descriptor { return &d.Descriptor })
}
