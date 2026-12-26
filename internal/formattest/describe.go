// Text descriptions of files for the tests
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

package formattest

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Describe returns the packets, the streams and the programs of a file. Each line has the values that the program ffprobe
// of FFmpeg shows for one of them:
//   - A packet: the stream, the times, the duration, the size, the position and the flags.
//   - A stream: the position, the codec, the profile, the level, the number of the stream, the format, the rates, the start,
//     the duration, the size of the extradata, the dispositions and the metadata.
//   - A program: the number, the packets with its table and its clock, the streams and the metadata.
//
// Parameters:
//   - in: the input.
//   - packets: the packets.
func Describe(in *avformat.Input, packets []*avcodec.Packet) string {
	var out strings.Builder
	for _, p := range packets {
		flags := []byte("___")
		for i, f := range []struct {
			set  bool
			name byte
		}{{p.Key, 'K'}, {p.Discard, 'D'}, {p.Corrupt, 'C'}} {
			if f.set {
				flags[i] = f.name
			}
		}
		fmt.Fprintf(&out, "%d,%s,%s,%d,%d,%d,%s\n", p.Stream, number(p.PTS), number(p.DTS), p.Duration, len(p.Data), p.Position, flags)
	}
	for _, s := range in.Streams {
		describeStream(&out, s)
	}
	for _, p := range in.Programs {
		streams := strings.Trim(fmt.Sprint(p.Streams), "[]")
		fmt.Fprintf(&out, "program,%d,%d,%d,%s,%s\n", p.Number, p.PMTPID, p.PCRPID, streams, describeMetadata(&p.Metadata))
	}
	return out.String()
}

// describeStream writes the line for a stream.
//
// Parameters:
//   - out: the output.
//   - s: the stream.
func describeStream(out *strings.Builder, s *avformat.Stream) {
	code := ""
	if s.Code != 0 {
		code = fmt.Sprintf("0x%x", uint32(s.Code))
	}
	fmt.Fprintf(out, "%d,%s,%s,%d,%s", s.Index, cmp.Or(s.ID, "unknown"), cmp.Or(s.ID.ProfileName(s.Profile), "unknown"), s.Level.Or(-99), code)
	switch s.Type {
	case avcodec.Video:
		aspect := "N/A"
		if a := s.GuessAspect(); a.Num != 0 {
			aspect = strings.ReplaceAll(a.String(), "/", ":")
		}
		fmt.Fprintf(out, ",%d,%d,%d,%s,%s,%s,%s,%s", s.Width, s.Height, s.VideoDelay, aspect, s.PixelFormat, s.Color.Range,
			s.Color.Location, s.FieldOrder)
	case avcodec.Audio:
		fmt.Fprintf(out, ",%d,%d,%s", s.SampleRate, s.Layout.Channels, s.Layout)
	}
	var dispositions []string
	for _, d := range avformat.DispositionNames {
		if s.Disposition&d.Value != 0 {
			dispositions = append(dispositions, d.Name)
		}
	}
	fmt.Fprintf(out, ",%s,%s,%s,%s,%s,%d,%s,%s\n", s.BaseRate, s.AverageRate, s.TimeBase, number(s.Start), number(s.Duration),
		len(s.Extradata), strings.Join(dispositions, "+"), describeMetadata(&s.Metadata))
}

// describeMetadata returns the names and the values in the metadata.
//
// Parameters:
//   - metadata: the metadata.
func describeMetadata(metadata *avutil.Dict) string {
	var entries []string
	for key, value := range metadata.All() {
		entries = append(entries, key+"="+value)
	}
	return strings.Join(entries, " ")
}

// number returns the text for a time.
//
// Parameters:
//   - time: the time.
func number(time int64) string {
	if time == avutil.NoTimestamp {
		return "N/A"
	}
	return fmt.Sprint(time)
}

// DescribeGroups returns the groups of streams as text.
//
// Parameters:
//   - in: the input.
func DescribeGroups(in *avformat.Input) string {
	var out strings.Builder
	for _, g := range in.Groups {
		values := strings.TrimPrefix(fmt.Sprintf("%+v", g.Parameters), "&")
		fmt.Fprintf(&out, "%d %s %s, disposition %d, entries", g.Code, g.Parameters.GroupName(), values, g.Disposition)
		for _, e := range g.Entries {
			if e.Stream != nil {
				fmt.Fprintf(&out, " %d", e.Stream.Code)
			} else {
				fmt.Fprintf(&out, " group %d", e.Group.Code)
			}
		}
		for _, s := range g.SideData {
			fmt.Fprintf(&out, ", %s (%d)", s.Type, len(s.Data))
		}
		out.WriteString("\n")
	}
	return out.String()
}
