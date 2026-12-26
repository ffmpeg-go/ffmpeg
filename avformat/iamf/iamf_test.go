// Tests of IAMF files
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

package iamf_test

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/iamf"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

const (
	frameSize = 960 // The number of samples in each packet.
	rate      = 48000
)

// opusHead is the header of an Opus stream with two channels and an initial padding of 312 samples.
var opusHead = []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")

// parameter returns a parameter for the samples of one packet.
//
// Parameters:
//   - kind: the purpose of the parameter.
//   - id: the number of the parameter.
//   - duration: the duration in the definition. It is zero if each packet has its own duration.
//   - values: the values of each block.
func parameter(kind iamf.ParameterKind, id, duration uint32, values ...iamf.Values) *iamf.Parameter {
	p := iamf.NewParameter(kind, len(values))
	p.ID, p.Rate, p.Duration, p.ConstantDuration = id, rate, duration, duration/uint32(max(len(values), 1))
	for i, v := range values {
		p.Blocks[i] = iamf.Block{Duration: frameSize / uint32(len(values)), Values: v}
	}
	return p
}

// fraction returns a number with 8 bits after the point.
//
// Parameters:
//   - numerator: the number of parts.
func fraction(numerator int) avutil.Rational { return avutil.Rational{Num: numerator, Den: 256} }

// layout returns a layout with a name.
//
// Parameters:
//   - name: the name.
func layout(name string) avutil.ChannelLayout {
	l, err := avutil.ParseLayout(name)
	if err != nil {
		panic(err)
	}
	return l
}

// surround returns a file with one element that has a layer for stereo and a layer for 5.1 channels. The packets of the first
// stream change the three types of parameters.
//
// Parameters:
//   - frames: the number of the packets in each stream.
func surround(frames int) formattest.File {
	f := formattest.File{Setup: func(out *avformat.Output) {
		element := &iamf.AudioElement{
			Layers:        []*iamf.Layer{iamf.NewLayer(), iamf.NewLayer()},
			Demixing:      parameter(iamf.ParameterDemixing, 7, frameSize, &iamf.Demixing{Mode: 2}),
			ReconGain:     parameter(iamf.ParameterReconGain, 8, frameSize, &iamf.ReconGain{}),
			DefaultWeight: 5,
		}
		element.Layers[0].Layout, element.Layers[1].Layout = avutil.Stereo, layout("5.1(side)")
		element.Layers[1].ReconGain = true
		element.Layers[1].GainChannels, element.Layers[1].OutputGain = iamf.GainFL|iamf.GainBR, fraction(-100)

		mix, submix, part := &iamf.MixPresentation{}, iamf.NewSubmix(), iamf.NewSubmixElement(300)
		mix.Annotations.Set("en-us", "Mix")
		part.Annotations.Set("en-us", "Part")
		part.Gain = parameter(iamf.ParameterMixGain, 9, 0)
		submix.Output, submix.DefaultGain = parameter(iamf.ParameterMixGain, 10, 0), fraction(-512)
		submix.Elements = []*iamf.SubmixElement{part}
		speakers := iamf.NewSubmixLayout()
		speakers.System, speakers.TruePeak, speakers.AlbumLoudness = avutil.Stereo, fraction(-300), fraction(-5000)
		submix.Layouts = []*iamf.SubmixLayout{speakers}
		mix.Submixes = []*iamf.Submix{submix}

		first, second := out.AddGroup(300, element), out.AddGroup(400, mix)
		for i, l := range []avutil.ChannelLayout{avutil.Stereo, avutil.Stereo, avutil.Mono, avutil.Mono} {
			s := out.AddStream(avcodec.Parameters{
				Type: avcodec.Audio, ID: "opus", Extradata: opusHead, SampleRate: rate, Layout: l, FrameSize: frameSize,
			}, avutil.Rational{Num: 1, Den: rate})
			s.Code = 20 + i // Only the last streams have numbers that do not fit in the type of a unit.
			first.Add(s)
			second.Add(s)
		}
	}}
	noise := testmedia.Noise(100)
	for i := range frames {
		for stream := range 4 {
			// The first byte shows one frame of 20 ms.
			p := avcodec.Packet{Stream: stream, Data: append([]byte{0x78}, noise[:10*stream+i%7]...), Duration: frameSize, Key: true}
			p.PTS = int64(i * frameSize)
			p.DTS = p.PTS
			if stream == 0 {
				for kind, value := range changes(i) {
					p.SideData.Set(kind, value.Pack())
				}
			}
			f.Packets = append(f.Packets, p)
		}
	}
	return f
}

// changes returns the parameters of a packet.
//
// Parameters:
//   - i: the position of the packet.
func changes(i int) map[avcodec.SideDataType]*iamf.Parameter {
	gain := iamf.NewParameter(iamf.ParameterMixGain, 1).Blocks[0].Values.(*iamf.MixGain)
	gain.Animation, gain.Start = iamf.Animation(i%3), fraction(10*i)
	if gain.Animation >= iamf.AnimationLinear {
		gain.End = fraction(-20)
	}
	if gain.Animation == iamf.AnimationBezier {
		gain.Control, gain.ControlTime = fraction(-7), fraction(100)
	}
	recon := &iamf.ReconGain{}
	recon[1] = [12]uint8{2: 50, 3: 60} // The center and the low frequencies.
	return map[avcodec.SideDataType]*iamf.Parameter{
		avcodec.SideIAMFMixGain:   parameter(iamf.ParameterMixGain, 9, frameSize, gain),
		avcodec.SideIAMFDemixing:  parameter(iamf.ParameterDemixing, 7, frameSize, &iamf.Demixing{Mode: uint32(i % 3)}),
		avcodec.SideIAMFReconGain: parameter(iamf.ParameterReconGain, 8, frameSize, recon),
	}
}

// TestRoundTrip writes a file, reads it, and writes the results again. The two files must be equal.
func TestRoundTrip(t *testing.T) {
	want := surround(6)
	file := formattest.Write(t, "iamf", want)
	in, packets := formattest.Read(t, "", file, nil)
	if in.Format.Name != "iamf" || len(in.Groups) != 2 || len(in.Streams) != 4 || len(packets) != len(want.Packets) {
		t.Fatalf("got the format %s with %d groups, %d streams and %d packets", in.Format.Name, len(in.Groups), len(in.Streams), len(packets))
	}
	for i, p := range packets {
		if !bytes.Equal(p.Data, want.Packets[i].Data) {
			t.Errorf("the data of the packet %d is different", i)
		}
	}
	for i := range 6 {
		for kind, want := range changes(i) {
			if got, correct := iamf.Unpack(packets[4*i].SideData.Get(kind)); !correct {
				t.Errorf("the packet %d has no correct %s", 4*i, kind)
			} else if !reflect.DeepEqual(got, want) {
				t.Errorf("packet %d, %s: got %+v, want %+v", 4*i, kind, got, want)
			}
		}
	}

	again := formattest.Copy(in, packets, nil)
	setup := again.Setup
	again.Setup = func(out *avformat.Output) {
		setup(out)
		for i, s := range in.Streams {
			out.Streams[i].Code = s.Code
		}
		for _, g := range in.Groups {
			copied := out.AddGroup(g.Code, g.Parameters)
			for _, i := range g.Streams() {
				copied.Add(out.Streams[i])
			}
		}
	}
	if !bytes.Equal(formattest.Write(t, "iamf", again), file) {
		t.Error("the copy is different")
	}
}

// TestIncorrectGroups writes files with streams that do not agree with their groups.
func TestIncorrectGroups(t *testing.T) {
	for name, change := range map[string]func(*avformat.Output){
		"the channel layout": func(out *avformat.Output) {
			out.Groups[0].Parameters.(*iamf.AudioElement).Layers[1].Layout = layout("7.0")
		},
		"the missing layers": func(out *avformat.Output) { out.Groups[0].Parameters.(*iamf.AudioElement).Layers = nil },
		"the unknown element": func(out *avformat.Output) {
			out.Groups[1].Parameters.(*iamf.MixPresentation).Submixes[0].Elements[0].Element = 5
		},
		"the missing group": func(out *avformat.Output) { out.Groups = out.Groups[:1] },
		"the codec":         func(out *avformat.Output) { out.Streams[0].ID = "vorbis" },
	} {
		f := surround(1)
		descriptor, err := avformat.MuxerByName("iamf")
		if err != nil {
			t.Fatal(err)
		}
		out := avformat.NewOutput(&testmedia.Memory{}, descriptor)
		f.Setup(out)
		change(out)
		if out.WriteHeader(nil) == nil {
			t.Errorf("%s: there is no error", name)
		}
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) {
	formattest.Damage(t, "iamf", formattest.Write(t, "iamf", surround(6)), nil)
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "iamf", nil, formattest.Write(f, "iamf", surround(3)))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "iamf", formattest.Write(b, "iamf", surround(2000)))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) { formattest.BenchmarkWrite(b, "iamf", surround(2000)) }
