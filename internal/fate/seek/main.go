// Seek test
// Copyright (c) 2003 Fabrice Bellard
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

// Ported to Go from libavformat/tests/seek.c in FFmpeg 9.1.

// Command seek goes to many positions of a file and shows the packet at each position. The FATE tests of FFmpeg use it.
package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// errorName returns the text for the result of an operation, as in FFmpeg.
//
// Parameters:
//   - err: the error, or nil.
func errorName(err error) string {
	switch {
	case err == nil:
		return " 0"
	case errors.Is(err, io.EOF):
		return "-EOF"
	}
	return "-1"
}

// timeText returns a time in seconds.
//
// Parameters:
//   - time: the time.
//   - base: its unit.
func timeText(time int64, base avutil.Rational) string {
	if time == avutil.NoTimestamp {
		return " NOPTS   "
	}
	time = avutil.RescaleTime(time, base, avutil.Microseconds)
	sign := ' '
	if time < 0 {
		sign, time = '-', -time
	}
	return fmt.Sprintf("%c%d.%06d", sign, time/1000000, time%1000000)
}

// settings contains the options of the command.
type settings struct {
	first, lowest int64 // The position of the first seek and its lower limit, or avutil.NoTimestamp.
	back          bool  // The first seek must go to a position before the time.
	stream        int   // The stream of the first seek, or -1.
	frames        int   // The number of packets to show after each seek.
	duration      int64 // The part of the file to use, in seconds.
}

// parse reads the options of the command.
//
// Parameters:
//   - arguments: the arguments after the file name.
//
// The second result contains the options of the demuxer.
func parse(arguments []string) (settings, map[string]string, error) {
	s := settings{first: avutil.NoTimestamp, lowest: avutil.NoTimestamp, stream: -1, frames: 1, duration: 4}
	hints := map[string]string{"ch_layout": "mono", "sample_rate": "22050"}
	for ; len(arguments) >= 2; arguments = arguments[2:] {
		name, value := arguments[0], arguments[1]
		number, err := strconv.ParseInt(value, 10, 64)
		switch name {
		case "-seekforw":
			s.first = number
		case "-seekback":
			s.first, s.back = number, true
		case "-seekmin":
			s.lowest = number
		case "-stream_id":
			s.stream = int(number)
		case "-frames":
			s.frames = int(number)
		case "-duration":
			s.duration = number
		case "-fastseek":
			if number != 0 {
				hints["fflags"] = "+fastseek"
			}
		default:
			hints[name[1:]], err = value, nil
		}
		if err != nil {
			return s, nil, err
		}
	}
	return s, hints, nil
}

// showPacket reads a packet and writes its properties.
//
// Parameters:
//   - in: the file.
func showPacket(in *avformat.Input) error {
	var p avcodec.Packet
	defer p.Release()
	if err := in.ReadPacket(&p); err != nil {
		fmt.Printf("ret:%s\n", errorName(err))
		return err
	}
	base, flags := in.Streams[p.Stream].TimeBase, 0
	for i, set := range []bool{p.Key, p.Corrupt, p.Discard} {
		if set {
			flags |= 1 << i
		}
	}
	fmt.Printf("ret:%-10s st:%2d flags:%d dts:%s pts:%s pos:%7d size:%6d",
		" 0", p.Stream, flags, timeText(p.DTS, base), timeText(p.PTS, base), p.Position, len(p.Data))
	if p.SkipStart != 0 || p.SkipEnd != 0 {
		fmt.Printf(" skip:%d discard:%d", p.SkipStart, p.SkipEnd)
	}
	fmt.Println()
	return nil
}

// run does the test.
//
// Parameters:
//   - path: the name of the file.
//   - arguments: the other arguments.
func run(path string, arguments []string) error {
	s, hints, err := parse(arguments)
	if err != nil {
		return err
	}
	in, err := avformat.OpenInput(path, avformat.InputOptions{Hints: hints})
	if err != nil {
		return err
	}
	defer in.Close()
	if s.first != avutil.NoTimestamp {
		var stream *avformat.Stream
		if s.stream >= 0 {
			stream = in.Streams[s.stream]
		}
		low, high := int64(math.MinInt64), s.first
		if !s.back {
			if low, high = s.first, math.MaxInt64; s.lowest != avutil.NoTimestamp {
				low = s.lowest
			}
		}
		in.SeekRange(stream, low, s.first, high, 0) // As in FFmpeg, the next packet shows the result.
	}
	const last = 26
	for i := 0; ; i++ {
		if err == nil {
			for range s.frames {
				err = showPacket(in)
			}
		}
		if i >= last {
			return nil
		}
		number := (i>>1)%(len(in.Streams)+1) - 1
		time := int64(i)*19362894167%(s.duration*1000000) - 1000000
		var stream *avformat.Stream
		base := avutil.Microseconds
		if number >= 0 {
			stream = in.Streams[number]
			time, base = avutil.RescaleTime(time, base, stream.TimeBase), stream.TimeBase
		}
		if i&1 != 0 {
			err = in.SeekRange(stream, math.MinInt64, time, time, 0)
		} else {
			err = in.SeekRange(stream, time, time, math.MaxInt64, 0)
		}
		fmt.Printf("ret:%-10s st:%2d flags:%d  ts:%s\n", errorName(err), number, i&1, timeText(time, base))
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Printf("usage: %s input_file\n", os.Args[0])
		os.Exit(1)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "cannot open", os.Args[1]+":", err)
		os.Exit(1)
	}
}
